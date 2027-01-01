// Package web implements the web server for cronn application
package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"sync"
	"time"

	"github.com/didip/tollbooth/v8"
	log "github.com/go-pkgz/lgr"
	"github.com/go-pkgz/rest"
	"github.com/go-pkgz/rest/logger"
	"github.com/go-pkgz/routegroup"

	"github.com/umputun/cronn/app/crontab"
	"github.com/umputun/cronn/app/service"
	"github.com/umputun/cronn/app/service/request"
	"github.com/umputun/cronn/app/web/enums"
	"github.com/umputun/cronn/app/web/persistence"
)

//go:embed templates/*.html templates/partials/*.html
var templatesFS embed.FS

//go:embed static/*
var staticFS embed.FS

// session represents an active user session
type session struct {
	token     string
	createdAt time.Time
}

// Server represents the web server
type Server struct {
	store              Persistence
	templates          map[string]*template.Template
	jobsMu             sync.RWMutex
	jobs               map[string]persistence.JobInfo // job id -> job info
	removedDisabled    map[string]bool                // ids of disabled jobs not in the crontab, guarded by jobsMu
	active             map[string]map[int64]activeRun // job id -> start (unix micro) -> run in progress, guarded by jobsMu
	schedule           *scheduleDescriber             // readable schedule text for templates
	jobsProvider       JobsProvider                   // for loading job specifications
	eventChan          chan JobEvent
	updateInterval     time.Duration
	baseURL            string // base URL path for reverse proxy (e.g., /cronn), empty for root
	hostname           string // hostname to display in UI
	version            string
	passwordHash       string                          // bcrypt hash for basic auth
	loginTTL           time.Duration                   // session TTL
	manualTrigger      chan<- service.ManualJobRequest // channel to send manual trigger requests to scheduler
	runStopper         RunStopper                      // stops runs in progress; nil disables stopping
	nextRuns           NextRunsProvider                // next run times from the scheduler
	csrfProtection     *http.CrossOriginProtection     // csrf protection for POST endpoints
	sessions           map[string]session              // active user sessions
	sessionsMu         sync.Mutex                      // protects sessions map
	disableManual      bool                            // disable manual job execution
	disableCommandEdit bool                            // disable command editing in manual run dialog
	settingsInfo       SettingsInfo                    // runtime configuration for settings/about modal
	logExecMaxLines    int                             // max log lines to store per execution (0 = disabled)
	logExecMaxHist     int                             // max executions to keep per job
	neighborsURL       string                          // URL to fetch neighbor instances JSON
	neighborsMu        sync.RWMutex                    // protects neighbors cache
	neighborsCache     []NeighborInstance              // cached neighbor instances
	neighborsCacheTime time.Time                       // when neighbors were last fetched
}

// JobsProvider returns the complete list of scheduled jobs. It has to be the scheduler's own list, not the
// crontab file's: a job dropped here loses its disabled state while the scheduler may still run it.
type JobsProvider interface {
	// List returns the jobs in crontab order, or an error while there is no list yet
	List() ([]crontab.JobSpec, error)
}

//go:generate moq -out mocks/persistence.go -pkg mocks -skip-ensure -fmt goimports . Persistence
//go:generate moq -out mocks/run_stopper.go -pkg mocks -skip-ensure -fmt goimports . RunStopper

// RunStopper stops a job's run in progress, identified by the job command and the run's start time in unix
// microseconds; it reports false when that run is not in progress
type RunStopper interface {
	StopRun(command string, start int64) bool
}

//go:generate moq -out mocks/next_runs_provider.go -pkg mocks -skip-ensure -fmt goimports . NextRunsProvider

// NextRunsProvider returns the scheduler's own next run times. They can't be derived from the schedule alone:
// an "@every" interval counts from the moment the job was scheduled or last fired.
type NextRunsProvider interface {
	NextRuns() map[service.JobKey]time.Time
}

// Persistence defines storage operations for job management
type Persistence interface {
	LoadJobs() ([]persistence.JobInfo, error)
	SaveJobs(jobs []persistence.JobInfo) error
	RecordExecution(req request.RecordExecution) error
	GetExecutions(jobID string, limit int) ([]persistence.ExecutionInfo, error)
	RecentRuns(limit int) (map[string][]persistence.RunSummary, error)
	JobRuns(jobID string, limit int) ([]persistence.RunSummary, error)
	GetExecutionByID(execID int) (persistence.ExecutionInfo, error)
	GetExecutionByStart(jobID string, start int64) (persistence.ExecutionInfo, error)
	CleanupOldExecutions(jobID string, limit int) error
	Close() error
}

