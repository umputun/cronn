package persistence

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/cronn/app/service/request"
	"github.com/umputun/cronn/app/web/enums"
)

func TestNewSQLiteStore(t *testing.T) {
	t.Run("successful creation", func(t *testing.T) {
		tmpDir := t.TempDir()
		dbPath := filepath.Join(tmpDir, "test.db")

		store, err := NewSQLiteStore(dbPath)
		require.NoError(t, err)
		assert.NotNil(t, store)
		err = store.Close()
		require.NoError(t, err)
	})

	t.Run("invalid path", func(t *testing.T) {
		// try to create database in non-existent directory
		store, err := NewSQLiteStore("/invalid/path/that/does/not/exist/test.db")
		require.Error(t, err)
		assert.Nil(t, store)
	})
}

func TestSQLiteStore_TablesCreated(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)
	defer store.Close()

	ctx := context.Background()

	// verify tables were created during initialization
	var count int
	err = store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='jobs'").Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count)

	err = store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='executions'").Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

func TestSQLiteStore_SaveAndLoadJobs(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)
	defer store.Close()

	// create test jobs
	now := time.Now()
	jobs := []JobInfo{
		{
			ID:         "job1",
			Command:    "echo test1",
			Schedule:   "* * * * *",
			NextRun:    now.Add(time.Minute),
			LastRun:    now.Add(-time.Hour),
			LastStatus: enums.JobStatusSuccess,
			Enabled:    true,
			CreatedAt:  now,
			UpdatedAt:  now,
			SortIndex:  0,
		},
		{
			ID:         "job2",
			Command:    "echo test2",
			Schedule:   "@daily",
			NextRun:    now.Add(24 * time.Hour),
			LastRun:    time.Time{}, // zero time
			LastStatus: enums.JobStatusIdle,
			Enabled:    false,
			CreatedAt:  now,
			UpdatedAt:  now,
			SortIndex:  1,
		},
	}

	// save jobs
	err = store.SaveJobs(jobs)
	require.NoError(t, err)

	// load jobs back
	loadedJobs, err := store.LoadJobs()
	require.NoError(t, err)
	assert.Len(t, loadedJobs, 2)

	// create map for easier verification
	jobMap := make(map[string]JobInfo)
	for _, job := range loadedJobs {
		jobMap[job.ID] = job
	}

	// verify job1
	job1 := jobMap["job1"]
	assert.Equal(t, "echo test1", job1.Command)
	assert.Equal(t, "* * * * *", job1.Schedule)
	assert.Equal(t, enums.JobStatusSuccess, job1.LastStatus)
	assert.True(t, job1.Enabled)
	assert.WithinDuration(t, now.Add(time.Minute), job1.NextRun, time.Second)
	assert.WithinDuration(t, now.Add(-time.Hour), job1.LastRun, time.Second)

	// verify job2
	job2 := jobMap["job2"]
	assert.Equal(t, "echo test2", job2.Command)
	assert.Equal(t, "@daily", job2.Schedule)
	assert.Equal(t, enums.JobStatusIdle, job2.LastStatus)
	assert.False(t, job2.Enabled)
	assert.True(t, job2.LastRun.IsZero())
}

func TestSQLiteStore_RecordExecution(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)
	defer store.Close()

	// record an execution
	started := time.Now().Add(-5 * time.Second)
	finished := time.Now()
	err = store.RecordExecution(request.RecordExecution{
		JobID:           "job1",
		StartedAt:       started,
		FinishedAt:      finished,
		Status:          enums.JobStatusSuccess,
		ExitCode:        0,
		ExecutedCommand: "echo test",
		Output:          "",
	})
	require.NoError(t, err)

	ctx := context.Background()

	// verify execution was recorded
	var count int
	err = store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM executions WHERE job_id = ?", "job1").Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count)

	// verify execution details
	var jobID, status string
	var startedAt, finishedAt time.Time
	var exitCode int
	err = store.db.QueryRowContext(ctx, "SELECT job_id, started_at, finished_at, status, exit_code FROM executions WHERE job_id = ?", "job1").
		Scan(&jobID, &startedAt, &finishedAt, &status, &exitCode)
	require.NoError(t, err)
	assert.Equal(t, "job1", jobID)
	assert.WithinDuration(t, started, startedAt, time.Second)
	assert.WithinDuration(t, finished, finishedAt, time.Second)
	assert.Equal(t, enums.JobStatusSuccess.String(), status)
	assert.Equal(t, 0, exitCode)
}

func TestSQLiteStore_RecordExecutionWithEditedCommand(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)
	defer store.Close()

	// record execution with different executed command
	started := time.Now().Add(-5 * time.Second)
	finished := time.Now()
	err = store.RecordExecution(request.RecordExecution{
		JobID:           "job1",
		StartedAt:       started,
		FinishedAt:      finished,
		Status:          enums.JobStatusSuccess,
		ExitCode:        0,
		ExecutedCommand: "echo edited",
		Output:          "",
	})
	require.NoError(t, err)

	// verify executed command is stored
	executions, err := store.GetExecutions("job1", 50)
	require.NoError(t, err)
	require.Len(t, executions, 1)
	assert.Equal(t, "echo edited", executions[0].ExecutedCommand)
	assert.Equal(t, enums.JobStatusSuccess, executions[0].Status)
}

