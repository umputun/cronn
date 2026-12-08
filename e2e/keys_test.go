//go:build e2e

package e2e

import (
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func blurFocus(t *testing.T, page playwright.Page) {
	t.Helper()
	_, err := page.Evaluate(`() => document.activeElement && document.activeElement.blur()`)
	require.NoError(t, err)
}

func press(t *testing.T, page playwright.Page, key string) {
	t.Helper()
	require.NoError(t, page.Keyboard().Press(key))
}

func cursorID(t *testing.T, page playwright.Page) string {
	t.Helper()
	res, err := page.Evaluate(`() => { const r = document.querySelectorAll('#rows .it.cur'); return r.length === 1 ? r[0].dataset.jobId : String(r.length) }`)
	require.NoError(t, err)
	return res.(string)
}

func typeJump(t *testing.T, page playwright.Page, text string) {
	t.Helper()
	press(t, page, "/")
	require.True(t, focusOn(t, page, "search"))
	typed := regexp.MustCompile(`/api/jobs/jump\?q=` + regexp.QuoteMeta(url.QueryEscape(text)) + `&`)
	_, err := page.ExpectResponse(typed, func() error { return page.Keyboard().Type(text) })
	require.NoError(t, err)
	waitVisible(t, page.Locator("#jdrop a.ji.cur"))
}

func TestKeys_IndexCursorMovesOpensAndRuns(t *testing.T) {
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)
	ids := rowIDs(t, page)
	blurFocus(t, page)

	press(t, page, "j")
	assert.Equal(t, ids[0], cursorID(t, page))
	press(t, page, "j")
	assert.Equal(t, ids[1], cursorID(t, page))
	press(t, page, "k")
	assert.Equal(t, ids[0], cursorID(t, page))
	press(t, page, "k")
	assert.Equal(t, ids[0], cursorID(t, page), "the cursor stops at the first row")

	waitForPoll(t, page)
	assert.Equal(t, ids[0], cursorID(t, page), "the cursor survives a poll that replaces the rows")

	press(t, page, "r")
	waitVisible(t, page.Locator(`#run-dialog[open][data-job-id="`+ids[0]+`"]`))
	press(t, page, "Escape")
	waitHidden(t, page.Locator("#run-dialog"))
	require.Eventually(t, func() bool { return focusOn(t, page, "run-"+ids[0]) }, 3*time.Second, 50*time.Millisecond,
		"focus returns to the row's Run")

	blurFocus(t, page)
	press(t, page, "Enter")
	waitJobPage(t, page, ids[0])
}

func TestKeys_IndexArrowsHomeEndMoveCursor(t *testing.T) {
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)
	ids := rowIDs(t, page)
	require.GreaterOrEqual(t, len(ids), 3)
	blurFocus(t, page)

	press(t, page, "ArrowDown")
	assert.Equal(t, ids[0], cursorID(t, page), "the first press lands on the first row")
	press(t, page, "ArrowDown")
	assert.Equal(t, ids[1], cursorID(t, page))
	press(t, page, "ArrowUp")
	assert.Equal(t, ids[0], cursorID(t, page))
	press(t, page, "End")
	assert.Equal(t, ids[len(ids)-1], cursorID(t, page))
	press(t, page, "ArrowDown")
	assert.Equal(t, ids[len(ids)-1], cursorID(t, page), "the cursor stops at the last row")
	press(t, page, "Home")
	assert.Equal(t, ids[0], cursorID(t, page))
	require.NoError(t, page.Locator("#sort-lastrun").Focus())
	press(t, page, "ArrowDown")
	assert.False(t, focusOn(t, page, "sort-lastrun"), "moving the cursor takes focus off a control")
	press(t, page, "Enter")
	waitJobPage(t, page, ids[1])

	assert.False(t, evalBool(t, page, `() => {
		const evt = new KeyboardEvent('keydown', {key: 'ArrowDown', bubbles: true, cancelable: true});
		document.body.dispatchEvent(evt);
		return evt.defaultPrevented;
	}`), "on a job page the arrows keep scrolling")
}

