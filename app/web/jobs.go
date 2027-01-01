package web

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	log "github.com/go-pkgz/lgr"

	"github.com/umputun/cronn/app/crontab"
	"github.com/umputun/cronn/app/service"
	"github.com/umputun/cronn/app/service/request"
	"github.com/umputun/cronn/app/web/enums"
	"github.com/umputun/cronn/app/web/persistence"
)

// OnJobStart implements service.JobEventHandler interface
func (s *Server) OnJobStart(req request.OnJobStart) {
	event := JobEvent{
		JobID:           HashCommand(req.Command),
		Command:         req.Command,
		ExecutedCommand: req.ExecutedCommand,
		Schedule:        req.Schedule,
		EventType:       enums.EventTypeStarted,
		StartedAt:       req.StartTime,
		LiveOutput:      req.LiveOutput,
	}
	select {
	case s.eventChan <- event:
	default:
		log.Printf("[WARN] event channel full, dropping event")
	}
}

// OnJobComplete implements service.JobEventHandler interface
func (s *Server) OnJobComplete(req request.OnJobComplete) {
	eventType := enums.EventTypeCompleted
	if req.Err != nil {
		eventType = enums.EventTypeFailed
	}
	event := JobEvent{
		JobID:           HashCommand(req.Command),
		Command:         req.Command,
		ExecutedCommand: req.ExecutedCommand,
		Schedule:        req.Schedule,
		EventType:       eventType,
		ExitCode:        req.ExitCode,
		Output:          req.Output,
		StartedAt:       req.StartTime,
		FinishedAt:      req.EndTime,
	}
	select {
	case s.eventChan <- event:
	default:
		log.Printf("[WARN] event channel full, dropping event")
	}
}

// syncJobs updates the jobs from the scheduler's loaded list, at start and on every update interval
func (s *Server) syncJobs(ctx context.Context) {
	// initial sync
	if err := s.loadJobsFromCrontab(); err != nil {
		log.Printf("[WARN] failed to load jobs from crontab: %v", err)
	}

	// if update interval is 0, don't start ticker
	if s.updateInterval <= 0 {
		<-ctx.Done()
		return
	}

	ticker := time.NewTicker(s.updateInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.loadJobsFromCrontab(); err != nil {
				log.Printf("[WARN] failed to load jobs from crontab: %v", err)
			}
		}
	}
}

// loadJobsFromDB loads existing job history from database. It runs before the scheduler is filled in, so a
// missing next run comes from the schedule.
func (s *Server) loadJobsFromDB() {
	jobs, err := s.store.LoadJobs()
	if err != nil {
		log.Printf("[WARN] failed to load jobs from database: %v", err)
		return
	}

	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()

	for _, job := range jobs {
		// calculate next run from schedule if not set
		if job.NextRun.IsZero() {
			s.updateNextRun(&job, nil)
		}

		s.jobs[job.ID] = job
		log.Printf("[DEBUG] loaded job from DB: %s (%s)", job.Command, job.LastStatus)
	}
}

// loadJobsFromCrontab updates the jobs to the ones the scheduler has loaded from the crontab
func (s *Server) loadJobsFromCrontab() error {
	if s.jobsProvider == nil {
		return fmt.Errorf("cannot load jobs: JobsProvider not configured")
	}

	specs, err := s.jobsProvider.List()
	if err != nil {
		return fmt.Errorf("failed to load job specifications from provider: %w", err)
	}

	scheduled := s.scheduledRuns()
	s.jobsMu.Lock()
	// mark all jobs as potentially removed
	oldJobs := make(map[string]bool)
	for id := range s.jobs {
		oldJobs[id] = true
	}

	for idx, spec := range specs {
		id := HashCommand(spec.Command)

		// update or create job
		job, exists := s.jobs[id]
		if exists {
			job.Name = spec.Name
			job.Schedule = spec.Spec
			job.UpdatedAt = time.Now()
			job.SortIndex = idx // update sort index in case order changed
			delete(oldJobs, id)
		} else {
			job = persistence.JobInfo{
				ID:         id,
				Name:       spec.Name,
				Command:    spec.Command,
				Schedule:   spec.Spec,
				LastStatus: enums.JobStatusIdle,
				Enabled:    !s.removedDisabled[id],
				CreatedAt:  time.Now(),
				UpdatedAt:  time.Now(),
				SortIndex:  idx,
			}
			delete(s.removedDisabled, id)
		}
		s.updateNextRun(&job, scheduled)
		s.jobs[id] = job
	}

	// remove jobs that no longer exist
	for id := range oldJobs {
		if !s.jobs[id].Enabled {
			s.removedDisabled[id] = true
		}
		delete(s.jobs, id)
	}
	s.jobsMu.Unlock()

	// persist to database (after releasing the lock)
	s.persistJobs()
	return nil
}

