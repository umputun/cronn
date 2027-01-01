package web

import (
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/cronn/app/crontab"
	"github.com/umputun/cronn/app/service"
	"github.com/umputun/cronn/app/web/enums"
	"github.com/umputun/cronn/app/web/persistence"
)

func TestNew_RestoresDisabledJobs(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := persistence.NewSQLiteStore(dbPath)
	require.NoError(t, err)
	id := HashCommand("echo off")
	require.NoError(t, store.SaveJobs([]persistence.JobInfo{
		{ID: id, Command: "echo off", Schedule: "@every 1s", LastStatus: enums.JobStatusIdle}}))
	require.NoError(t, store.Close())

	server, err := New(Config{DBPath: dbPath, JobsProvider: &service.Scheduler{}, NextRuns: &service.Scheduler{}})
	require.NoError(t, err)
	defer server.store.Close()
	assert.True(t, server.IsJobDisabled(id))
}

func TestNew(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	t.Run("default LoginTTL", func(t *testing.T) {
		cfg := Config{
			DBPath:         dbPath,
			UpdateInterval: time.Minute,
			Version:        "test",
			JobsProvider:   createTestProvider(t, tmpDir),
		}

		server, err := New(cfg)
		require.NoError(t, err)
		assert.NotNil(t, server)
		assert.NotNil(t, server.store)
		assert.NotNil(t, server.templates)
		assert.NotNil(t, server.jobs)
		assert.NotNil(t, server.eventChan)
		assert.Equal(t, 24*time.Hour, server.loginTTL)

		// verify store is initialized by loading jobs (should not fail)
		jobs, err := server.store.LoadJobs()
		require.NoError(t, err)
		assert.NotNil(t, jobs)

		require.NoError(t, server.store.Close())
	})

	t.Run("custom LoginTTL", func(t *testing.T) {
		cfg := Config{
			DBPath:         filepath.Join(tmpDir, "test2.db"),
			UpdateInterval: time.Minute,
			Version:        "test",
			JobsProvider:   createTestProvider(t, tmpDir),
			LoginTTL:       12 * time.Hour,
		}

		server, err := New(cfg)
		require.NoError(t, err)
		assert.Equal(t, 12*time.Hour, server.loginTTL)
		require.NoError(t, server.store.Close())
	})
}

func TestHashCommand(t *testing.T) {
	tests := []struct {
		name string
		cmd  string
		want string
	}{
		{"simple command", "echo hello", "echo hello"},
		{"complex command", "sh -c 'echo test'", "sh -c 'echo test'"},
		{"empty command", "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := HashCommand(tt.cmd)
			assert.Len(t, got, 64) // SHA256 is 64 hex chars
			// verify consistency
			assert.Equal(t, got, HashCommand(tt.cmd))
		})
	}
}

func TestServer_getSortMode(t *testing.T) {
	server := &Server{}

	tests := []struct {
		name      string
		cookieVal string
		wantSort  enums.SortMode
	}{
		{"no cookie", "", enums.SortModeDefault},
		{"default sort", "default", enums.SortModeDefault},
		{"last run sort", "lastrun", enums.SortModeLastrun},
		{"next run sort", "nextrun", enums.SortModeNextrun},
		{"invalid sort", "invalid", enums.SortModeDefault},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", http.NoBody)
			if tt.cookieVal != "" {
				req.AddCookie(&http.Cookie{Name: "sort-mode", Value: tt.cookieVal})
			}

			got := server.getSortMode(req)
			assert.Equal(t, tt.wantSort, got)
		})
	}
}