func TestKeys_ArrowDownFromSearchEntersTheList(t *testing.T) {
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)
	hourly := jobID(t, page, jobHourly)
	blurFocus(t, page)

	press(t, page, "/")
	require.NoError(t, page.Keyboard().Type("hourly"))
	require.Eventually(t, func() bool { ids := rowIDs(t, page); return len(ids) == 1 && ids[0] == hourly },
		5*time.Second, 50*time.Millisecond)
	press(t, page, "ArrowDown")
	require.Eventually(t, func() bool { return cursorID(t, page) == hourly }, 5*time.Second, 50*time.Millisecond)
	assert.False(t, focusOn(t, page, "search"))
	press(t, page, "Enter")
	waitJobPage(t, page, hourly)
}

func TestKeys_ArrowDownFromSearchWaitsForRowsOfItsQuery(t *testing.T) {
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)
	hourly := jobID(t, page, jobHourly)
	require.NotEqual(t, hourly, rowIDs(t, page)[0])
	blurFocus(t, page)

	delayRoute(t, page, jobsRe, time.Second)
	press(t, page, "/")
	require.NoError(t, page.Keyboard().Type("hourly"))
	press(t, page, "ArrowDown")
	require.Eventually(t, func() bool { return cursorID(t, page) == hourly }, 5*time.Second, 50*time.Millisecond,
		"the cursor lands on the first row of the query in the field")
	assert.False(t, focusOn(t, page, "search"))
	press(t, page, "Enter")
	waitJobPage(t, page, hourly)
}

func TestKeys_SearchFocusAndEnterOpensFirstMatch(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)
	hourly := jobID(t, page, jobHourly)
	blurFocus(t, page)

	press(t, page, "/")
	require.True(t, focusOn(t, page, "search"))
	require.NoError(t, page.Keyboard().Type("hourly"))
	assert.Equal(t, "0", cursorID(t, page), "keys typed into the field move nothing")
	count, err := page.Locator("#run-dialog").Count()
	require.NoError(t, err)
	assert.Zero(t, count, "r typed into the field opens nothing")
	press(t, page, "Enter")
	waitJobPage(t, page, hourly)

	navigateToDashboard(t, page)
	blurFocus(t, page)
	press(t, page, "/")
	press(t, page, "Escape")
	assert.False(t, focusOn(t, page, "search"), "Esc on an empty search leaves it")
	press(t, page, "j")
	assert.NotEqual(t, "0", cursorID(t, page), "keys act again after Esc")

	press(t, page, "Control+k")
	assert.True(t, focusOn(t, page, "search"), "Ctrl+K focuses the search")
	blurFocus(t, page)
	press(t, page, "Meta+k")
	assert.True(t, focusOn(t, page, "search"), "Cmd+K focuses the search")
}

func TestKeys_IgnoredWhileDialogOpen(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)
	theme, err := page.Locator("html").GetAttribute("data-theme")
	require.NoError(t, err)

	openSettings(t, page)
	press(t, page, "t")
	press(t, page, "j")
	assert.Never(t, func() bool {
		v, e := page.Locator("html").GetAttribute("data-theme")
		return e != nil || v != theme
	}, 700*time.Millisecond, 100*time.Millisecond, "t does nothing under an open dialog")
	assert.Equal(t, "0", cursorID(t, page))
	press(t, page, "Escape")
	waitHidden(t, page.Locator("dialog.settings-modal"))
}

func TestKeys_ThemeAndShortcutsDialog(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)
	theme, err := page.Locator("html").GetAttribute("data-theme")
	require.NoError(t, err)
	blurFocus(t, page)

	press(t, page, "t")
	require.Eventually(t, func() bool {
		v, e := page.Locator("html").GetAttribute("data-theme")
		return e == nil && v != theme
	}, 5*time.Second, 50*time.Millisecond, "t switches the theme")
	waitForJobsLoaded(t, page)
	blurFocus(t, page)
	press(t, page, "t")
	require.Eventually(t, func() bool {
		v, e := page.Locator("html").GetAttribute("data-theme")
		return e == nil && v == theme
	}, 5*time.Second, 50*time.Millisecond)
	waitForJobsLoaded(t, page)

	blurFocus(t, page)
	press(t, page, "?")
	dlg := page.Locator("#keys-dialog[open]")
	waitVisible(t, dlg)
	assert.Contains(t, pageText(t, page, "#keys-dialog"), "Enable or disable the schedule")
	press(t, page, "Escape")
	waitHidden(t, dlg)

	require.NoError(t, page.Locator("#gear-menu summary").Click())
	require.NoError(t, page.Locator("#open-keys").Click())
	waitVisible(t, dlg)
	require.NoError(t, page.Locator("#keys-dialog .modal-close").Click())
	waitHidden(t, dlg)
	press(t, page, "?")
	waitVisible(t, dlg)
	press(t, page, "Escape")
}

