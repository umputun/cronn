package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/cronn/app/crontab"
	"github.com/umputun/cronn/app/service"
	"github.com/umputun/cronn/app/service/request"
	"github.com/umputun/cronn/app/web/enums"
	"github.com/umputun/cronn/app/web/mocks"
	"github.com/umputun/cronn/app/web/persistence"
)

func TestServer_sortJobs(t *testing.T) {
	server := &Server{}

	// create test jobs with different attributes
	now := time.Now()
	jobs := []persistence.JobInfo{
		{ID: "1", Command: "cmd1", Enabled: true, SortIndex: 2, LastRun: now.Add(-2 * time.Hour), NextRun: now.Add(2 * time.Hour)},
		{ID: "2", Command: "cmd2", Enabled: true, SortIndex: 0, LastRun: now.Add(-1 * time.Hour), NextRun: now.Add(1 * time.Hour)},
		{ID: "3", Command: "cmd3", Enabled: true, SortIndex: 1, LastRun: now.Add(-3 * time.Hour), NextRun: now.Add(30 * time.Minute)},
		{ID: "4", Command: "cmd4", Enabled: true, SortIndex: 3, LastRun: time.Time{}, NextRun: time.Time{}}, // never run
	}

	t.Run("default sort", func(t *testing.T) {
		sorted := make([]persistence.JobInfo, len(jobs))
		copy(sorted, jobs)
		server.sortJobs(sorted, enums.SortModeDefault, false)

		// should be sorted by SortIndex
		assert.Equal(t, "2", sorted[0].ID)
		assert.Equal(t, "3", sorted[1].ID)
		assert.Equal(t, "1", sorted[2].ID)
		assert.Equal(t, "4", sorted[3].ID)
	})

	t.Run("sort by last run", func(t *testing.T) {
		sorted := make([]persistence.JobInfo, len(jobs))
		copy(sorted, jobs)
		server.sortJobs(sorted, enums.SortModeLastrun, false)

		// should be sorted by LastRun, most recent first
		assert.Equal(t, "2", sorted[0].ID, "First should be ID 2 (1 hour ago - most recent)")
		assert.Equal(t, "1", sorted[1].ID, "Second should be ID 1 (2 hours ago)")
		assert.Equal(t, "3", sorted[2].ID, "Third should be ID 3 (3 hours ago)")
		assert.Equal(t, "4", sorted[3].ID, "Fourth should be ID 4 (never run)")

		// verify actual time ordering
		assert.True(t, sorted[0].LastRun.After(sorted[1].LastRun), "First job should have later LastRun than second")
		assert.True(t, sorted[1].LastRun.After(sorted[2].LastRun), "Second job should have later LastRun than third")
		assert.True(t, sorted[3].LastRun.IsZero(), "Last job should have zero LastRun")
	})

	t.Run("sort by next run", func(t *testing.T) {
		sorted := make([]persistence.JobInfo, len(jobs))
		copy(sorted, jobs)
		server.sortJobs(sorted, enums.SortModeNextrun, false)

		// should be sorted by NextRun, soonest first
		assert.Equal(t, "3", sorted[0].ID) // 30 minutes
		assert.Equal(t, "2", sorted[1].ID) // 1 hour
		assert.Equal(t, "1", sorted[2].ID) // 2 hours
		assert.Equal(t, "4", sorted[3].ID) // never (zero time)
	})

	t.Run("direction and jobs without a value", func(t *testing.T) {
		mixed := []persistence.JobInfo{
			{ID: "a", Enabled: true, SortIndex: 0, LastRun: now.Add(-time.Hour), NextRun: now.Add(2 * time.Hour)},
			{ID: "b", Enabled: true, SortIndex: 1, LastRun: now.Add(-3 * time.Hour), NextRun: now.Add(time.Hour)},
			{ID: "off", Enabled: false, SortIndex: 2, LastRun: now.Add(-2 * time.Hour), NextRun: now.Add(time.Minute)},
			{ID: "never", Enabled: true, SortIndex: 3, NextRun: now.Add(3 * time.Hour)},
			{ID: "nosched", Enabled: true, SortIndex: 4, LastRun: now.Add(-4 * time.Hour)},
		}
		tbl := []struct {
			name    string
			mode    enums.SortMode
			reverse bool
			want    []string
		}{
			{name: "crontab order", mode: enums.SortModeDefault, want: []string{"a", "b", "off", "never", "nosched"}},
			{name: "crontab reversed", mode: enums.SortModeDefault, reverse: true, want: []string{"nosched", "never", "off", "b", "a"}},
			{name: "last run newest first", mode: enums.SortModeLastrun, want: []string{"a", "off", "b", "nosched", "never"}},
			{name: "last run oldest first", mode: enums.SortModeLastrun, reverse: true, want: []string{"nosched", "b", "off", "a", "never"}},
			{name: "next run soonest first, disabled last", mode: enums.SortModeNextrun, want: []string{"b", "a", "never", "off", "nosched"}},
			{name: "next run latest first, disabled last", mode: enums.SortModeNextrun, reverse: true, want: []string{"never", "a", "b", "off", "nosched"}},
		}
		for _, tc := range tbl {
			t.Run(tc.name, func(t *testing.T) {
				sorted := make([]persistence.JobInfo, len(mixed))
				copy(sorted, mixed)
				server.sortJobs(sorted, tc.mode, tc.reverse)
				ids := make([]string, 0, len(sorted))
				for _, j := range sorted {
					ids = append(ids, j.ID)
				}
				assert.Equal(t, tc.want, ids)
			})
		}
	})

	t.Run("stable sort with equal times", func(t *testing.T) {
		// create jobs with some having equal next run times
		sameTime := now.Add(1 * time.Hour)
		sameTime2 := now.Add(2 * time.Hour)
		jobsEqual := []persistence.JobInfo{
			{ID: "A", Command: "cmdA", Enabled: true, SortIndex: 0, NextRun: sameTime, LastRun: sameTime2},
			{ID: "B", Command: "cmdB", Enabled: true, SortIndex: 1, NextRun: sameTime, LastRun: sameTime2},
			{ID: "C", Command: "cmdC", Enabled: true, SortIndex: 2, NextRun: sameTime, LastRun: sameTime2},
			{ID: "D", Command: "cmdD", Enabled: true, SortIndex: 3, NextRun: now.Add(30 * time.Minute), LastRun: now},
			{ID: "E", Command: "cmdE", Enabled: true, SortIndex: 4, NextRun: sameTime, LastRun: sameTime2},
		}

		// test next run sorting stability
		sortedNext := make([]persistence.JobInfo, len(jobsEqual))
		copy(sortedNext, jobsEqual)
		server.sortJobs(sortedNext, enums.SortModeNextrun, false)

		// d should be first (30 minutes), then A,B,C,E in original order (all 1 hour)
		assert.Equal(t, "D", sortedNext[0].ID, "D should be first (soonest)")
		assert.Equal(t, "A", sortedNext[1].ID, "A should maintain position relative to B,C,E")
		assert.Equal(t, "B", sortedNext[2].ID, "B should maintain position relative to C,E")
		assert.Equal(t, "C", sortedNext[3].ID, "C should maintain position relative to E")
		assert.Equal(t, "E", sortedNext[4].ID, "E should be last among equal times")

		// test last run sorting stability
		sortedLast := make([]persistence.JobInfo, len(jobsEqual))
		copy(sortedLast, jobsEqual)
		server.sortJobs(sortedLast, enums.SortModeLastrun, false)

		// a,B,C,E have same LastRun (2 hours from now), D is different (now)
		// since LastRun sorts most recent first, A,B,C,E should come first in original order
		assert.Equal(t, "A", sortedLast[0].ID, "A should maintain position relative to B,C,E")
		assert.Equal(t, "B", sortedLast[1].ID, "B should maintain position relative to C,E")
		assert.Equal(t, "C", sortedLast[2].ID, "C should maintain position relative to E")
		assert.Equal(t, "E", sortedLast[3].ID, "E should be last among equal times")
		assert.Equal(t, "D", sortedLast[4].ID, "D should be last (oldest)")
	})
}

