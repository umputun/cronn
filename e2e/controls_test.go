//go:build e2e

package e2e

import (
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// clickSort clicks a sort column header and waits for it to show the expected direction
func clickSort(t *testing.T, page playwright.Page, mode, dir string) {
	t.Helper()
	_, err := page.ExpectResponse(`**/api/sort-mode`, func() error { return page.Locator("#sort-" + mode).Click() })
	require.NoError(t, err)
	waitVisible(t, page.Locator("#sort-"+mode+`.on[data-dir="`+dir+`"]`))
}

// clickPill clicks a filter pill and waits for it to become the active one
func clickPill(t *testing.T, page playwright.Page, mode string) {
	t.Helper()
	_, err := page.ExpectResponse(`**/api/filter-mode`, func() error { return page.Locator("#pill-" + mode).Click() })
	require.NoError(t, err)
	waitVisible(t, page.Locator("#pill-"+mode+".on"))
}

// stableRows returns the grid order and the job state it was rendered from. A scheduled run can
// land between the render and the API read, so the read brackets a fresh poll and repeats when
// the state moved inside it
func stableRows(t *testing.T, page playwright.Page) ([]string, map[string]apiJob) {
	t.Helper()
	for range 3 {
		before := allJobs(t)
		_, err := page.Evaluate(`() => { document.querySelector('#rows .it').dataset.stale = '1' }`)
		require.NoError(t, err)
		_, err = page.WaitForFunction(`() => !document.querySelector('#rows [data-stale]')`, nil,
			playwright.PageWaitForFunctionOptions{Timeout: new(8000.0)})
		require.NoError(t, err)
		ids := rowIDs(t, page)
		after := allJobs(t)
		if reflect.DeepEqual(before, after) {
			return ids, after
		}
	}
	t.Fatal("job state kept changing during the read")
	return nil, nil
}

// assertSorted checks the grid order: jobs with a value first, ascending or descending, the rest
// after them in either direction
func assertSorted(t *testing.T, page playwright.Page, value func(apiJob) (time.Time, bool), desc bool) {
	t.Helper()
	ids, jobs := stableRows(t, page)
	require.Len(t, ids, totalJobs)
	var prev time.Time
	seenEmpty := false
	for i, id := range ids {
		v, ok := value(jobs[id])
		if !ok {
			seenEmpty = true
			continue
		}
		assert.False(t, seenEmpty, "row %d (%s) has a value after a row without one", i, id)
		if !prev.IsZero() {
			outOfOrder := v.Before(prev)
			if desc {
				outOfOrder = v.After(prev)
			}
			assert.False(t, outOfOrder, "row %d (%s) out of order", i, id)
		}
		prev = v
	}
}

func lastRunOf(j apiJob) (time.Time, bool) { return j.LastRun, !j.LastRun.IsZero() }

func nextRunOf(j apiJob) (time.Time, bool) { return j.NextRun, j.Enabled && !j.NextRun.IsZero() }

func TestTheme_ToggleDarkLight(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)

	initialTheme, err := page.Locator("html").GetAttribute("data-theme")
	require.NoError(t, err)
	newTheme := clickThemeToggle(t, page, initialTheme)
	assert.NotEqual(t, initialTheme, newTheme, "theme should change after toggle")
	clickThemeToggle(t, page, newTheme)
}

func TestTheme_ToggleReachableOnPhone(t *testing.T) {
	page := newPageSized(t, 390, 844)
	navigateToDashboard(t, page)

	initial, err := page.Locator("html").GetAttribute("data-theme")
	require.NoError(t, err)
	next := clickThemeToggle(t, page, initial)
	assert.NotEqual(t, initial, next)
	clickThemeToggle(t, page, next)
}

func TestTheme_BothThemesRenderIndexAndJobPage(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)
	theme, err := page.Locator("html").GetAttribute("data-theme")
	require.NoError(t, err)
	initial := theme
	id := jobID(t, page, jobHourly)

	backgrounds := map[string]string{}
	for range 2 {
		gotoJob(t, page, id, "")
		bg, err := page.Evaluate(`() => getComputedStyle(document.body).backgroundColor`)
		require.NoError(t, err)
		backgrounds[theme] = bg.(string)
		visible, err := page.Locator("#cmdin").IsVisible()
		require.NoError(t, err)
		assert.True(t, visible, "job page should render in %s theme", theme)
		theme = clickThemeToggle(t, page, theme)
	}
	assert.Equal(t, initial, theme)
	require.Len(t, backgrounds, 2)
	assert.NotEqual(t, backgrounds["dark"], backgrounds["light"], "themes should use different backgrounds")
}