func TestKeys_JobPage(t *testing.T) {
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)
	ids := rowIDs(t, page)
	id := jobID(t, page, jobFailing)
	setEnabled(t, id, true)
	runJob(t, id)
	runJob(t, id)
	gotoJob(t, page, id, "?sort=default&rev=0&filter=all")
	blurFocus(t, page)

	runs, err := page.Locator("#jruns .jr").EvaluateAll(`els => els.map(e => e.dataset.run)`)
	require.NoError(t, err)
	list := runs.([]any)
	require.GreaterOrEqual(t, len(list), 2)
	require.Equal(t, list[0], selectedRun(page))
	press(t, page, "]")
	require.Eventually(t, func() bool { return selectedRun(page) == list[1] }, 5*time.Second, 50*time.Millisecond, "] selects the older run")
	press(t, page, "[")
	require.Eventually(t, func() bool { return selectedRun(page) == list[0] }, 5*time.Second, 50*time.Millisecond, "[ selects the newer run")

	blurFocus(t, page)
	press(t, page, "r")
	waitVisible(t, page.Locator(`#run-dialog[open][data-job-id="`+id+`"]`))
	press(t, page, "Escape")
	waitHidden(t, page.Locator("#run-dialog"))
	require.Eventually(t, func() bool { return focusOn(t, page, "run-now") }, 3*time.Second, 50*time.Millisecond)

	blurFocus(t, page)
	press(t, page, "Shift+E")
	waitVisible(t, page.Locator(`#toggle-`+id+`[aria-checked="false"]`))
	assert.False(t, jobStatus(t, id).Enabled)
	blurFocus(t, page)
	press(t, page, "Shift+E")
	waitVisible(t, page.Locator(`#toggle-`+id+`[aria-checked="true"]`))
	assert.True(t, jobStatus(t, id).Enabled)

	at := 0
	for i, v := range ids {
		if v == id {
			at = i
		}
	}
	require.Less(t, at, len(ids)-1)
	blurFocus(t, page)
	press(t, page, "j")
	waitJobPage(t, page, ids[at+1])
	blurFocus(t, page)
	press(t, page, "k")
	waitJobPage(t, page, id)

	press(t, page, "/")
	require.True(t, focusOn(t, page, "search"))
	press(t, page, "Escape")
	assert.False(t, focusOn(t, page, "search"), "Esc leaves the jump field")
	assert.Contains(t, page.URL(), "/jobs/"+id, "Esc in the jump field stays on the job page")
	press(t, page, "Escape")
	waitForJobsLoaded(t, page)
	assert.NotContains(t, page.URL(), "/jobs/")
}

func TestKeys_StopOnIndexAndJobPage(t *testing.T) {
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)
	id := startLive(t, page)
	started := time.Now()
	stopBtn := row(page, jobLive).Locator("#stop-" + id)
	waitVisible(t, stopBtn)
	tip, err := stopBtn.GetAttribute("data-tip")
	require.NoError(t, err)
	assert.Equal(t, "Stop this run", tip, "the row tip names no key, which acts on the cursor row")

	blurFocus(t, page)
	for cursorID(t, page) != id {
		before := cursorID(t, page)
		press(t, page, "j")
		require.NotEqual(t, before, cursorID(t, page), "the cursor reaches the live job's row")
	}
	press(t, page, "s")
	waitVisible(t, page.Locator(`#stop-dialog[open][data-job-id="`+id+`"]`))
	assert.True(t, focusOn(t, page, "sf-cancel"), "the stop confirmation opens on Cancel")
	press(t, page, "Escape")
	waitHidden(t, page.Locator("#stop-dialog"))
	assert.True(t, jobStatus(t, id).IsRunning, "Esc in the confirmation stops nothing")

	gotoJob(t, page, id, "")
	waitVisible(t, page.Locator("#stop-run"))
	assert.Equal(t, "s", pageText(t, page, "#stop-run kbd"))
	stopKeys, err := page.Locator("#stop-run").GetAttribute("aria-keyshortcuts")
	require.NoError(t, err)
	assert.Equal(t, "s", stopKeys)
	blurFocus(t, page)
	press(t, page, "s")
	waitVisible(t, page.Locator(`#stop-dialog[open][data-job-id="`+id+`"]`))
	confirmStop(t, page)
	requireStopped(t, id, started)
	waitVisible(t, page.Locator("#run-now"))
}

