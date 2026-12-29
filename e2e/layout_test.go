//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGrid_ShowsColumnsOnWideScreens(t *testing.T) {
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)

	headers, err := page.Locator("#ihead > *:visible").AllTextContents()
	require.NoError(t, err)
	joined := strings.ToLower(strings.Join(headers, "|"))
	for _, h := range []string{"job", "history", "schedule", "last run", "next"} {
		assert.Contains(t, joined, h)
	}
	visible, err := row(page, jobHourly).Locator(".strip").IsVisible()
	require.NoError(t, err)
	assert.True(t, visible)
}

func TestGrid_RowsAndPillsAreSeparateBlocks(t *testing.T) {
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)

	for _, sel := range []string{".it", "#pills > button"} {
		first, err := page.Locator(sel).Nth(0).BoundingBox()
		require.NoError(t, err)
		second, err := page.Locator(sel).Nth(1).BoundingBox()
		require.NoError(t, err)
		gap := max(second.Y-first.Y-first.Height, second.X-first.X-first.Width)
		assert.Greater(t, gap, 2.0, "%s have a gap between them", sel)
	}

	filled := func(loc playwright.Locator) bool {
		res, err := loc.Evaluate(`el => {
			const s = getComputedStyle(el);
			return parseFloat(s.borderRadius) > 0 && s.backgroundColor !== 'rgba(0, 0, 0, 0)' && s.backgroundColor !== getComputedStyle(document.body).backgroundColor;
		}`, nil)
		require.NoError(t, err)
		return res.(bool)
	}
	assert.True(t, filled(page.Locator("#pills > button").Nth(1)), "pills are filled and rounded")
	assert.False(t, filled(row(page, jobHourly)), "a row lets the page through")
	require.NoError(t, row(page, jobHourly).Locator(".nm").Hover())
	assert.True(t, filled(row(page, jobHourly)), "the row under the pointer is filled and rounded")
}

func TestResponsive_PillsFitTheBarAboveTheirBreakpoint(t *testing.T) {
	page := newPageSized(t, 1121, 800)
	navigateToDashboard(t, page)
	waitVisible(t, page.Locator("#pills"))
	assert.True(t, topBarFits(t, page))

	require.NoError(t, page.SetViewportSize(1120, 800))
	waitHidden(t, page.Locator("#pills"))
	waitVisible(t, page.Locator("#fdd"))
}

func topBarFits(t *testing.T, page playwright.Page) bool {
	t.Helper()
	return evalBool(t, page, `() => { const b = document.querySelector('.tb'); return b.scrollWidth <= b.clientWidth }`)
}

func TestResponsive_LongHostNameLeavesRoomForControls(t *testing.T) {
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)
	host := page.Locator(".tb-host .mono")
	whole := `el => {
		const text = document.createRange();
		text.selectNodeContents(el);
		return text.getBoundingClientRect().width <= el.getBoundingClientRect().width + 0.01;
	}`

	for _, width := range []int{390, 601, 1121} {
		require.NoError(t, page.SetViewportSize(width, 800))
		res, err := host.Evaluate(whole, nil)
		require.NoError(t, err)
		assert.Equal(t, true, res, "a short name is not cut at %dpx", width)
	}

	_, err := host.Evaluate(`el => { el.textContent = 'ip-10-0-12-34.us-west-2.compute.internal' }`, nil)
	require.NoError(t, err)
	for _, width := range []int{320, 390, 601, 733, 1121, 1232} {
		require.NoError(t, page.SetViewportSize(width, 800))
		assert.True(t, topBarFits(t, page), "the gear stays on screen at %dpx", width)
	}
	require.NoError(t, page.SetViewportSize(1440, 800))
	res, err := host.Evaluate(whole, nil)
	require.NoError(t, err)
	assert.Equal(t, true, res, "the long name is whole where it fits")
}

func TestResponsive_ExitCodeFitsNarrowPhones(t *testing.T) {
	page := newPageSized(t, 320, 640)
	navigateToDashboard(t, page)
	for _, width := range []int{320, 341, 360, 375, 385, 386, 390} {
		require.NoError(t, page.SetViewportSize(width, 640))
		fits, err := row(page, jobHourly).Locator(".last").Evaluate(`el => {
			el.closest('.it').querySelector('.badge').textContent = 'Failed';
			el.innerHTML = 'just now · <span class="bad">exit 127</span>';
			return el.scrollWidth <= el.clientWidth;
		}`, nil)
		require.NoError(t, err)
		assert.Equal(t, true, fits, "the exit code is whole at %dpx", width)
	}
}

func TestResponsive_FailedRunsStayOnTwoLines(t *testing.T) {
	page := newPageSized(t, 1000, 800)
	navigateToDashboard(t, page)
	gotoJob(t, page, jobID(t, page, jobHourly), "")
	oneLine, err := page.Locator("#jruns").Evaluate(`el => {
		el.insertAdjacentHTML('beforeend', '<button class="jr"><span class="dot fail"></span><b>Dec 28 15:04</b>' +
			'<span class="x"><span class="bad">exit 127</span> · 2m 14s</span><small>scheduled</small></button>');
		const b = el.querySelector('.jr:last-of-type b');
		return b.getClientRects().length === 1 && b.getBoundingClientRect().height < 24;
	}`, nil)
	require.NoError(t, err)
	assert.Equal(t, true, oneLine)
}