func TestServer_getSortReverse(t *testing.T) {
	server := &Server{}
	tests := []struct {
		name, query, cookie string
		want                bool
	}{
		{name: "nothing", want: false},
		{name: "cookie on", cookie: "1", want: true},
		{name: "cookie off", cookie: "0", want: false},
		{name: "cookie junk", cookie: "yes", want: false},
		{name: "form on over cookie off", query: "rev=1", cookie: "0", want: true},
		{name: "form off over cookie on", query: "rev=0", cookie: "1", want: false},
		{name: "form junk falls back to cookie", query: "rev=x", cookie: "1", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/?"+tt.query, http.NoBody)
			if tt.cookie != "" {
				req.AddCookie(&http.Cookie{Name: "sort-rev", Value: tt.cookie})
			}
			assert.Equal(t, tt.want, server.getSortReverse(req))
		})
	}
}

func TestServer_listQuery(t *testing.T) {
	server := &Server{}

	t.Run("form values", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?filter=failed&sort=nextrun&rev=1&search=sync", http.NoBody)
		assert.Equal(t, jobsQuery{sort: enums.SortModeNextrun, filter: enums.FilterModeFailed, search: "sync", reverse: true},
			server.listQuery(req))
	})

	t.Run("cookies then defaults", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		req.AddCookie(&http.Cookie{Name: "sort-mode", Value: "lastrun"})
		req.AddCookie(&http.Cookie{Name: "sort-rev", Value: "1"})
		assert.Equal(t, jobsQuery{sort: enums.SortModeLastrun, filter: enums.FilterModeAll, reverse: true}, server.listQuery(req))
	})

	t.Run("round trip through values", func(t *testing.T) {
		q := jobsQuery{sort: enums.SortModeLastrun, filter: enums.FilterModeDisabled, search: "a b&c", reverse: true}
		req := httptest.NewRequest(http.MethodGet, "/?"+q.values().Encode(), http.NoBody)
		req.AddCookie(&http.Cookie{Name: "sort-rev", Value: "0"})
		assert.Equal(t, q, server.listQuery(req))
	})
}

func TestServer_parseJobSpecs(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	crontabFile := filepath.Join(tmpDir, "crontab")

	// create test crontab file
	crontabContent := `0 * * * * echo hourly
*/5 * * * * echo five-minutes
@daily echo daily
@every 2h echo every-two-hours`
	err := os.WriteFile(crontabFile, []byte(crontabContent), 0o600)
	require.NoError(t, err)

	// create crontab parser as jobs provider
	parser := crontab.New(crontabFile, 0, nil)

	cfg := Config{
		DBPath:         dbPath,
		UpdateInterval: time.Minute,
		Version:        "test",
		JobsProvider:   parser,
	}

	server, err := New(cfg)
	require.NoError(t, err)
	defer server.store.Close()

	// load jobs from crontab
	err = server.loadJobsFromCrontab()
	require.NoError(t, err)

	server.jobsMu.RLock()
	specs := make([]crontab.JobSpec, 0, len(server.jobs))
	for _, job := range server.jobs {
		specs = append(specs, crontab.JobSpec{
			Spec:    job.Schedule,
			Command: job.Command,
		})
	}
	server.jobsMu.RUnlock()
	assert.Len(t, specs, 4)

	// verify specs - jobs are in a map so order is not guaranteed
	expectedJobs := map[string]string{
		"echo hourly":          "0 * * * *",
		"echo five-minutes":    "*/5 * * * *",
		"echo daily":           "@daily",
		"echo every-two-hours": "@every 2h",
	}

	for _, spec := range specs {
		expectedSchedule, exists := expectedJobs[spec.Command]
		assert.True(t, exists, "unexpected job command: %s", spec.Command)
		assert.Equal(t, expectedSchedule, spec.Spec, "schedule for %s", spec.Command)
	}
}