func TestKeys_JobPageButtonsShowTheirKeys(t *testing.T) {
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)
	id := jobID(t, page, jobHourly)
	gotoJob(t, page, id, "")

	for sel, key := range map[string]string{"#back-link": "esc", "#toggle-" + id: "⇧E", "#run-now": "r"} {
		waitVisible(t, page.Locator(sel+" kbd"))
		assert.Equal(t, key, pageText(t, page, sel+" kbd"), sel)
	}
	assert.Equal(t, "Run now", pageText(t, page, "#run-now .lbl"), "the key sits outside the label Run edited rewrites")
	hidden, err := page.Locator("#run-now kbd").GetAttribute("aria-hidden")
	require.NoError(t, err)
	assert.Equal(t, "true", hidden, "the key stays out of the button's accessible name")
	label, err := page.Locator("#back-link").GetAttribute("aria-label")
	require.NoError(t, err)
	assert.Equal(t, "All jobs", label)
	for sel, keys := range map[string]string{"#back-link": "Escape", "#toggle-" + id: "Shift+E", "#run-now": "r"} {
		got, err := page.Locator(sel).GetAttribute("aria-keyshortcuts")
		require.NoError(t, err)
		assert.Equal(t, keys, got, sel)
	}

	require.NoError(t, page.SetViewportSize(560, 900))
	waitHidden(t, page.Locator("#back-link kbd"))
}

func TestKeys_JobPageCommandCopyAndWrap(t *testing.T) {
	page := newPageSized(t, 1440, 900)
	require.NoError(t, page.Context().GrantPermissions([]string{"clipboard-read", "clipboard-write"}))
	navigateToDashboard(t, page)
	id := jobID(t, page, jobHourly)
	gotoJob(t, page, id, "")
	blurFocus(t, page)

	press(t, page, "e")
	require.True(t, focusOn(t, page, "cmdin"), "e focuses the command field")
	val, err := page.Locator("#cmdin").InputValue()
	require.NoError(t, err)
	assert.Equal(t, `echo "job2: hourly"`, val, "the key itself is not typed into the field")
	press(t, page, "Escape")
	assert.False(t, focusOn(t, page, "cmdin"), "Esc leaves the command field")
	assert.Contains(t, page.URL(), "/jobs/"+id)

	press(t, page, "c")
	waitVisible(t, page.Locator("#toasts .t", playwright.PageLocatorOptions{HasText: "Command copied"}))
	clip, err := page.Evaluate(`() => navigator.clipboard.readText()`)
	require.NoError(t, err)
	assert.Equal(t, `echo "job2: hourly"`, clip)

	press(t, page, "w")
	checked, err := page.Locator("#wrap").IsChecked()
	require.NoError(t, err)
	assert.False(t, checked, "w unwraps the log")
	assert.True(t, evalBool(t, page, `() => getComputedStyle(document.querySelector('.wraptg')).outlineStyle === 'none'`),
		"w without a Tab press draws no ring on the wrap toggle")
	press(t, page, "Tab")
	press(t, page, "Shift+Tab")
	require.True(t, focusOn(t, page, "wrap"))
	assert.True(t, evalBool(t, page, `() => getComputedStyle(document.querySelector('.wraptg')).outlineStyle !== 'none'`),
		"after a Tab press the wrap toggle shows its ring")
	press(t, page, "w")
	checked, err = page.Locator("#wrap").IsChecked()
	require.NoError(t, err)
	assert.True(t, checked, "w again wraps it back")

	press(t, page, "?")
	waitVisible(t, page.Locator("#keys-dialog[open]"))
	keys := pageText(t, page, "#keys-dialog .keys")
	for _, line := range []string{"Stop the running job", "focus the command", "copy the command", "wrap or unwrap log lines"} {
		assert.Contains(t, keys, line)
	}
	press(t, page, "Escape")
	waitHidden(t, page.Locator("#keys-dialog"))
}