func TestSQLiteStore_Migration_ExecutedCommandColumn(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	ctx := context.Background()

	// create database with old schema (without executed_command column)
	db, err := sqlx.Open("sqlite", dbPath)
	require.NoError(t, err)

	// create old schema without executed_command column
	_, err = db.ExecContext(ctx, `CREATE TABLE executions (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		job_id TEXT,
		started_at DATETIME,
		finished_at DATETIME,
		status TEXT,
		exit_code INTEGER,
		FOREIGN KEY (job_id) REFERENCES jobs(id)
	)`)
	require.NoError(t, err)

	// insert a record with old schema
	_, err = db.ExecContext(ctx, `INSERT INTO executions (job_id, started_at, finished_at, status, exit_code)
		VALUES (?, ?, ?, ?, ?)`, "job1", time.Now(), time.Now(), "success", 0)
	require.NoError(t, err)

	// close old connection
	require.NoError(t, db.Close())

	// open with new store (should run migration)
	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)
	defer store.Close()

	// verify executed_command column was added
	var columnExists bool
	err = store.db.QueryRowContext(ctx, `
		SELECT COUNT(*) > 0
		FROM pragma_table_info('executions')
		WHERE name = 'executed_command'
	`).Scan(&columnExists)
	require.NoError(t, err)
	assert.True(t, columnExists, "executed_command column should exist after migration")

	// verify we can insert with executed_command
	now := time.Now()
	err = store.RecordExecution(request.RecordExecution{
		JobID:           "job2",
		StartedAt:       now,
		FinishedAt:      now,
		Status:          enums.JobStatusSuccess,
		ExitCode:        0,
		ExecutedCommand: "echo migrated",
		Output:          "",
	})
	require.NoError(t, err)

	// verify we can read executions (old one should have empty executed_command)
	executions, err := store.GetExecutions("job1", 50)
	require.NoError(t, err)
	require.Len(t, executions, 1)
	assert.Empty(t, executions[0].ExecutedCommand, "old execution should have empty executed_command")
}

func TestSQLiteStore_UpdateExistingJobs(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)
	defer store.Close()

	// save initial job
	now := time.Now()
	jobs := []JobInfo{
		{
			ID:         "job1",
			Command:    "echo test",
			Schedule:   "* * * * *",
			LastStatus: enums.JobStatusIdle,
			Enabled:    true,
			CreatedAt:  now,
			UpdatedAt:  now,
		},
	}
	err = store.SaveJobs(jobs)
	require.NoError(t, err)

	// update the job
	jobs[0].LastStatus = enums.JobStatusSuccess
	jobs[0].LastRun = now
	jobs[0].UpdatedAt = now.Add(time.Minute)
	err = store.SaveJobs(jobs)
	require.NoError(t, err)

	// load and verify update
	loadedJobs, err := store.LoadJobs()
	require.NoError(t, err)
	assert.Len(t, loadedJobs, 1)
	assert.Equal(t, enums.JobStatusSuccess, loadedJobs[0].LastStatus)
	assert.WithinDuration(t, now, loadedJobs[0].LastRun, time.Second)
}

func TestSQLiteStore_EmptyDatabase(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)
	defer store.Close()

	// loading from empty database should not fail
	jobs, err := store.LoadJobs()
	require.NoError(t, err)
	assert.Empty(t, jobs)
}

func TestSQLiteStore_WALMode(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)
	defer store.Close()

	ctx := context.Background()

	// verify WAL mode is enabled
	var mode string
	err = store.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode)
	require.NoError(t, err)
	assert.Equal(t, "wal", mode)
}

func TestSQLiteStore_LoadJobs_Error(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)

	ctx := context.Background()

	// corrupt the database by dropping the jobs table
	_, err = store.db.ExecContext(ctx, "DROP TABLE jobs")
	require.NoError(t, err)

	// now LoadJobs should fail
	jobs, err := store.LoadJobs()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to query jobs")
	assert.Nil(t, jobs)

	err = store.Close()
	require.NoError(t, err)
}

func TestSQLiteStore_SaveJobs_Error(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)
	defer store.Close()

	ctx := context.Background()

	// corrupt the database by dropping the jobs table
	_, err = store.db.ExecContext(ctx, "DROP TABLE jobs")
	require.NoError(t, err)

	jobs := []JobInfo{
		{
			ID:       "test",
			Command:  "echo test",
			Schedule: "* * * * *",
		},
	}

	err = store.SaveJobs(jobs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to save job")
}