// persistJobs saves jobs to database
func (s *Server) persistJobs() {
	s.jobsMu.RLock()
	jobs := make([]persistence.JobInfo, 0, len(s.jobs))
	for _, job := range s.jobs {
		// determine status to save
		status := job.LastStatus
		if job.IsRunning {
			status = enums.JobStatusRunning
		}
		job.LastStatus = status
		jobs = append(jobs, job)
	}
	s.jobsMu.RUnlock()

	if err := s.store.SaveJobs(jobs); err != nil {
		log.Printf("[WARN] failed to persist jobs: %v", err)
	}
}

// processEvents processes job execution events
func (s *Server) processEvents(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-s.eventChan:
			s.handleJobEvent(event)
			// persist jobs after status changes to ensure database stays in sync
			if event.EventType == enums.EventTypeCompleted || event.EventType == enums.EventTypeFailed {
				s.persistJobs()
			}
		}
	}
}

// activeRun is a run in progress, keyed in Server.active by its start time
type activeRun struct {
	StartedAt       time.Time
	ExecutedCommand string
	Output          func() string // output so far; nil when output capture is disabled
}

// activeRuns returns the job's runs in progress, newest first
func (s *Server) activeRuns(jobID string) []activeRun {
	s.jobsMu.RLock()
	defer s.jobsMu.RUnlock()
	res := make([]activeRun, 0, len(s.active[jobID]))
	for _, run := range s.active[jobID] {
		res = append(res, run)
	}
	sort.Slice(res, func(i, j int) bool { return res[i].StartedAt.After(res[j].StartedAt) })
	return res
}

// activeRunAt returns the job's run in progress that started at start (unix micro)
func (s *Server) activeRunAt(jobID string, start int64) (activeRun, bool) {
	s.jobsMu.RLock()
	defer s.jobsMu.RUnlock()
	run, ok := s.active[jobID][start]
	return run, ok
}

// handleJobEvent handles a single job event. A job can have several runs in progress at once (no --dedup,
// or a manual run with an edited command), so each is tracked by its start time until it finishes.
func (s *Server) handleJobEvent(event JobEvent) {
	id := HashCommand(event.Command)
	finished := event.EventType == enums.EventTypeCompleted || event.EventType == enums.EventTypeFailed
	runStatus := enums.JobStatusSuccess
	if event.EventType == enums.EventTypeFailed {
		runStatus = enums.JobStatusFailed
	}

	// recorded before the run leaves the active set, so a poll of its output always finds it in one of the two.
	// the database write stays outside the lock to avoid blocking dashboard reads
	if finished {
		s.recordExecutionAndCleanup(id, event, runStatus)
	}

	scheduled := s.scheduledRuns()
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	job, exists := s.jobs[id]
	if !exists {
		// create new job entry if it doesn't exist
		job = persistence.JobInfo{
			ID:         id,
			Command:    event.Command,
			Schedule:   event.Schedule,
			LastStatus: enums.JobStatusIdle,
			CreatedAt:  time.Now(),
			UpdatedAt:  time.Now(),
			Enabled:    !s.removedDisabled[id],
		}
		delete(s.removedDisabled, id)
		// calculate next run for new job
		s.updateNextRun(&job, scheduled)
		if !job.NextRun.IsZero() {
			log.Printf("[DEBUG] calculated NextRun for new job %s: %v", event.Command, job.NextRun)
		} else {
			log.Printf("[WARN] failed to parse schedule %q for job %s", event.Schedule, event.Command)
		}
	}

	switch {
	case event.EventType == enums.EventTypeStarted:
		if s.active[id] == nil {
			s.active[id] = make(map[int64]activeRun)
		}
		s.active[id][event.StartedAt.UnixMicro()] = activeRun{StartedAt: event.StartedAt,
			ExecutedCommand: event.ExecutedCommand, Output: event.LiveOutput}
		job.IsRunning = true
		if event.StartedAt.After(job.LastRun) {
			job.LastRun = event.StartedAt
		}
		job.LastStatus = enums.JobStatusRunning
	case finished:
		delete(s.active[id], event.StartedAt.UnixMicro())
		if len(s.active[id]) == 0 {
			delete(s.active, id)
		}
		job.IsRunning = len(s.active[id]) > 0
		job.LastStatus = runStatus
		if job.IsRunning {
			job.LastStatus = enums.JobStatusRunning
		}
		job.LastExitCode = &event.ExitCode
		job.LastDuration = event.FinishedAt.Sub(event.StartedAt)
		if job.Enabled {
			s.updateNextRun(&job, scheduled)
		}
	}
	job.UpdatedAt = time.Now()
	s.jobs[id] = job
}