func TestServer_OnJobStart(t *testing.T) {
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

	// start event processor
	ctx := t.Context()
	go server.processEvents(ctx)

	startTime := time.Now()
	server.OnJobStart(request.OnJobStart{
		Command:         "echo test",
		ExecutedCommand: "echo test",
		Schedule:        "* * * * *",
		StartTime:       startTime,
	})

	// wait for event to be processed
	require.Eventually(t, func() bool {
		server.jobsMu.RLock()
		defer server.jobsMu.RUnlock()
		_, exists := server.jobs[HashCommand("echo test")]
		return exists
	}, time.Second, 10*time.Millisecond)

	// verify job in memory (not in database since persistJobs runs periodically)
	server.jobsMu.RLock()
	job, exists := server.jobs[HashCommand("echo test")]
	server.jobsMu.RUnlock()

	assert.True(t, exists)
	assert.Equal(t, "echo test", job.Command)
	assert.Equal(t, "* * * * *", job.Schedule)
	assert.True(t, job.IsRunning)
	assert.Equal(t, enums.JobStatusRunning.String(), job.LastStatus.String())
	assert.Equal(t, startTime.Unix(), job.LastRun.Unix())
}

func TestServer_OnJobComplete(t *testing.T) {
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

	// start event processor
	ctx := t.Context()
	go server.processEvents(ctx)

	startTime := time.Now()
	endTime := startTime.Add(time.Second)

	// first start the job
	server.OnJobStart(request.OnJobStart{Command: "echo test", ExecutedCommand: "echo test", Schedule: "* * * * *", StartTime: startTime})
	require.Eventually(t, func() bool {
		server.jobsMu.RLock()
		defer server.jobsMu.RUnlock()
		job, exists := server.jobs[HashCommand("echo test")]
		return exists && job.LastStatus == enums.JobStatusRunning
	}, time.Second, 10*time.Millisecond)

	// then complete it successfully
	server.OnJobComplete(request.OnJobComplete{Command: "echo test", ExecutedCommand: "echo test", Schedule: "* * * * *", StartTime: startTime, EndTime: endTime, ExitCode: 0, Output: "", Err: nil})
	require.Eventually(t, func() bool {
		server.jobsMu.RLock()
		defer server.jobsMu.RUnlock()
		job, exists := server.jobs[HashCommand("echo test")]
		return exists && job.LastStatus == enums.JobStatusSuccess
	}, time.Second, 10*time.Millisecond)

	// verify job status was updated in memory
	server.jobsMu.RLock()
	job, exists := server.jobs[HashCommand("echo test")]
	server.jobsMu.RUnlock()

	assert.True(t, exists)
	assert.False(t, job.IsRunning)
	assert.Equal(t, enums.JobStatusSuccess, job.LastStatus)
	require.NotNil(t, job.LastExitCode)
	assert.Equal(t, 0, *job.LastExitCode)
	assert.Equal(t, time.Second, job.LastDuration)

	// test with error
	server.OnJobStart(request.OnJobStart{Command: "echo error", ExecutedCommand: "echo error", Schedule: "* * * * *", StartTime: startTime})
	require.Eventually(t, func() bool {
		server.jobsMu.RLock()
		defer server.jobsMu.RUnlock()
		job, exists := server.jobs[HashCommand("echo error")]
		return exists && job.LastStatus == enums.JobStatusRunning
	}, time.Second, 10*time.Millisecond)

	server.OnJobComplete(request.OnJobComplete{Command: "echo error", ExecutedCommand: "echo error", Schedule: "* * * * *", StartTime: startTime, EndTime: endTime, ExitCode: 1, Output: "", Err: fmt.Errorf("test error")})
	require.Eventually(t, func() bool {
		server.jobsMu.RLock()
		defer server.jobsMu.RUnlock()
		job, exists := server.jobs[HashCommand("echo error")]
		return exists && job.LastStatus == enums.JobStatusFailed
	}, time.Second, 10*time.Millisecond)

	server.jobsMu.RLock()
	job2, exists2 := server.jobs[HashCommand("echo error")]
	server.jobsMu.RUnlock()

	assert.True(t, exists2)
	assert.False(t, job2.IsRunning)
	assert.Equal(t, enums.JobStatusFailed, job2.LastStatus)
	require.NotNil(t, job2.LastExitCode)
	assert.Equal(t, 1, *job2.LastExitCode)
	assert.Equal(t, time.Second, job2.LastDuration)
}