func TestNew_NilProviderReturnsError(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	// attempt to create server without JobsProvider
	_, err := New(Config{
		DBPath:         dbPath,
		UpdateInterval: time.Minute,
		JobsProvider:   nil,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "web server initialization failed: JobsProvider is required")
}

func TestServer_Templates(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	// create a dummy provider for the test
	crontabFile := filepath.Join(tmpDir, "dummy")
	require.NoError(t, os.WriteFile(crontabFile, []byte(""), 0o600))
	parser := crontab.New(crontabFile, 0, nil)

	cfg := Config{
		DBPath:         dbPath,
		UpdateInterval: time.Minute,
		Version:        "test",
		JobsProvider:   parser,
	}

	server, err := New(cfg)
	require.NoError(t, err)
	defer server.store.Close()

	t.Run("each page is its own set with the partials", func(t *testing.T) {
		for _, name := range []string{"index", "job", "partials", "login"} {
			assert.NotNil(t, server.templates[name], name)
		}
		assert.Nil(t, server.templates["base.html"])
		for _, page := range []string{"index", "job"} {
			tmpl := server.templates[page]
			for _, name := range []string{"layout", "main", "grid-rows", "job-facts", "job-output", "run-confirm",
				"stop-form", "settings-modal", "jump-list"} {
				assert.NotNil(t, tmpl.Lookup(name), "%s: %s template should be defined", page, name)
			}
			for _, name := range []string{"inspector", "jobs-table", "failing-alert", "run-form"} {
				assert.Nil(t, tmpl.Lookup(name), "%s: %s template is gone", page, name)
			}
		}
		assert.Nil(t, server.templates["partials"].Lookup("layout"), "partials hold no page shell")
	})

	t.Run("execute grid-rows template", func(t *testing.T) {
		job := persistence.JobInfo{ID: "test123", Command: "echo test", Schedule: "* * * * *",
			LastStatus: enums.JobStatusSuccess, LastRun: time.Now(), NextRun: time.Now().Add(time.Minute), Enabled: true}
		data := TemplateData{Rows: []indexRow{{Job: job, Link: "/jobs/test123?filter=all",
			Strip: []stripBar{{Class: "e"}, {Key: "7", Class: "ok", Height: 60, Tip: "ok run", Href: "/jobs/test123?run=7"}}}}}

		var buf strings.Builder
		require.NoError(t, server.templates["partials"].ExecuteTemplate(&buf, "grid-rows", data))
		output := buf.String()
		assert.Contains(t, output, "echo test")
		assert.Contains(t, output, "Every minute")
		assert.Contains(t, output, `<span class="badge ok">OK</span>`)
		assert.Contains(t, output, `href="/jobs/test123?filter=all"`)
		assert.Contains(t, output, `<i class="e"></i><a class="ok" href="/jobs/test123?run=7" data-tip="ok run"`)
		assert.Contains(t, output, `style="height: 60%"`)
	})
}

func TestTemplateHelpers(t *testing.T) {
	// create a minimal server instance for testing
	s := &Server{}

	t.Run("when", func(t *testing.T) {
		today := time.Date(time.Now().Year(), time.Now().Month(), time.Now().Day(), 9, 5, 7, 0, time.Local)
		assert.Equal(t, "09:05:07", s.when(today))
		assert.Equal(t, "Jan 2 09:05", s.when(time.Date(2001, 1, 2, 9, 5, 7, 0, time.Local)))
	})

	t.Run("ago", func(t *testing.T) {
		assert.Equal(t, "never", s.ago(time.Time{}))
		assert.Equal(t, "just now", s.ago(time.Now().Add(-2*time.Second)))
		assert.Equal(t, "45s ago", s.ago(time.Now().Add(-45*time.Second)))
		assert.Equal(t, "3m ago", s.ago(time.Now().Add(-3*time.Minute-10*time.Second)))
		assert.Equal(t, "2d ago", s.ago(time.Now().Add(-50*time.Hour)))
	})

	t.Run("runDuration", func(t *testing.T) {
		tbl := []struct {
			in   time.Duration
			want string
		}{
			{-time.Second, "0.0s"},
			{100 * time.Millisecond, "0.1s"},
			{2 * time.Second, "2.0s"},
			{4*time.Minute + 12*time.Second, "4m 12s"},
			{time.Hour + 5*time.Minute + 30*time.Second, "1h 5m"},
		}
		for _, tt := range tbl {
			assert.Equal(t, tt.want, s.runDuration(tt.in), tt.in.String())
		}
	})

	t.Run("clock", func(t *testing.T) {
		assert.Empty(t, s.clock(time.Time{}))
		today := time.Date(time.Now().Year(), time.Now().Month(), time.Now().Day(), 16, 53, 0, 0, time.Local)
		assert.Equal(t, "16:53", s.clock(today))
		assert.Equal(t, "Sep 30 02:00", s.clock(time.Date(1999, 9, 30, 2, 0, 0, 0, time.Local)))
	})

	t.Run("deref", func(t *testing.T) {
		code := -1
		assert.Equal(t, -1, s.deref(&code))
		assert.Equal(t, 0, s.deref(nil))
	})

	t.Run("humanDuration", func(t *testing.T) {
		tests := []struct {
			name     string
			input    time.Duration
			expected string
		}{
			{name: "seconds", input: 30 * time.Second, expected: "30s"},
			{name: "minutes", input: 5 * time.Minute, expected: "5m"},
			{name: "hours", input: 3 * time.Hour, expected: "3h"},
			{name: "days", input: 48 * time.Hour, expected: "2d"},
			{name: "less than minute", input: 45 * time.Second, expected: "45s"},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				result := s.humanDuration(tt.input)
				assert.Equal(t, tt.expected, result)
			})
		}
	})

	t.Run("timeUntil", func(t *testing.T) {
		tests := []struct {
			name     string
			input    time.Time
			expected string
		}{
			{name: "zero time", input: time.Time{}, expected: "Never"},
			{name: "past time", input: time.Now().Add(-time.Hour), expected: "Overdue"},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				result := s.timeUntil(tt.input)
				assert.Equal(t, tt.expected, result)
			})
		}

		// test future time dynamically to avoid timing issues
		t.Run("future time", func(t *testing.T) {
			futureTime := time.Now().Add(5 * time.Minute)
			result := s.timeUntil(futureTime)
			// should be approximately 5m, but allow for slight timing differences
			assert.Contains(t, []string{"5m", "4m"}, result)
		})
	})
}

