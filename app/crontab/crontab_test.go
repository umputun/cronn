package crontab

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	tbl := []struct {
		inp      string
		js       JobSpec
		wasError bool
	}{
		{"* * 1 2 3 ls -la blah", JobSpec{Spec: "* * 1 2 3", Command: "ls -la blah"}, false},
		{"*/5  * 1   2 3    ls -la  blah  ", JobSpec{Spec: "*/5 * 1 2 3", Command: "ls -la blah"}, false},
		{"* * 1 2 ", JobSpec{}, true},
		{"*", JobSpec{}, true},
		{"@reboot echo", JobSpec{Spec: "@reboot", Command: "echo"}, false},
		{"@midnight echo 123", JobSpec{Spec: "@midnight", Command: "echo 123"}, false},
		{"@every 2h30m echo 123", JobSpec{Spec: "@every 2h30m", Command: "echo 123"}, false},
		// inline comment should be stripped
		{"* * * * * echo foo # bar baz", JobSpec{Spec: "* * * * *", Command: "echo foo"}, false},
		{`* * * * * echo "a b" 'c' # it's "bar`, JobSpec{Spec: "* * * * *", Command: `echo "a b" 'c'`}, false},
		// # inside quotes is not a comment
		{`* * * * * echo "build #5 done"`, JobSpec{Spec: "* * * * *", Command: `echo "build #5 done"`}, false},
		{`* * * * * echo 'build #5 done' # bar`, JobSpec{Spec: "* * * * *", Command: `echo 'build #5 done'`}, false},
		{`* * * * * echo "it's \" #5" # bar`, JobSpec{Spec: "* * * * *", Command: `echo "it's \" #5"`}, false},
		{`* * * * * echo it\'s # bar`, JobSpec{Spec: "* * * * *", Command: `echo it\'s`}, false},
		{`@every 1h echo "$(echo "it's ok")" # note`, JobSpec{Spec: "@every 1h", Command: `echo "$(echo "it's ok")"`}, false},
		{`@every 1h echo $'it\'s' # note`, JobSpec{Spec: "@every 1h", Command: `echo $'it\'s'`}, false},
		// an apostrophe in the comment doesn't close the nested quote
		{`@every 1h echo "$(echo "it's ok")" # don't remove`, JobSpec{Spec: "@every 1h", Command: `echo "$(echo "it's ok")"`}, false},
		{`@every 1h echo $'it\'s' # don't remove`, JobSpec{Spec: "@every 1h", Command: `echo $'it\'s'`}, false},
		// quotes in shell comments could change the job id
		{"@daily backup.sh\t# workaround for \"Error #1045\"", JobSpec{Spec: "@daily", Command: `backup.sh # workaround for "Error`}, false},
		{"@daily echo \"build #5\"\t# note", JobSpec{Spec: "@daily", Command: `echo "build #5" # note`}, false},
		{`@daily echo ok;# today's run # don't remove`, JobSpec{Spec: "@daily", Command: `echo ok;# today's run`}, false},
		{`@daily grep -E ERROR\|#1045 "build #5.log"`, JobSpec{Spec: "@daily", Command: `grep -E ERROR\|#1045 "build #5.log"`}, false},
		// an apostrophe in a template could make the scanner keep the comment
		{`@daily echo "{{printf "it's %s" .YYYY}}" # note`, JobSpec{Spec: "@daily", Command: `echo "{{printf "it's %s" .YYYY}}"`}, false},
	}

	for _, tt := range tbl {
		r, err := Parse(tt.inp)
		if tt.wasError {
			require.Error(t, err, tt.inp)
		} else {
			require.NoError(t, err, tt.inp)
		}
		assert.Equal(t, tt.js, r, tt.inp)
	}
}