func TestServer_OnJobStart_LeavesLastResultUnknown(t *testing.T) {
	tmpDir := t.TempDir()
	server, err := New(Config{DBPath: filepath.Join(tmpDir, "test.db"), UpdateInterval: time.Minute, Version: "test",
		JobsProvider: createTestProvider(t, tmpDir)})
	require.NoError(t, err)
	defer server.store.Close()
	go server.processEvents(t.Context())

	server.OnJobStart(request.OnJobStart{Command: "echo new", Schedule: "* * * * *", StartTime: time.Now()})
	require.Eventually(t, func() bool {
		server.jobsMu.RLock()
		defer server.jobsMu.RUnlock()
		job, exists := server.jobs[HashCommand("echo new")]
		return exists && job.LastStatus == enums.JobStatusRunning
	}, time.Second, 10*time.Millisecond)

	server.jobsMu.RLock()
	job := server.jobs[HashCommand("echo new")]
	server.jobsMu.RUnlock()
	assert.Nil(t, job.LastExitCode)
	assert.Zero(t, job.LastDuration)
}

func TestServer_loadJobsFromCrontab_Name(t *testing.T) {
	tmpDir := t.TempDir()
	crontabFile := filepath.Join(tmpDir, "crontab.yml")
	writeJobs := func(yml string) { require.NoError(t, os.WriteFile(crontabFile, []byte(yml), 0o600)) }
	writeJobs(`jobs:
  - spec: "0 2 * * *"
    command: "backup /data"
    name: "Nightly backup"
  - spec: "@hourly"
    command: "echo unnamed"
`)
	server, err := New(Config{DBPath: filepath.Join(tmpDir, "test.db"), UpdateInterval: time.Minute, Version: "test",
		JobsProvider: crontab.New(crontabFile, 0, nil)})
	require.NoError(t, err)
	defer server.store.Close()

	require.NoError(t, server.loadJobsFromCrontab())
	server.jobsMu.RLock()
	assert.Equal(t, "Nightly backup", server.jobs[HashCommand("backup /data")].Name)
	assert.Empty(t, server.jobs[HashCommand("echo unnamed")].Name)
	server.jobsMu.RUnlock()

	writeJobs(`jobs:
  - spec: "0 2 * * *"
    command: "backup /data"
    name: "Backup to S3"
  - spec: "@hourly"
    command: "echo unnamed"
    name: "Ping"
`)
	require.NoError(t, server.loadJobsFromCrontab())
	server.persistJobs()

	jobs, err := server.store.LoadJobs()
	require.NoError(t, err)
	names := map[string]string{}
	for _, j := range jobs {
		names[j.Command] = j.Name
	}
	assert.Equal(t, map[string]string{"backup /data": "Backup to S3", "echo unnamed": "Ping"}, names)
}