func TestSQLiteStore_GetExecutions(t *testing.T) {
	t.Run("retrieves executions ordered by started_at desc", func(t *testing.T) {
		tmpDir := t.TempDir()
		dbPath := filepath.Join(tmpDir, "test.db")

		store, err := NewSQLiteStore(dbPath)
		require.NoError(t, err)
		defer store.Close()

		baseTime := time.Now()
		executions := []struct {
			started  time.Time
			finished time.Time
			status   enums.JobStatus
			exitCode int
		}{
			{baseTime.Add(-5 * time.Minute), baseTime.Add(-4 * time.Minute), enums.JobStatusSuccess, 0},
			{baseTime.Add(-4 * time.Minute), baseTime.Add(-3 * time.Minute), enums.JobStatusFailed, 1},
			{baseTime.Add(-3 * time.Minute), baseTime.Add(-2 * time.Minute), enums.JobStatusSuccess, 0},
			{baseTime.Add(-2 * time.Minute), baseTime.Add(-1 * time.Minute), enums.JobStatusSuccess, 0},
			{baseTime.Add(-1 * time.Minute), baseTime, enums.JobStatusFailed, 2},
		}

		for _, exec := range executions {
			err = store.RecordExecution(request.RecordExecution{
				JobID:           "job1",
				StartedAt:       exec.started,
				FinishedAt:      exec.finished,
				Status:          exec.status,
				ExitCode:        exec.exitCode,
				ExecutedCommand: "echo test",
				Output:          "",
			})
			require.NoError(t, err)
		}

		results, err := store.GetExecutions("job1", 10)
		require.NoError(t, err)
		assert.Len(t, results, 5)

		// verify ordering - most recent first
		for i := 0; i < len(results)-1; i++ {
			assert.True(t, results[i].StartedAt.After(results[i+1].StartedAt) || results[i].StartedAt.Equal(results[i+1].StartedAt))
		}

		// verify first execution is the most recent
		assert.WithinDuration(t, baseTime.Add(-1*time.Minute), results[0].StartedAt, time.Second)
		assert.Equal(t, enums.JobStatusFailed, results[0].Status)
		assert.Equal(t, 2, results[0].ExitCode)

		// verify last execution is the oldest
		assert.WithinDuration(t, baseTime.Add(-5*time.Minute), results[4].StartedAt, time.Second)
		assert.Equal(t, enums.JobStatusSuccess, results[4].Status)
		assert.Equal(t, 0, results[4].ExitCode)
	})

	t.Run("respects limit parameter", func(t *testing.T) {
		tmpDir := t.TempDir()
		dbPath := filepath.Join(tmpDir, "test.db")

		store, err := NewSQLiteStore(dbPath)
		require.NoError(t, err)
		defer store.Close()

		baseTime := time.Now()
		for i := range 10 {
			started := baseTime.Add(-time.Duration(10-i) * time.Minute)
			finished := started.Add(30 * time.Second)
			err = store.RecordExecution(request.RecordExecution{
				JobID:           "job1",
				StartedAt:       started,
				FinishedAt:      finished,
				Status:          enums.JobStatusSuccess,
				ExitCode:        0,
				ExecutedCommand: "echo test",
				Output:          "",
			})
			require.NoError(t, err)
		}

		results, err := store.GetExecutions("job1", 3)
		require.NoError(t, err)
		assert.Len(t, results, 3)
	})

	t.Run("returns empty slice for job with no executions", func(t *testing.T) {
		tmpDir := t.TempDir()
		dbPath := filepath.Join(tmpDir, "test.db")

		store, err := NewSQLiteStore(dbPath)
		require.NoError(t, err)
		defer store.Close()

		results, err := store.GetExecutions("nonexistent", 50)
		require.NoError(t, err)
		assert.Empty(t, results)
	})

	t.Run("error when table dropped", func(t *testing.T) {
		tmpDir := t.TempDir()
		dbPath := filepath.Join(tmpDir, "test.db")

		store, err := NewSQLiteStore(dbPath)
		require.NoError(t, err)
		defer store.Close()

		ctx := context.Background()

		_, err = store.db.ExecContext(ctx, "DROP TABLE executions")
		require.NoError(t, err)

		results, err := store.GetExecutions("job1", 50)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to query executions")
		assert.Nil(t, results)
	})
}

func recordRuns(t *testing.T, store *SQLiteStore, jobID string, base time.Time, n int) {
	t.Helper()
	for i := range n {
		cmd := ""
		if i%2 == 1 {
			cmd = "echo manual"
		}
		require.NoError(t, store.RecordExecution(request.RecordExecution{JobID: jobID, StartedAt: base.Add(time.Duration(i) * time.Minute),
			FinishedAt: base.Add(time.Duration(i)*time.Minute + 10*time.Second), Status: enums.JobStatusSuccess, ExecutedCommand: cmd,
			Output: "out"}))
	}
}

func TestSQLiteStore_RecentRuns(t *testing.T) {
	newStore := func(t *testing.T) *SQLiteStore {
		t.Helper()
		store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "test.db"))
		require.NoError(t, err)
		t.Cleanup(func() { _ = store.Close() })
		return store
	}
	base := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

	t.Run("newest runs per job up to the limit", func(t *testing.T) {
		store := newStore(t)
		recordRuns(t, store, "job1", base, 5)
		recordRuns(t, store, "job2", base, 2)

		res, err := store.RecentRuns(3)
		require.NoError(t, err)
		require.Len(t, res, 2)
		require.Len(t, res["job1"], 3)
		require.Len(t, res["job2"], 2)
		assert.True(t, res["job1"][0].StartedAt.Equal(base.Add(4*time.Minute)))
		assert.True(t, res["job1"][2].StartedAt.Equal(base.Add(2*time.Minute)))
		assert.True(t, res["job1"][0].FinishedAt.Equal(base.Add(4*time.Minute+10*time.Second)))
		assert.Equal(t, "job1", res["job1"][0].JobID)
		assert.Equal(t, enums.JobStatusSuccess, res["job1"][0].Status)
		assert.False(t, res["job1"][0].Manual)
		assert.True(t, res["job1"][1].Manual)
		assert.NotZero(t, res["job1"][0].ID)
	})

	t.Run("equal start times ordered by id, newest id first", func(t *testing.T) {
		store := newStore(t)
		for range 3 {
			require.NoError(t, store.RecordExecution(request.RecordExecution{JobID: "job1", StartedAt: base, FinishedAt: base,
				Status: enums.JobStatusSuccess}))
		}
		res, err := store.RecentRuns(2)
		require.NoError(t, err)
		require.Len(t, res["job1"], 2)
		assert.Greater(t, res["job1"][0].ID, res["job1"][1].ID)
	})

	t.Run("null executed_command is not manual", func(t *testing.T) {
		store := newStore(t)
		_, err := store.db.Exec(`INSERT INTO executions (job_id, started_at, finished_at, status, exit_code, executed_command)
			VALUES ('job1', ?, ?, 'success', 0, NULL)`, base, base)
		require.NoError(t, err)
		res, err := store.RecentRuns(5)
		require.NoError(t, err)
		require.Len(t, res["job1"], 1)
		assert.False(t, res["job1"][0].Manual)
	})

	t.Run("empty table", func(t *testing.T) {
		res, err := newStore(t).RecentRuns(5)
		require.NoError(t, err)
		assert.Empty(t, res)
	})

	t.Run("query error", func(t *testing.T) {
		store := newStore(t)
		_, err := store.db.Exec("DROP TABLE executions")
		require.NoError(t, err)
		_, err = store.RecentRuns(5)
		require.ErrorContains(t, err, "failed to query recent runs")
	})
}