// JobEvent represents job execution events
type JobEvent struct {
	JobID           string
	Command         string
	ExecutedCommand string
	Schedule        string
	EventType       enums.EventType
	ExitCode        int
	Output          string
	StartedAt       time.Time
	FinishedAt      time.Time
	LiveOutput      func() string // started events only; nil when output capture is disabled
}

// TemplateData holds the data every page and the top bar render
type TemplateData struct {
	Rows               []indexRow // index rows, in list order
	BaseURL            string     // base URL path for reverse proxy (e.g., /cronn)
	Hostname           string     // hostname to display in UI
	PageTitle          string     // job name on a job page, empty on the index
	Theme              enums.Theme
	SortMode           enums.SortMode
	FilterMode         enums.FilterMode
	Reverse            bool        // sort flipped
	Search             string      // search term applied to the job list
	IndexLink          string      // index URL with the list state
	OnJob              bool        // rendering a job page: pills and menu entries link back to the index
	TotalCount         int         // all jobs, disabled included
	RunningCount       int         // enabled jobs running now
	SuccessCount       int         // enabled jobs whose last run succeeded
	FailedCount        int         // enabled jobs whose last run failed
	IdleCount          int         // enabled jobs that have not run yet
	DisabledCount      int         // disabled jobs
	MatchCount         int         // jobs shown after search and filter
	HiddenBySearch     int         // jobs the filter would show that the search hides, set when none match
	Tabs               []filterTab // filter pills with their counts, in display order
	SortCols           []sortCol   // sortable columns: crontab order, last run, next run
	AuthEnabled        bool        // whether authentication is enabled
	ManualDisabled     bool        // whether manual job execution is disabled
	StopEnabled        bool        // whether a running job can be stopped
	CommandEditEnabled bool        // whether the command can be edited for a manual run
	NeighborsEnabled   bool        // whether neighbor instances selector is enabled
}

// newTemplateData creates a TemplateData with common fields populated from request
func (s *Server) newTemplateData(r *http.Request) TemplateData {
	return TemplateData{
		BaseURL:            s.baseURL,
		Hostname:           s.hostname,
		SortMode:           s.getSortMode(r),
		FilterMode:         s.getFilterMode(r),
		ManualDisabled:     s.disableManual,
		StopEnabled:        !s.disableManual && s.runStopper != nil,
		CommandEditEnabled: !s.disableCommandEdit,
		NeighborsEnabled:   s.neighborsURL != "",
	}
}

// jobsStats holds statistics about jobs
type jobsStats struct {
	jobs           []persistence.JobInfo
	totalCount     int
	runningCount   int
	successCount   int
	failedCount    int
	idleCount      int
	disabledCount  int
	hiddenBySearch int
}

// Config holds server configuration
type Config struct {
	DBPath             string
	UpdateInterval     time.Duration
	BaseURL            string // base URL path for reverse proxy (e.g., /cronn), empty for root
	Hostname           string // hostname to display in UI
	Version            string
	ManualTrigger      chan<- service.ManualJobRequest // channel for sending manual trigger requests
	RunStopper         RunStopper                      // stops runs in progress, nil disables stopping
	NextRuns           NextRunsProvider                // next run times, nil computes them from the schedules
	JobsProvider       JobsProvider                    // interface for loading job specifications
	PasswordHash       string                          // bcrypt hash for basic auth (empty to disable)
	LoginTTL           time.Duration                   // session TTL, defaults to 24h if not set
	DisableManual      bool                            // disable manual job execution
	DisableCommandEdit bool                            // disable command editing in manual run dialog
	Settings           SettingsInfo                    // runtime configuration for settings/about modal
	ExecMaxLogLines    int                             // max log lines to store per execution (0 = disabled)
	LogExecMaxHist     int                             // max executions to keep per job
	NeighborsURL       string                          // URL to fetch neighbor instances JSON
}