func TestTheme_PersistsAcrossReload(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)

	initialTheme, err := page.Locator("html").GetAttribute("data-theme")
	require.NoError(t, err)
	newTheme := clickThemeToggle(t, page, initialTheme)

	_, err = page.Reload()
	require.NoError(t, err)
	waitVisible(t, page.Locator(".tb"))
	persisted, err := page.Locator("html").GetAttribute("data-theme")
	require.NoError(t, err)
	assert.Equal(t, newTheme, persisted, "theme should persist after reload")
	clickThemeToggle(t, page, newTheme)
}

// openInAgterm serves the pages as agterm shows them, with its theme variables set before the page's own styles
func openInAgterm(t *testing.T, page playwright.Page, background, foreground string, palette ...string) {
	t.Helper()
	style := fmt.Sprintf(`<style>:where(html) { --agterm-background: %s; --agterm-foreground: %s; %s }</style>`,
		background, foreground, strings.Join(palette, " "))
	require.NoError(t, page.Route("**/*", func(r playwright.Route) {
		if r.Request().ResourceType() != "document" {
			_ = r.Continue()
			return
		}
		resp, err := r.Fetch()
		if err != nil {
			_ = r.Abort()
			return
		}
		body, err := resp.Text()
		if err != nil {
			_ = r.Abort()
			return
		}
		_ = r.Fulfill(playwright.RouteFulfillOptions{Response: resp, Body: new(strings.Replace(body, "<head>", "<head>"+style, 1))})
	}))
}

func pageLook(t *testing.T, page playwright.Page) map[string]any {
	t.Helper()
	res, err := page.Evaluate(`() => ({
		theme: document.documentElement.dataset.theme,
		scheme: getComputedStyle(document.documentElement).colorScheme,
		background: getComputedStyle(document.body).backgroundColor,
		text: getComputedStyle(document.body).color,
	})`)
	require.NoError(t, err)
	return res.(map[string]any)
}

func TestTheme_AgtermThemeReplacesOwn(t *testing.T) {
	tests := []struct {
		name, background, foreground string
		want                         map[string]any
	}{
		{name: "dark", background: "#303030", foreground: "#ffffff", want: map[string]any{
			"theme": "agterm", "scheme": "dark", "background": "rgb(48, 48, 48)", "text": "rgb(255, 255, 255)"}},
		{name: "light", background: "#eff1f5", foreground: "#4c4f69", want: map[string]any{
			"theme": "agterm", "scheme": "light", "background": "rgb(239, 241, 245)", "text": "rgb(76, 79, 105)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := newPage(t)
			openInAgterm(t, page, tt.background, tt.foreground)
			navigateToDashboard(t, page)
			assert.Equal(t, tt.want, pageLook(t, page))

			gotoJob(t, page, jobID(t, page, jobHourly), "")
			assert.Equal(t, tt.want, pageLook(t, page), "the job page follows it too")
		})
	}
}

// shiftedPalette puts each status color in another one's slot, so neither a fallback nor a swapped slot looks right
var shiftedPalette = []string{"--agterm-color-1: #0000ff;", "--agterm-color-2: #ff0000;", "--agterm-color-3: #0000ff;", "--agterm-color-4: #00ff00;"}

// strongestChannel tells which of red, green and blue leads in a computed color
func strongestChannel(t *testing.T, loc playwright.Locator, property string) string {
	t.Helper()
	res, err := loc.Evaluate(`(el, property) => {
		const c = document.createElement('canvas').getContext('2d');
		c.fillStyle = getComputedStyle(el)[property];
		c.fillRect(0, 0, 1, 1);
		const [r, g, b, a] = c.getImageData(0, 0, 1, 1).data;
		if (a === 0) return 'transparent';
		return r > g && r > b ? 'red' : g > r && g > b ? 'green' : b > r && b > g ? 'blue' : 'none';
	}`, property)
	require.NoError(t, err)
	return res.(string)
}