func TestSQLiteStore_JobRuns(t *testing.T) {
	base := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "test.db"))
	require.NoError(t, err)
	defer store.Close()
	recordRuns(t, store, "job1", base, 5)
	recordRuns(t, store, "job2", base, 2)

	runs, err := store.JobRuns("job1", 3)
	require.NoError(t, err)
	require.Len(t, runs, 3)
	assert.True(t, runs[0].StartedAt.Equal(base.Add(4*time.Minute)))
	assert.True(t, runs[2].StartedAt.Equal(base.Add(2*time.Minute)))
	assert.True(t, runs[1].Manual)
	for _, r := range runs {
		assert.Equal(t, "job1", r.JobID)
	}

	runs, err = store.JobRuns("missing", 3)
	require.NoError(t, err)
	assert.NotNil(t, runs)
	assert.Empty(t, runs)

	_, err = store.db.Exec("DROP TABLE executions")
	require.NoError(t, err)
	_, err = store.JobRuns("job1", 3)
	require.ErrorContains(t, err, "failed to query job runs")
}

func TestSQLiteStore_Migration_OutputColumn(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	ctx := context.Background()

	// create database with old schema (without output column)
	db, err := sqlx.Open("sqlite", dbPath)
	require.NoError(t, err)

	// create old schema without output column
	_, err = db.ExecContext(ctx, `CREATE TABLE executions (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		job_id TEXT,
		started_at DATETIME,
		finished_at DATETIME,
		status TEXT,
		exit_code INTEGER,
		executed_command TEXT,
		FOREIGN KEY (job_id) REFERENCES jobs(id)
	)`)
	require.NoError(t, err)

	// insert a record with old schema
	_, err = db.ExecContext(ctx, `INSERT INTO executions (job_id, started_at, finished_at, status, exit_code, executed_command)
		VALUES (?, ?, ?, ?, ?, ?)`, "job1", time.Now(), time.Now(), "success", 0, "echo test")
	require.NoError(t, err)

	// close old connection
	require.NoError(t, db.Close())

	// open with new store (should run migration)
	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)
	defer store.Close()

	// verify output column was added
	var columnExists bool
	err = store.db.QueryRowContext(ctx, `
		SELECT COUNT(*) > 0
		FROM pragma_table_info('executions')
		WHERE name = 'output'
	`).Scan(&columnExists)
	require.NoError(t, err)
	assert.True(t, columnExists, "output column should exist after migration")

	// verify we can insert with output
	now := time.Now()
	err = store.RecordExecution(request.RecordExecution{
		JobID:           "job2",
		StartedAt:       now,
		FinishedAt:      now,
		Status:          enums.JobStatusSuccess,
		ExitCode:        0,
		ExecutedCommand: "echo migrated",
		Output:          "test output",
	})
	require.NoError(t, err)

	// verify we can read executions (old one should have empty output)
	executions, err := store.GetExecutions("job1", 50)
	require.NoError(t, err)
	require.Len(t, executions, 1)
	assert.Empty(t, executions[0].Output, "old execution should have empty output")
}

func TestSQLiteStore_RecordExecutionWithOutput(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)
	defer store.Close()

	// record execution with output
	started := time.Now().Add(-5 * time.Second)
	finished := time.Now()
	output := "line 1\nline 2\nline 3"
	err = store.RecordExecution(request.RecordExecution{
		JobID:           "job1",
		StartedAt:       started,
		FinishedAt:      finished,
		Status:          enums.JobStatusSuccess,
		ExitCode:        0,
		ExecutedCommand: "echo test",
		Output:          output,
	})
	require.NoError(t, err)

	// verify output is stored
	executions, err := store.GetExecutions("job1", 50)
	require.NoError(t, err)
	require.Len(t, executions, 1)
	assert.Equal(t, output, executions[0].Output)
	assert.Equal(t, "echo test", executions[0].ExecutedCommand)
	assert.Equal(t, enums.JobStatusSuccess, executions[0].Status)
}