func TestGrid_NarrowLayoutHidesSchedule(t *testing.T) {
	page := newPageSized(t, 820, 1180)
	navigateToDashboard(t, page)

	visible, err := row(page, jobHourly).Locator(".sched").IsVisible()
	require.NoError(t, err)
	assert.False(t, visible, "the schedule column folds away")
	visible, err = row(page, jobHourly).Locator(".strip").IsVisible()
	require.NoError(t, err)
	assert.True(t, visible, "the history stays")
}

func TestGrid_TouchTargetsOnTouchScreens(t *testing.T) {
	ctx, err := browser.NewContext(playwright.BrowserNewContextOptions{
		Viewport: &playwright.Size{Width: 390, Height: 844}, HasTouch: new(true), IsMobile: new(true),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = ctx.Close() })
	page, err := ctx.NewPage()
	require.NoError(t, err)
	navigateToDashboard(t, page)

	small, err := page.Evaluate(`() => [...document.querySelectorAll('.ibtn, .btn')]
		.filter(el => el.offsetParent !== null)
		.filter(el => el.getBoundingClientRect().height < 35.5)
		.map(el => el.id || el.className)`)
	require.NoError(t, err)
	assert.Empty(t, small, "buttons are at least 36px tall on a touch screen")
	box, err := row(page, jobHourly).BoundingBox()
	require.NoError(t, err)
	assert.GreaterOrEqual(t, box.Height, 47.5, "rows are at least 48px tall")
}

func TestResponsive_PlainHostLabelIsNotSizedAsControl(t *testing.T) {
	page := newPageSized(t, 390, 844)
	navigateToDashboard(t, page)

	box, err := page.Locator(".tb-host.static").BoundingBox()
	require.NoError(t, err)
	assert.Less(t, box.Height, 30.0, "a hostname without a server selector is a label, not a touch target")
}

func TestResponsive_NoHorizontalScroll(t *testing.T) {
	jobPage := ""
	for _, size := range []struct{ w, h int }{{320, 640}, {390, 844}, {600, 900}, {820, 1180}, {1024, 768}, {1121, 800}, {1440, 900}} {
		t.Run(fmt.Sprintf("%dx%d", size.w, size.h), func(t *testing.T) {
			page := newPageSized(t, size.w, size.h)
			navigateToDashboard(t, page)
			assert.True(t, noHorizontalScroll(t, page), "the index must not scroll sideways")
			if jobPage == "" {
				jobPage = jobID(t, page, jobFailing)
			}
			gotoJob(t, page, jobPage, "")
			assert.True(t, noHorizontalScroll(t, page), "the job page must not scroll sideways")
		})
	}
}

func TestResponsive_PhoneRowsAreTwoLineBlocks(t *testing.T) {
	page := newPageSized(t, 390, 844)
	navigateToDashboard(t, page)

	visible, err := page.Locator("#ihead").IsVisible()
	require.NoError(t, err)
	assert.False(t, visible)
	nm, err := row(page, jobHourly).Locator(".nm").BoundingBox()
	require.NoError(t, err)
	last, err := row(page, jobHourly).Locator(".last").BoundingBox()
	require.NoError(t, err)
	assert.GreaterOrEqual(t, last.Y, nm.Y+nm.Height-1, "the times sit on a second line under the name")
	label, err := row(page, jobHourly).Locator(".st .badge").BoundingBox()
	require.NoError(t, err)
	assert.GreaterOrEqual(t, label.Y, nm.Y+nm.Height-1, "the state label sits on the second line")
	assert.LessOrEqual(t, label.X+label.Width, last.X, "the state label comes before the last run")
	visible, err = page.Locator("#search").IsVisible()
	require.NoError(t, err)
	assert.True(t, visible, "search stays visible on phones")
}

func TestLayout_KeyboardFocusRing(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)
	id := jobID(t, page, jobHourly)

	require.NoError(t, page.Locator("#open-"+id).Focus())
	require.NoError(t, page.Keyboard().Press("Tab"))
	assert.True(t, focusRingShown(t, page), "Tab shows the ring on the next control")
	require.NoError(t, page.Keyboard().Press("Shift+Tab"))
	require.True(t, focusOn(t, page, "open-"+id))
	assert.True(t, focusRingShown(t, page), "Shift+Tab shows the ring on the row")

	require.NoError(t, page.Locator("#search").Focus())
	assert.False(t, focusRingShown(t, page), "the search input keeps its own border styling in place of the ring")

	require.NoError(t, page.Locator(".tb-live").Click())
	require.NoError(t, page.Locator("#open-"+id).Focus())
	assert.False(t, focusRingShown(t, page), "a mouse press ends keyboard mode")
}