func TestServer_OnJobComplete_OutputStorage(t *testing.T) {
	t.Run("stores output when logExecMaxLines > 0", func(t *testing.T) {
		tmpDir := t.TempDir()
		dbPath := filepath.Join(tmpDir, "test.db")

		cfg := Config{
			DBPath:          dbPath,
			UpdateInterval:  time.Minute,
			Version:         "test",
			JobsProvider:    createTestProvider(t, tmpDir),
			ExecMaxLogLines: 100,
			LogExecMaxHist:  50,
		}

		server, err := New(cfg)
		require.NoError(t, err)
		defer server.store.Close()

		ctx := t.Context()
		go server.processEvents(ctx)

		startTime := time.Now()
		endTime := startTime.Add(time.Second)
		output := "line 1\nline 2\nline 3"

		server.OnJobStart(request.OnJobStart{
			Command:         "echo test",
			ExecutedCommand: "echo test",
			Schedule:        "* * * * *",
			StartTime:       startTime,
		})

		server.OnJobComplete(request.OnJobComplete{
			Command:         "echo test",
			ExecutedCommand: "echo test",
			Schedule:        "* * * * *",
			StartTime:       startTime,
			EndTime:         endTime,
			ExitCode:        0,
			Output:          output,
			Err:             nil,
		})

		// wait for event processing
		require.Eventually(t, func() bool {
			execs, errGet := server.store.GetExecutions(HashCommand("echo test"), 10)
			return errGet == nil && len(execs) == 1
		}, time.Second, 10*time.Millisecond)

		// verify output was stored
		executions, err := server.store.GetExecutions(HashCommand("echo test"), 10)
		require.NoError(t, err)
		require.Len(t, executions, 1)
		assert.Equal(t, output, executions[0].Output)
	})

	t.Run("skips output storage when logExecMaxLines == 0", func(t *testing.T) {
		tmpDir := t.TempDir()
		dbPath := filepath.Join(tmpDir, "test.db")

		cfg := Config{
			DBPath:          dbPath,
			UpdateInterval:  time.Minute,
			Version:         "test",
			JobsProvider:    createTestProvider(t, tmpDir),
			ExecMaxLogLines: 0, // disabled
			LogExecMaxHist:  50,
		}

		server, err := New(cfg)
		require.NoError(t, err)
		defer server.store.Close()

		ctx := t.Context()
		go server.processEvents(ctx)

		startTime := time.Now()
		endTime := startTime.Add(time.Second)
		output := "this should not be stored"

		server.OnJobStart(request.OnJobStart{
			Command:         "echo test",
			ExecutedCommand: "echo test",
			Schedule:        "* * * * *",
			StartTime:       startTime,
		})

		server.OnJobComplete(request.OnJobComplete{
			Command:         "echo test",
			ExecutedCommand: "echo test",
			Schedule:        "* * * * *",
			StartTime:       startTime,
			EndTime:         endTime,
			ExitCode:        0,
			Output:          output,
			Err:             nil,
		})

		// wait for event processing
		require.Eventually(t, func() bool {
			execs, errGet := server.store.GetExecutions(HashCommand("echo test"), 10)
			return errGet == nil && len(execs) == 1
		}, time.Second, 10*time.Millisecond)

		// verify output was NOT stored
		executions, err := server.store.GetExecutions(HashCommand("echo test"), 10)
		require.NoError(t, err)
		require.Len(t, executions, 1)
		assert.Empty(t, executions[0].Output, "output should be empty when logExecMaxLines is 0")
	})

	t.Run("cleanup old executions when logExecMaxHist > 0", func(t *testing.T) {
		tmpDir := t.TempDir()
		dbPath := filepath.Join(tmpDir, "test.db")

		cfg := Config{
			DBPath:          dbPath,
			UpdateInterval:  time.Minute,
			Version:         "test",
			JobsProvider:    createTestProvider(t, tmpDir),
			ExecMaxLogLines: 100,
			LogExecMaxHist:  3, // keep only 3 executions
		}

		server, err := New(cfg)
		require.NoError(t, err)
		defer server.store.Close()

		ctx := t.Context()
		go server.processEvents(ctx)

		// create 5 executions
		baseTime := time.Now()
		for i := range 5 {
			startTime := baseTime.Add(-time.Duration(5-i) * time.Minute)
			endTime := startTime.Add(time.Second)

			server.OnJobStart(request.OnJobStart{
				Command:         "echo test",
				ExecutedCommand: "echo test",
				Schedule:        "* * * * *",
				StartTime:       startTime,
			})

			server.OnJobComplete(request.OnJobComplete{
				Command:         "echo test",
				ExecutedCommand: "echo test",
				Schedule:        "* * * * *",
				StartTime:       startTime,
				EndTime:         endTime,
				ExitCode:        0,
				Output:          fmt.Sprintf("output %d", i),
				Err:             nil,
			})
		}

		// wait for all events to be processed - check that newest execution exists and count is 3
		require.Eventually(t, func() bool {
			execs, errGet := server.store.GetExecutions(HashCommand("echo test"), 100)
			if errGet != nil || len(execs) != 3 {
				return false
			}
			// verify newest execution (output 4) is present
			return execs[0].Output == "output 4"
		}, 2*time.Second, 10*time.Millisecond)

		// verify only 3 most recent executions remain
		executions, err := server.store.GetExecutions(HashCommand("echo test"), 100)
		require.NoError(t, err)
		assert.Len(t, executions, 3, "should keep only 3 most recent executions")

		// verify they are the most recent ones (outputs 2, 3, 4)
		assert.Contains(t, executions[0].Output, "output 4")
		assert.Contains(t, executions[1].Output, "output 3")
		assert.Contains(t, executions[2].Output, "output 2")
	})
}