func TestTheme_AgtermPaletteColorsStatuses(t *testing.T) {
	page := newPage(t)
	openInAgterm(t, page, "#303030", "#ffffff", shiftedPalette...)
	navigateToDashboard(t, page)
	assert.Equal(t, "blue", strongestChannel(t, page.Locator("#pills .dot.fail"), "backgroundColor"), "failing takes slot 1")
	assert.Equal(t, "red", strongestChannel(t, page.Locator("#pills .dot.ok"), "backgroundColor"), "ok takes slot 2")
	assert.Equal(t, "green", strongestChannel(t, page.Locator("#pills .dot.running"), "backgroundColor"), "running takes slot 4")
	assert.Equal(t, "green", strongestChannel(t, page.Locator("#pills .on"), "backgroundColor"), "the active filter takes slot 4")

	gotoJob(t, page, jobID(t, page, jobHourly), "")
	assert.Equal(t, "green", strongestChannel(t, page.Locator("#run-now"), "backgroundColor"), "Run now takes slot 4")
	require.NoError(t, page.Locator("#cmdin").Fill("echo edited"))
	assert.Equal(t, "blue", strongestChannel(t, page.Locator("#cmdin.edited"), "borderTopColor"), "a warning takes slot 3")
}

func TestTheme_AgtermPillShades(t *testing.T) {
	page := newPage(t)
	openInAgterm(t, page, "#303030", "#ffffff")
	navigateToDashboard(t, page)
	rgb := func(selector, property string) string {
		res, err := page.Locator(selector).First().Evaluate(`(el, property) => {
			const c = document.createElement('canvas').getContext('2d');
			c.fillStyle = getComputedStyle(el)[property];
			c.fillRect(0, 0, 1, 1);
			return [...c.getImageData(0, 0, 1, 1).data].slice(0, 3).join(' ');
		}`, property)
		require.NoError(t, err)
		return res.(string)
	}
	assert.Equal(t, "67 67 67", rgb("#pills > :not(.on)", "backgroundColor"))
	assert.Equal(t, "214 214 214", rgb("#pills > :not(.on)", "color"), "an idle filter is dimmer than the text")
	assert.Equal(t, "45 70 96", rgb("#pills .on", "backgroundColor"), "the active filter is the theme's own blue, not a pale one")
	assert.Equal(t, "255 255 255", rgb("#pills .on", "color"))
	require.NoError(t, page.Locator("#pills .on").Hover())
	assert.Equal(t, "45 70 96", rgb("#pills .on", "backgroundColor"), "the active filter keeps its color under the pointer")
}

func TestTheme_RunningLabelStandsOutOnSelectedRow(t *testing.T) {
	page := newPage(t)
	openInAgterm(t, page, "#303030", "#ffffff")
	navigateToDashboard(t, page)
	differs, err := row(page, jobHourly).Evaluate(`el => {
		const label = el.querySelector('.badge');
		label.className = 'badge running';
		el.classList.add('cur');
		return getComputedStyle(label).backgroundColor !== getComputedStyle(el).backgroundColor;
	}`, nil)
	require.NoError(t, err)
	assert.Equal(t, true, differs)
}

func TestTheme_SelectedRowLiftsFaintText(t *testing.T) {
	page := newPage(t)
	openInAgterm(t, page, "#eff1f5", "#4c4f69")
	navigateToDashboard(t, page)
	gotoJob(t, page, jobID(t, page, jobHourly), "")
	press(t, page, "/")
	waitVisible(t, page.Locator("a.ji.cur"))
	color := `el => getComputedStyle(el).color`
	selected, err := page.Locator("a.ji.cur .k").Evaluate(color, nil)
	require.NoError(t, err)
	other, err := page.Locator("a.ji:not(.cur) .k").First().Evaluate(color, nil)
	require.NoError(t, err)
	assert.NotEqual(t, other, selected)
}