func TestParseSchedule(t *testing.T) {
	tests := []struct {
		spec    string
		wantErr string
	}{
		{spec: "*/5 * * * *"},
		{spec: "@every 5m"},
		{spec: "TZ=UTC 0 3 * * *"},
		{spec: "CRON_TZ=America/New_York @daily"},
		{spec: "TZ=UTC", wantErr: "no schedule after the time zone"},
		{spec: "CRON_TZ=UTC", wantErr: "no schedule after the time zone"},
		{spec: "TZ=UTC ", wantErr: "invalid schedule"},
		{spec: "TZ=Nowhere/City 0 3 * * *", wantErr: "bad location"},
		{spec: "@every 5", wantErr: "invalid schedule"},
		{spec: "", wantErr: "invalid schedule"},
	}
	for _, tt := range tests {
		t.Run(tt.spec, func(t *testing.T) {
			sched, err := ParseSchedule(tt.spec)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.False(t, sched.Next(time.Now()).IsZero())
		})
	}
}

func TestParser_List(t *testing.T) {
	ctab := New("testfiles/crontab", time.Hour, nil)
	jobs, err := ctab.List()
	require.NoError(t, err)
	assert.Len(t, jobs, 3)
	assert.Equal(t, []JobSpec{{Spec: "*/5 * * * *", Command: "ls -la ."}, {Spec: "*/2 1-18 * * *", Command: "export"},
		{Spec: "*/1 * * * *", Command: "something blah bad"}}, jobs)
	assert.Equal(t, "testfiles/crontab", ctab.String())

	ctab = New("testfiles/no-file", time.Hour, nil)
	_, err = ctab.List()
	assert.Error(t, err)
}

func TestParser_ListYAML(t *testing.T) {
	ctab := New("testfiles/crontab.yml", time.Hour, nil)
	jobs, err := ctab.List()
	require.NoError(t, err)
	assert.Len(t, jobs, 4)
	assert.Equal(t, []JobSpec{
		{Spec: "*/5 * * * *", Command: "ls -la .", Name: "Directory listing"},
		{Spec: "*/2 1-18 * * *", Command: "export", Name: ""},
		{Spec: "@every 2h30m", Command: "echo test", Name: "Test echo job"},
		{Spec: "@midnight", Command: "backup /data", Name: "Nightly backup"},
	}, jobs)
	assert.Equal(t, "testfiles/crontab.yml", ctab.String())
	assert.True(t, ctab.isYAML)
}

func TestParser_ListYAMLInvalid(t *testing.T) {
	// test invalid YAML
	tmp, err := os.CreateTemp("", "crontab*.yml")
	require.NoError(t, err)
	defer func() {
		require.NoError(t, tmp.Close())
		require.NoError(t, os.Remove(tmp.Name()))
	}()

	// write invalid YAML
	_, err = tmp.WriteString("not valid yaml: [\n")
	require.NoError(t, err)

	ctab := New(tmp.Name(), time.Hour, nil)
	_, err = ctab.List()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to parse YAML")
}

func TestParser_ListYAMLEmptyFields(t *testing.T) {
	// test YAML with empty fields
	tmp, err := os.CreateTemp("", "crontab*.yml")
	require.NoError(t, err)
	defer func() {
		require.NoError(t, tmp.Close())
		require.NoError(t, os.Remove(tmp.Name()))
	}()

	// write YAML with neither spec nor sched
	_, err = tmp.WriteString(`jobs:
  - command: "test"`)
	require.NoError(t, err)

	ctab := New(tmp.Name(), time.Hour, nil)
	_, err = ctab.List()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "either 'spec' or 'sched' field is required")

	// write YAML with empty command
	require.NoError(t, tmp.Truncate(0))
	_, err = tmp.Seek(0, 0)
	require.NoError(t, err)
	_, err = tmp.WriteString(`jobs:
  - spec: "* * * * *"
    command: ""`)
	require.NoError(t, err)

	ctab = New(tmp.Name(), time.Hour, nil)
	_, err = ctab.List()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "command is required")
}