func TestSQLiteStore_CleanupOldExecutions(t *testing.T) {
	t.Run("removes old executions beyond limit", func(t *testing.T) {
		tmpDir := t.TempDir()
		dbPath := filepath.Join(tmpDir, "test.db")

		store, err := NewSQLiteStore(dbPath)
		require.NoError(t, err)
		defer store.Close()

		// create 10 executions
		baseTime := time.Now()
		for i := range 10 {
			started := baseTime.Add(-time.Duration(10-i) * time.Minute)
			finished := started.Add(30 * time.Second)
			err = store.RecordExecution(request.RecordExecution{
				JobID:           "job1",
				StartedAt:       started,
				FinishedAt:      finished,
				Status:          enums.JobStatusSuccess,
				ExitCode:        0,
				ExecutedCommand: "echo test",
				Output:          "output",
			})
			require.NoError(t, err)
		}

		// verify 10 executions exist
		executions, err := store.GetExecutions("job1", 100)
		require.NoError(t, err)
		assert.Len(t, executions, 10)

		// cleanup keeping only last 5
		err = store.CleanupOldExecutions("job1", 5)
		require.NoError(t, err)

		// verify only 5 remain
		executions, err = store.GetExecutions("job1", 100)
		require.NoError(t, err)
		assert.Len(t, executions, 5)

		// verify the 5 most recent executions are kept
		for i := 0; i < len(executions)-1; i++ {
			assert.True(t, executions[i].StartedAt.After(executions[i+1].StartedAt) || executions[i].StartedAt.Equal(executions[i+1].StartedAt))
		}
	})

	t.Run("does nothing when executions below limit", func(t *testing.T) {
		tmpDir := t.TempDir()
		dbPath := filepath.Join(tmpDir, "test.db")

		store, err := NewSQLiteStore(dbPath)
		require.NoError(t, err)
		defer store.Close()

		// create 3 executions
		baseTime := time.Now()
		for i := range 3 {
			started := baseTime.Add(-time.Duration(3-i) * time.Minute)
			finished := started.Add(30 * time.Second)
			err = store.RecordExecution(request.RecordExecution{
				JobID:           "job1",
				StartedAt:       started,
				FinishedAt:      finished,
				Status:          enums.JobStatusSuccess,
				ExitCode:        0,
				ExecutedCommand: "echo test",
				Output:          "output",
			})
			require.NoError(t, err)
		}

		// cleanup with higher limit
		err = store.CleanupOldExecutions("job1", 10)
		require.NoError(t, err)

		// verify all 3 still exist
		executions, err := store.GetExecutions("job1", 100)
		require.NoError(t, err)
		assert.Len(t, executions, 3)
	})

	t.Run("handles cleanup for specific job only", func(t *testing.T) {
		tmpDir := t.TempDir()
		dbPath := filepath.Join(tmpDir, "test.db")

		store, err := NewSQLiteStore(dbPath)
		require.NoError(t, err)
		defer store.Close()

		// create executions for two different jobs
		baseTime := time.Now()
		for i := range 10 {
			started := baseTime.Add(-time.Duration(10-i) * time.Minute)
			finished := started.Add(30 * time.Second)
			err = store.RecordExecution(request.RecordExecution{
				JobID:           "job1",
				StartedAt:       started,
				FinishedAt:      finished,
				Status:          enums.JobStatusSuccess,
				ExitCode:        0,
				ExecutedCommand: "echo test1",
				Output:          "output1",
			})
			require.NoError(t, err)
			err = store.RecordExecution(request.RecordExecution{
				JobID:           "job2",
				StartedAt:       started,
				FinishedAt:      finished,
				Status:          enums.JobStatusSuccess,
				ExitCode:        0,
				ExecutedCommand: "echo test2",
				Output:          "output2",
			})
			require.NoError(t, err)
		}

		// cleanup only job1
		err = store.CleanupOldExecutions("job1", 5)
		require.NoError(t, err)

		// verify job1 has 5 executions
		executions, err := store.GetExecutions("job1", 100)
		require.NoError(t, err)
		assert.Len(t, executions, 5)

		// verify job2 still has 10 executions
		executions, err = store.GetExecutions("job2", 100)
		require.NoError(t, err)
		assert.Len(t, executions, 10)
	})
}

func TestSQLiteStore_GetExecutionByID(t *testing.T) {
	t.Run("retrieves execution by ID", func(t *testing.T) {
		tmpDir := t.TempDir()
		dbPath := filepath.Join(tmpDir, "test.db")

		store, err := NewSQLiteStore(dbPath)
		require.NoError(t, err)
		defer store.Close()

		// create an execution
		started := time.Now().Add(-5 * time.Second)
		finished := time.Now()
		output := "test output"

		err = store.RecordExecution(request.RecordExecution{
			JobID:           "job1",
			StartedAt:       started,
			FinishedAt:      finished,
			Status:          enums.JobStatusSuccess,
			ExitCode:        0,
			ExecutedCommand: "echo test",
			Output:          output,
		})
		require.NoError(t, err)

		// get executions to find the ID
		executions, err := store.GetExecutions("job1", 10)
		require.NoError(t, err)
		require.Len(t, executions, 1)
		execID := executions[0].ID

		// retrieve by ID
		execution, err := store.GetExecutionByID(execID)
		require.NoError(t, err)
		assert.Equal(t, execID, execution.ID)
		assert.Equal(t, "job1", execution.JobID)
		assert.Equal(t, enums.JobStatusSuccess, execution.Status)
		assert.Equal(t, 0, execution.ExitCode)
		assert.Equal(t, "echo test", execution.ExecutedCommand)
		assert.Equal(t, output, execution.Output)
	})

	t.Run("returns ErrNotFound for non-existent execution", func(t *testing.T) {
		tmpDir := t.TempDir()
		dbPath := filepath.Join(tmpDir, "test.db")

		store, err := NewSQLiteStore(dbPath)
		require.NoError(t, err)
		defer store.Close()

		_, err = store.GetExecutionByID(99999)
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrNotFound)
	})
}

func TestSQLiteStore_GetExecutionByStart(t *testing.T) {
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "test.db"))
	require.NoError(t, err)
	defer store.Close()

	start := time.Now().Add(-time.Hour)
	for i, rec := range []request.RecordExecution{
		{JobID: "job1", StartedAt: start, Output: "job1 at start"},
		{JobID: "job1", StartedAt: start.Add(time.Minute), Output: "job1 later"},
		{JobID: "job2", StartedAt: start.Add(2 * time.Minute), Output: "job2"},
	} {
		rec.FinishedAt, rec.Status = rec.StartedAt.Add(time.Second), enums.JobStatusSuccess
		require.NoError(t, store.RecordExecution(rec), "record %d", i)
	}

	tbl := []struct {
		name    string
		jobID   string
		start   int64
		wantOut string
	}{
		{name: "first start of the job", jobID: "job1", start: start.UnixMicro(), wantOut: "job1 at start"},
		{name: "later start of the job", jobID: "job1", start: start.Add(time.Minute).UnixMicro(), wantOut: "job1 later"},
		{name: "start of another job", jobID: "job1", start: start.Add(2 * time.Minute).UnixMicro()},
		{name: "unknown start", jobID: "job1", start: start.Add(time.Microsecond).UnixMicro()},
		{name: "unknown job", jobID: "job3", start: start.UnixMicro()},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			got, err := store.GetExecutionByStart(tt.jobID, tt.start)
			if tt.wantOut == "" {
				require.ErrorIs(t, err, ErrNotFound)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.jobID, got.JobID)
			assert.Equal(t, tt.wantOut, got.Output)
			assert.Equal(t, tt.start, got.StartedAt.UnixMicro())
		})
	}

	t.Run("query error", func(t *testing.T) {
		_, err := store.db.Exec("DROP TABLE executions")
		require.NoError(t, err)
		_, err = store.GetExecutionByStart("job1", start.UnixMicro())
		require.Error(t, err)
		assert.NotErrorIs(t, err, ErrNotFound)
	})
}