func TestServer_OnJobStartEdgeCases(t *testing.T) {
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

	// start event processor
	ctx := t.Context()
	go server.processEvents(ctx)

	// test with invalid schedule that will fail to parse
	startTime := time.Now()
	server.OnJobStart(request.OnJobStart{Command: "echo test", ExecutedCommand: "echo test", Schedule: "invalid schedule", StartTime: startTime})

	// wait a bit for processing
	time.Sleep(50 * time.Millisecond)

	// job should still be created but NextRun calculation might fail
	server.jobsMu.RLock()
	job, exists := server.jobs[HashCommand("echo test")]
	server.jobsMu.RUnlock()

	assert.True(t, exists)
	assert.Equal(t, "echo test", job.Command)
	assert.Equal(t, "invalid schedule", job.Schedule)
	assert.True(t, job.IsRunning)
	assert.Equal(t, enums.JobStatusRunning, job.LastStatus)

	// test updating an existing job - schedule should NOT change from events
	server.OnJobStart(request.OnJobStart{Command: "echo test", ExecutedCommand: "echo test", Schedule: "* * * * *", StartTime: startTime.Add(time.Hour)})

	require.Eventually(t, func() bool {
		server.jobsMu.RLock()
		defer server.jobsMu.RUnlock()
		job, exists := server.jobs[HashCommand("echo test")]
		return exists && job.LastRun.Equal(startTime.Add(time.Hour))
	}, time.Second, 10*time.Millisecond)

	server.jobsMu.RLock()
	updatedJob := server.jobs[HashCommand("echo test")]
	server.jobsMu.RUnlock()

	// schedule should remain unchanged - job events don't update schedule
	assert.Equal(t, "invalid schedule", updatedJob.Schedule)
	assert.True(t, updatedJob.IsRunning)
}

func TestServer_syncWithCrontab(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	crontabFile := filepath.Join(tmpDir, "crontab")

	// create test crontab file
	crontabContent := `# test crontab
0 * * * * echo hourly
*/5 * * * * echo five-minutes
@daily echo daily`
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

	// persist the jobs to database
	server.persistJobs()

	// verify jobs were synced by loading from store
	jobs, err := server.store.LoadJobs()
	require.NoError(t, err)
	assert.Len(t, jobs, 3)

	// create map for easier verification
	jobMap := make(map[string]string)
	for _, job := range jobs {
		jobMap[job.Command] = job.Schedule
	}

	assert.Equal(t, "@daily", jobMap["echo daily"])
	assert.Equal(t, "*/5 * * * *", jobMap["echo five-minutes"])
	assert.Equal(t, "0 * * * *", jobMap["echo hourly"])
}

func TestServer_loadJobsFromCrontab_NilProvider(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	// create server with some existing jobs
	crontabFile := filepath.Join(tmpDir, "crontab")
	require.NoError(t, os.WriteFile(crontabFile, []byte("0 * * * * echo initial"), 0o600))
	parser := crontab.New(crontabFile, 0, nil)

	server, err := New(Config{
		DBPath:         dbPath,
		UpdateInterval: time.Minute,
		JobsProvider:   parser,
	})
	require.NoError(t, err)
	defer server.store.Close()

	// load initial job
	err = server.loadJobsFromCrontab()
	require.NoError(t, err)
	assert.Len(t, server.jobs, 1)

	// set provider to nil and attempt to load again
	server.jobsProvider = nil
	err = server.loadJobsFromCrontab()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot load jobs")

	// verify that jobs map remains unchanged after error
	assert.Len(t, server.jobs, 1)
	assert.Contains(t, server.jobs, HashCommand("echo initial"))
}