func TestServer_render_ErrorHandling(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	cfg := Config{
		DBPath:         dbPath,
		UpdateInterval: time.Minute,
		Version:        "test",
		JobsProvider:   createTestProvider(t, tmpDir),
	}

	server, err := New(cfg)
	require.NoError(t, err)
	defer server.store.Close()

	t.Run("template not found", func(t *testing.T) {
		rec := httptest.NewRecorder()

		server.render(rec, "nonexistent.html", "test", nil)

		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.Contains(t, rec.Body.String(), "Template not found")
	})

	t.Run("template execution error", func(t *testing.T) {
		// create a template with invalid data reference
		server.templates["error.html"] = template.Must(template.New("error").Parse(`{{.NonExistentField}}`))

		rec := httptest.NewRecorder()

		server.render(rec, "error.html", "error", struct{}{})

		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.Contains(t, rec.Body.String(), "Template error")
	})

	t.Run("template with nil data", func(t *testing.T) {
		server.templates["test.html"] = template.Must(template.New("test").Parse(`<div>Test</div>`))

		rec := httptest.NewRecorder()

		server.render(rec, "test.html", "test", nil)

		assert.Equal(t, http.StatusOK, rec.Code)
		assert.Contains(t, rec.Body.String(), "<div>Test</div>")
	})
}

