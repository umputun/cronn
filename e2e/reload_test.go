//go:build e2e

package e2e

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func startReloadServer(t *testing.T, crontabFile string, updateArgs ...string) {
	t.Helper()
	args := append([]string{
		"-f", crontabFile,
		"--log.enabled",
		"--web.enabled",
		"--web.address=:" + reloadPort,
		"--web.db-path=" + filepath.Join(t.TempDir(), "reload.db"),
		"--web.update-interval=1s",
		"--web.hostname=e2e-reload-test",
	}, updateArgs...)
	cmd := exec.Command("/tmp/cronn-e2e", args...) //nolint:noctx // stopped by the cleanup
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	require.NoError(t, waitForServer(reloadBaseURL+"/ping", 10*time.Second))
}

func openReloadDashboard(t *testing.T, page playwright.Page) {
	t.Helper()
	_, err := page.Goto(reloadBaseURL)
	require.NoError(t, err)
	waitForJobsLoaded(t, page)
}

func TestReload_EveryJobCountsDown(t *testing.T) {
	crontabFile := filepath.Join(t.TempDir(), "crontab.yml")
	require.NoError(t, os.WriteFile(crontabFile, []byte(`jobs: [{spec: "@every 55s", command: "echo tick", name: "Ticker"}]`), 0o600))
	startReloadServer(t, crontabFile, "--update", "--update-interval=1s")

	page := newPageSized(t, 1440, 900)
	openReloadDashboard(t, page)
	left := func(loc playwright.Locator) time.Duration {
		text, err := loc.TextContent()
		require.NoError(t, err)
		_, text, ok := strings.Cut(text, "in ")
		require.True(t, ok, "%q has no time left", text)
		d, err := time.ParseDuration(strings.TrimSpace(text))
		require.NoError(t, err)
		return d
	}

	first := left(page.Locator(".it .next"))
	require.Eventually(t, func() bool { return left(page.Locator(".it .next")) <= first-4*time.Second },
		15*time.Second, 200*time.Millisecond, "the list's poll brings the next run closer")

	_, err := page.Goto(reloadBaseURL + "/jobs/" + jobID(t, page, "Ticker"))
	require.NoError(t, err)
	onJobPage := left(page.Locator("#fact-next"))
	assert.LessOrEqual(t, onJobPage, first-4*time.Second)
	require.Eventually(t, func() bool { return left(page.Locator("#fact-next")) <= onJobPage-4*time.Second },
		15*time.Second, 200*time.Millisecond, "the job page's poll brings it closer too")
}

func TestReload_EmptyCrontabSaysWhenJobsShowUp(t *testing.T) {
	crontabFile := filepath.Join(t.TempDir(), "crontab.yml")
	require.NoError(t, os.WriteFile(crontabFile, []byte("jobs: []"), 0o600))
	startReloadServer(t, crontabFile)

	page := newPageSized(t, 1440, 900)
	_, err := page.Goto(reloadBaseURL)
	require.NoError(t, err)
	waitVisible(t, page.Locator("#rows .empty"))
	text, err := page.Locator("#rows .empty").TextContent()
	require.NoError(t, err)
	assert.Contains(t, text, "No jobs configured")
	assert.Contains(t, text, "They show up here after cronn reloads the file or restarts.")
}

func TestReload_InvalidCrontabKeepsJobs(t *testing.T) {
	dir := t.TempDir()
	beats, manual := filepath.Join(dir, "beats"), filepath.Join(dir, "manual")
	crontabFile := filepath.Join(dir, "crontab.yml")
	heartbeat := `  - {spec: "@every 1s", command: "echo beat >> ` + beats + `", name: "Heartbeat"}` + "\n"
	report := `  - {spec: "0 0 1 1 *", command: "echo ran >> ` + manual + `", name: "Report"}` + "\n"
	write := func(jobs string) {
		require.NoError(t, os.WriteFile(crontabFile+".new", []byte("jobs:\n"+jobs), 0o600))
		require.NoError(t, os.Rename(crontabFile+".new", crontabFile))
	}
	beatCount := func() int {
		data, err := os.ReadFile(beats) // #nosec G304 - test file
		if err != nil {
			return 0
		}
		return strings.Count(string(data), "beat")
	}

	write(heartbeat + report)
	startReloadServer(t, crontabFile, "--update", "--update-interval=1s")
	page := newPageSized(t, 1440, 900)
	openReloadDashboard(t, page)
	require.Equal(t, []string{"Heartbeat", "Report"}, rowNames(t, page))

	for name, broken := range map[string]string{
		"invalid schedule": `  - {spec: "@every 5", command: "echo typo", name: "Typo"}` + "\n",
		"invalid yaml":     "  - {spec: oops\n",
	} {
		t.Run(name, func(t *testing.T) {
			_ = os.Remove(manual)
			write(broken)
			before := beatCount()
			require.Eventually(t, func() bool { return beatCount() >= before+5 }, 15*time.Second, 100*time.Millisecond,
				"the schedule goes on well past the next file check")
			openReloadDashboard(t, page)
			assert.Equal(t, []string{"Heartbeat", "Report"}, rowNames(t, page))

			openConfirm(t, page, row(page, "Report").Locator("button.ibtn.go"))
			require.NoError(t, page.Locator("#cf-run").Click())
			require.Eventually(t, func() bool { _, err := os.Stat(manual); return err == nil }, 10*time.Second, 100*time.Millisecond,
				"a run from the dashboard starts")
		})
	}

	write(heartbeat + strings.Replace(report, `"Report"`, `"Report fixed"`, 1))
	require.Eventually(t, func() bool {
		openReloadDashboard(t, page)
		return rowNames(t, page)[1] == "Report fixed"
	}, 10*time.Second, 500*time.Millisecond, "a valid file is picked up again")
}