func TestLayout_JumpListNamesAreNotToasts(t *testing.T) {
	// the jump list name span shared the toast class, so names showed as fading toast boxes
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)
	gotoJob(t, page, jobID(t, page, jobHourly), "")
	typeJump(t, page, "job")

	style, err := page.Locator("#jdrop a.ji .t").First().Evaluate(
		`el => { const s = getComputedStyle(el); return s.backgroundColor + '|' + s.animationName }`, nil)
	require.NoError(t, err)
	assert.Equal(t, "rgba(0, 0, 0, 0)|none", style)
}

func TestHTMX_PollingIsConfigured(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)

	trigger, err := page.Locator("#rows").GetAttribute("hx-trigger")
	require.NoError(t, err)
	assert.Equal(t, "every 5s [!uiHeld], refresh-jobs from:body", trigger)
	scripts, err := page.Evaluate(`() => [...document.querySelectorAll("script[src]")].map(s => s.src.split("/").pop())`)
	require.NoError(t, err)
	assert.ElementsMatch(t, []any{"htmx.min.js", "ui.js"}, scripts)
}

func TestHTMX_FailedPollShowsOnLiveIndicatorAndRecovers(t *testing.T) {
	tbl := []struct {
		name string
		page bool
	}{{"index", false}, {"job page", true}}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			page := newPageSized(t, 1440, 900)
			navigateToDashboard(t, page)
			re := jobsRe
			if tt.page {
				gotoJob(t, page, jobID(t, page, jobHourly), "")
				re = factsRe
			}
			failed := page.Locator(".tb-live .lv-failed")
			require.NoError(t, page.Route(re, func(r playwright.Route) {
				_ = r.Fulfill(playwright.RouteFulfillOptions{Status: new(500), Body: "boom"})
			}))
			require.NoError(t, failed.WaitFor(playwright.LocatorWaitForOptions{State: playwright.WaitForSelectorStateVisible, Timeout: new(8000.0)}))
			if !tt.page {
				assert.Len(t, rowIDs(t, page), totalJobs, "the last rows stay while polls fail")
			}
			require.NoError(t, page.Unroute(re))
			require.NoError(t, failed.WaitFor(playwright.LocatorWaitForOptions{State: playwright.WaitForSelectorStateHidden, Timeout: new(8000.0)}))
		})
	}
}

func TestHTMX_ControlRequestFailureDoesNotMarkPollFailed(t *testing.T) {
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)
	id := jobID(t, page, jobFailing)
	setEnabled(t, id, true)
	runJob(t, id)
	runJob(t, id)
	gotoJob(t, page, id, "")

	require.NoError(t, page.Route(outputRe, func(r playwright.Route) {
		_ = r.Fulfill(playwright.RouteFulfillOptions{Status: new(500), Body: "boom"})
	}))
	t.Cleanup(func() { _ = page.Unroute(outputRe) })
	_, err := page.ExpectResponse(outputRe, func() error { return page.Locator("#facts .strip a").First().Click() })
	require.NoError(t, err)
	assert.Never(t, func() bool {
		v, e := page.Locator(".tb-live .lv-failed").IsVisible()
		return e == nil && v
	}, 1*time.Second, 100*time.Millisecond, "only the poll itself decides the notice")
}

func TestHTMX_HeldSortClickActsAfterPoll(t *testing.T) {
	// a poll that replaced the header between press and release swallowed the click
	page := newPageSized(t, 1440, 900)
	navigateToDashboard(t, page)

	btn := page.Locator("#sort-lastrun")
	require.NoError(t, btn.Hover())
	_, err := page.Evaluate(`() => { document.querySelector('#rows .it').dataset.held = '1' }`)
	require.NoError(t, err)
	require.NoError(t, page.Mouse().Down())
	assert.Never(t, func() bool {
		count, e := page.Locator("#rows [data-held]").Count()
		return e != nil || count == 0
	}, 6*time.Second, 200*time.Millisecond, "no poll replaces the rows while a button is pressed")
	_, err = page.ExpectResponse(`**/api/sort-mode`, func() error { return page.Mouse().Up() })
	require.NoError(t, err)
	waitVisible(t, page.Locator(`#sort-lastrun.on[data-dir="down"]`))
	clickSort(t, page, "default", "down")
}

func TestJobStatus_NeverRanIsNotAWarning(t *testing.T) {
	page := newPage(t)
	navigateToDashboard(t, page)

	state, err := row(page, jobTemplated).GetAttribute("data-state")
	require.NoError(t, err)
	require.Equal(t, "never", state, "no test runs the templated job")
	label := row(page, jobTemplated).Locator(".st .badge.never")
	name, err := label.TextContent()
	require.NoError(t, err)
	assert.Equal(t, "Never", name)
	color := `el => getComputedStyle(el).color`
	labelColor, err := label.Evaluate(color, nil)
	require.NoError(t, err)
	plain, err := row(page, jobTemplated).Locator(".sched").Evaluate(color, nil)
	require.NoError(t, err)
	assert.Equal(t, plain, labelColor, "a job that never ran gets the plain dimmed color, not a warning one")
	text, err := row(page, jobTemplated).Locator(".last").TextContent()
	require.NoError(t, err)
	assert.Contains(t, text, "never ran")
	assert.NotContains(t, text, "exit")
}