func TestServer_getTheme_CookieErrors(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	// create a dummy provider for testing
	crontabFile := filepath.Join(tmpDir, "dummy")
	require.NoError(t, os.WriteFile(crontabFile, []byte(""), 0o600))
	parser := crontab.New(crontabFile, 0, nil)

	cfg := Config{
		DBPath:         dbPath,
		UpdateInterval: time.Minute,
		Version:        "test",
		JobsProvider:   parser,
	}

	server, err := New(cfg)
	require.NoError(t, err)
	defer server.store.Close()

	t.Run("invalid theme value", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", http.NoBody)
		req.AddCookie(&http.Cookie{
			Name:  "theme",
			Value: "invalid-theme",
		})

		theme := server.getTheme(req)
		assert.Equal(t, enums.ThemeDark, theme) // should return default
	})

	t.Run("empty cookie value", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", http.NoBody)
		req.AddCookie(&http.Cookie{
			Name:  "theme",
			Value: "",
		})

		theme := server.getTheme(req)
		assert.Equal(t, enums.ThemeDark, theme) // should return default
	})

	t.Run("no cookie", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", http.NoBody)
		// no cookie set

		theme := server.getTheme(req)
		assert.Equal(t, enums.ThemeDark, theme) // should return dark default
	})
}

func TestServer_getSortMode_CookieErrors(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	// create a dummy provider for testing
	crontabFile := filepath.Join(tmpDir, "dummy")
	require.NoError(t, os.WriteFile(crontabFile, []byte(""), 0o600))
	parser := crontab.New(crontabFile, 0, nil)

	cfg := Config{
		DBPath:         dbPath,
		UpdateInterval: time.Minute,
		Version:        "test",
		JobsProvider:   parser,
	}

	server, err := New(cfg)
	require.NoError(t, err)
	defer server.store.Close()

	t.Run("invalid sort mode value", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", http.NoBody)
		req.AddCookie(&http.Cookie{
			Name:  "sort-mode",
			Value: "invalid-sort",
		})

		mode := server.getSortMode(req)
		assert.Equal(t, enums.SortModeDefault, mode) // should return default
	})

	t.Run("empty cookie value", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", http.NoBody)
		req.AddCookie(&http.Cookie{
			Name:  "sort-mode",
			Value: "",
		})

		mode := server.getSortMode(req)
		assert.Equal(t, enums.SortModeDefault, mode) // should return default
	})
}

func TestServer_getFilterMode(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	// create crontab parser as jobs provider
	parser := crontab.New("test-crontab", 0, nil)

	server, err := New(Config{
		DBPath:         dbPath,
		UpdateInterval: time.Minute,
		JobsProvider:   parser,
	})
	require.NoError(t, err)
	defer server.store.Close()

	t.Run("no cookie returns all", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", http.NoBody)
		mode := server.getFilterMode(req)
		assert.Equal(t, enums.FilterModeAll, mode)
	})

	t.Run("valid cookie", func(t *testing.T) {
		tests := []struct {
			cookieValue string
			expected    enums.FilterMode
		}{
			{"all", enums.FilterModeAll},
			{"running", enums.FilterModeRunning},
			{"success", enums.FilterModeSuccess},
			{"failed", enums.FilterModeFailed},
		}

		for _, tc := range tests {
			t.Run(tc.cookieValue, func(t *testing.T) {
				req := httptest.NewRequest("GET", "/", http.NoBody)
				req.AddCookie(&http.Cookie{
					Name:  "filter-mode",
					Value: tc.cookieValue,
				})
				mode := server.getFilterMode(req)
				assert.Equal(t, tc.expected, mode)
			})
		}
	})

	t.Run("invalid cookie returns all", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", http.NoBody)
		req.AddCookie(&http.Cookie{
			Name:  "filter-mode",
			Value: "invalid",
		})
		mode := server.getFilterMode(req)
		assert.Equal(t, enums.FilterModeAll, mode)
	})
}

func TestServer_Run(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	crontabFile := filepath.Join(tmpDir, "crontab")

	// create test crontab file
	err := os.WriteFile(crontabFile, []byte("* * * * * echo test\n"), 0o600)
	require.NoError(t, err)

	// create crontab parser as jobs provider
	parser := crontab.New(crontabFile, 0, nil)

	cfg := Config{
		DBPath:         dbPath,
		UpdateInterval: time.Minute,
		Version:        "test",
		JobsProvider:   parser,
	}

	server, err := New(cfg)
	require.NoError(t, err)
	defer server.store.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// start server in background
	done := make(chan error)
	go func() {
		done <- server.Run(ctx, ":0")
	}()

	// give server time to start
	time.Sleep(100 * time.Millisecond)

	// cancel context to stop server
	cancel()

	// wait for server to stop
	select {
	case err := <-done:
		// server returns nil when shut down gracefully (ErrServerClosed is filtered out)
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("server did not stop in time")
	}
}

