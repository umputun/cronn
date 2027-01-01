package web

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnsiStyle_Parse(t *testing.T) {
	tests := []struct {
		name string
		line string
		want []logSpan
	}{
		{name: "empty", line: "", want: nil},
		{name: "plain", line: "no codes [36m here", want: []logSpan{{Text: "no codes [36m here"}}},
		{name: "color and reset", line: "\x1b[36m[cookies]\x1b[0m opening",
			want: []logSpan{{Text: "[cookies]", Class: "fg-6"}, {Text: " opening"}}},
		{name: "empty parameters reset", line: "\x1b[31mred\x1b[mplain", want: []logSpan{{Text: "red", Class: "fg-1"}, {Text: "plain"}}},
		{name: "bright colors share the base ones", line: "\x1b[91ma\x1b[102mb", want: []logSpan{{Text: "a", Class: "fg-1"}, {Text: "b", Class: "fg-1 bg-2"}}},
		{name: "attributes", line: "\x1b[1;2;3;4mall\x1b[22mno weight\x1b[23;24mplain",
			want: []logSpan{{Text: "all", Class: "bold dim italic underline"}, {Text: "no weight", Class: "italic underline"}, {Text: "plain"}}},
		{name: "default colors", line: "\x1b[31;42ma\x1b[39mb\x1b[49mc",
			want: []logSpan{{Text: "a", Class: "fg-1 bg-2"}, {Text: "b", Class: "bg-2"}, {Text: "c"}}},
		{name: "inverse swaps colors", line: "\x1b[31;42;7ma\x1b[27mb", want: []logSpan{{Text: "a", Class: "fg-2 bg-1"}, {Text: "b", Class: "fg-1 bg-2"}}},
		{name: "inverse of default colors", line: "\x1b[7ma", want: []logSpan{{Text: "a", Class: "bg-7"}}},
		{name: "256 colors", line: "\x1b[38;5;9ma\x1b[38;5;208mb\x1b[48;5;244mc",
			want: []logSpan{{Text: "a", Class: "fg-1"}, {Text: "b", Class: "fg-rgb", FG: "#ff8700"},
				{Text: "c", Class: "fg-rgb bg-rgb", FG: "#ff8700", BG: "#808080"}}},
		{name: "true color", line: "\x1b[1;38;2;1;2;255;4ma", want: []logSpan{{Text: "a", Class: "fg-rgb bold underline", FG: "#0102ff"}}},
		{name: "colon forms are ignored", line: "\x1b[38:5:208;1ma", want: []logSpan{{Text: "a", Class: "bold"}}},
		{name: "invalid colors are ignored", line: "\x1b[38;5;256ma\x1b[38;2;1;2mb\x1b[38mc\x1b[38;5md\x1b[38;9;1me\x1b[99999999999999999999mf",
			want: []logSpan{{Text: "abcdef"}}},
		{name: "underline color is ignored with its arguments", line: "\x1b[31;4;58;2;255;0;0ma\x1b[58;5;1mb",
			want: []logSpan{{Text: "ab", Class: "fg-1 underline"}}},
		{name: "zero-padded codes", line: "\x1b[038;05;208ma\x1b[00mb\x1b[01mc",
			want: []logSpan{{Text: "a", Class: "fg-rgb", FG: "#ff8700"}, {Text: "b"}, {Text: "c", Class: "bold"}}},
		{name: "intermediate bytes make another code", line: "\x1b[31 ma\x1b[31$mb", want: []logSpan{{Text: "ab"}}},
		{name: "other codes are dropped", line: "\x1b[2K\x1b[1Aa\x1b[?25lb\x1b(Bc\x1b[>4;1md\x1b7e\x1bPq#0\x1b\\f", want: []logSpan{{Text: "abcdef"}}},
		{name: "links keep their text only", line: "\x1b]8;;http://example.com\x07link\x1b]8;;\x1b\\ end", want: []logSpan{{Text: "link end"}}},
		{name: "unterminated codes keep the text after them", line: "a\x1b]0;title", want: []logSpan{{Text: "a0;title"}}},
		{name: "cut code at the end", line: "a\x1b[3", want: []logSpan{{Text: "a"}}},
		{name: "lone escape at the end", line: "a\x1b", want: []logSpan{{Text: "a"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var style ansiStyle
			assert.Equal(t, tt.want, style.parse(tt.line))
		})
	}
}

func TestAnsiStyle_ParseKeepsStyleAcrossLines(t *testing.T) {
	var style ansiStyle
	assert.Equal(t, []logSpan{{Text: "one", Class: "fg-1"}}, style.parse("\x1b[31mone"))
	assert.Equal(t, []logSpan{{Text: "two", Class: "fg-1"}, {Text: " end"}}, style.parse("two\x1b[0m end"))
	assert.Equal(t, []logSpan{{Text: "three"}}, style.parse("three"))
}

func TestAnsiStyle_ParseJoinsCodeCutByLineBreak(t *testing.T) {
	tests := []struct {
		name          string
		first, second string
		want          []logSpan
	}{
		{name: "in parameters", first: "\x1b[32mINFO\x1b[0", second: "m request", want: []logSpan{{Text: " request"}}},
		{name: "after the bracket", first: "\x1b[32mINFO\x1b[", second: "31mERR", want: []logSpan{{Text: "ERR", Class: "fg-1"}}},
		{name: "after the escape", first: "\x1b[32mINFO\x1b", second: "[0m request", want: []logSpan{{Text: " request"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var style ansiStyle
			assert.Equal(t, []logSpan{{Text: "INFO", Class: "fg-2"}}, style.parse(tt.first))
			assert.Equal(t, tt.want, style.parse(tt.second))
			assert.Equal(t, tt.want, style.parse(tt.want[0].Text), "the cut code is used once")
		})
	}
}

func TestLogLines_RenderColors(t *testing.T) {
	s := &Server{}
	tmpl, err := s.parseTemplates()
	require.NoError(t, err)
	var buf bytes.Buffer
	lines := s.logLines("\x1b[36m<b>x</b>\x1b[0m y\n\x1b[38;5;208;48;2;1;2;3mz\x1b[0m\n\x1b[31mERR\x1b[0mOR")
	require.NoError(t, tmpl["partials"].ExecuteTemplate(&buf, "log-lines", lines))
	assert.Equal(t, `<div><span class="fg-6">&lt;b&gt;x&lt;/b&gt;</span> y</div>`+
		`<div><span class="fg-rgb bg-rgb" style="--ink: #ff8700; --fill: #010203">z</span></div>`+
		`<div class="err"><span class="fg-1">ERR</span>OR</div>`, buf.String())
}
