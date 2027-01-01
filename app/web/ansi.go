package web

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// ansiCode matches one terminal escape sequence: a CSI one, its parameters and final byte captured, a
// terminated string one (title, link), or a short one. An unterminated string one matches only its first two
// bytes, so the text after it stays
var ansiCode = regexp.MustCompile(`\x1b(?:\[([\x30-\x3f]*)[\x20-\x2f]*([\x40-\x7e]?)` +
	`|[\]PX^_][^\x07\x1b]*(?:\x07|\x1b\\)` +
	`|[\x20-\x2f]*[\x30-\x7e]?)`)

// ansiCut matches a CSI sequence with no final byte yet at the end of a line
var ansiCut = regexp.MustCompile(`\x1b(?:\[[\x20-\x3f]*)?$`)

// logSpan is a part of a log line in one text style
type logSpan struct {
	Text  string
	Class string // empty for plain text
	FG    string // #rrggbb of an fg-rgb class
	BG    string // #rrggbb of a bg-rgb class
}

// ansiStyle is the text style set by the escape sequences read so far. A color is a theme color number
// (0-7), #rrggbb, or empty for the default one
type ansiStyle struct {
	fg, bg                                string
	bold, dim, italic, underline, inverse bool

	cut string // start of a sequence the next line continues
}

// parse splits a line into styled spans and drops its escape sequences. The style it ends with applies to the
// next line, as in a terminal. So does a cut sequence: output capture ends a line wherever a read from the job
// ended, which can be inside one
func (a *ansiStyle) parse(line string) []logSpan {
	line = a.cut + line
	cut := ansiCut.FindString(line)
	line = strings.TrimSuffix(line, cut)

	var spans []logSpan
	add := func(text string) {
		if text == "" {
			return
		}
		span := a.span(text)
		if n := len(spans); n > 0 {
			if last := &spans[n-1]; last.Class == span.Class && last.FG == span.FG && last.BG == span.BG {
				last.Text += text
				return
			}
		}
		spans = append(spans, span)
	}

	pos := 0
	for _, m := range ansiCode.FindAllStringSubmatchIndex(line, -1) {
		add(line[pos:m[0]])
		pos = m[1]
		if m[4] >= 0 && m[3] == m[4] && line[m[4]:m[5]] == "m" { // bytes between the two make it another code
			a.apply(line[m[2]:m[3]])
		}
	}
	add(line[pos:])
	a.cut = cut
	return spans
}

// apply updates the style with the parameters of one SGR ("m") sequence. Codes it does not know are ignored
func (a *ansiStyle) apply(params string) {
	if strings.ContainsAny(params, "<=>?") {
		return // a private sequence, not a style
	}
	args := strings.Split(params, ";")
	for i := 0; i < len(args); i++ {
		if args[i] == "" {
			args[i] = "0"
		}
		code, err := strconv.Atoi(args[i])
		if err != nil {
			continue
		}
		if code != 38 && code != 48 && code != 58 {
			a.applyCode(code)
			continue
		}
		color, used := a.extendedColor(args[i+1:])
		i += used
		if color != "" && code == 38 {
			a.fg = color
		}
		if color != "" && code == 48 {
			a.bg = color
		}
	}
}

// applyCode applies one single-number style code
func (a *ansiStyle) applyCode(code int) {
	switch code {
	case 0:
		*a = ansiStyle{}
	case 1:
		a.bold = true
	case 2:
		a.dim = true
	case 3:
		a.italic = true
	case 4:
		a.underline = true
	case 7:
		a.inverse = true
	case 22:
		a.bold, a.dim = false, false
	case 23:
		a.italic = false
	case 24:
		a.underline = false
	case 27:
		a.inverse = false
	case 30, 31, 32, 33, 34, 35, 36, 37, 90, 91, 92, 93, 94, 95, 96, 97:
		a.fg = strconv.Itoa(code % 10)
	case 39:
		a.fg = ""
	case 40, 41, 42, 43, 44, 45, 46, 47, 100, 101, 102, 103, 104, 105, 106, 107:
		a.bg = strconv.Itoa(code % 10)
	case 49:
		a.bg = ""
	}
}

// extendedColor reads the arguments of a 38, 48 or 58 (underline color) code, 5;n or 2;r;g;b, and returns the
// color, empty if it is invalid, with the number of arguments it took
func (a *ansiStyle) extendedColor(args []string) (color string, used int) {
	if len(args) == 0 {
		return "", 0
	}
	count := map[string]int{"5": 1, "2": 3}[strings.TrimLeft(args[0], "0")]
	if count == 0 || len(args) <= count {
		return "", len(args)
	}
	nums := make([]uint8, count)
	for i := range nums {
		n, err := strconv.ParseUint(args[i+1], 10, 8)
		if err != nil {
			return "", count + 1
		}
		nums[i] = uint8(n)
	}
	if count == 1 {
		return a.paletteColor(int(nums[0])), 2
	}
	return fmt.Sprintf("#%02x%02x%02x", nums[0], nums[1], nums[2]), 4
}

// paletteColor maps a number of the 256-color palette: 16 theme colors, a 6x6x6 color cube and 24 grays
func (a *ansiStyle) paletteColor(n int) string {
	if n < 16 {
		return strconv.Itoa(n % 8)
	}
	if n >= 232 {
		gray := 8 + (n-232)*10
		return fmt.Sprintf("#%02x%02x%02x", gray, gray, gray)
	}
	levels := [6]int{0, 95, 135, 175, 215, 255}
	n -= 16
	return fmt.Sprintf("#%02x%02x%02x", levels[n/36], levels[n/6%6], levels[n%6])
}

// span makes a span of text in the style as it stands
func (a *ansiStyle) span(text string) logSpan {
	res := logSpan{Text: text}
	fg, bg := a.fg, a.bg
	if a.inverse {
		fg, bg = bg, fg
		if bg == "" {
			bg = "7" // the default text color
		}
	}

	var classes []string
	if strings.HasPrefix(fg, "#") {
		res.FG, fg = fg, "rgb"
	}
	if fg != "" {
		classes = append(classes, "fg-"+fg)
	}
	if strings.HasPrefix(bg, "#") {
		res.BG, bg = bg, "rgb"
	}
	if bg != "" {
		classes = append(classes, "bg-"+bg)
	}
	if a.bold {
		classes = append(classes, "bold")
	}
	if a.dim {
		classes = append(classes, "dim")
	}
	if a.italic {
		classes = append(classes, "italic")
	}
	if a.underline {
		classes = append(classes, "underline")
	}
	res.Class = strings.Join(classes, " ")
	return res
}