func TestServer_since(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	cfg := Config{
		DBPath:         dbPath,
		UpdateInterval: time.Minute,
		Version:        "test",
		JobsProvider:   createTestProvider(t, tmpDir),
	}

	server, err := New(cfg)
	require.NoError(t, err)
	defer server.store.Close()

	now := time.Now()
	past := now.Add(-1 * time.Hour)

	duration := server.since(past)

	assert.InDelta(t, time.Hour.Seconds(), duration.Seconds(), 1.0)
}

func TestServer_BaseURL(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	t.Run("url helper without baseURL", func(t *testing.T) {
		cfg := Config{DBPath: dbPath, UpdateInterval: time.Minute, Version: "test", JobsProvider: createTestProvider(t, tmpDir), BaseURL: ""}
		server, err := New(cfg)
		require.NoError(t, err)
		defer server.store.Close()

		assert.Equal(t, "/", server.url("/"))
		assert.Equal(t, "/api/jobs", server.url("/api/jobs"))
		assert.Equal(t, "/static/style.css", server.url("/static/style.css"))
	})

	t.Run("url helper with baseURL", func(t *testing.T) {
		cfg := Config{DBPath: filepath.Join(tmpDir, "test2.db"), UpdateInterval: time.Minute, Version: "test", JobsProvider: createTestProvider(t, tmpDir), BaseURL: "/cronn"}
		server, err := New(cfg)
		require.NoError(t, err)
		defer server.store.Close()

		assert.Equal(t, "/cronn/", server.url("/"))
		assert.Equal(t, "/cronn/api/jobs", server.url("/api/jobs"))
		assert.Equal(t, "/cronn/static/style.css", server.url("/static/style.css"))
	})

	t.Run("cookiePath without baseURL", func(t *testing.T) {
		cfg := Config{DBPath: filepath.Join(tmpDir, "test3.db"), UpdateInterval: time.Minute, Version: "test", JobsProvider: createTestProvider(t, tmpDir), BaseURL: ""}
		server, err := New(cfg)
		require.NoError(t, err)
		defer server.store.Close()

		assert.Equal(t, "/", server.cookiePath())
	})

	t.Run("cookiePath with baseURL", func(t *testing.T) {
		cfg := Config{DBPath: filepath.Join(tmpDir, "test4.db"), UpdateInterval: time.Minute, Version: "test", JobsProvider: createTestProvider(t, tmpDir), BaseURL: "/cronn"}
		server, err := New(cfg)
		require.NoError(t, err)
		defer server.store.Close()

		assert.Equal(t, "/cronn/", server.cookiePath())
	})

	t.Run("routing with baseURL", func(t *testing.T) {
		cfg := Config{DBPath: filepath.Join(tmpDir, "test5.db"), UpdateInterval: time.Minute, Version: "test", JobsProvider: createTestProvider(t, tmpDir), BaseURL: "/cronn"}
		server, err := New(cfg)
		require.NoError(t, err)
		defer server.store.Close()

		// start server to test routing
		srv := &http.Server{Addr: ":0", Handler: server.routes(), ReadHeaderTimeout: time.Second}
		handler := srv.Handler
		if server.baseURL != "" {
			handler = http.StripPrefix(server.baseURL, handler)
		}

		// test request to /cronn/api/jobs should work
		req := httptest.NewRequest("GET", "/cronn/api/jobs", http.NoBody)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusOK, rec.Code)

		// test request to /api/jobs (without prefix) should fail with baseURL
		req = httptest.NewRequest("GET", "/api/jobs", http.NoBody)
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusNotFound, rec.Code)
	})

	t.Run("cookie paths with baseURL", func(t *testing.T) {
		cfg := Config{DBPath: filepath.Join(tmpDir, "test6.db"), UpdateInterval: time.Minute, Version: "test", JobsProvider: createTestProvider(t, tmpDir), BaseURL: "/cronn"}
		server, err := New(cfg)
		require.NoError(t, err)
		defer server.store.Close()

		req := httptest.NewRequest("POST", "/api/sort-mode", strings.NewReader("sort=lastrun"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		server.handleSortModeChange(rec, req)

		cookies := rec.Result().Cookies()
		require.Len(t, cookies, 2)
		assert.Equal(t, "sort-mode", cookies[0].Name)
		assert.Equal(t, "/cronn/", cookies[0].Path)
		assert.Equal(t, "sort-rev", cookies[1].Name)
		assert.Equal(t, "/cronn/", cookies[1].Path)
	})

	t.Run("redirects with baseURL", func(t *testing.T) {
		passwordHash := "$2a$10$test" // bcrypt hash placeholder
		cfg := Config{
			DBPath:         filepath.Join(tmpDir, "test7.db"),
			UpdateInterval: time.Minute,
			Version:        "test",
			JobsProvider:   createTestProvider(t, tmpDir),
			BaseURL:        "/cronn",
			PasswordHash:   passwordHash,
		}
		server, err := New(cfg)
		require.NoError(t, err)
		defer server.store.Close()

		// test auth redirect to login uses correct base URL
		req := httptest.NewRequest("GET", "/", http.NoBody)
		req.Header.Set("Accept", "text/html")
		rec := httptest.NewRecorder()
		server.authMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})).ServeHTTP(rec, req)

		assert.Equal(t, http.StatusSeeOther, rec.Code)
		location := rec.Header().Get("Location")
		assert.Equal(t, "/cronn/login", location)
	})

	t.Run("template data includes baseURL", func(t *testing.T) {
		cfg := Config{DBPath: filepath.Join(tmpDir, "test8.db"), UpdateInterval: time.Minute, Version: "test", JobsProvider: createTestProvider(t, tmpDir), BaseURL: "/myapp"}
		server, err := New(cfg)
		require.NoError(t, err)
		defer server.store.Close()

		req := httptest.NewRequest("GET", "/", http.NoBody)
		data := server.newTemplateData(req)

		assert.Equal(t, "/myapp", data.BaseURL)
	})

	t.Run("base URL with multiple segments", func(t *testing.T) {
		cfg := Config{DBPath: filepath.Join(tmpDir, "test9.db"), UpdateInterval: time.Minute, Version: "test", JobsProvider: createTestProvider(t, tmpDir), BaseURL: "/app/cronn"}
		server, err := New(cfg)
		require.NoError(t, err)
		defer server.store.Close()

		assert.Equal(t, "/app/cronn/api/jobs", server.url("/api/jobs"))
		assert.Equal(t, "/app/cronn/", server.cookiePath())
	})

	t.Run("base URL without trailing slash redirects", func(t *testing.T) {
		cfg := Config{DBPath: filepath.Join(tmpDir, "test10.db"), UpdateInterval: time.Minute, Version: "test", JobsProvider: createTestProvider(t, tmpDir), BaseURL: "/cronn"}
		server, err := New(cfg)
		require.NoError(t, err)
		defer server.store.Close()

		ts := httptest.NewServer(server.handler())
		defer ts.Close()

		client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/cronn", http.NoBody)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()

		assert.Equal(t, http.StatusMovedPermanently, resp.StatusCode)
		assert.Equal(t, "/cronn/", resp.Header.Get("Location"))
	})
}

// createTestProvider creates a dummy JobsProvider for testing
func createTestProvider(t *testing.T, tmpDir string) JobsProvider {
	t.Helper()
	crontabFile := filepath.Join(tmpDir, "test-crontab")
	require.NoError(t, os.WriteFile(crontabFile, []byte(""), 0o600))
	return crontab.New(crontabFile, 0, nil)
}