func TestSQLiteStore_SaveAndLoadJobs_NameAndLastResult(t *testing.T) {
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "test.db"))
	require.NoError(t, err)
	defer store.Close()

	exitCode := -1
	jobs := []JobInfo{
		{ID: "named", Name: "Nightly backup", Command: "backup", Schedule: "0 2 * * *", LastExitCode: &exitCode,
			LastDuration: 4*time.Minute + 12*time.Second, LastStatus: enums.JobStatusFailed, Enabled: true},
		{ID: "unnamed", Command: "echo hi", Schedule: "@hourly", LastStatus: enums.JobStatusIdle, Enabled: true},
	}
	require.NoError(t, store.SaveJobs(jobs))

	loaded, err := store.LoadJobs()
	require.NoError(t, err)
	require.Len(t, loaded, 2)

	assert.Equal(t, "Nightly backup", loaded[0].Name)
	require.NotNil(t, loaded[0].LastExitCode)
	assert.Equal(t, -1, *loaded[0].LastExitCode)
	assert.Equal(t, 4*time.Minute+12*time.Second, loaded[0].LastDuration)

	assert.Empty(t, loaded[1].Name)
	assert.Nil(t, loaded[1].LastExitCode)
	assert.Zero(t, loaded[1].LastDuration)
}