func TestServer_loadJobsFromCrontab_ProviderError(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	// first create a working crontab to load initial jobs
	crontabFile := filepath.Join(tmpDir, "crontab")
	require.NoError(t, os.WriteFile(crontabFile, []byte("0 * * * * echo existing"), 0o600))
	parser := crontab.New(crontabFile, 0, nil)

	server, err := New(Config{
		DBPath:         dbPath,
		UpdateInterval: time.Minute,
		JobsProvider:   parser,
	})
	require.NoError(t, err)
	defer server.store.Close()

	// load initial job successfully
	err = server.loadJobsFromCrontab()
	require.NoError(t, err)
	assert.Len(t, server.jobs, 1)
	initialJobID := HashCommand("echo existing")
	assert.Contains(t, server.jobs, initialJobID)

	// now remove the file to trigger error
	require.NoError(t, os.Remove(crontabFile))

	// test that loadJobsFromCrontab handles provider errors
	err = server.loadJobsFromCrontab()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load job specifications")

	// verify that jobs map remains unchanged after error
	assert.Len(t, server.jobs, 1)
	assert.Contains(t, server.jobs, initialJobID)

	// verify the existing job details remain intact
	job := server.jobs[initialJobID]
	assert.Equal(t, "echo existing", job.Command)
	assert.Equal(t, "0 * * * *", job.Schedule)
}

func TestServer_updateNextRun(t *testing.T) {
	scheduled := time.Now().Add(17 * time.Second)
	provider := &mocks.NextRunsProviderMock{NextRunsFunc: func() map[service.JobKey]time.Time {
		return map[service.JobKey]time.Time{{Command: "echo tick", Schedule: "@every 1h"}: scheduled}
	}}

	tests := []struct {
		name     string
		provider NextRunsProvider
		job      persistence.JobInfo
		want     time.Time
	}{
		{"scheduled job", provider, persistence.JobInfo{Command: "echo tick", Schedule: "@every 1h"}, scheduled},
		{"job with another schedule", provider, persistence.JobInfo{Command: "echo tick", Schedule: "@every 2h"}, time.Now().Add(2 * time.Hour)},
		{"job not scheduled", provider, persistence.JobInfo{Command: "echo new", Schedule: "@every 1h"}, time.Now().Add(time.Hour)},
		{"no provider", nil, persistence.JobInfo{Command: "echo tick", Schedule: "@every 1h"}, time.Now().Add(time.Hour)},
		{"invalid schedule", provider, persistence.JobInfo{Command: "echo bad", Schedule: "@every 5"}, time.Time{}},
		{"no schedule", provider, persistence.JobInfo{Command: "echo none"}, time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newHandlersTestServer(t, Config{NextRuns: tt.provider})
			server.updateNextRun(&tt.job, server.scheduledRuns())
			assert.WithinDuration(t, tt.want, tt.job.NextRun, 5*time.Second)
		})
	}
}

func TestServer_filterJobs(t *testing.T) {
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

	// create test jobs
	jobs := []persistence.JobInfo{
		{ID: "1", Command: "cmd1", Enabled: true, IsRunning: true, LastStatus: enums.JobStatusRunning},
		{ID: "2", Command: "cmd2", Enabled: true, IsRunning: false, LastStatus: enums.JobStatusSuccess},
		{ID: "3", Command: "cmd3", Enabled: true, IsRunning: false, LastStatus: enums.JobStatusFailed},
		{ID: "4", Command: "cmd4", Enabled: true, IsRunning: false, LastStatus: enums.JobStatusSuccess},
		{ID: "5", Command: "cmd5", Enabled: true, IsRunning: true, LastStatus: enums.JobStatusRunning},
		{ID: "6", Command: "cmd6", Enabled: false, IsRunning: false, LastStatus: enums.JobStatusFailed},
	}

	t.Run("disabled jobs appear only under all and disabled", func(t *testing.T) {
		filtered := server.filterJobs(jobs, enums.FilterModeDisabled)
		require.Len(t, filtered, 1)
		assert.Equal(t, "6", filtered[0].ID)
	})

	t.Run("filter all returns everything", func(t *testing.T) {
		filtered := server.filterJobs(jobs, enums.FilterModeAll)
		assert.Len(t, filtered, 6)
	})

	t.Run("filter running", func(t *testing.T) {
		filtered := server.filterJobs(jobs, enums.FilterModeRunning)
		assert.Len(t, filtered, 2)
		for _, job := range filtered {
			assert.True(t, job.IsRunning)
		}
	})

	t.Run("filter success", func(t *testing.T) {
		filtered := server.filterJobs(jobs, enums.FilterModeSuccess)
		assert.Len(t, filtered, 2)
		for _, job := range filtered {
			assert.Equal(t, enums.JobStatusSuccess, job.LastStatus)
		}
	})

	t.Run("filter failed", func(t *testing.T) {
		filtered := server.filterJobs(jobs, enums.FilterModeFailed)
		assert.Len(t, filtered, 1)
		assert.Equal(t, enums.JobStatusFailed, filtered[0].LastStatus)
	})

	t.Run("empty input", func(t *testing.T) {
		filtered := server.filterJobs([]persistence.JobInfo{}, enums.FilterModeRunning)
		assert.Empty(t, filtered)
	})

	t.Run("nil input", func(t *testing.T) {
		filtered := server.filterJobs(nil, enums.FilterModeRunning)
		assert.Empty(t, filtered)
	})
}