func TestTheme_NoOwnSwitchInAgterm(t *testing.T) {
	page := newPage(t)
	openInAgterm(t, page, "#303030", "#ffffff")
	navigateToDashboard(t, page)
	waitHidden(t, page.Locator("#theme-toggle"))

	var toggles atomic.Int32
	page.OnRequest(func(r playwright.Request) {
		if strings.HasSuffix(r.URL(), "/api/theme") {
			toggles.Add(1)
		}
	})
	blurFocus(t, page)
	press(t, page, "t")
	press(t, page, "?")
	waitVisible(t, page.Locator("#keys-dialog[open]"))
	for _, part := range []string{"dt", "dd"} {
		loc := page.Locator("#keys-dialog " + part + ".theme-key")
		count, err := loc.Count()
		require.NoError(t, err)
		require.Equal(t, 1, count)
		waitHidden(t, loc)
	}
	assert.Zero(t, toggles.Load(), "t has nothing to switch")
}

func TestSort_DefaultIsCrontabOrder(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)

	waitVisible(t, page.Locator(`#sort-default.on[data-dir="down"]`))
	names := rowNames(t, page)
	require.Len(t, names, totalJobs)
	assert.Equal(t, jobFiveMin, names[0])
	assert.Equal(t, jobTemplated, names[totalJobs-1])
}

func TestSort_HeaderSortsEachColumnBothWays(t *testing.T) {
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)
	failing := jobID(t, page, jobFailing)
	setEnabled(t, failing, true)
	runJob(t, failing)
	silent := jobID(t, page, jobSilent)
	setEnabled(t, silent, false)
	t.Cleanup(func() { setEnabled(t, silent, true) })

	clickSort(t, page, "default", "up")
	names := rowNames(t, page)
	assert.Equal(t, jobTemplated, names[0], "crontab order flipped")
	assert.Equal(t, jobFiveMin, names[totalJobs-1])

	clickSort(t, page, "lastrun", "down")
	assertSorted(t, page, lastRunOf, true)
	if first := rowIDs(t, page)[0]; first != failing {
		assert.True(t, jobStatus(t, first).LastRun.After(jobStatus(t, failing).LastRun), "the job that ran last is first")
	}
	clickSort(t, page, "lastrun", "up")
	assertSorted(t, page, lastRunOf, false)

	clickSort(t, page, "nextrun", "down")
	assertSorted(t, page, nextRunOf, false)
	ids := rowIDs(t, page)
	assert.Equal(t, silent, ids[len(ids)-1], "a disabled job is last")
	clickSort(t, page, "nextrun", "up")
	assertSorted(t, page, nextRunOf, true)
	ids = rowIDs(t, page)
	assert.Equal(t, silent, ids[len(ids)-1], "a disabled job stays last when flipped")

	_, err := page.Reload()
	require.NoError(t, err)
	waitForJobsLoaded(t, page)
	waitVisible(t, page.Locator(`#sort-nextrun.on[data-dir="up"]`))

	clickSort(t, page, "default", "down")
	assert.Equal(t, jobFiveMin, rowNames(t, page)[0])
}

func TestSort_NeverRanJobsStayLast(t *testing.T) {
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)
	for _, dir := range []string{"down", "up"} {
		clickSort(t, page, "lastrun", dir)
		texts, err := page.Locator(".it .last").AllTextContents()
		require.NoError(t, err)
		seenNever := false
		for _, txt := range texts {
			never := strings.TrimSpace(txt) == "never ran"
			assert.False(t, seenNever && !never, "%s: a job that ran is listed after one that never ran", dir)
			seenNever = seenNever || never
		}
	}
	clickSort(t, page, "default", "down")
}

func TestFilter_DefaultShowsAll(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)

	waitVisible(t, page.Locator("#pill-all.on"))
	count, err := page.Locator(".it").Count()
	require.NoError(t, err)
	assert.Equal(t, totalJobs, count)
}

func TestFilter_TabsFilterAndPersist(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)
	id := jobID(t, page, jobFailing)
	setEnabled(t, id, true)
	runJob(t, id)

	clickPill(t, page, "failed")
	require.Eventually(t, func() bool {
		return strings.Contains(strings.Join(rowNames(t, page), ","), jobFailing)
	}, 5*time.Second, 100*time.Millisecond)
	assert.True(t, evalBool(t, page, `() => [...document.querySelectorAll('.it')].every(r => r.dataset.state === 'fail')`),
		"the Failing pill should list only failed jobs")

	_, err := page.Reload()
	require.NoError(t, err)
	waitForJobsLoaded(t, page)
	waitVisible(t, page.Locator("#pill-failed.on"))

	clickPill(t, page, "all")
	count, err := page.Locator(".it").Count()
	require.NoError(t, err)
	assert.Equal(t, totalJobs, count)
}