func TestSQLiteStore_Migration_BackfillsLastResult(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	ctx := context.Background()

	db, err := sqlx.Open("sqlite", dbPath)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `CREATE TABLE jobs (
		id TEXT PRIMARY KEY, command TEXT NOT NULL, schedule TEXT NOT NULL, next_run DATETIME, last_run DATETIME,
		last_status TEXT, enabled BOOLEAN DEFAULT 1, created_at DATETIME, updated_at DATETIME, sort_index INTEGER DEFAULT 0)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `CREATE TABLE executions (
		id INTEGER PRIMARY KEY AUTOINCREMENT, job_id TEXT, started_at DATETIME, finished_at DATETIME,
		status TEXT, exit_code INTEGER, FOREIGN KEY (job_id) REFERENCES jobs(id))`)
	require.NoError(t, err)

	start := time.Date(2026, 9, 29, 16, 0, 0, 0, time.UTC)
	for _, j := range []struct{ id, status string }{{"failing", "failed"}, {"fresh", "idle"}} {
		_, err = db.ExecContext(ctx, `INSERT INTO jobs (id, command, schedule, next_run, last_run, last_status, enabled,
			created_at, updated_at, sort_index) VALUES (?, ?, '* * * * *', ?, ?, ?, 1, ?, ?, 0)`,
			j.id, "cmd "+j.id, start, start, j.status, start, start)
		require.NoError(t, err)
	}
	insertExec := `INSERT INTO executions (job_id, started_at, finished_at, status, exit_code) VALUES (?, ?, ?, ?, ?)`
	_, err = db.ExecContext(ctx, insertExec, "failing", start.Add(-time.Hour), start.Add(-time.Hour+time.Second), "success", 0)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, insertExec, "failing", start, start.Add(45*time.Second), "failed", 7)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)
	loaded, err := store.LoadJobs()
	require.NoError(t, err)
	require.NoError(t, store.Close())

	byID := map[string]JobInfo{}
	for _, j := range loaded {
		byID[j.ID] = j
	}
	require.NotNil(t, byID["failing"].LastExitCode)
	assert.Equal(t, 7, *byID["failing"].LastExitCode)
	assert.Equal(t, 45*time.Second, byID["failing"].LastDuration)
	assert.Empty(t, byID["failing"].Name)
	assert.Nil(t, byID["fresh"].LastExitCode)
	assert.Zero(t, byID["fresh"].LastDuration)

	store, err = NewSQLiteStore(dbPath)
	require.NoError(t, err)
	updated := byID["failing"]
	zero := 0
	updated.LastExitCode, updated.LastDuration = &zero, time.Second
	require.NoError(t, store.SaveJobs([]JobInfo{updated, byID["fresh"]}))
	require.NoError(t, store.Close())

	store, err = NewSQLiteStore(dbPath)
	require.NoError(t, err)
	defer store.Close()
	reloaded, err := store.LoadJobs()
	require.NoError(t, err)
	require.Len(t, reloaded, 2)
	require.Equal(t, "failing", reloaded[0].ID)
	require.NotNil(t, reloaded[0].LastExitCode)
	assert.Equal(t, 0, *reloaded[0].LastExitCode)
	assert.Equal(t, time.Second, reloaded[0].LastDuration)

	var hasOutput bool
	require.NoError(t, store.db.QueryRowContext(ctx,
		"SELECT COUNT(*) > 0 FROM pragma_table_info('executions') WHERE name = 'output'").Scan(&hasOutput))
	assert.True(t, hasOutput)
}

func TestSQLiteStore_Migration_BackfillRecoversOnMigratedSchema(t *testing.T) {
	// regression: the backfill ran only in the start that added last_exit_code, so an interrupted upgrade never recovered
	dbPath := filepath.Join(t.TempDir(), "test.db")
	ctx := context.Background()
	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)

	start := time.Date(2026, 9, 29, 16, 0, 0, 0, time.UTC)
	signal := -1
	require.NoError(t, store.SaveJobs([]JobInfo{
		{ID: "lost", Command: "cmd lost", Schedule: "* * * * *", LastRun: start, LastStatus: enums.JobStatusFailed,
			Enabled: true, CreatedAt: start, UpdatedAt: start},
		{ID: "known", Command: "cmd known", Schedule: "* * * * *", LastRun: start, LastStatus: enums.JobStatusFailed,
			LastExitCode: &signal, LastDuration: 3 * time.Second, Enabled: true, CreatedAt: start, UpdatedAt: start, SortIndex: 1},
	}))
	insertExec := `INSERT INTO executions (job_id, started_at, finished_at, status, exit_code) VALUES (?, ?, ?, ?, ?)`
	_, err = store.db.ExecContext(ctx, insertExec, "lost", start, start.Add(2*time.Second), "failed", 4)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, insertExec, "known", start, start.Add(time.Second), "success", 0)
	require.NoError(t, err)
	require.NoError(t, store.Close())

	store, err = NewSQLiteStore(dbPath)
	require.NoError(t, err)
	defer store.Close()
	loaded, err := store.LoadJobs()
	require.NoError(t, err)
	require.Len(t, loaded, 2)
	require.NotNil(t, loaded[0].LastExitCode)
	assert.Equal(t, 4, *loaded[0].LastExitCode)
	assert.Equal(t, 2*time.Second, loaded[0].LastDuration)
	require.NotNil(t, loaded[1].LastExitCode)
	assert.Equal(t, -1, *loaded[1].LastExitCode, "a known result is never overwritten")
	assert.Equal(t, 3*time.Second, loaded[1].LastDuration)
}

func TestSQLiteStore_TimesRoundTripInAnyZone(t *testing.T) {
	zones := []*time.Location{
		time.UTC,
		time.FixedZone("CEST", 2*60*60),
		time.FixedZone("+08", 8*60*60),
		time.FixedZone("+0330", 3*60*60+30*60),
		time.FixedZone("-0930", -(9*60*60 + 30*60)),
	}
	for _, zone := range zones {
		t.Run(zone.String(), func(t *testing.T) {
			store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "test.db"))
			require.NoError(t, err)
			defer store.Close()

			start := time.Date(2026, 9, 29, 16, 0, 0, 123456789, zone)
			finish := start.Add(time.Second)
			require.NoError(t, store.SaveJobs([]JobInfo{{ID: "job1", Command: "cmd", Schedule: "* * * * *",
				NextRun: finish, LastRun: start, LastStatus: enums.JobStatusSuccess, CreatedAt: start, UpdatedAt: finish}}))
			require.NoError(t, store.RecordExecution(request.RecordExecution{JobID: "job1", StartedAt: start, FinishedAt: finish,
				Status: enums.JobStatusSuccess}))

			jobs, err := store.LoadJobs()
			require.NoError(t, err)
			require.Len(t, jobs, 1)
			assert.True(t, start.Equal(jobs[0].LastRun), "last run %s", jobs[0].LastRun)
			assert.True(t, finish.Equal(jobs[0].NextRun), "next run %s", jobs[0].NextRun)

			runs, err := store.JobRuns("job1", 10)
			require.NoError(t, err)
			require.Len(t, runs, 1)
			assert.True(t, start.Equal(runs[0].StartedAt), "started at %s", runs[0].StartedAt)
			assert.True(t, finish.Equal(runs[0].FinishedAt), "finished at %s", runs[0].FinishedAt)
		})
	}
}

func TestSQLiteStore_Migration_RewritesTimesWithZoneNames(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)
	_, err = store.db.Exec(`INSERT INTO jobs (id, command, schedule, next_run, last_run, last_status, created_at, updated_at) VALUES
		('job1', 'cmd', '* * * * *', '2026-09-29 16:01:00 +0330 +0330', '2026-09-29 16:00:00.5 +0330 +0330 m=+1.25', 'failed',
		 '2026-09-29 15:00:00 +0330 +0330', '2026-09-29 16:00:02 +0330 +0330')`)
	require.NoError(t, err)
	_, err = store.db.Exec(`INSERT INTO executions (job_id, started_at, finished_at, status, exit_code) VALUES
		('job1', '2026-09-29 14:00:00.123456789 +0200 CEST m=+0.5', '2026-09-29 14:00:01 +0200 CEST', 'success', 0),
		('job1', '2026-09-29 16:00:00.5 +0330 +0330 m=+1.25', '2026-09-29 16:00:02 +0330 +0330', 'failed', 7),
		('job1', '2026-09-29 20:00:00.5+03:30', NULL, 'failed', 1)`)
	require.NoError(t, err)
	require.NoError(t, store.Close())

	store, err = NewSQLiteStore(dbPath)
	require.NoError(t, err)
	defer store.Close()

	var stored []string
	require.NoError(t, store.db.Select(&stored, `SELECT CAST(started_at AS TEXT) || ' ' || COALESCE(CAST(finished_at AS TEXT), 'null')
		FROM executions ORDER BY id`))
	assert.Equal(t, []string{
		"2026-09-29 14:00:00.123456789+02:00 2026-09-29 14:00:01+02:00",
		"2026-09-29 16:00:00.5+03:30 2026-09-29 16:00:02+03:30",
		"2026-09-29 20:00:00.5+03:30 null",
	}, stored)

	jobs, err := store.LoadJobs()
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, time.Date(2026, 9, 29, 12, 30, 0, 5e8, time.UTC), jobs[0].LastRun.UTC())
	assert.Equal(t, time.Date(2026, 9, 29, 12, 31, 0, 0, time.UTC), jobs[0].NextRun.UTC())
	assert.Equal(t, time.Date(2026, 9, 29, 11, 30, 0, 0, time.UTC), jobs[0].CreatedAt.UTC())
	assert.Equal(t, time.Date(2026, 9, 29, 12, 30, 2, 0, time.UTC), jobs[0].UpdatedAt.UTC())
}

func TestNewSQLiteStore_ReadOnlyDatabase(t *testing.T) {
	for _, started := range []string{"2026-09-29 16:00:00+02:00", "2026-09-29 16:00:00 +0200 CEST m=+1.25"} {
		t.Run(started, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			store, err := NewSQLiteStore(dbPath)
			require.NoError(t, err)
			_, err = store.db.Exec(`INSERT INTO executions (job_id, started_at, finished_at, status, exit_code)
				VALUES ('job1', ?, ?, 'success', 0)`, started, started)
			require.NoError(t, err)
			require.NoError(t, store.Close())

			store, err = NewSQLiteStore("file:" + dbPath + "?mode=ro")
			require.NoError(t, err)
			defer store.Close()
			runs, err := store.JobRuns("job1", 10)
			require.NoError(t, err)
			require.Len(t, runs, 1)
			assert.Equal(t, time.Date(2026, 9, 29, 14, 0, 0, 0, time.UTC), runs[0].StartedAt.UTC())
		})
	}
}

func TestNewSQLiteStore_EmptyPath(t *testing.T) {
	t.Chdir(t.TempDir())
	store, err := NewSQLiteStore("")
	require.NoError(t, err)
	defer store.Close()

	start := time.Date(2026, 9, 29, 16, 0, 0, 0, time.FixedZone("+0330", 3*60*60+30*60))
	require.NoError(t, store.RecordExecution(request.RecordExecution{JobID: "job1", StartedAt: start, FinishedAt: start,
		Status: enums.JobStatusSuccess}))
	runs, err := store.JobRuns("job1", 10)
	require.NoError(t, err)
	assert.Len(t, runs, 1)

	files, err := os.ReadDir(".")
	require.NoError(t, err)
	assert.Empty(t, files)
}

func TestSQLiteStore_Migration_FailedTimeRewriteRetriedOnNextStart(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := NewSQLiteStore(dbPath)
	require.NoError(t, err)
	const started = "2026-09-29 16:00:00 +0330 +0330 m=+1.25"
	_, err = store.db.Exec(`INSERT INTO jobs (id, command, schedule, last_status) VALUES ('job1', 'cmd', '* * * * *', 'failed')`)
	require.NoError(t, err)
	_, err = store.db.Exec(`INSERT INTO executions (job_id, started_at, finished_at, status, exit_code)
		VALUES ('job1', ?, ?, 'failed', 7)`, started, started)
	require.NoError(t, err)
	_, err = store.db.Exec(`CREATE TRIGGER fail BEFORE UPDATE ON executions BEGIN SELECT RAISE(ABORT, 'no rewrite'); END`)
	require.NoError(t, err)
	require.NoError(t, store.Close())

	store, err = NewSQLiteStore(dbPath)
	require.NoError(t, err)
	var stored string
	require.NoError(t, store.db.Get(&stored, "SELECT CAST(started_at AS TEXT) FROM executions"))
	assert.Equal(t, started, stored)
	_, err = store.db.Exec("DROP TRIGGER fail")
	require.NoError(t, err)
	require.NoError(t, store.Close())

	store, err = NewSQLiteStore(dbPath)
	require.NoError(t, err)
	defer store.Close()
	runs, err := store.JobRuns("job1", 10)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, time.Date(2026, 9, 29, 12, 30, 0, 0, time.UTC), runs[0].StartedAt.UTC())
	var exitCode int
	require.NoError(t, store.db.Get(&exitCode, "SELECT last_exit_code FROM jobs"))
	assert.Equal(t, 7, exitCode)
}

func TestNewSQLiteStore_PathStartsWithQuestionMark(t *testing.T) {
	for _, dbPath := range []string{"?jobs.db", "?a b%20#1?mode=ro"} {
		t.Run(dbPath, func(t *testing.T) {
			t.Chdir(t.TempDir())
			db, err := sqlx.Open("sqlite", dbPath)
			require.NoError(t, err)
			_, err = db.Exec("CREATE TABLE kept (id INTEGER)")
			require.NoError(t, err)
			require.NoError(t, db.Close())

			store, err := NewSQLiteStore(dbPath)
			require.NoError(t, err)
			_, err = store.db.Exec("INSERT INTO kept VALUES (1)")
			require.NoError(t, err)
			start := time.Date(2026, 9, 29, 16, 0, 0, 0, time.FixedZone("+0330", 3*60*60+30*60))
			require.NoError(t, store.RecordExecution(request.RecordExecution{JobID: "job1", StartedAt: start, FinishedAt: start,
				Status: enums.JobStatusSuccess}))
			runs, err := store.JobRuns("job1", 10)
			require.NoError(t, err)
			assert.Len(t, runs, 1)
			require.NoError(t, store.Close())

			files, err := os.ReadDir(".")
			require.NoError(t, err)
			require.Len(t, files, 1)
			assert.Equal(t, dbPath, files[0].Name())
		})
	}
}