// recordExecutionAndCleanup saves execution to database and cleans up old executions
func (s *Server) recordExecutionAndCleanup(jobID string, event JobEvent, status enums.JobStatus) {
	output := event.Output
	if s.logExecMaxLines == 0 {
		output = "" // skip storing output if disabled
	}

	if err := s.store.RecordExecution(request.RecordExecution{
		JobID:           jobID,
		StartedAt:       event.StartedAt,
		FinishedAt:      event.FinishedAt,
		Status:          status,
		ExitCode:        event.ExitCode,
		ExecutedCommand: event.ExecutedCommand,
		Output:          output,
	}); err != nil {
		log.Printf("[WARN] failed to save execution: %v", err)
	}

	// cleanup old executions if limit configured
	if s.logExecMaxHist > 0 {
		if err := s.store.CleanupOldExecutions(jobID, s.logExecMaxHist); err != nil {
			log.Printf("[WARN] failed to cleanup old executions: %v", err)
		}
	}
}

// scheduledRuns returns the scheduler's next run times, nil without a scheduler
func (s *Server) scheduledRuns() map[service.JobKey]time.Time {
	if s.nextRuns == nil {
		return nil
	}
	return s.nextRuns.NextRuns()
}

// updateNextRun sets the job's next run time to the scheduled one. A job the scheduler does not have gets
// the time its schedule gives from now.
func (s *Server) updateNextRun(job *persistence.JobInfo, scheduled map[service.JobKey]time.Time) {
	if next, ok := scheduled[service.JobKey{Command: job.Command, Schedule: job.Schedule}]; ok {
		job.NextRun = next
		return
	}
	if job.Schedule == "" {
		return
	}
	if schedule, err := crontab.ParseSchedule(job.Schedule); err == nil {
		job.NextRun = schedule.Next(time.Now())
	}
}

// sortJobs orders jobs by mode with the nearest to now first, or the farthest first when reverse is set.
// Jobs without a value for the mode (never ran for last run; disabled or unscheduled for next run) stay
// last in both directions, and ties keep crontab order
func (s *Server) sortJobs(jobs []persistence.JobInfo, mode enums.SortMode, reverse bool) {
	key := func(j persistence.JobInfo) (time.Time, bool) {
		switch mode {
		case enums.SortModeLastrun:
			return j.LastRun, !j.LastRun.IsZero()
		case enums.SortModeNextrun:
			return j.NextRun, j.Enabled && !j.NextRun.IsZero()
		default:
			return time.Time{}, false
		}
	}
	sort.SliceStable(jobs, func(i, j int) bool {
		a, b := jobs[i], jobs[j]
		if mode == enums.SortModeDefault {
			if reverse {
				return a.SortIndex > b.SortIndex
			}
			return a.SortIndex < b.SortIndex
		}
		ta, okA := key(a)
		tb, okB := key(b)
		if okA != okB {
			return okA
		}
		if !okA || ta.Equal(tb) {
			return a.SortIndex < b.SortIndex
		}
		nearer := ta.Before(tb) // next run: sooner is nearer
		if mode == enums.SortModeLastrun {
			nearer = ta.After(tb) // last run: more recent is nearer
		}
		return nearer != reverse
	})
}

// filterJobs filters jobs based on the selected filter mode. Disabled jobs appear only under all and disabled,
// so the result filters answer what will run
func (s *Server) filterJobs(jobs []persistence.JobInfo, filterMode enums.FilterMode) []persistence.JobInfo {
	if filterMode == enums.FilterModeAll {
		return jobs
	}

	filtered := make([]persistence.JobInfo, 0, len(jobs))
	for _, job := range jobs {
		var match bool
		switch filterMode {
		case enums.FilterModeDisabled:
			match = !job.Enabled
		case enums.FilterModeRunning:
			match = job.Enabled && job.IsRunning
		case enums.FilterModeSuccess:
			match = job.Enabled && job.LastStatus == enums.JobStatusSuccess
		case enums.FilterModeFailed:
			match = job.Enabled && job.LastStatus == enums.JobStatusFailed
		case enums.FilterModeIdle:
			match = job.Enabled && job.LastStatus == enums.JobStatusIdle
		}
		if match {
			filtered = append(filtered, job)
		}
	}
	return filtered
}

// searchJobs filters jobs by search term, matching name or command case-insensitively
func (s *Server) searchJobs(jobs []persistence.JobInfo, searchTerm string) []persistence.JobInfo {
	if searchTerm == "" {
		return jobs
	}

	searchLower := strings.ToLower(searchTerm)
	filtered := make([]persistence.JobInfo, 0, len(jobs))
	for _, job := range jobs {
		if strings.Contains(strings.ToLower(job.Command), searchLower) || strings.Contains(strings.ToLower(job.Name), searchLower) {
			filtered = append(filtered, job)
		}
	}
	return filtered
}