func TestKeys_JumpListArrowsEnterAndShiftEnter(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)
	weekday := jobID(t, page, jobWeekday)
	setEnabled(t, weekday, true)
	gotoJob(t, page, weekday, "")

	typeJump(t, page, "job")
	items, err := page.Locator("#jdrop a.ji").EvaluateAll(`els => els.map(e => e.dataset.jobId)`)
	require.NoError(t, err)
	list := items.([]any)
	require.GreaterOrEqual(t, len(list), 2)
	current := func() string {
		v, e := page.Locator("#jdrop a.ji.cur").GetAttribute("data-job-id")
		if e != nil {
			return ""
		}
		return v
	}
	assert.Equal(t, list[0], current())
	press(t, page, "ArrowDown")
	assert.Equal(t, list[1], current())
	press(t, page, "ArrowUp")
	assert.Equal(t, list[0], current())
	press(t, page, "ArrowDown")
	press(t, page, "Enter")
	waitJobPage(t, page, list[1].(string))

	require.NotEqual(t, weekday, list[1])
	typeJump(t, page, "weekday")
	press(t, page, "Shift+Enter")
	waitVisible(t, page.Locator(`#run-dialog[open][data-job-id="`+weekday+`"]`))
	assert.Contains(t, pageText(t, page, "#run-dialog h4"), jobWeekday)
	assert.Contains(t, page.URL(), list[1].(string), "Shift+Enter stays on this page")
	press(t, page, "Escape")
	waitHidden(t, page.Locator("#run-dialog"))
}

func TestKeys_WorkAfterWrapToggle(t *testing.T) {
	// a focused wrap checkbox counted as a text field and swallowed every shortcut
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)
	gotoJob(t, page, jobID(t, page, jobHourly), "")

	require.NoError(t, page.Locator(".wraptg").Click())
	require.NoError(t, page.Locator("#wrap").Focus())
	require.True(t, focusOn(t, page, "wrap"))
	press(t, page, "?")
	waitVisible(t, page.Locator("#keys-dialog[open]"))
	press(t, page, "Escape")
	waitHidden(t, page.Locator("#keys-dialog"))
}

func TestKeys_SearchEnterWaitsForRowsOfItsQuery(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)
	hourly := jobID(t, page, jobHourly)
	blurFocus(t, page)

	delayRoute(t, page, jobsRe, time.Second)
	_, err := page.Evaluate(`() => htmx.trigger(document.body, 'refresh-jobs')`)
	require.NoError(t, err)
	press(t, page, "/")
	require.NoError(t, page.Keyboard().Type("hourly"))
	press(t, page, "Enter")
	waitJobPage(t, page, hourly)
}

func TestKeys_JumpEnterWaitsForListOfItsQuery(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)
	weekday, hourly := jobID(t, page, jobWeekday), jobID(t, page, jobHourly)
	gotoJob(t, page, weekday, "")
	blurFocus(t, page)

	press(t, page, "/")
	waitVisible(t, page.Locator("#jdrop a.ji").First())
	delayRoute(t, page, regexp.MustCompile(`/api/jobs/jump`), time.Second)
	require.NoError(t, page.Keyboard().Type("hourly"))
	press(t, page, "Enter")
	require.NoError(t, page.Locator(`#jdrop [data-q="hourly"]`).WaitFor(playwright.LocatorWaitForOptions{
		State: playwright.WaitForSelectorStateAttached}))
	assert.Contains(t, page.URL(), "/jobs/"+weekday, "Enter on the list of an older query opens nothing")
	press(t, page, "Enter")
	waitJobPage(t, page, hourly)
}

func TestKeys_EscOnJumpLinkClosesTheList(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)
	weekday := jobID(t, page, jobWeekday)
	gotoJob(t, page, weekday, "")
	blurFocus(t, page)

	press(t, page, "/")
	waitVisible(t, page.Locator("#jdrop a.ji").First())
	press(t, page, "Tab")
	require.True(t, evalBool(t, page, `() => document.activeElement.matches('#jdrop a.ji')`))
	press(t, page, "Escape")
	waitHidden(t, page.Locator("#jdrop"))
	assert.Never(t, func() bool { return !strings.Contains(page.URL(), "/jobs/"+weekday) }, 500*time.Millisecond, 50*time.Millisecond,
		"Esc closes the list and stays on the job page")
}