// SettingsInfo holds safe-to-display runtime configuration for settings/about modal
type SettingsInfo struct {
	// version & build info
	Version   string
	StartTime time.Time

	// web settings
	WebEnabled         bool
	WebAddress         string
	WebHostname        string
	WebUpdateInterval  time.Duration
	AuthEnabled        bool
	ManualEnabled      bool
	CommandEditEnabled bool

	// crontab/scheduler settings
	CrontabPath         string // or "command mode" if using --command
	UpdateEnabled       bool
	UpdateInterval      time.Duration
	JitterEnabled       bool
	DeDupEnabled        bool
	MaxConcurrentChecks int

	// advanced features
	ResumeEnabled     bool
	ResumePath        string
	AltTemplateFormat bool

	// repeater defaults
	RepeaterAttempts int
	RepeaterDuration time.Duration
	RepeaterFactor   float64
	RepeaterJitter   bool

	// notification summary (counts, no secrets)
	EmailNotifications  bool
	SlackIntegration    bool
	SlackChannelCount   int
	TelegramIntegration bool
	TelegramDestCount   int
	WebhookCount        int
	NotificationTimeout time.Duration

	// logging settings
	LoggingEnabled bool
	DebugMode      bool
	LogFilePath    string
	LogMaxSize     int
	LogMaxAge      int
	LogMaxBackups  int
}

// New creates a new web server
func New(cfg Config) (*Server, error) {
	// validate required dependencies
	if cfg.JobsProvider == nil {
		return nil, fmt.Errorf("web server initialization failed: JobsProvider is required")
	}

	schedule, err := newScheduleDescriber()
	if err != nil {
		return nil, fmt.Errorf("web server initialization failed: %w", err)
	}

	// create persistence store (it initializes itself)
	store, err := persistence.NewSQLiteStore(cfg.DBPath)
	if err != nil {
		return nil, fmt.Errorf("web server initialization failed: failed to create SQLite store at %q: %w", cfg.DBPath, err)
	}

	// create CSRF protection
	csrfProtection := http.NewCrossOriginProtection()

	// set default LoginTTL if not specified
	loginTTL := cfg.LoginTTL
	if loginTTL == 0 {
		loginTTL = 24 * time.Hour
	}

	s := &Server{
		store:              store,
		jobs:               make(map[string]persistence.JobInfo),
		removedDisabled:    make(map[string]bool),
		active:             make(map[string]map[int64]activeRun),
		schedule:           schedule,
		jobsProvider:       cfg.JobsProvider,
		eventChan:          make(chan JobEvent, 1000),
		updateInterval:     cfg.UpdateInterval,
		baseURL:            cfg.BaseURL,
		hostname:           cfg.Hostname,
		version:            cfg.Version,
		passwordHash:       cfg.PasswordHash,
		loginTTL:           loginTTL,
		manualTrigger:      cfg.ManualTrigger,
		runStopper:         cfg.RunStopper,
		nextRuns:           cfg.NextRuns,
		csrfProtection:     csrfProtection,
		disableManual:      cfg.DisableManual,
		disableCommandEdit: cfg.DisableCommandEdit,
		settingsInfo:       cfg.Settings,
		logExecMaxLines:    cfg.ExecMaxLogLines,
		logExecMaxHist:     cfg.LogExecMaxHist,
		neighborsURL:       cfg.NeighborsURL,
	}

	// parse templates
	templates, err := s.parseTemplates()
	if err != nil {
		if closeErr := store.Close(); closeErr != nil {
			return nil, fmt.Errorf("web server initialization failed: failed to parse HTML templates: %w (also failed to close store: %v)", err, closeErr)
		}
		return nil, fmt.Errorf("web server initialization failed: failed to parse HTML templates: %w", err)
	}
	s.templates = templates

	// restored here and not in Run, as the scheduler asks for disabled jobs from its first tick
	s.loadJobsFromDB()

	return s, nil
}

// Run starts the web server
func (s *Server) Run(ctx context.Context, address string) error {
	// start background job sync
	go s.syncJobs(ctx)

	// start event processor
	go s.processEvents(ctx)

	server := &http.Server{
		Addr:              address,
		Handler:           s.handler(),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       30 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("[WARN] failed to shutdown server: %v", err)
		}
	}()

	log.Printf("[INFO] starting web server on %s", address)
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("web server failed: %w", err)
	}
	return nil
}