func TestReload_RestoredJobStaysDisabled(t *testing.T) {
	dir := t.TempDir()
	beats, crontabFile := filepath.Join(dir, "beats"), filepath.Join(dir, "crontab.yml")
	other := `  - {spec: "@yearly", command: "echo other", name: "Other"}` + "\n"
	heartbeat := `  - {spec: "@every 1s", command: "echo beat >> ` + beats + `", name: "Heartbeat"}` + "\n"
	write := func(jobs string) {
		require.NoError(t, os.WriteFile(crontabFile+".new", []byte("jobs:\n"+jobs), 0o600))
		require.NoError(t, os.Rename(crontabFile+".new", crontabFile))
	}
	write(other + heartbeat)
	startReloadServer(t, crontabFile, "--update", "--update-interval=1s")
	page := newPageSized(t, 1440, 900)
	openReloadDashboard(t, page)
	rowsBecome := func(names ...string) {
		t.Helper()
		require.NoError(t, playwright.NewPlaywrightAssertions(15000).Locator(page.Locator(".it .nm")).ToHaveText(names))
	}
	require.Eventually(t, func() bool { _, err := os.Stat(beats); return err == nil }, 10*time.Second, 100*time.Millisecond)

	resp, err := http.Post(reloadBaseURL+"/api/jobs/"+jobID(t, page, "Heartbeat")+"/toggle", "", nil) //nolint:noctx // test request
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode)
	write(other)
	rowsBecome("Other")
	before, err := os.ReadFile(beats) // #nosec G304 - test file
	require.NoError(t, err)

	write(other + heartbeat)
	rowsBecome("Other", "Heartbeat")
	time.Sleep(3 * time.Second)
	after, err := os.ReadFile(beats) // #nosec G304 - test file
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "the restored job does not run")
	state, err := row(page, "Heartbeat").GetAttribute("data-state")
	require.NoError(t, err)
	assert.Equal(t, "off", state)
}

func TestReload_EditNotLoadedKeepsDisabledJobOff(t *testing.T) {
	for name, updateArgs := range map[string][]string{
		"without update":               nil,
		"before the scheduler's check": {"--update", "--update-interval=1h"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			beats, crontabFile := filepath.Join(dir, "beats"), filepath.Join(dir, "crontab.yml")
			beatCount := func() int {
				data, err := os.ReadFile(beats) // #nosec G304 - test file
				if err != nil {
					return 0
				}
				return strings.Count(string(data), "beat")
			}
			require.NoError(t, os.WriteFile(crontabFile,
				[]byte(`jobs: [{spec: "@every 1s", command: "echo beat >> `+beats+`", name: "Heartbeat"}]`), 0o600))
			startReloadServer(t, crontabFile, updateArgs...)
			page := newPageSized(t, 1440, 900)
			openReloadDashboard(t, page)
			require.Eventually(t, func() bool { return beatCount() > 0 }, 10*time.Second, 100*time.Millisecond)

			resp, err := http.Post(reloadBaseURL+"/api/jobs/"+jobID(t, page, "Heartbeat")+"/toggle", "", nil) //nolint:noctx // test request
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, http.StatusOK, resp.StatusCode)
			time.Sleep(time.Second)
			before := beatCount()

			require.NoError(t, os.WriteFile(crontabFile, []byte(`jobs: [{spec: "@yearly", command: "echo new", name: "New"}]`), 0o600))
			time.Sleep(4 * time.Second)
			assert.Equal(t, before, beatCount(), "the disabled job stays off")
			openReloadDashboard(t, page)
			assert.Equal(t, []string{"Heartbeat"}, rowNames(t, page))
			state, err := row(page, "Heartbeat").GetAttribute("data-state")
			require.NoError(t, err)
			assert.Equal(t, "off", state)
		})
	}
}