func TestParser_ListYAMLEmptyFile(t *testing.T) {
	t.Run("empty file", func(t *testing.T) {
		tmp, err := os.CreateTemp("", "crontab*.yml")
		require.NoError(t, err)
		defer os.Remove(tmp.Name())
		defer tmp.Close()

		// empty file should return empty list without error
		ctab := New(tmp.Name(), time.Hour, nil)
		jobs, err := ctab.List()
		require.NoError(t, err)
		assert.Empty(t, jobs)
	})

	t.Run("whitespace only", func(t *testing.T) {
		tmp, err := os.CreateTemp("", "crontab*.yml")
		require.NoError(t, err)
		defer os.Remove(tmp.Name())
		defer tmp.Close()

		_, err = tmp.WriteString("   \n\t\n  ")
		require.NoError(t, err)
		require.NoError(t, tmp.Sync())

		ctab := New(tmp.Name(), time.Hour, nil)
		jobs, err := ctab.List()
		require.NoError(t, err)
		assert.Empty(t, jobs)
	})

	t.Run("jobs header only", func(t *testing.T) {
		tmp, err := os.CreateTemp("", "crontab*.yml")
		require.NoError(t, err)
		defer os.Remove(tmp.Name())
		defer tmp.Close()

		_, err = tmp.WriteString("jobs:\n")
		require.NoError(t, err)
		require.NoError(t, tmp.Sync())

		ctab := New(tmp.Name(), time.Hour, nil)
		jobs, err := ctab.List()
		require.NoError(t, err)
		assert.Empty(t, jobs)
	})

	t.Run("jobs empty array", func(t *testing.T) {
		tmp, err := os.CreateTemp("", "crontab*.yml")
		require.NoError(t, err)
		defer os.Remove(tmp.Name())
		defer tmp.Close()

		_, err = tmp.WriteString("jobs: []\n")
		require.NoError(t, err)
		require.NoError(t, tmp.Sync())

		ctab := New(tmp.Name(), time.Hour, nil)
		jobs, err := ctab.List()
		require.NoError(t, err)
		assert.Empty(t, jobs)
	})
}

func TestParser_ListYAMLSched(t *testing.T) {
	ctab := New("testfiles/crontab-sched.yml", time.Hour, nil)
	jobs, err := ctab.List()
	require.NoError(t, err)
	assert.Len(t, jobs, 4)

	// verify sched fields are converted to spec
	assert.Equal(t, "0 2 * * *", jobs[0].Spec)
	assert.Equal(t, "backup /data", jobs[0].Command)
	assert.Equal(t, "Nightly backup", jobs[0].Name)

	assert.Equal(t, "0,30 9-17 1-15 */2 1-5", jobs[1].Spec)
	assert.Equal(t, "sync files", jobs[1].Command)
	assert.Equal(t, "Business hours sync", jobs[1].Name)

	assert.Equal(t, "15 * * * *", jobs[2].Spec)
	assert.Equal(t, "check health", jobs[2].Command)
	assert.Equal(t, "Every hour at 15 minutes", jobs[2].Name)

	assert.Equal(t, "@midnight", jobs[3].Spec)
	assert.Equal(t, "cleanup temp", jobs[3].Command)
	assert.Equal(t, "Midnight cleanup", jobs[3].Name)
}

func TestParser_ListYAMLSchedConflict(t *testing.T) {
	ctab := New("testfiles/crontab-conflict.yml", time.Hour, nil)
	_, err := ctab.List()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "'spec' and 'sched' fields are mutually exclusive")
}