// handler returns the http.Handler with base URL wrapping applied
func (s *Server) handler() http.Handler {
	routes := s.routes()
	if s.baseURL == "" {
		return routes
	}

	// create a mux that handles the redirect and then the stripped routes
	mux := http.NewServeMux()
	// handle base URL without trailing slash - redirect to with trailing slash
	mux.HandleFunc(s.baseURL, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, s.baseURL+"/", http.StatusMovedPermanently)
	})
	// handle all other routes under base URL with StripPrefix
	mux.Handle(s.baseURL+"/", http.StripPrefix(s.baseURL, routes))
	return mux
}

// routes returns the http.Handler with all routes configured
func (s *Server) routes() http.Handler {
	router := routegroup.New(http.NewServeMux())

	// global middleware - applied to all routes
	router.Use(
		rest.RealIP,
		rest.Recoverer(log.Default()),
		rest.Throttle(1000),
		rest.AppInfo("cronn", "umputun", s.version),
		rest.Ping,
		rest.Trace,
		rest.SizeLimit(64*1024), // 64KB max request size
		logger.New(logger.Log(log.Default()), logger.Prefix("[DEBUG]")).Handler,
	)

	// add auth middleware if password hash is configured
	// must be done before any routes are defined
	if s.passwordHash != "" {
		log.Printf("[INFO] authentication enabled for web UI")
		// custom auth middleware that checks cookie or basic auth
		router.Use(s.authMiddleware)
	}

	// login routes - not protected by auth (Maybe middleware condition returns false for /login)
	if s.passwordHash != "" {
		router.HandleFunc("GET /login", s.handleLoginForm)
		router.With(s.csrfProtection.Handler, tollbooth.HTTPMiddleware(loginLimiter)).HandleFunc("POST /login", s.handleLogin)
		router.HandleFunc("GET /logout", s.handleLogout)
	}

	// pages; the index route is an exact match so unknown paths get 404 instead of the index
	router.HandleFunc("GET /{$}", s.handleIndex)
	router.HandleFunc("GET /jobs/{id}", s.handleJobPage)

	// api routes with grouping (HTMX endpoints)
	router.Mount("/api").Route(func(api *routegroup.Bundle) {
		// api-specific middleware
		api.Use(rest.NoCache)             // prevent caching of API responses
		api.Use(s.csrfProtection.Handler) // CSRF protection for POST endpoints

		// HTMX endpoints
		api.HandleFunc("GET /jobs", s.handleJobsPartial)
		api.HandleFunc("POST /theme", s.handleThemeToggle)
		api.HandleFunc("POST /sort-mode", s.handleSortModeChange)
		api.HandleFunc("POST /filter-mode", s.handleFilterModeChange)
		api.HandleFunc("GET /jobs/jump", s.handleJump)
		api.HandleFunc("POST /jobs/{id}/run-confirm", s.handleRunConfirm)
		api.HandleFunc("POST /jobs/{id}/run", s.handleRunJob)
		api.HandleFunc("POST /jobs/{id}/toggle", s.handleToggleJob)
		api.HandleFunc("GET /jobs/{id}/stop-form", s.handleStopForm)
		api.HandleFunc("POST /jobs/{id}/stop", s.handleStopRun)
		api.HandleFunc("GET /jobs/{id}/facts", s.handleJobFacts)
		api.HandleFunc("GET /jobs/{id}/runs", s.handleJobRuns)
		api.HandleFunc("GET /jobs/{id}/executions/{exec_id}/output", s.handleRunOutput)
		api.HandleFunc("GET /jobs/{id}/live-output", s.handleLiveOutput)
		api.HandleFunc("GET /settings/modal", s.handleSettingsModal)
		api.HandleFunc("GET /neighbors", s.handleNeighbors)
	})

	// JSON API for CLI/programmatic access
	router.Mount("/api/v1").Route(func(api *routegroup.Bundle) {
		api.Use(rest.NoCache)
		api.HandleFunc("GET /status", s.handleAPIStatus)
		api.HandleFunc("GET /jobs/{id}/history", s.handleAPIJobHistory)
		api.HandleFunc("GET /jobs/{id}/executions/{exec_id}/logs", s.handleAPIExecutionLogs)
	})

	// static files with proper error handling
	fsys, err := fs.Sub(staticFS, "static")
	if err != nil {
		log.Printf("[ERROR] failed to create static file system: %v", err)
		// fallback to direct FileServer if Sub fails
		router.Handle("GET /static/", http.FileServer(http.FS(staticFS)))
	} else {
		router.HandleFiles("/static/", http.FS(fsys))
	}

	return router
}