func TestServer_sortJobs_EdgeCases(t *testing.T) {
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

	now := time.Now()

	t.Run("sort by next run with zero times", func(t *testing.T) {
		jobs := []persistence.JobInfo{
			{ID: "1", Command: "cmd1", Enabled: true, NextRun: time.Time{}},
			{ID: "2", Command: "cmd2", Enabled: true, NextRun: now.Add(time.Hour)},
			{ID: "3", Command: "cmd3", Enabled: true, NextRun: time.Time{}},
			{ID: "4", Command: "cmd4", Enabled: true, NextRun: now.Add(-time.Hour)},
		}

		server.sortJobs(jobs, enums.SortModeNextrun, false)
		sorted := jobs

		// zero times should be sorted last
		assert.Equal(t, "4", sorted[0].ID) // past time first
		assert.Equal(t, "2", sorted[1].ID) // future time second
		assert.Equal(t, "1", sorted[2].ID) // zero times last
		assert.Equal(t, "3", sorted[3].ID) // zero times last
	})

	t.Run("sort by last run with zero times", func(t *testing.T) {
		jobs := []persistence.JobInfo{
			{ID: "1", Command: "cmd1", LastRun: now},
			{ID: "2", Command: "cmd2", LastRun: time.Time{}},
			{ID: "3", Command: "cmd3", LastRun: now.Add(-time.Hour)},
			{ID: "4", Command: "cmd4", LastRun: time.Time{}},
		}

		server.sortJobs(jobs, enums.SortModeLastrun, false)
		sorted := jobs

		// most recent first, zero times last
		assert.Equal(t, "1", sorted[0].ID) // most recent
		assert.Equal(t, "3", sorted[1].ID) // older
		assert.Equal(t, "2", sorted[2].ID) // zero time
		assert.Equal(t, "4", sorted[3].ID) // zero time
	})

	t.Run("empty job list", func(t *testing.T) {
		jobs := []persistence.JobInfo{}
		server.sortJobs(jobs, enums.SortModeDefault, false)
		assert.Empty(t, jobs)
	})

	t.Run("single job", func(t *testing.T) {
		jobs := []persistence.JobInfo{
			{ID: "1", Command: "cmd1"},
		}
		server.sortJobs(jobs, enums.SortModeDefault, false)
		assert.Len(t, jobs, 1)
		assert.Equal(t, "1", jobs[0].ID)
	})

	t.Run("sort by status with all same status", func(t *testing.T) {
		jobs := []persistence.JobInfo{
			{ID: "1", Command: "zzz", LastStatus: enums.JobStatusSuccess},
			{ID: "2", Command: "aaa", LastStatus: enums.JobStatusSuccess},
			{ID: "3", Command: "mmm", LastStatus: enums.JobStatusSuccess},
		}

		server.sortJobs(jobs, enums.SortModeDefault, false)
		sorted := jobs

		// when all statuses are same, should maintain original order
		assert.Equal(t, "1", sorted[0].ID)
		assert.Equal(t, "2", sorted[1].ID)
		assert.Equal(t, "3", sorted[2].ID)
	})
}

func TestServer_DisabledJobRemovedAndRestored(t *testing.T) {
	const command, line = "echo off", "0 * * * * echo off"
	id := HashCommand(command)
	dir := t.TempDir()
	crontabFile := filepath.Join(dir, "crontab")
	newServer := func(t *testing.T) *Server {
		t.Helper()
		s, err := New(Config{DBPath: filepath.Join(dir, "test.db"), JobsProvider: crontab.New(crontabFile, 0, nil)})
		require.NoError(t, err)
		return s
	}
	sync := func(t *testing.T, s *Server, content string) {
		t.Helper()
		require.NoError(t, os.WriteFile(crontabFile, []byte(content), 0o600))
		require.NoError(t, s.loadJobsFromCrontab())
	}
	toggle := func(t *testing.T, s *Server) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/jobs/"+id+"/toggle", http.NoBody)
		req.SetPathValue("id", id)
		w := httptest.NewRecorder()
		s.handleToggleJob(w, req)
		require.Equal(t, http.StatusOK, w.Code)
	}

	s := newServer(t)
	sync(t, s, line)
	toggle(t, s)
	sync(t, s, "")
	_, shown := s.jobs[id]
	assert.False(t, shown, "a removed job leaves the list")
	assert.True(t, s.IsJobDisabled(id), "the scheduler can load the restored job before the next sync")
	sync(t, s, line)
	assert.True(t, s.IsJobDisabled(id))
	assert.False(t, s.jobs[id].Enabled)

	started := time.Now()
	s.handleJobEvent(JobEvent{Command: command, Schedule: "0 * * * *", EventType: enums.EventTypeStarted, StartedAt: started})
	sync(t, s, "")
	s.handleJobEvent(JobEvent{Command: command, Schedule: "0 * * * *", EventType: enums.EventTypeCompleted, StartedAt: started, FinishedAt: time.Now()})
	assert.True(t, s.IsJobDisabled(id), "a run that ends after the removal does not enable the job")
	sync(t, s, "")
	assert.True(t, s.IsJobDisabled(id))

	require.NoError(t, s.store.Close())
	s = newServer(t)
	defer func() { require.NoError(t, s.store.Close()) }()
	sync(t, s, "")
	sync(t, s, line)
	assert.True(t, s.IsJobDisabled(id), "a restart while the job is absent keeps it disabled")

	toggle(t, s)
	sync(t, s, "")
	assert.False(t, s.IsJobDisabled(id))
	sync(t, s, line)
	assert.False(t, s.IsJobDisabled(id), "a job enabled before its removal comes back enabled")
	assert.True(t, s.jobs[id].Enabled)
}