func TestParser_SchedToSpec(t *testing.T) {
	p := Parser{}

	tests := []struct {
		name     string
		sched    Schedule
		expected string
	}{
		{
			name:     "all fields",
			sched:    Schedule{Minute: "0", Hour: "2", Day: "15", Month: "*/3", Weekday: "1-5"},
			expected: "0 2 15 */3 1-5",
		},
		{
			name:     "partial fields",
			sched:    Schedule{Minute: "30", Hour: "9"},
			expected: "30 9 * * *",
		},
		{
			name:     "empty fields default to *",
			sched:    Schedule{},
			expected: "* * * * *",
		},
		{
			name:     "complex patterns",
			sched:    Schedule{Minute: "0,15,30,45", Hour: "*/2", Day: "1-7,15-21"},
			expected: "0,15,30,45 */2 1-7,15-21 * *",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := p.schedToSpec(tt.sched)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestParser_Changes(t *testing.T) {
	tmp, err := os.CreateTemp("", "crontab")
	require.NoError(t, err)
	defer func() {
		require.NoError(t, tmp.Close())
		require.NoError(t, os.Remove(tmp.Name()))
	}()

	_, err = tmp.WriteString("1 * * * * ls\n")
	require.NoError(t, err)
	_, err = tmp.WriteString("2 * * * * ls\n")
	require.NoError(t, err)

	ctab := New(tmp.Name(), time.Millisecond*200, nil)
	jobs, err := ctab.List()
	require.NoError(t, err)
	assert.Len(t, jobs, 2)

	time.AfterFunc(time.Millisecond*500, func() {
		_, e := tmp.WriteString("3 * * * * ls\n")
		require.NoError(t, e)
	})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second*3)
	defer cancel()
	ch, err := ctab.Changes(ctx)
	require.NoError(t, err)
	updJobs := <-ch
	require.Len(t, updJobs, 3)
	assert.Equal(t, "3 * * * *", updJobs[2].Spec)
	jobs, err = ctab.List()
	require.NoError(t, err)
	assert.Len(t, jobs, 3)
}

func TestParser_ChangesHup(t *testing.T) {
	tmp, err := os.CreateTemp("", "crontab")
	require.NoError(t, err)
	defer func() {
		require.NoError(t, tmp.Close())
		require.NoError(t, os.Remove(tmp.Name()))
	}()

	_, err = tmp.WriteString("1 * * * * ls\n")
	require.NoError(t, err)
	_, err = tmp.WriteString("2 * * * * ls\n")
	require.NoError(t, err)

	hupCh := make(chan struct{})
	ctab := New(tmp.Name(), time.Hour, hupCh)
	jobs, err := ctab.List()
	require.NoError(t, err)
	assert.Len(t, jobs, 2)

	time.AfterFunc(time.Millisecond*500, func() {
		_, e := tmp.WriteString("3 * * * * ls\n")
		require.NoError(t, e)
		hupCh <- struct{}{}
	})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second*3)
	defer cancel()
	ch, err := ctab.Changes(ctx)
	require.NoError(t, err)
	updJobs := <-ch
	assert.Len(t, updJobs, 3)
	assert.Equal(t, "3 * * * *", updJobs[2].Spec)
	jobs, err = ctab.List()
	require.NoError(t, err)
	assert.Len(t, jobs, 3)
}

func TestParser_ChangesFileCreatedLater(t *testing.T) {
	// use a path that doesn't exist yet
	tmpDir := t.TempDir()
	filePath := tmpDir + "/nonexistent-crontab"

	ctab := New(filePath, time.Millisecond*100, nil)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second*3)
	defer cancel()

	// changes should not return error even when file doesn't exist
	ch, err := ctab.Changes(ctx)
	require.NoError(t, err, "Changes() should not error when file doesn't exist")
	require.NotNil(t, ch, "channel should be returned")

	// create file after a short delay, writing atomically (temp file + rename) so the
	// poll-based watcher never observes the empty intermediate file, which would yield
	// zero jobs and flake the test
	time.AfterFunc(time.Millisecond*300, func() {
		tmp := filePath + ".tmp"
		if e := os.WriteFile(tmp, []byte("1 * * * * ls\n"), 0o600); e != nil { //nolint:gosec // test file in temp directory
			panic("failed to write test file: " + e.Error())
		}
		if e := os.Rename(tmp, filePath); e != nil {
			panic("failed to rename test file: " + e.Error())
		}
	})

	// should receive the jobs once file is created and detected
	select {
	case updJobs := <-ch:
		require.Len(t, updJobs, 1)
		assert.Equal(t, "1 * * * *", updJobs[0].Spec)
		assert.Equal(t, "ls", updJobs[0].Command)
	case <-ctx.Done():
		t.Fatal("timeout waiting for file creation detection")
	}
}