func TestFilter_TabModesSurviveCookiesChangedElsewhere(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)

	require.NoError(t, page.Context().AddCookies([]playwright.OptionalCookie{
		{Name: "filter-mode", Value: "failed", URL: &baseURL},
		{Name: "sort-mode", Value: "lastrun", URL: &baseURL},
	}))
	waitForPoll(t, page)
	assert.Len(t, rowNames(t, page), totalJobs, "a poll keeps this tab's All filter")
	waitVisible(t, page.Locator("#pill-all.on"))

	clickPill(t, page, "success")
	waitVisible(t, page.Locator(`#sort-default.on`))
	clickPill(t, page, "all")
}

func TestFilter_MatchCountFollowsFilter(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)

	text, err := page.Locator("#match-count").TextContent()
	require.NoError(t, err)
	assert.Equal(t, strconv.Itoa(totalJobs)+" jobs", strings.TrimSpace(text))

	id := jobID(t, page, jobFailing)
	setEnabled(t, id, true)
	runJob(t, id)
	clickPill(t, page, "failed")
	shown, err := page.Locator(".it").Count()
	require.NoError(t, err)
	require.GreaterOrEqual(t, shown, 1)
	text, err = page.Locator("#match-count").TextContent()
	require.NoError(t, err)
	assert.Equal(t, strconv.Itoa(shown)+" of "+strconv.Itoa(totalJobs), strings.TrimSpace(text))
	clickPill(t, page, "all")
}

func TestList_StateSurvivesReloadAndThemeToggle(t *testing.T) {
	// filter, sort and search changes never reached the address bar, so a reload brought back the old state
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)
	failing := jobID(t, page, jobFailing)
	setEnabled(t, failing, true)
	runJob(t, failing)
	_, err := page.Goto(baseURL + "/?filter=all&rev=0&sort=default")
	require.NoError(t, err)
	waitForJobsLoaded(t, page)

	clickPill(t, page, "failed")
	_, err = page.ExpectResponse(jobsRe, func() error { return page.Locator("#search").Fill("vendor") })
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return strings.Contains(page.URL(), "filter=failed") && strings.Contains(page.URL(), "search=vendor")
	}, 5*time.Second, 50*time.Millisecond, "the address carries the list state")
	waitForPoll(t, page)
	assert.True(t, evalBool(t, page, `() => localStorage.getItem('htmx-history-cache') === null`),
		"no page snapshot with commands is kept in the browser")

	_, err = page.Reload()
	require.NoError(t, err)
	waitForJobsLoaded(t, page)
	assert.Equal(t, []string{jobFailing}, rowNames(t, page), "a reload keeps the filter and the search")
	val, err := page.Locator("#search").InputValue()
	require.NoError(t, err)
	assert.Equal(t, "vendor", val)

	require.NoError(t, page.Locator("#theme-toggle").Click())
	require.NoError(t, page.WaitForLoadState(playwright.PageWaitForLoadStateOptions{State: playwright.LoadStateLoad}))
	waitForJobsLoaded(t, page)
	assert.Equal(t, []string{jobFailing}, rowNames(t, page), "the theme reload keeps them too")
	require.NoError(t, page.Locator("#theme-toggle").Click())
	require.NoError(t, page.WaitForLoadState(playwright.PageWaitForLoadStateOptions{State: playwright.LoadStateLoad}))
}