// render renders a template
func (s *Server) render(w http.ResponseWriter, page, tmplName string, data any) {
	s.renderParts(w, renderReq{set: page, names: []string{tmplName}, status: http.StatusOK, data: data})
}

// renderReq is what renderParts writes: the named templates of one set, in order, under one status
type renderReq struct {
	set    string
	names  []string
	status int
	data   any
}

// renderParts renders every named template into one buffer first, so a failing part answers 500 instead
// of a truncated page
func (s *Server) renderParts(w http.ResponseWriter, req renderReq) {
	tmpl, ok := s.templates[req.set]
	if !ok {
		log.Printf("[WARN] template %s not found", req.set)
		http.Error(w, "Template not found", http.StatusInternalServerError)
		return
	}

	buf := new(bytes.Buffer)
	for _, name := range req.names {
		if err := tmpl.ExecuteTemplate(buf, name, req.data); err != nil {
			log.Printf("[WARN] failed to execute template %s: %v", name, err)
			http.Error(w, "Template error", http.StatusInternalServerError)
			return
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(req.status)
	if _, err := buf.WriteTo(w); err != nil {
		log.Printf("[WARN] failed to write response: %v", err)
	}
}

// parseTemplates parses all templates
func (s *Server) parseTemplates() (map[string]*template.Template, error) {
	templates := make(map[string]*template.Template)

	funcMap := template.FuncMap{
		"humanDuration":    s.humanDuration,
		"timeUntil":        s.timeUntil,
		"since":            s.since,
		"url":              s.url,
		"describeSchedule": s.schedule.describe,
		"ago":              s.ago,
		"runDuration":      s.runDuration,
		"clock":            s.clock,
		"when":             s.when,
		"deref":            s.deref,
	}

	// each page is its own set, so each defines "main" once; partials alone serve the htmx fragments
	pages := map[string]string{"index": "templates/index.html", "job": "templates/job.html"}
	for name, file := range pages {
		set, err := template.New("layout.html").Funcs(funcMap).ParseFS(templatesFS,
			"templates/layout.html", file, "templates/partials/*.html")
		if err != nil {
			return nil, fmt.Errorf("failed to parse %s template: %w", name, err)
		}
		templates[name] = set
	}

	partials, err := template.New("partials").Funcs(funcMap).ParseFS(templatesFS, "templates/partials/*.html")
	if err != nil {
		return nil, fmt.Errorf("failed to parse partials: %w", err)
	}
	templates["partials"] = partials

	// parse login template (standalone, doesn't use base)
	login, err := template.New("login.html").Funcs(funcMap).ParseFS(templatesFS,
		"templates/login.html", "templates/partials/head.html")
	if err != nil {
		return nil, fmt.Errorf("failed to parse login template: %w", err)
	}
	templates["login"] = login

	return templates, nil
}

func (s *Server) getTheme(r *http.Request) enums.Theme {
	cookie, err := r.Cookie("theme")
	if err != nil {
		return enums.ThemeDark // default to dark when no cookie
	}
	theme, err := enums.ParseTheme(cookie.Value)
	if err != nil {
		log.Printf("[WARN] invalid theme %q: %v", cookie.Value, err)
		return enums.ThemeDark // default on parse error
	}
	return theme
}

// getSortMode returns the sort mode the page sent, else the cookie, else "default". The page sends its own
// mode so a change made in another tab (which rewrites the shared cookie) does not leak into this one
func (s *Server) getSortMode(r *http.Request) enums.SortMode {
	if mode, err := enums.ParseSortMode(r.FormValue("sort")); err == nil {
		return mode
	}
	cookie, err := r.Cookie("sort-mode")
	if err != nil || cookie.Value == "" {
		return enums.SortModeDefault
	}
	mode, err := enums.ParseSortMode(cookie.Value)
	if err != nil {
		log.Printf("[WARN] invalid sort mode cookie %q: %v", cookie.Value, err)
		return enums.SortModeDefault
	}
	return mode
}

// getSortReverse returns the sort direction the page sent ("1" flips it), else the cookie, else false
func (s *Server) getSortReverse(r *http.Request) bool {
	if v := r.FormValue("rev"); v == "0" || v == "1" {
		return v == "1"
	}
	cookie, err := r.Cookie("sort-rev")
	return err == nil && cookie.Value == "1"
}

// listQuery returns the list state of the request: search, filter, sort and direction
func (s *Server) listQuery(r *http.Request) jobsQuery {
	return jobsQuery{sort: s.getSortMode(r), filter: s.getFilterMode(r), search: r.FormValue("search"),
		reverse: s.getSortReverse(r)}
}

// getFilterMode returns the filter mode the page sent, else the cookie, else "all"; see getSortMode
func (s *Server) getFilterMode(r *http.Request) enums.FilterMode {
	if mode, err := enums.ParseFilterMode(r.FormValue("filter")); err == nil {
		return mode
	}
	cookie, err := r.Cookie("filter-mode")
	if err != nil {
		return enums.FilterModeAll // default to all
	}
	mode, err := enums.ParseFilterMode(cookie.Value)
	if err != nil {
		log.Printf("[WARN] invalid filter mode %q: %v", cookie.Value, err)
		return enums.FilterModeAll
	}
	return mode
}

// setSortCookie sets the sort mode and sort direction cookies
func (s *Server) setSortCookie(w http.ResponseWriter, mode enums.SortMode, reverse bool) {
	rev := "0"
	if reverse {
		rev = "1"
	}
	for _, c := range [][2]string{{"sort-mode", mode.String()}, {"sort-rev", rev}} {
		http.SetCookie(w, &http.Cookie{
			Name:     c[0],
			Value:    c[1],
			Path:     s.cookiePath(),
			MaxAge:   365 * 24 * 60 * 60, // 1 year
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
		})
	}
}

// setFilterCookie sets the filter mode cookie
func (s *Server) setFilterCookie(w http.ResponseWriter, mode enums.FilterMode) {
	http.SetCookie(w, &http.Cookie{
		Name:     "filter-mode",
		Value:    mode.String(),
		Path:     s.cookiePath(),
		MaxAge:   365 * 24 * 60 * 60, // 1 year
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// template helper functions

func (s *Server) humanDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func (s *Server) timeUntil(t time.Time) string {
	if t.IsZero() {
		return "Never"
	}
	d := time.Until(t)
	if d < 0 {
		return "Overdue"
	}
	return s.humanDuration(d)
}

func (s *Server) since(t time.Time) time.Duration {
	return time.Since(t)
}

// ago renders a past time relative to now, e.g. "3m ago"
func (s *Server) ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	if d < 5*time.Second {
		return "just now"
	}
	return s.humanDuration(d) + " ago"
}

// clock renders a time as HH:MM when it falls today and with the date otherwise
func (s *Server) clock(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	now := time.Now()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}

// when labels a run by its start: the time with seconds today, the date and time otherwise
func (s *Server) when(t time.Time) string {
	now := time.Now()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04:05")
	}
	return t.Format("Jan 2 15:04")
}

// deref returns the value of a nullable exit code; templates call it only after a nil check
func (s *Server) deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// runDuration renders how long a run took: tenths of a second under a minute, minutes and seconds under an
// hour, hours and minutes above
func (s *Server) runDuration(d time.Duration) string {
	switch {
	case d < 0:
		return "0.0s"
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

// url prepends the base URL to a path for reverse proxy support
func (s *Server) url(path string) string {
	return s.baseURL + path
}

// cookiePath returns the cookie path with base URL support
func (s *Server) cookiePath() string {
	if s.baseURL == "" {
		return "/"
	}
	return s.baseURL + "/"
}

// IsJobDisabled returns true if the job with the given ID is disabled. A job removed from the crontab keeps its
// state, since the scheduler can load it again before the jobs are synced.
func (s *Server) IsJobDisabled(jobID string) bool {
	s.jobsMu.RLock()
	defer s.jobsMu.RUnlock()
	if job, exists := s.jobs[jobID]; exists {
		return !job.Enabled
	}
	return s.removedDisabled[jobID]
}

// helper functions

// HashCommand generates a SHA256 hash of a command for use as a unique ID
func HashCommand(cmd string) string {
	h := sha256.Sum256([]byte(cmd))
	return hex.EncodeToString(h[:])
}