func TestParseYAMLWithRepeater(t *testing.T) {
	p := New("testfiles/crontab-repeater.yml", time.Hour, nil)
	jobs, err := p.List()
	require.NoError(t, err)
	require.Len(t, jobs, 3)

	// job with full repeater config
	assert.Equal(t, "0 * * * *", jobs[0].Spec)
	assert.Equal(t, "echo 'hourly job with custom repeater'", jobs[0].Command)
	assert.Equal(t, "custom repeater job", jobs[0].Name)
	require.NotNil(t, jobs[0].Repeater)
	assert.Equal(t, 5, *jobs[0].Repeater.Attempts)
	assert.Equal(t, 2*time.Second, *jobs[0].Repeater.Duration)
	assert.InDelta(t, 2.5, *jobs[0].Repeater.Factor, 0.001)
	assert.True(t, *jobs[0].Repeater.Jitter)

	// job with partial repeater config
	assert.Equal(t, "*/5 * * * *", jobs[1].Spec)
	assert.Equal(t, "echo 'job with partial repeater'", jobs[1].Command)
	assert.Equal(t, "partial repeater", jobs[1].Name)
	require.NotNil(t, jobs[1].Repeater)
	assert.Equal(t, 3, *jobs[1].Repeater.Attempts)
	assert.Nil(t, jobs[1].Repeater.Duration)
	assert.Nil(t, jobs[1].Repeater.Factor)
	assert.Nil(t, jobs[1].Repeater.Jitter)

	// job without repeater config
	assert.Equal(t, "@daily", jobs[2].Spec)
	assert.Equal(t, "echo 'daily job without repeater'", jobs[2].Command)
	assert.Equal(t, "default repeater", jobs[2].Name)
	assert.Nil(t, jobs[2].Repeater)
}

func TestParser_ChangesMinuteBoundaryCrossing(t *testing.T) {
	// this test verifies that Parser.Changes detects file modifications correctly
	// even when the modification time crosses a minute boundary from now.
	// the previous bug used time.Now().Second() - m.Second() which fails across boundaries.

	tmp, err := os.CreateTemp("", "crontab-boundary")
	require.NoError(t, err)
	defer func() {
		require.NoError(t, tmp.Close())
		require.NoError(t, os.Remove(tmp.Name()))
	}()

	// write initial content
	_, err = tmp.WriteString("1 * * * * ls\n")
	require.NoError(t, err)
	require.NoError(t, tmp.Sync())

	// set modification time to 65 seconds ago (crosses minute boundary)
	// this simulates the bug scenario where Second() arithmetic fails
	oldMtime := time.Now().Add(-65 * time.Second)
	require.NoError(t, os.Chtimes(tmp.Name(), oldMtime, oldMtime))

	// use short update interval to trigger check quickly
	ctab := New(tmp.Name(), time.Millisecond*100, nil)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second*2)
	defer cancel()

	ch, err := ctab.Changes(ctx)
	require.NoError(t, err)

	// modify file and update mtime to now (simulating external file update)
	time.AfterFunc(time.Millisecond*200, func() {
		f, e := os.OpenFile(tmp.Name(), os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // test file
		if e != nil {
			return
		}
		_, _ = f.WriteString("2 * * * * echo test\n")
		_ = f.Close()
	})

	// should receive update - this would fail with old bug if mtime crossed minute boundary
	select {
	case jobs := <-ch:
		require.Len(t, jobs, 2)
		assert.Equal(t, "1 * * * *", jobs[0].Spec)
		assert.Equal(t, "2 * * * *", jobs[1].Spec)
	case <-ctx.Done():
		t.Fatal("timeout: Changes did not detect file modification across minute boundary")
	}
}