func TestServer_handleJobEventOverlappingRuns(t *testing.T) {
	id := HashCommand("overlap")
	start := func(at time.Time, output string) JobEvent {
		return JobEvent{Command: "overlap", Schedule: "* * * * *", EventType: enums.EventTypeStarted, StartedAt: at,
			LiveOutput: func() string { return output }}
	}
	finish := func(typ enums.EventType, at time.Time, code int) JobEvent {
		return JobEvent{Command: "overlap", Schedule: "* * * * *", EventType: typ, StartedAt: at,
			FinishedAt: at.Add(time.Second), ExitCode: code}
	}
	statuses := func(t *testing.T, s *Server) []enums.JobStatus {
		t.Helper()
		runs, err := s.store.GetExecutions(id, 10)
		require.NoError(t, err)
		res := make([]enums.JobStatus, 0, len(runs))
		for _, run := range runs {
			res = append(res, run.Status)
		}
		return res
	}

	t.Run("older run finishes first", func(t *testing.T) {
		server := newHandlersTestServer(t, Config{})
		a, b := time.Now().Add(-time.Minute), time.Now().Add(-30*time.Second)
		server.handleJobEvent(start(a, "a out"))
		server.handleJobEvent(start(b, "b out"))
		server.handleJobEvent(finish(enums.EventTypeFailed, a, 2))

		job, ok := server.jobByID(id)
		require.True(t, ok)
		assert.True(t, job.IsRunning, "the newer run is still in progress")
		assert.Equal(t, enums.JobStatusRunning, job.LastStatus)
		assert.Equal(t, 2, *job.LastExitCode)
		assert.True(t, b.Equal(job.LastRun))
		assert.Equal(t, []enums.JobStatus{enums.JobStatusFailed}, statuses(t, server), "the finished run keeps its own status")
		active := server.activeRuns(id)
		require.Len(t, active, 1)
		assert.Equal(t, "b out", active[0].Output())

		server.handleJobEvent(finish(enums.EventTypeCompleted, b, 0))
		job, _ = server.jobByID(id)
		assert.False(t, job.IsRunning)
		assert.Equal(t, enums.JobStatusSuccess, job.LastStatus)
		assert.Empty(t, server.activeRuns(id))
		assert.Equal(t, []enums.JobStatus{enums.JobStatusSuccess, enums.JobStatusFailed}, statuses(t, server))
	})

	t.Run("newer run finishes first", func(t *testing.T) {
		server := newHandlersTestServer(t, Config{})
		a, b := time.Now().Add(-time.Minute), time.Now().Add(-30*time.Second)
		server.handleJobEvent(start(b, "b out"))
		server.handleJobEvent(start(a, "a out"))
		job, _ := server.jobByID(id)
		assert.True(t, b.Equal(job.LastRun), "a start event arriving late does not move last run back")
		server.handleJobEvent(finish(enums.EventTypeCompleted, b, 0))

		job, _ = server.jobByID(id)
		assert.True(t, job.IsRunning, "the older run is still in progress")
		assert.Equal(t, enums.JobStatusRunning, job.LastStatus)
		assert.True(t, b.Equal(job.LastRun), "last run does not move back to the older start")
		active := server.activeRuns(id)
		require.Len(t, active, 1)
		assert.Equal(t, "a out", active[0].Output(), "the older run keeps its own output")

		server.handleJobEvent(finish(enums.EventTypeFailed, a, 1))
		job, _ = server.jobByID(id)
		assert.False(t, job.IsRunning)
		assert.Equal(t, enums.JobStatusFailed, job.LastStatus)
		assert.Equal(t, []enums.JobStatus{enums.JobStatusSuccess, enums.JobStatusFailed}, statuses(t, server))
	})
}