func TestMenu_FilterAndSortWhenPillsDoNotFit(t *testing.T) {
	page := newPageSized(t, 820, 1180)
	navigateToDashboard(t, page)

	pillsVisible, err := page.Locator("#pills").IsVisible()
	require.NoError(t, err)
	assert.False(t, pillsVisible, "the pills fold into the menu")
	menu := page.Locator("#fdd")
	require.NoError(t, menu.Locator("summary").Click())
	waitVisible(t, page.Locator("#menu-filter-idle"))
	idle, err := page.Locator("#mcount-idle").TextContent()
	require.NoError(t, err)
	assert.Equal(t, strconv.Itoa(countOf(t, page, "idle")), strings.TrimSpace(idle))

	_, err = page.ExpectResponse(`**/api/filter-mode`, func() error { return page.Locator("#menu-filter-idle").Click() })
	require.NoError(t, err)
	assert.True(t, evalBool(t, page, `() => [...document.querySelectorAll('.it')].every(r => r.dataset.state === 'never')`))
	assert.False(t, evalBool(t, page, `() => document.querySelector('#fdd').open`), "a choice closes the menu")
	summary, err := menu.Locator("summary").TextContent()
	require.NoError(t, err)
	assert.Contains(t, summary, "Never")

	require.NoError(t, menu.Locator("summary").Click())
	_, err = page.ExpectResponse(`**/api/sort-mode`, func() error { return page.Locator("#menu-sort-nextrun").Click() })
	require.NoError(t, err)
	require.NoError(t, menu.Locator("summary").Click())
	waitVisible(t, page.Locator(`#menu-sort-nextrun.on [data-dir="down"]`))
	_, err = page.ExpectResponse(`**/api/sort-mode`, func() error { return page.Locator("#menu-sort-nextrun").Click() })
	require.NoError(t, err)
	require.NoError(t, menu.Locator("summary").Click())
	waitVisible(t, page.Locator(`#menu-sort-nextrun.on [data-dir="up"]`))

	_, err = page.ExpectResponse(`**/api/filter-mode`, func() error { return page.Locator("#menu-filter-all").Click() })
	require.NoError(t, err)
	require.NoError(t, menu.Locator("summary").Click())
	_, err = page.ExpectResponse(`**/api/sort-mode`, func() error { return page.Locator("#menu-sort-default").Click() })
	require.NoError(t, err)
	assert.Equal(t, jobFiveMin, rowNames(t, page)[0])
}

func TestMenu_SortsOnPhone(t *testing.T) {
	page := newPageSized(t, 390, 844)
	navigateToDashboard(t, page)

	headVisible, err := page.Locator("#ihead").IsVisible()
	require.NoError(t, err)
	assert.False(t, headVisible, "the grid header is hidden on a phone")
	require.NoError(t, page.Locator("#fdd summary").Click())
	_, err = page.ExpectResponse(`**/api/sort-mode`, func() error { return page.Locator("#menu-sort-default").Click() })
	require.NoError(t, err)
	assert.Equal(t, jobTemplated, rowNames(t, page)[0], "a second click on the sorted column flips it")
	require.NoError(t, page.Locator("#fdd summary").Click())
	_, err = page.ExpectResponse(`**/api/sort-mode`, func() error { return page.Locator("#menu-sort-default").Click() })
	require.NoError(t, err)
	assert.Equal(t, jobFiveMin, rowNames(t, page)[0])
}

func TestMenu_ClosesOnOutsideClickAndEsc(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)

	gear := page.Locator("#gear-menu")
	require.NoError(t, gear.Locator("summary").Click())
	waitVisible(t, page.Locator("#open-settings"))
	require.NoError(t, page.Locator("#ilist").Click(playwright.LocatorClickOptions{Position: &playwright.Position{X: 5, Y: 5}}))
	waitHidden(t, page.Locator("#open-settings"))

	require.NoError(t, gear.Locator("summary").Click())
	waitVisible(t, page.Locator("#open-settings"))
	require.NoError(t, page.Keyboard().Press("Escape"))
	waitHidden(t, page.Locator("#open-settings"))
}

func TestList_ClearSearchKeepsStateWhenPollLandsInFlight(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)
	require.NoError(t, page.Locator("#search").Fill("no-such-job-xyz"))
	waitVisible(t, page.Locator("#clear-search"))

	delayRoute(t, page, regexp.MustCompile(`reset-search=1`), 1500*time.Millisecond)
	require.NoError(t, page.Locator("#clear-search").Click())
	_, err := page.Evaluate(`() => htmx.trigger(document.body, 'refresh-jobs')`)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		n, cerr := page.Locator("#rows .it").Count()
		return cerr == nil && n == totalJobs
	}, 8*time.Second, 100*time.Millisecond, "the cleared list shows every job")
	val, err := page.Locator("#search").InputValue()
	require.NoError(t, err)
	assert.Empty(t, val, "the search field is cleared with the list")
	waitForPoll(t, page)
	n, err := page.Locator("#rows .it").Count()
	require.NoError(t, err)
	assert.Equal(t, totalJobs, n, "the next poll keeps the cleared list")
}