func TestParseYAMLWithConditions(t *testing.T) {
	p := New("testfiles/crontab-conditions.yml", time.Hour, nil)
	jobs, err := p.List()
	require.NoError(t, err)
	require.Len(t, jobs, 5)

	// job with cpu condition only
	assert.Equal(t, "0 * * * *", jobs[0].Spec)
	assert.Equal(t, "echo 'cpu test'", jobs[0].Command)
	assert.Equal(t, "cpu check", jobs[0].Name)
	require.NotNil(t, jobs[0].Conditions)
	assert.NotNil(t, jobs[0].Conditions.CPUBelow)
	assert.Equal(t, 50, *jobs[0].Conditions.CPUBelow)
	assert.Nil(t, jobs[0].Conditions.MaxPostpone)

	// job with memory and postponement
	assert.Equal(t, "*/30 * * * *", jobs[1].Spec)
	assert.Equal(t, "echo 'memory test'", jobs[1].Command)
	assert.Equal(t, "memory check with postpone", jobs[1].Name)
	require.NotNil(t, jobs[1].Conditions)
	assert.NotNil(t, jobs[1].Conditions.MemoryBelow)
	assert.Equal(t, 70, *jobs[1].Conditions.MemoryBelow)
	assert.NotNil(t, jobs[1].Conditions.MaxPostpone)
	assert.Equal(t, time.Hour, *jobs[1].Conditions.MaxPostpone)
	assert.NotNil(t, jobs[1].Conditions.CheckInterval)
	assert.Equal(t, 5*time.Minute, *jobs[1].Conditions.CheckInterval)

	// job with disk and custom script
	assert.Equal(t, "0 2 * * *", jobs[2].Spec)
	assert.Equal(t, "echo 'disk test'", jobs[2].Command)
	assert.Equal(t, "disk and custom check", jobs[2].Name)
	require.NotNil(t, jobs[2].Conditions)
	assert.NotNil(t, jobs[2].Conditions.DiskFreeAbove)
	assert.Equal(t, 20, *jobs[2].Conditions.DiskFreeAbove)
	assert.Equal(t, "/var/log", jobs[2].Conditions.DiskFreePath)
	assert.Equal(t, "/usr/local/bin/check.sh", jobs[2].Conditions.Custom)

	// job with all conditions
	assert.Equal(t, "0 3 * * *", jobs[3].Spec)
	assert.Equal(t, "echo 'all conditions'", jobs[3].Command)
	assert.Equal(t, "all conditions", jobs[3].Name)
	require.NotNil(t, jobs[3].Conditions)
	assert.NotNil(t, jobs[3].Conditions.CPUBelow)
	assert.Equal(t, 40, *jobs[3].Conditions.CPUBelow)
	assert.NotNil(t, jobs[3].Conditions.MemoryBelow)
	assert.Equal(t, 60, *jobs[3].Conditions.MemoryBelow)
	assert.NotNil(t, jobs[3].Conditions.LoadAvgBelow)
	assert.InDelta(t, 2.5, *jobs[3].Conditions.LoadAvgBelow, 0.001)
	assert.NotNil(t, jobs[3].Conditions.DiskFreeAbove)
	assert.Equal(t, 15, *jobs[3].Conditions.DiskFreeAbove)
	assert.Equal(t, "/", jobs[3].Conditions.DiskFreePath)
	assert.Equal(t, "/bin/true", jobs[3].Conditions.Custom)
	assert.NotNil(t, jobs[3].Conditions.MaxPostpone)
	assert.Equal(t, 2*time.Hour, *jobs[3].Conditions.MaxPostpone)
	assert.NotNil(t, jobs[3].Conditions.CheckInterval)
	assert.Equal(t, time.Minute, *jobs[3].Conditions.CheckInterval)

	// job with conditions and repeater
	assert.Equal(t, "0 4 * * *", jobs[4].Spec)
	assert.Equal(t, "echo 'both'", jobs[4].Command)
	assert.Equal(t, "conditions and repeater", jobs[4].Name)
	require.NotNil(t, jobs[4].Conditions)
	assert.NotNil(t, jobs[4].Conditions.CPUBelow)
	assert.Equal(t, 50, *jobs[4].Conditions.CPUBelow)
	require.NotNil(t, jobs[4].Repeater)
	assert.NotNil(t, jobs[4].Repeater.Attempts)
	assert.Equal(t, 3, *jobs[4].Repeater.Attempts)
}
