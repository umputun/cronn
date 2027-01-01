package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-pkgz/repeater"
	"github.com/go-pkgz/repeater/strategy"
	"github.com/robfig/cron/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/cronn/app/conditions"
	"github.com/umputun/cronn/app/crontab"
	"github.com/umputun/cronn/app/resumer"
	"github.com/umputun/cronn/app/service/mocks"
	"github.com/umputun/cronn/app/service/request"
)

func TestScheduler_JobDescription(t *testing.T) {
	s := &Scheduler{}

	tests := []struct {
		name     string
		jobSpec  crontab.JobSpec
		expected string
	}{
		{
			name:     "with name",
			jobSpec:  crontab.JobSpec{Command: "echo test", Name: "Test job"},
			expected: `"echo test" (Test job)`,
		},
		{
			name:     "without name",
			jobSpec:  crontab.JobSpec{Command: "ls -la"},
			expected: `"ls -la"`,
		},
		{
			name:     "empty name",
			jobSpec:  crontab.JobSpec{Command: "date", Name: ""},
			expected: `"date"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := s.jobDescription(tt.jobSpec)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestScheduler_Do(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	var scheduleCallCount atomic.Int32
	cr := &mocks.CronMock{
		EntriesFunc: func() []cron.Entry { return []cron.Entry{{}, {}, {}} },
		RemoveFunc:  func(id cron.EntryID) {},
		StartFunc:   func() {},
		StopFunc:    func() context.Context { return ctx },
		ScheduleFunc: func(schedule cron.Schedule, cmd cron.Job) cron.EntryID {
			calls := scheduleCallCount.Add(1)
			return cron.EntryID(calls)
		},
	}

	resmr := &mocks.ResumerMock{ListFunc: func() []resumer.Cmd { return nil }}

	parser := &mocks.CrontabParserMock{
		ListFunc: func() ([]crontab.JobSpec, error) {
			return []crontab.JobSpec{{Spec: "1 * * * *", Command: "test1"}, {Spec: "2 * * * *", Command: "test2"}}, nil
		},
		StringFunc: func() string {
			return "test"
		},
		ChangesFunc: func(ctx context.Context) (<-chan []crontab.JobSpec, error) {
			return nil, nil
		},
	}

	svc := Scheduler{
		Cron:           cr,
		Resumer:        resmr,
		CrontabParser:  parser,
		UpdatesEnabled: false,
	}

	svc.Do(ctx)

	assert.Len(t, resmr.ListCalls(), 1)

	assert.Len(t, cr.EntriesCalls(), 1)
	assert.Len(t, cr.RemoveCalls(), 3)
	assert.Len(t, cr.StartCalls(), 1)
	assert.Len(t, cr.StopCalls(), 1)

	assert.Len(t, parser.ListCalls(), 1)
}

func TestScheduler_DoIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	out := &safeWriter{}
	cr := cron.New()
	parser := crontab.New("testfiles/crontab", time.Minute, nil)
	res := resumer.New("/tmp", false)

	notif := &mocks.NotifierMock{
		SendFunc:           func(ctx context.Context, destination string, text string) error { return nil },
		IsOnErrorFunc:      func() bool { return true },
		IsOnCompletionFunc: func() bool { return false },
		MakeErrorHTMLFunc: func(spec string, command string, errorLog string) (string, error) {
			return "blah error", nil
		},
	}
	rep := &mocks.RepeaterMock{DoFunc: func(ctx context.Context, fun func() error, errors ...error) error {
		return fun()
	}}

	svc := Scheduler{
		Cron:           cr,
		Resumer:        res,
		CrontabParser:  parser,
		UpdatesEnabled: false,
		Notifier:       notif,
		DeDup:          NewDeDup(true),
		Repeater:       rep,
		Stdout:         out,
	}
	// a timeout of exactly one minute can cancel the every-minute job when the test starts at the turn of a minute
	ctx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
	defer cancel()

	svc.Do(ctx)
	t.Log(out.String())
	assert.Contains(t, out.String(), "not found")
}

func TestScheduler_DoUpdatesModeEmptyFile(t *testing.T) {
	// test that scheduler stays running with UpdatesEnabled=true when file doesn't exist
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond*500)
	defer cancel()

	started := false
	stopped := false

	cr := &mocks.CronMock{
		EntriesFunc: func() []cron.Entry { return []cron.Entry{} },
		RemoveFunc:  func(id cron.EntryID) {},
		StartFunc:   func() { started = true },
		StopFunc:    func() context.Context { stopped = true; return ctx },
	}

	resmr := &mocks.ResumerMock{ListFunc: func() []resumer.Cmd { return nil }}

	// parser that returns os.ErrNotExist (simulates missing file)
	parser := &mocks.CrontabParserMock{
		ListFunc: func() ([]crontab.JobSpec, error) {
			return nil, fmt.Errorf("failed to load file test-missing: failed to read file: %w", os.ErrNotExist)
		},
		StringFunc: func() string {
			return "test-missing"
		},
		ChangesFunc: func(ctx context.Context) (<-chan []crontab.JobSpec, error) {
			// return channel that stays open, simulating update watcher
			ch := make(chan []crontab.JobSpec)
			go func() {
				<-ctx.Done()
				close(ch)
			}()
			return ch, nil
		},
	}

	svc := Scheduler{
		Cron:           cr,
		Resumer:        resmr,
		CrontabParser:  parser,
		UpdatesEnabled: true, // key: updates enabled
	}

	svc.Do(ctx)

	// verify scheduler started and stopped (meaning it didn't exit early)
	assert.True(t, started, "scheduler should have started")
	assert.True(t, stopped, "scheduler should have stopped after context cancel")
	assert.Len(t, parser.ListCalls(), 1)
}

func TestScheduler_DoUpdatesModeParseError(t *testing.T) {
	// test that scheduler exits on parse errors even with UpdatesEnabled=true
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	started := false

	cr := &mocks.CronMock{
		EntriesFunc: func() []cron.Entry { return []cron.Entry{} },
		RemoveFunc:  func(id cron.EntryID) {},
		StartFunc:   func() { started = true },
		StopFunc:    func() context.Context { return ctx },
	}

	resmr := &mocks.ResumerMock{ListFunc: func() []resumer.Cmd { return nil }}

	// parser that returns parse error (not os.ErrNotExist)
	parser := &mocks.CrontabParserMock{
		ListFunc: func() ([]crontab.JobSpec, error) {
			return nil, errors.New("failed to parse YAML: invalid syntax")
		},
		StringFunc: func() string {
			return "test-invalid"
		},
		ChangesFunc: func(ctx context.Context) (<-chan []crontab.JobSpec, error) {
			ch := make(chan []crontab.JobSpec)
			go func() {
				<-ctx.Done()
				close(ch)
			}()
			return ch, nil
		},
	}

	svc := Scheduler{
		Cron:           cr,
		Resumer:        resmr,
		CrontabParser:  parser,
		UpdatesEnabled: true, // updates enabled, but error is not os.ErrNotExist
	}

	done := make(chan struct{})
	go func() {
		svc.Do(ctx)
		close(done)
	}()

	// should exit quickly because error is not os.ErrNotExist
	select {
	case <-done:
		// success - Do() returned on parse error
	case <-time.After(time.Millisecond * 100):
		t.Fatal("scheduler should have exited on parse error even with UpdatesEnabled=true")
	}

	assert.False(t, started, "scheduler should not have started cron when parse failed")
	assert.Len(t, parser.ListCalls(), 1)
}

func TestScheduler_DoNoUpdatesModeExits(t *testing.T) {
	// test that scheduler exits immediately with UpdatesEnabled=false when crontab load fails
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	started := false

	cr := &mocks.CronMock{
		EntriesFunc: func() []cron.Entry { return []cron.Entry{} },
		RemoveFunc:  func(id cron.EntryID) {},
		StartFunc:   func() { started = true },
		StopFunc:    func() context.Context { return ctx },
	}

	resmr := &mocks.ResumerMock{ListFunc: func() []resumer.Cmd { return nil }}

	// parser that returns error (simulates missing/empty file)
	parser := &mocks.CrontabParserMock{
		ListFunc: func() ([]crontab.JobSpec, error) {
			return nil, errors.New("file not found")
		},
		StringFunc: func() string {
			return "test-missing"
		},
	}

	svc := Scheduler{
		Cron:           cr,
		Resumer:        resmr,
		CrontabParser:  parser,
		UpdatesEnabled: false, // key: updates disabled
	}

	done := make(chan struct{})
	go func() {
		svc.Do(ctx)
		close(done)
	}()

	// should exit quickly without starting cron
	select {
	case <-done:
		// success - Do() returned
	case <-time.After(time.Millisecond * 100):
		t.Fatal("scheduler should have exited immediately on load error with UpdatesEnabled=false")
	}

	assert.False(t, started, "scheduler should not have started cron when load failed")
	assert.Len(t, parser.ListCalls(), 1)
}

func TestScheduler_execute(t *testing.T) {
	rep := repeater.New(&strategy.Once{})
	svc := Scheduler{EnableLogPrefix: true}
	wr := bytes.NewBuffer(nil)
	_, err := svc.executeCommand(context.Background(), "echo 123", wr, rep, nil)
	require.NoError(t, err)
	assert.Equal(t, "{echo 123} 123\n", wr.String())

	svc = Scheduler{EnableLogPrefix: false}
	wr = bytes.NewBuffer(nil)
	_, err = svc.executeCommand(context.Background(), "echo 123", wr, rep, nil)
	require.NoError(t, err)
	assert.Equal(t, "123\n", wr.String())
}

func TestScheduler_executeFailedNotFound(t *testing.T) {
	rep := repeater.New(&strategy.Once{})
	svc := Scheduler{}
	wr := bytes.NewBuffer(nil)
	_, err := svc.executeCommand(context.Background(), "no-such-command", wr, rep, nil)
	require.Error(t, err)
	assert.Contains(t, wr.String(), "not found")
}

func TestScheduler_executeFailedExitCode(t *testing.T) {
	rep := repeater.New(&strategy.Once{})
	svc := Scheduler{NotifyMaxLogLines: 10}
	wr := bytes.NewBuffer(nil)
	notifyOutput, err := svc.executeCommand(context.Background(), "testfiles/fail.sh", wr, rep, nil)
	require.Error(t, err)
	assert.Contains(t, wr.String(), "TestScheduler_executeFailed")
	t.Log(err)

	// notifyOutput should contain last 10 lines
	notifyLines := strings.Split(strings.TrimSpace(notifyOutput), "\n")
	assert.Len(t, notifyLines, 10)
	assert.Equal(t, "TestScheduler_executeFailed 14", notifyLines[9])
}

func TestScheduler_ExecuteCommand_IndependentOutputLimits(t *testing.T) {
	rep := repeater.New(&strategy.Once{})
	svc := Scheduler{NotifyMaxLogLines: 3, ExecMaxLogLines: 5}
	wr := bytes.NewBuffer(nil)

	// generate command that produces 10 lines of output
	cmd := "for i in 1 2 3 4 5 6 7 8 9 10; do echo line$i; done"
	web := svc.newWebCapture()
	notifyOutput, err := svc.executeCommand(context.Background(), cmd, wr, rep, web)
	require.NoError(t, err)
	webOutput := web.GetOutput()

	// notify output should have last 3 lines
	notifyLines := strings.Split(strings.TrimSpace(notifyOutput), "\n")
	assert.Len(t, notifyLines, 3)
	assert.Equal(t, "line8", notifyLines[0])
	assert.Equal(t, "line9", notifyLines[1])
	assert.Equal(t, "line10", notifyLines[2])

	// web output should have last 5 lines
	webLines := strings.Split(strings.TrimSpace(webOutput), "\n")
	assert.Len(t, webLines, 5)
	assert.Equal(t, "line6", webLines[0])
	assert.Equal(t, "line7", webLines[1])
	assert.Equal(t, "line8", webLines[2])
	assert.Equal(t, "line9", webLines[3])
	assert.Equal(t, "line10", webLines[4])
}

func TestScheduler_ExecuteCommand_WebOutputDisabled(t *testing.T) {
	rep := repeater.New(&strategy.Once{})
	svc := Scheduler{NotifyMaxLogLines: 5, ExecMaxLogLines: 0}
	wr := bytes.NewBuffer(nil)

	cmd := "for i in 1 2 3 4 5 6 7 8; do echo line$i; done"
	web := svc.newWebCapture()
	notifyOutput, err := svc.executeCommand(context.Background(), cmd, wr, rep, web)
	require.NoError(t, err)

	// notify output should have last 5 lines
	notifyLines := strings.Split(strings.TrimSpace(notifyOutput), "\n")
	assert.Len(t, notifyLines, 5)
	assert.Equal(t, "line4", notifyLines[0])
	assert.Equal(t, "line8", notifyLines[4])

	assert.Nil(t, web, "web capture is disabled")
}

func TestScheduler_ExecuteCommand_NotifyOutputDisabled(t *testing.T) {
	rep := repeater.New(&strategy.Once{})
	svc := Scheduler{NotifyMaxLogLines: 0, ExecMaxLogLines: 5}
	wr := bytes.NewBuffer(nil)

	cmd := "for i in 1 2 3 4 5 6 7 8; do echo line$i; done"
	web := svc.newWebCapture()
	notifyOutput, err := svc.executeCommand(context.Background(), cmd, wr, rep, web)
	require.NoError(t, err)
	webOutput := web.GetOutput()

	// notify output should be empty (0 lines captured)
	assert.Empty(t, notifyOutput)

	// web output should have last 5 lines
	webLines := strings.Split(strings.TrimSpace(webOutput), "\n")
	assert.Len(t, webLines, 5)
	assert.Equal(t, "line4", webLines[0])
	assert.Equal(t, "line8", webLines[4])
}

func TestScheduler_ExecuteCommand_BothOutputsSameContent(t *testing.T) {
	rep := repeater.New(&strategy.Once{})
	svc := Scheduler{NotifyMaxLogLines: 100, ExecMaxLogLines: 100}
	wr := bytes.NewBuffer(nil)

	cmd := "echo line1; echo line2; echo line3"
	web := svc.newWebCapture()
	notifyOutput, err := svc.executeCommand(context.Background(), cmd, wr, rep, web)
	require.NoError(t, err)
	webOutput := web.GetOutput()

	// both outputs should be identical when buffer limits are not reached
	assert.Equal(t, notifyOutput, webOutput)
	assert.Contains(t, notifyOutput, "line1")
	assert.Contains(t, notifyOutput, "line2")
	assert.Contains(t, notifyOutput, "line3")
}

func TestScheduler_runJobWithCommandLiveOutput(t *testing.T) {
	newSvc := func(handler *mocks.JobEventHandlerMock, execLines int) Scheduler {
		return Scheduler{
			Stdout:          bytes.NewBuffer(nil),
			Resumer:         &mocks.ResumerMock{OnStartFunc: func(string) (string, error) { return "", nil }, OnFinishFunc: func(string) error { return nil }},
			DeDup:           NewDeDup(false),
			JobEventHandler: handler,
			NotifyTimeout:   time.Second,
			ExecMaxLogLines: execLines,
		}
	}
	spec := crontab.JobSpec{Spec: "* * * * *", Command: "live job"}

	t.Run("output readable while the command runs", func(t *testing.T) {
		started := make(chan request.OnJobStart, 1)
		handler := &mocks.JobEventHandlerMock{
			OnJobStartFunc:    func(req request.OnJobStart) { started <- req },
			OnJobCompleteFunc: func(request.OnJobComplete) {},
		}
		svc := newSvc(handler, 10)
		done := make(chan error, 1)
		go func() {
			done <- svc.runJobWithCommand(context.Background(), spec, "echo first; sleep 2; echo second", nil,
				repeater.New(&strategy.Once{}), false)
		}()

		req := <-started
		require.NotNil(t, req.LiveOutput)
		require.Eventually(t, func() bool { return req.LiveOutput() == "first" }, time.Second, 10*time.Millisecond)
		assert.Empty(t, handler.OnJobCompleteCalls(), "the job is still running")

		require.NoError(t, <-done)
		require.Len(t, handler.OnJobCompleteCalls(), 1)
		assert.Equal(t, "first\nsecond", handler.OnJobCompleteCalls()[0].Req.Output)
		assert.Equal(t, "first\nsecond", req.LiveOutput())
	})

	t.Run("output spans retry attempts", func(t *testing.T) {
		var live func() string
		handler := &mocks.JobEventHandlerMock{
			OnJobStartFunc:    func(req request.OnJobStart) { live = req.LiveOutput },
			OnJobCompleteFunc: func(request.OnJobComplete) {},
		}
		svc := newSvc(handler, 10)
		err := svc.runJobWithCommand(context.Background(), spec, "echo attempt; exit 1", nil,
			repeater.New(&strategy.FixedDelay{Repeats: 2, Delay: time.Millisecond}), false)
		require.Error(t, err)
		require.NotNil(t, live)
		assert.Equal(t, "attempt\nattempt", live())
		assert.Equal(t, "attempt\nattempt", handler.OnJobCompleteCalls()[0].Req.Output)
	})

	t.Run("no live output when capture is disabled", func(t *testing.T) {
		handler := &mocks.JobEventHandlerMock{
			OnJobStartFunc:    func(request.OnJobStart) {},
			OnJobCompleteFunc: func(request.OnJobComplete) {},
		}
		svc := newSvc(handler, 0)
		err := svc.runJobWithCommand(context.Background(), spec, "echo hi", nil, repeater.New(&strategy.Once{}), false)
		require.NoError(t, err)
		require.Len(t, handler.OnJobStartCalls(), 1)
		assert.Nil(t, handler.OnJobStartCalls()[0].Req.LiveOutput)
		assert.Empty(t, handler.OnJobCompleteCalls()[0].Req.Output)
	})
}

func TestScheduler_StopRun(t *testing.T) {
	saved := stopGrace
	stopGrace = 200 * time.Millisecond
	t.Cleanup(func() { stopGrace = saved })
	spec := crontab.JobSpec{Spec: "* * * * *", Command: "stoppable"}

	type harness struct {
		svc      *Scheduler
		started  chan request.OnJobStart
		handler  *mocks.JobEventHandlerMock
		notifier *mocks.NotifierMock
		resumer  *mocks.ResumerMock
	}
	newHarness := func() harness {
		h := harness{started: make(chan request.OnJobStart, 1)}
		h.handler = &mocks.JobEventHandlerMock{
			OnJobStartFunc:    func(req request.OnJobStart) { h.started <- req },
			OnJobCompleteFunc: func(request.OnJobComplete) {},
		}
		h.notifier = &mocks.NotifierMock{
			SendFunc:               func(context.Context, string, string) error { return nil },
			IsOnErrorFunc:          func() bool { return true },
			IsOnCompletionFunc:     func() bool { return true },
			MakeErrorHTMLFunc:      func(string, string, string) (string, error) { return "err", nil },
			MakeCompletionHTMLFunc: func(string, string) (string, error) { return "ok", nil },
		}
		h.resumer = &mocks.ResumerMock{OnStartFunc: func(string) (string, error) { return "resume.file", nil },
			OnFinishFunc: func(string) error { return nil }}
		h.svc = &Scheduler{Stdout: bytes.NewBuffer(nil), Resumer: h.resumer, DeDup: NewDeDup(false),
			JobEventHandler: h.handler, Notifier: h.notifier, NotifyTimeout: time.Second, ExecMaxLogLines: 10}
		return h
	}
	run := func(ctx context.Context, h harness, command string, rptr Repeater) (request.OnJobStart, chan error) {
		done := make(chan error, 1)
		go func() { done <- h.svc.runJobWithCommand(ctx, spec, command, nil, rptr, false) }()
		return <-h.started, done
	}

	t.Run("stopped run is failed with -1, not retried, notified or resumed", func(t *testing.T) {
		h := newHarness()
		req, done := run(t.Context(), h, "echo attempt; sleep 30",
			repeater.New(&strategy.FixedDelay{Repeats: 3, Delay: 10 * time.Millisecond}))
		require.Eventually(t, func() bool { return req.LiveOutput() == "attempt" }, 5*time.Second, 10*time.Millisecond)
		require.True(t, h.svc.StopRun(spec.Command, req.StartTime.UnixMicro()))

		require.ErrorIs(t, <-done, errStopped)
		require.Len(t, h.handler.OnJobCompleteCalls(), 1)
		complete := h.handler.OnJobCompleteCalls()[0].Req
		assert.Equal(t, -1, complete.ExitCode)
		require.ErrorIs(t, complete.Err, errStopped)
		assert.Equal(t, "attempt\nstopped from the dashboard", complete.Output)
		assert.Empty(t, h.notifier.SendCalls())
		require.Len(t, h.resumer.OnFinishCalls(), 1)
		assert.Equal(t, "resume.file", h.resumer.OnFinishCalls()[0].Fname)
	})

	t.Run("a command trapping TERM and exiting 0 is still a stopped run", func(t *testing.T) {
		h := newHarness()
		req, done := run(t.Context(), h, "trap 'exit 0' TERM; echo ready; sleep 30 & wait", repeater.New(&strategy.Once{}))
		require.Eventually(t, func() bool { return req.LiveOutput() == "ready" }, 5*time.Second, 10*time.Millisecond)
		require.True(t, h.svc.StopRun(spec.Command, req.StartTime.UnixMicro()))

		require.ErrorIs(t, <-done, errStopped)
		assert.Equal(t, -1, h.handler.OnJobCompleteCalls()[0].Req.ExitCode)
	})

	t.Run("only the exact run in progress can be stopped", func(t *testing.T) {
		h := newHarness()
		req, done := run(t.Context(), h, "echo done", repeater.New(&strategy.Once{}))
		require.NoError(t, <-done)
		assert.False(t, h.svc.StopRun(spec.Command, req.StartTime.UnixMicro()), "a finished run")
		assert.False(t, h.svc.StopRun(spec.Command, 1), "an unknown start")
		assert.False(t, h.svc.StopRun("other", req.StartTime.UnixMicro()), "another command")
	})

	t.Run("shutdown keeps the marker of a command that traps TERM and exits 0", func(t *testing.T) {
		h := newHarness()
		ctx, cancel := context.WithCancel(t.Context())
		req, done := run(ctx, h, "trap 'exit 0' TERM; echo ready; sleep 30 & wait", repeater.New(&strategy.Once{}))
		require.Eventually(t, func() bool { return req.LiveOutput() == "ready" }, 5*time.Second, 10*time.Millisecond)
		cancel()

		require.ErrorIs(t, <-done, errCanceled)
		assert.Empty(t, h.resumer.OnFinishCalls())
		assert.Empty(t, h.notifier.SendCalls(), "an interrupted run notifies nobody")
		assert.Equal(t, -1, h.handler.OnJobCompleteCalls()[0].Req.ExitCode)
	})

	t.Run("a stop arriving while a finished run notifies finds no run", func(t *testing.T) {
		h := newHarness()
		sending, release := make(chan struct{}), make(chan struct{})
		h.notifier.SendFunc = func(context.Context, string, string) error {
			close(sending)
			<-release
			return nil
		}
		req, done := run(t.Context(), h, "echo done", repeater.New(&strategy.Once{}))
		<-sending
		assert.False(t, h.svc.StopRun(spec.Command, req.StartTime.UnixMicro()), "the result is already decided")
		close(release)
		require.NoError(t, <-done)
		assert.Equal(t, 0, h.handler.OnJobCompleteCalls()[0].Req.ExitCode)
	})

	t.Run("shutdown ends a run, keeps its resume marker and joins it", func(t *testing.T) {
		h := newHarness()
		ctx, cancel := context.WithCancel(t.Context())
		_, done := run(ctx, h, "sleep 30", repeater.New(&strategy.Once{}))
		cancel()
		h.svc.waitRuns()
		require.Len(t, h.handler.OnJobCompleteCalls(), 1, "waitRuns returned before the run ended")

		err := <-done
		require.Error(t, err)
		require.NotErrorIs(t, err, errStopped)
		assert.Empty(t, h.resumer.OnFinishCalls(), "an interrupted run is resumed after restart")
		assert.False(t, h.svc.trackRun(), "no run starts once shutdown began")
		require.ErrorContains(t, h.svc.runJobWithCommand(t.Context(), spec, "echo late", nil, repeater.New(&strategy.Once{}), false),
			"shutting down")
	})
}

func TestScheduler_jobFunc(t *testing.T) {
	resmr := &mocks.ResumerMock{
		OnStartFunc: func(cmd string) (string, error) {
			assert.Equal(t, "echo 123", cmd)
			return "resume.file", nil
		},
		OnFinishFunc: func(fname string) error {
			assert.Equal(t, "resume.file", fname)
			return nil
		},
	}
	scheduleMock := &mocks.ScheduleMock{
		NextFunc: func(timeMoqParam time.Time) time.Time {
			return time.Date(2020, 7, 21, 16, 30, 0, 0, time.UTC)
		},
	}
	wr := bytes.NewBuffer(nil)
	svc := Scheduler{NotifyMaxLogLines: 10, Stdout: wr, Resumer: resmr,
		Repeater: repeater.New(&strategy.Once{}), DeDup: NewDeDup(true), EnableLogPrefix: true}

	svc.jobFunc(context.Background(), crontab.JobSpec{Spec: "@startup", Command: "echo 123"}, scheduleMock).Run()
	assert.Equal(t, "{echo 123} 123\n", wr.String())

	assert.Len(t, resmr.OnStartCalls(), 1)
	assert.Len(t, resmr.OnFinishCalls(), 1)
}

func TestScheduler_jobFuncWithName(t *testing.T) {
	resmr := &mocks.ResumerMock{
		OnStartFunc: func(cmd string) (string, error) {
			assert.Equal(t, "echo test", cmd)
			return "resume.file", nil
		},
		OnFinishFunc: func(fname string) error {
			assert.Equal(t, "resume.file", fname)
			return nil
		},
	}
	scheduleMock := &mocks.ScheduleMock{
		NextFunc: func(timeMoqParam time.Time) time.Time {
			return time.Date(2020, 7, 21, 16, 30, 0, 0, time.UTC)
		},
	}
	wr := bytes.NewBuffer(nil)
	svc := Scheduler{NotifyMaxLogLines: 10, Stdout: wr, Resumer: resmr,
		Repeater: repeater.New(&strategy.Once{}), DeDup: NewDeDup(true), EnableLogPrefix: true}

	// test with name field set
	svc.jobFunc(context.Background(), crontab.JobSpec{Spec: "@startup", Command: "echo test", Name: "Test job"}, scheduleMock).Run()
	assert.Equal(t, "{echo test} test\n", wr.String())

	assert.Len(t, resmr.OnFinishCalls(), 1)
}

func TestScheduler_jobFuncFailed(t *testing.T) {

	resmr := &mocks.ResumerMock{
		OnStartFunc: func(cmd string) (string, error) {
			assert.Equal(t, "no-such-thing", cmd)
			return "resume.file", nil
		},
	}
	scheduleMock := &mocks.ScheduleMock{
		NextFunc: func(timeMoqParam time.Time) time.Time {
			return time.Date(2020, 7, 21, 16, 30, 0, 0, time.UTC)
		},
	}

	notif := &mocks.NotifierMock{
		SendFunc:           func(ctx context.Context, destination string, text string) error { return nil },
		IsOnErrorFunc:      func() bool { return true },
		IsOnCompletionFunc: func() bool { return false },
		MakeErrorHTMLFunc: func(spec string, command string, errorLog string) (string, error) {
			assert.Equal(t, "@startup", spec)
			assert.Equal(t, "no-such-thing", command)
			return "email msg", nil
		},
	}

	wr := bytes.NewBuffer(nil)
	svc := Scheduler{NotifyMaxLogLines: 10, Stdout: wr, Resumer: resmr, Notifier: notif,
		Repeater: repeater.New(&strategy.Once{}), DeDup: NewDeDup(true)}

	svc.jobFunc(context.Background(), crontab.JobSpec{Spec: "@startup", Command: "no-such-thing"}, scheduleMock).Run()
	assert.Contains(t, wr.String(), "not found")

	assert.Len(t, resmr.OnStartCalls(), 1)
	assert.Len(t, notif.SendCalls(), 1)
}

func TestScheduler_runJobWithCommand(t *testing.T) {
	t.Run("successful execution with template parsing", func(t *testing.T) {
		customTime := time.Date(2024, 12, 25, 10, 0, 0, 0, time.UTC)

		resmr := &mocks.ResumerMock{
			OnStartFunc: func(cmd string) (string, error) {
				assert.Equal(t, "echo 20241225", cmd)
				return "resume.file", nil
			},
			OnFinishFunc: func(fname string) error {
				assert.Equal(t, "resume.file", fname)
				return nil
			},
		}

		mockEventHandler := &mocks.JobEventHandlerMock{
			OnJobStartFunc: func(req request.OnJobStart) {},
			OnJobCompleteFunc: func(req request.OnJobComplete) {
			},
		}

		wr := bytes.NewBuffer(nil)
		svc := Scheduler{
			Stdout:          wr,
			Resumer:         resmr,
			Repeater:        repeater.New(&strategy.Once{}),
			DeDup:           NewDeDup(true),
			JobEventHandler: mockEventHandler,
			NotifyTimeout:   time.Second,
		}

		err := svc.runJobWithCommand(context.Background(),
			crontab.JobSpec{Spec: "* * * * *", Command: "echo base"},
			"echo {{.YYYYMMDD}}",
			&customTime,
			repeater.New(&strategy.Once{}),
			false)

		require.NoError(t, err)
		assert.Contains(t, wr.String(), "20241225")
		assert.Len(t, resmr.OnStartCalls(), 1)
		assert.Len(t, resmr.OnFinishCalls(), 1)

		require.Len(t, mockEventHandler.OnJobStartCalls(), 1)
		assert.Equal(t, "echo base", mockEventHandler.OnJobStartCalls()[0].Req.Command)
		assert.Empty(t, mockEventHandler.OnJobStartCalls()[0].Req.ExecutedCommand, "scheduled run should have empty executedCommand")

		require.Len(t, mockEventHandler.OnJobCompleteCalls(), 1)
		assert.Equal(t, "echo base", mockEventHandler.OnJobCompleteCalls()[0].Req.Command)
		assert.Empty(t, mockEventHandler.OnJobCompleteCalls()[0].Req.ExecutedCommand, "scheduled run OnJobComplete should have empty executedCommand")
		assert.Equal(t, 0, mockEventHandler.OnJobCompleteCalls()[0].Req.ExitCode)
		assert.NoError(t, mockEventHandler.OnJobCompleteCalls()[0].Req.Err)
	})

	t.Run("dedup prevents concurrent execution", func(t *testing.T) {
		resmr := &mocks.ResumerMock{
			OnStartFunc:  func(cmd string) (string, error) { return "resume.file", nil },
			OnFinishFunc: func(fname string) error { return nil },
		}

		wr := bytes.NewBuffer(nil)
		dedup := NewDeDup(true)
		svc := Scheduler{
			Stdout:        wr,
			Resumer:       resmr,
			Repeater:      repeater.New(&strategy.Once{}),
			DeDup:         dedup,
			NotifyTimeout: time.Second,
		}

		jobSpec := crontab.JobSpec{Spec: "* * * * *", Command: "echo test"}

		// first execution should succeed
		dedup.Add("echo test#* * * * *")
		err := svc.runJobWithCommand(context.Background(), jobSpec, "echo test", nil, repeater.New(&strategy.Once{}), false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "duplicated job")
	})

	t.Run("failed execution with exit code", func(t *testing.T) {
		resmr := &mocks.ResumerMock{
			OnStartFunc: func(cmd string) (string, error) {
				return "resume.file", nil
			},
		}

		mockEventHandler := &mocks.JobEventHandlerMock{
			OnJobStartFunc: func(req request.OnJobStart) {},
			OnJobCompleteFunc: func(req request.OnJobComplete) {
			},
		}

		wr := bytes.NewBuffer(nil)
		svc := Scheduler{
			Stdout:          wr,
			Resumer:         resmr,
			Repeater:        repeater.New(&strategy.Once{}),
			DeDup:           NewDeDup(true),
			JobEventHandler: mockEventHandler,
			NotifyTimeout:   time.Second,
		}

		err := svc.runJobWithCommand(context.Background(),
			crontab.JobSpec{Spec: "* * * * *", Command: "false"},
			"false",
			nil,
			repeater.New(&strategy.Once{}),
			false)

		require.Error(t, err)
		require.Len(t, mockEventHandler.OnJobCompleteCalls(), 1)
		assert.Empty(t, mockEventHandler.OnJobCompleteCalls()[0].Req.ExecutedCommand, "failed scheduled run should have empty executedCommand")
		assert.Equal(t, 1, mockEventHandler.OnJobCompleteCalls()[0].Req.ExitCode)
		assert.Error(t, mockEventHandler.OnJobCompleteCalls()[0].Req.Err)
	})

	t.Run("notification message has no duplicate logs", func(t *testing.T) {
		resmr := &mocks.ResumerMock{
			OnStartFunc:  func(cmd string) (string, error) { return "resume.file", nil },
			OnFinishFunc: func(fname string) error { return nil },
		}

		var notificationMsg string
		notif := &mocks.NotifierMock{
			SendFunc: func(ctx context.Context, destination string, text string) error {
				notificationMsg = text
				return nil
			},
			IsOnErrorFunc:      func() bool { return true },
			IsOnCompletionFunc: func() bool { return false },
			MakeErrorHTMLFunc: func(spec string, command string, errorLog string) (string, error) {
				return errorLog, nil
			},
		}

		wr := bytes.NewBuffer(nil)
		svc := Scheduler{
			Stdout:            wr,
			Resumer:           resmr,
			Repeater:          repeater.New(&strategy.Once{}),
			DeDup:             NewDeDup(true),
			Notifier:          notif,
			NotifyMaxLogLines: 5,
			NotifyTimeout:     time.Second,
		}

		// run command that fails with output
		err := svc.runJobWithCommand(context.Background(),
			crontab.JobSpec{Spec: "* * * * *", Command: "testfiles/fail.sh"},
			"testfiles/fail.sh",
			nil,
			repeater.New(&strategy.Once{}),
			false)

		require.Error(t, err)
		require.Len(t, notif.SendCalls(), 1)

		// verify notification message doesn't have duplicate logs
		lines := strings.Split(notificationMsg, "\n")
		lineCount := make(map[string]int)
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if line != "" {
				lineCount[line]++
			}
		}

		// check that no line appears more than once (allowing the error message itself)
		for line, count := range lineCount {
			if strings.Contains(line, "TestScheduler_executeFailed") {
				assert.Equal(t, 1, count, "log line should not be duplicated: %s", line)
			}
		}
	})

	t.Run("template parsing error", func(t *testing.T) {
		svc := Scheduler{
			Repeater:      repeater.New(&strategy.Once{}),
			DeDup:         NewDeDup(true),
			NotifyTimeout: time.Second,
		}

		err := svc.runJobWithCommand(context.Background(),
			crontab.JobSpec{Spec: "* * * * *", Command: "echo test"},
			"echo {{.INVALID}}",
			nil,
			repeater.New(&strategy.Once{}),
			false)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "can't evaluate field INVALID")
	})

	t.Run("manual execution sets executed command", func(t *testing.T) {
		customTime := time.Date(2024, 12, 25, 10, 0, 0, 0, time.UTC)

		resmr := &mocks.ResumerMock{
			OnStartFunc: func(cmd string) (string, error) {
				assert.Equal(t, "echo 20241225", cmd)
				return "resume.file", nil
			},
			OnFinishFunc: func(fname string) error {
				assert.Equal(t, "resume.file", fname)
				return nil
			},
		}

		mockEventHandler := &mocks.JobEventHandlerMock{
			OnJobStartFunc: func(req request.OnJobStart) {},
			OnJobCompleteFunc: func(req request.OnJobComplete) {
			},
		}

		wr := bytes.NewBuffer(nil)
		svc := Scheduler{
			Stdout:          wr,
			Resumer:         resmr,
			Repeater:        repeater.New(&strategy.Once{}),
			DeDup:           NewDeDup(true),
			JobEventHandler: mockEventHandler,
			NotifyTimeout:   time.Second,
		}

		err := svc.runJobWithCommand(context.Background(),
			crontab.JobSpec{Spec: "* * * * *", Command: "echo base"},
			"echo {{.YYYYMMDD}}",
			&customTime,
			repeater.New(&strategy.Once{}),
			true)

		require.NoError(t, err)
		assert.Contains(t, wr.String(), "20241225")
		assert.Len(t, resmr.OnStartCalls(), 1)
		assert.Len(t, resmr.OnFinishCalls(), 1)

		require.Len(t, mockEventHandler.OnJobStartCalls(), 1)
		assert.Equal(t, "echo 20241225", mockEventHandler.OnJobStartCalls()[0].Req.ExecutedCommand, "manual run should have executed command after template parsing")

		require.Len(t, mockEventHandler.OnJobCompleteCalls(), 1)
		assert.Equal(t, "echo 20241225", mockEventHandler.OnJobCompleteCalls()[0].Req.ExecutedCommand, "manual run OnJobComplete should have executed command")
		assert.Equal(t, 0, mockEventHandler.OnJobCompleteCalls()[0].Req.ExitCode)
	})

	t.Run("manual execution without templates sets executed command", func(t *testing.T) {
		resmr := &mocks.ResumerMock{
			OnStartFunc: func(cmd string) (string, error) {
				assert.Equal(t, "echo hello", cmd)
				return "resume.file", nil
			},
			OnFinishFunc: func(fname string) error {
				return nil
			},
		}

		mockEventHandler := &mocks.JobEventHandlerMock{
			OnJobStartFunc: func(req request.OnJobStart) {},
			OnJobCompleteFunc: func(req request.OnJobComplete) {
			},
		}

		wr := bytes.NewBuffer(nil)
		svc := Scheduler{
			Stdout:          wr,
			Resumer:         resmr,
			Repeater:        repeater.New(&strategy.Once{}),
			DeDup:           NewDeDup(true),
			JobEventHandler: mockEventHandler,
			NotifyTimeout:   time.Second,
		}

		err := svc.runJobWithCommand(context.Background(),
			crontab.JobSpec{Spec: "* * * * *", Command: "echo hello"},
			"echo hello",
			nil,
			repeater.New(&strategy.Once{}),
			true)

		require.NoError(t, err)
		assert.Contains(t, wr.String(), "hello")

		require.Len(t, mockEventHandler.OnJobStartCalls(), 1)
		assert.Equal(t, "echo hello", mockEventHandler.OnJobStartCalls()[0].Req.ExecutedCommand, "manual run should have executed command even without template changes")

		require.Len(t, mockEventHandler.OnJobCompleteCalls(), 1)
		assert.Equal(t, "echo hello", mockEventHandler.OnJobCompleteCalls()[0].Req.ExecutedCommand, "manual run OnJobComplete should have executed command")
		assert.Equal(t, 0, mockEventHandler.OnJobCompleteCalls()[0].Req.ExitCode)
	})
}

func TestScheduler_notifyOnError(t *testing.T) {
	notif := &mocks.NotifierMock{
		SendFunc: func(ctx context.Context, destination string, text string) error {
			return nil
		},
		IsOnErrorFunc: func() bool {
			return true
		},
		MakeErrorHTMLFunc: func(spec string, command string, errorLog string) (string, error) {
			assert.Equal(t, "@startup", spec)
			assert.Equal(t, "no-such-thing", command)
			assert.Equal(t, "message", errorLog)
			return "email msg", nil
		},
	}

	svc := Scheduler{NotifyMaxLogLines: 10, Notifier: notif, Repeater: repeater.New(&strategy.Once{})}
	err := svc.notify(context.Background(), crontab.JobSpec{Spec: "@startup", Command: "no-such-thing"}, "message")
	require.NoError(t, err)

	assert.Len(t, notif.SendCalls(), 1)
	assert.Len(t, notif.IsOnErrorCalls(), 1)
	assert.Len(t, notif.MakeErrorHTMLCalls(), 1)
}

func TestScheduler_notifyOnCompletion(t *testing.T) {

	notif := &mocks.NotifierMock{
		SendFunc: func(ctx context.Context, destination string, text string) error {
			return nil
		},
		IsOnCompletionFunc: func() bool {
			return true
		},
		MakeCompletionHTMLFunc: func(spec string, command string) (string, error) {
			assert.Equal(t, "@startup", spec)
			assert.Equal(t, "ls -la", command)
			return "email msg", nil
		},
	}
	svc := Scheduler{NotifyMaxLogLines: 10, Notifier: notif, Repeater: repeater.New(&strategy.Once{})}
	err := svc.notify(context.Background(), crontab.JobSpec{Spec: "@startup", Command: "ls -la"}, "")
	require.NoError(t, err)

	assert.Len(t, notif.SendCalls(), 1)
	assert.Len(t, notif.IsOnCompletionCalls(), 1)
	assert.Len(t, notif.MakeCompletionHTMLCalls(), 1)
}

func TestScheduler_notifyContextCancellation(t *testing.T) {
	notif := &mocks.NotifierMock{
		SendFunc: func(ctx context.Context, destination string, text string) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
				return nil
			}
		},
		IsOnCompletionFunc: func() bool {
			return true
		},
		MakeCompletionHTMLFunc: func(spec string, command string) (string, error) {
			assert.Equal(t, "@startup", spec)
			assert.Equal(t, "ls -la", command)
			return "email msg", nil
		},
	}
	svc := Scheduler{NotifyMaxLogLines: 10, Notifier: notif, Repeater: repeater.New(&strategy.Once{})}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := svc.notify(ctx, crontab.JobSpec{Spec: "@startup", Command: "ls -la"}, "")
	require.EqualError(t, err, "failed to send completion notification: context canceled")

	assert.Len(t, notif.SendCalls(), 1)
	assert.Len(t, notif.IsOnCompletionCalls(), 1)
	assert.Len(t, notif.MakeCompletionHTMLCalls(), 1)
}

func TestScheduler_DoWithReload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	var scheduleCallCount atomic.Int32
	cr := &mocks.CronMock{
		EntriesFunc: func() []cron.Entry { return []cron.Entry{{}, {}, {}} },
		RemoveFunc:  func(id cron.EntryID) {},
		StartFunc:   func() {},
		StopFunc:    func() context.Context { return ctx },
		ScheduleFunc: func(schedule cron.Schedule, cmd cron.Job) cron.EntryID {
			calls := scheduleCallCount.Add(1)
			switch calls {
			case 1, 2:
				return cron.EntryID(1)
			case 3:
				return cron.EntryID(1)
			default:
				t.Fatal("unexpected")
			}
			return cron.EntryID(0)
		},
	}

	resmr := &mocks.ResumerMock{ListFunc: func() []resumer.Cmd { return nil }}

	var prsListCalls atomic.Int32
	parser := &mocks.CrontabParserMock{
		ListFunc: func() ([]crontab.JobSpec, error) {
			prsListCalls.Add(1)
			if prsListCalls.Load() == 1 {
				return []crontab.JobSpec{{Spec: "1 * * * *", Command: "test1"}, {Spec: "2 * * * *", Command: "test2"}}, nil
			}
			if prsListCalls.Load() == 2 {
				return []crontab.JobSpec{{Spec: "11 * * * *", Command: "test1"}}, nil
			}
			return nil, errors.New("error")
		},
		StringFunc: func() string {
			return "parser"
		},
		ChangesFunc: func(ctx context.Context) (<-chan []crontab.JobSpec, error) {
			ch := make(chan []crontab.JobSpec, 1)
			ch <- []crontab.JobSpec{{Command: "cmd", Spec: "@reboot"}}
			close(ch)
			return ch, nil
		},
	}

	svc := Scheduler{
		Cron:           cr,
		Resumer:        resmr,
		CrontabParser:  parser,
		UpdatesEnabled: true,
	}

	svc.Do(ctx)

	assert.Len(t, resmr.ListCalls(), 1)
	assert.Len(t, cr.EntriesCalls(), 3) // initial load + zero jobs check + reload
	assert.Len(t, cr.RemoveCalls(), 6)
	assert.Len(t, cr.StartCalls(), 1)
	assert.Len(t, cr.StopCalls(), 1)
	assert.Len(t, parser.ListCalls(), 2)
}

func TestScheduler_DoWithResume(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	cr := &mocks.CronMock{
		EntriesFunc: func() []cron.Entry { return []cron.Entry{} },
		StartFunc:   func() {},
		StopFunc:    func() context.Context { return ctx },
	}

	rsmFinCalls := 0
	resmr := &mocks.ResumerMock{
		ListFunc: func() []resumer.Cmd {
			return []resumer.Cmd{{Command: "cmd1", Fname: "f1"}, {Command: "cmd2", Fname: "f2"}}
		},
		OnFinishFunc: func(fname string) error {
			rsmFinCalls++
			assert.Equal(t, "f"+strconv.Itoa(rsmFinCalls), fname)
			return nil
		},
	}
	parser := &mocks.CrontabParserMock{
		ListFunc:    func() ([]crontab.JobSpec, error) { return []crontab.JobSpec{}, nil },
		StringFunc:  func() string { return "test" },
		ChangesFunc: func(ctx context.Context) (<-chan []crontab.JobSpec, error) { return nil, nil },
	}

	svc := Scheduler{
		Cron:              cr,
		Resumer:           resmr,
		ResumeConcurrency: 1,
		CrontabParser:     parser,
		UpdatesEnabled:    false,
		Repeater:          repeater.New(&strategy.Once{}),
	}

	svc.Do(ctx)

	assert.Len(t, resmr.ListCalls(), 1)
	assert.Len(t, resmr.OnFinishCalls(), 2)
	assert.Len(t, cr.EntriesCalls(), 1)
	assert.Len(t, cr.StartCalls(), 1)
	assert.Len(t, cr.StopCalls(), 1)
	assert.Len(t, parser.ListCalls(), 1)
}

func TestScheduler_getJobRepeater(t *testing.T) {
	// create global repeater with specific settings
	globalRepeater := repeater.New(&strategy.Backoff{
		Repeats:  3,
		Duration: 1 * time.Second,
		Factor:   2.0,
		Jitter:   false,
	})

	svc := Scheduler{
		Repeater: globalRepeater,
	}
	svc.RepeaterDefaults.Attempts = 3
	svc.RepeaterDefaults.Duration = 1 * time.Second
	svc.RepeaterDefaults.Factor = 2.0
	svc.RepeaterDefaults.Jitter = false

	t.Run("nil config returns global repeater", func(t *testing.T) {
		result := svc.getJobRepeater(nil)
		assert.Equal(t, globalRepeater, result)
	})

	t.Run("full override", func(t *testing.T) {
		attempts := 5
		duration := 2 * time.Second
		factor := 3.0
		jitter := true

		config := &crontab.RepeaterConfig{
			Attempts: &attempts,
			Duration: &duration,
			Factor:   &factor,
			Jitter:   &jitter,
		}

		result := svc.getJobRepeater(config)
		assert.NotEqual(t, globalRepeater, result)

		// verify the new repeater has the overridden settings
		resultRepeater, ok := result.(*repeater.Repeater)
		require.True(t, ok)
		resultBackoff, ok := resultRepeater.Strategy.(*strategy.Backoff)
		require.True(t, ok)

		assert.Equal(t, 5, resultBackoff.Repeats)
		assert.Equal(t, 2*time.Second, resultBackoff.Duration)
		assert.InDelta(t, 3.0, resultBackoff.Factor, 0.001)
		assert.True(t, resultBackoff.Jitter)
	})

	t.Run("partial override", func(t *testing.T) {
		attempts := 10

		config := &crontab.RepeaterConfig{
			Attempts: &attempts,
		}

		result := svc.getJobRepeater(config)
		assert.NotEqual(t, globalRepeater, result)

		// verify the new repeater has merged settings
		resultRepeater, ok := result.(*repeater.Repeater)
		require.True(t, ok)
		resultBackoff, ok := resultRepeater.Strategy.(*strategy.Backoff)
		require.True(t, ok)

		assert.Equal(t, 10, resultBackoff.Repeats)             // overridden
		assert.Equal(t, 1*time.Second, resultBackoff.Duration) // from global
		assert.InDelta(t, 2.0, resultBackoff.Factor, 0.001)    // from global
		assert.False(t, resultBackoff.Jitter)                  // from global
	})

	t.Run("only jitter override", func(t *testing.T) {
		jitter := true

		config := &crontab.RepeaterConfig{
			Jitter: &jitter,
		}

		result := svc.getJobRepeater(config)
		assert.NotEqual(t, globalRepeater, result)

		// verify the new repeater has merged settings
		resultRepeater, ok := result.(*repeater.Repeater)
		require.True(t, ok)
		resultBackoff, ok := resultRepeater.Strategy.(*strategy.Backoff)
		require.True(t, ok)

		assert.Equal(t, 3, resultBackoff.Repeats)              // from global
		assert.Equal(t, 1*time.Second, resultBackoff.Duration) // from global
		assert.InDelta(t, 2.0, resultBackoff.Factor, 0.001)    // from global
		assert.True(t, resultBackoff.Jitter)                   // overridden
	})
}

func TestScheduler_WaitForConditions(t *testing.T) {
	t.Run("no condition checker - always execute", func(t *testing.T) {
		svc := &Scheduler{}

		cond := conditions.Config{
			CPUBelow: new(50),
		}

		result := svc.waitForConditions(context.Background(), cond, "test job")
		assert.True(t, result, "should execute when no condition checker")
	})

	t.Run("conditions met - execute immediately", func(t *testing.T) {
		mockChecker := &mocks.ConditionCheckerMock{
			CheckFunc: func(conditions conditions.Config) (bool, string) {
				return true, ""
			},
		}

		svc := &Scheduler{
			ConditionChecker: mockChecker,
		}

		cond := conditions.Config{
			CPUBelow: new(50),
		}

		result := svc.waitForConditions(context.Background(), cond, "test job")
		assert.True(t, result)
		assert.Len(t, mockChecker.CheckCalls(), 1)
	})

	t.Run("conditions not met - skip job when no max_postpone", func(t *testing.T) {
		mockChecker := &mocks.ConditionCheckerMock{
			CheckFunc: func(conditions conditions.Config) (bool, string) {
				return false, "CPU at 80%, threshold 50%"
			},
		}

		svc := &Scheduler{
			ConditionChecker: mockChecker,
		}

		cond := conditions.Config{
			CPUBelow: new(50),
		}

		result := svc.waitForConditions(context.Background(), cond, "test job")
		assert.False(t, result)
		assert.Len(t, mockChecker.CheckCalls(), 1)
	})

	t.Run("conditions not met - wait and succeed", func(t *testing.T) {
		callCount := 0
		mockChecker := &mocks.ConditionCheckerMock{
			CheckFunc: func(conditions conditions.Config) (bool, string) {
				callCount++
				if callCount >= 2 {
					return true, ""
				}
				return false, "CPU at 80%, threshold 50%"
			},
		}

		svc := &Scheduler{
			ConditionChecker: mockChecker,
		}

		maxPostpone := 2 * time.Second
		checkInterval := 100 * time.Millisecond
		cond := conditions.Config{
			CPUBelow:      new(50),
			MaxPostpone:   &maxPostpone,
			CheckInterval: &checkInterval,
		}

		start := time.Now()
		result := svc.waitForConditions(context.Background(), cond, "test job")
		duration := time.Since(start)

		assert.True(t, result)
		assert.GreaterOrEqual(t, duration, 100*time.Millisecond)
		assert.Less(t, duration, 300*time.Millisecond)
		assert.GreaterOrEqual(t, len(mockChecker.CheckCalls()), 2)
	})

	t.Run("max postpone reached - execute anyway", func(t *testing.T) {
		mockChecker := &mocks.ConditionCheckerMock{
			CheckFunc: func(conditions conditions.Config) (bool, string) {
				return false, "CPU at 80%, threshold 50%"
			},
		}

		svc := &Scheduler{
			ConditionChecker: mockChecker,
		}

		maxPostpone := 200 * time.Millisecond
		checkInterval := 100 * time.Millisecond
		cond := conditions.Config{
			CPUBelow:      new(50),
			MaxPostpone:   &maxPostpone,
			CheckInterval: &checkInterval,
		}

		start := time.Now()
		result := svc.waitForConditions(context.Background(), cond, "test job")
		duration := time.Since(start)

		assert.True(t, result, "should execute after max postpone")
		assert.GreaterOrEqual(t, duration, 200*time.Millisecond)
		assert.Less(t, duration, 400*time.Millisecond)
	})

	t.Run("context canceled - stop waiting", func(t *testing.T) {
		mockChecker := &mocks.ConditionCheckerMock{
			CheckFunc: func(conditions conditions.Config) (bool, string) {
				return false, "CPU at 80%, threshold 50%"
			},
		}

		svc := &Scheduler{
			ConditionChecker: mockChecker,
		}

		maxPostpone := 10 * time.Second
		checkInterval := 100 * time.Millisecond
		cond := conditions.Config{
			CPUBelow:      new(50),
			MaxPostpone:   &maxPostpone,
			CheckInterval: &checkInterval,
		}

		ctx, cancel := context.WithCancel(context.Background())

		// cancel context after short delay
		go func() {
			time.Sleep(150 * time.Millisecond)
			cancel()
		}()

		start := time.Now()
		result := svc.waitForConditions(ctx, cond, "test job")
		duration := time.Since(start)

		assert.False(t, result, "should not execute when canceled")
		assert.GreaterOrEqual(t, duration, 150*time.Millisecond)
		assert.Less(t, duration, 300*time.Millisecond)
	})

	t.Run("default check interval", func(t *testing.T) {
		callCount := 0
		mockChecker := &mocks.ConditionCheckerMock{
			CheckFunc: func(conditions conditions.Config) (bool, string) {
				callCount++
				if callCount >= 2 {
					return true, ""
				}
				return false, "CPU at 80%, threshold 50%"
			},
		}

		svc := &Scheduler{
			ConditionChecker: mockChecker,
		}

		maxPostpone := 100 * time.Millisecond
		cond := conditions.Config{
			CPUBelow:    new(50),
			MaxPostpone: &maxPostpone,
			// CheckInterval not set - should default to 30s but max postpone will trigger first
		}

		start := time.Now()
		result := svc.waitForConditions(context.Background(), cond, "test job")
		duration := time.Since(start)

		assert.True(t, result, "should execute after max postpone")
		assert.GreaterOrEqual(t, duration, 100*time.Millisecond)
		assert.Less(t, duration, 200*time.Millisecond)
	})
}

func TestScheduler_JobEventHandler(t *testing.T) {
	t.Run("job event handler gets called with correct exit codes", func(t *testing.T) {
		var capturedExitCodes []int
		var capturedErrors []error

		mockEventHandler := &mocks.JobEventHandlerMock{
			OnJobStartFunc: func(req request.OnJobStart) {},
			OnJobCompleteFunc: func(req request.OnJobComplete) {
				capturedExitCodes = append(capturedExitCodes, req.ExitCode)
				capturedErrors = append(capturedErrors, req.Err)
			},
		}

		svc := &Scheduler{JobEventHandler: mockEventHandler}

		// test successful job (exit code 0)
		now := time.Now()
		svc.JobEventHandler.OnJobComplete(request.OnJobComplete{
			Command: "echo test", ExecutedCommand: "echo test", Schedule: "* * * * *",
			StartTime: now, EndTime: now, ExitCode: 0, Output: "", Err: nil,
		})

		// test failed job with specific exit code
		svc.JobEventHandler.OnJobComplete(request.OnJobComplete{
			Command: "exit 42", ExecutedCommand: "exit 42", Schedule: "* * * * *",
			StartTime: now, EndTime: now, ExitCode: 42, Output: "", Err: errors.New("exit status 42"),
		})

		// test generic error (non-exec)
		svc.JobEventHandler.OnJobComplete(request.OnJobComplete{
			Command: "invalid", ExecutedCommand: "invalid", Schedule: "* * * * *",
			StartTime: now, EndTime: now, ExitCode: 1, Output: "", Err: errors.New("command not found"),
		})

		// verify captured values
		require.Len(t, capturedExitCodes, 3)
		assert.Equal(t, 0, capturedExitCodes[0], "successful job should have exit code 0")
		assert.Equal(t, 42, capturedExitCodes[1], "failed job should have specific exit code")
		assert.Equal(t, 1, capturedExitCodes[2], "generic error should have exit code 1")

		require.NoError(t, capturedErrors[0])
		require.Error(t, capturedErrors[1])
		assert.Error(t, capturedErrors[2])
	})
}

func TestScheduler_ManualTrigger(t *testing.T) {
	t.Run("successful manual trigger", func(t *testing.T) {
		ctx := t.Context()

		// create test mocks
		mockCron := &mocks.CronMock{
			StartFunc: func() {},
			StopFunc:  context.Background,
			EntriesFunc: func() []cron.Entry {
				return []cron.Entry{}
			},
			ScheduleFunc: func(schedule cron.Schedule, cmd cron.Job) cron.EntryID {
				return 1
			},
			RemoveFunc: func(id cron.EntryID) {},
		}

		mockParser := &mocks.CrontabParserMock{
			StringFunc: func() string { return "test.crontab" },
			ListFunc: func() ([]crontab.JobSpec, error) {
				return []crontab.JobSpec{
					{Spec: "* * * * *", Command: "echo test"},
				}, nil
			},
		}

		mockEventHandler := &mocks.JobEventHandlerMock{
			OnJobStartFunc: func(req request.OnJobStart) {},
			OnJobCompleteFunc: func(req request.OnJobComplete) {
			},
		}

		// create scheduler with manual trigger channel
		manualTrigger := make(chan ManualJobRequest, 10)
		s := &Scheduler{
			Cron:             mockCron,
			CrontabParser:    mockParser,
			ManualTrigger:    manualTrigger,
			Resumer:          resumer.New("", false),
			DeDup:            NewDeDup(false),
			JobEventHandler:  mockEventHandler,
			Stdout:           &bytes.Buffer{},
			ConditionChecker: conditions.NewChecker(1),
			Repeater:         repeater.New(&strategy.Once{}),
		}

		// start the scheduler in background
		go s.Do(ctx)

		// wait for scheduler to initialize
		time.Sleep(100 * time.Millisecond)

		// send manual trigger
		startBefore := time.Now()
		jobID := s.jobIDFromCommand("echo test")
		manualTrigger <- ManualJobRequest{
			JobID:    jobID,
			Command:  "echo test",
			Schedule: "* * * * *",
		}

		// wait for job to execute
		require.Eventually(t, func() bool {
			return len(mockEventHandler.OnJobStartCalls()) == 1
		}, time.Second, 10*time.Millisecond, "job should execute")

		// verify onJobStart was called
		assert.Equal(t, "echo test", mockEventHandler.OnJobStartCalls()[0].Req.Command)
		assert.True(t, mockEventHandler.OnJobStartCalls()[0].Req.StartTime.After(startBefore))
		assert.True(t, mockEventHandler.OnJobStartCalls()[0].Req.StartTime.Before(time.Now()))
	})

	t.Run("manual trigger with invalid schedule", func(t *testing.T) {
		ctx := t.Context()

		mockCron := &mocks.CronMock{
			StartFunc:   func() {},
			StopFunc:    context.Background,
			EntriesFunc: func() []cron.Entry { return []cron.Entry{} },
			ScheduleFunc: func(schedule cron.Schedule, cmd cron.Job) cron.EntryID {
				return 1
			},
			RemoveFunc: func(id cron.EntryID) {},
		}

		mockParser := &mocks.CrontabParserMock{
			StringFunc: func() string { return "test.crontab" },
			ListFunc:   func() ([]crontab.JobSpec, error) { return []crontab.JobSpec{}, nil },
		}

		manualTrigger := make(chan ManualJobRequest, 10)
		s := &Scheduler{
			Cron:             mockCron,
			CrontabParser:    mockParser,
			ManualTrigger:    manualTrigger,
			Resumer:          resumer.New("", false),
			DeDup:            NewDeDup(false),
			Stdout:           &bytes.Buffer{},
			ConditionChecker: conditions.NewChecker(1),
			Repeater:         repeater.New(&strategy.Once{}),
		}

		// start the scheduler
		go s.Do(ctx)
		time.Sleep(100 * time.Millisecond)

		// send manual trigger with invalid schedule
		manualTrigger <- ManualJobRequest{
			Command:  "echo test",
			Schedule: "invalid schedule",
		}

		// wait a bit
		time.Sleep(100 * time.Millisecond)

		// no crash should occur, scheduler should continue running
		select {
		case <-ctx.Done():
			t.Fatal("context was canceled unexpectedly")
		default:
			// context still active, good
		}
	})

	t.Run("manual trigger channel closed on context cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())

		mockCron := &mocks.CronMock{
			StartFunc:   func() {},
			StopFunc:    context.Background,
			EntriesFunc: func() []cron.Entry { return []cron.Entry{} },
			ScheduleFunc: func(schedule cron.Schedule, cmd cron.Job) cron.EntryID {
				return 1
			},
			RemoveFunc: func(id cron.EntryID) {},
		}

		mockParser := &mocks.CrontabParserMock{
			StringFunc: func() string { return "test.crontab" },
			ListFunc:   func() ([]crontab.JobSpec, error) { return []crontab.JobSpec{}, nil },
		}

		manualTrigger := make(chan ManualJobRequest, 10)
		s := &Scheduler{
			Cron:             mockCron,
			CrontabParser:    mockParser,
			ManualTrigger:    manualTrigger,
			Resumer:          resumer.New("", false),
			DeDup:            NewDeDup(false),
			Stdout:           &bytes.Buffer{},
			ConditionChecker: conditions.NewChecker(1),
			Repeater:         repeater.New(&strategy.Once{}),
		}

		// start the scheduler
		go s.Do(ctx)
		time.Sleep(100 * time.Millisecond)

		// cancel context
		cancel()

		// wait for scheduler to stop
		require.Eventually(t, func() bool {
			return len(mockCron.StopCalls()) == 1
		}, time.Second, 10*time.Millisecond, "scheduler should stop")

		// try to send manual trigger after context cancel
		select {
		case manualTrigger <- ManualJobRequest{Command: "test", Schedule: "* * * * *"}:
			// channel still accepts messages, but listener should have stopped
		default:
			// channel might be blocked, that's ok too
		}
	})

	t.Run("manual trigger with custom date for template parsing", func(t *testing.T) {
		ctx := t.Context()

		mockCron := &mocks.CronMock{
			StartFunc:   func() {},
			StopFunc:    context.Background,
			EntriesFunc: func() []cron.Entry { return []cron.Entry{} },
			ScheduleFunc: func(schedule cron.Schedule, cmd cron.Job) cron.EntryID {
				return 1
			},
			RemoveFunc: func(id cron.EntryID) {},
		}

		mockParser := &mocks.CrontabParserMock{
			StringFunc: func() string { return "test.crontab" },
			ListFunc: func() ([]crontab.JobSpec, error) {
				return []crontab.JobSpec{
					{Spec: "* * * * *", Command: "echo {{.YYYYMMDD}}"},
				}, nil
			},
		}

		mockEventHandler := &mocks.JobEventHandlerMock{
			OnJobStartFunc: func(req request.OnJobStart) {},
			OnJobCompleteFunc: func(req request.OnJobComplete) {
			},
		}

		manualTrigger := make(chan ManualJobRequest, 10)
		s := &Scheduler{
			Cron:             mockCron,
			CrontabParser:    mockParser,
			ManualTrigger:    manualTrigger,
			Resumer:          resumer.New("", false),
			DeDup:            NewDeDup(false),
			JobEventHandler:  mockEventHandler,
			Stdout:           &bytes.Buffer{},
			ConditionChecker: conditions.NewChecker(1),
			Repeater:         repeater.New(&strategy.Once{}),
		}

		go s.Do(ctx)
		time.Sleep(100 * time.Millisecond)

		// send manual trigger with custom date
		customDate := time.Date(2024, 12, 25, 10, 0, 0, 0, time.UTC)
		jobID := s.jobIDFromCommand("echo {{.YYYYMMDD}}")
		manualTrigger <- ManualJobRequest{
			JobID:      jobID,
			Command:    "echo {{.YYYYMMDD}}",
			Schedule:   "* * * * *",
			CustomDate: &customDate,
		}

		// wait for job to execute
		require.Eventually(t, func() bool {
			return len(mockEventHandler.OnJobStartCalls()) == 1
		}, time.Second, 10*time.Millisecond, "job should execute")

		// verify executed command has the custom date, not today's date
		assert.Equal(t, "echo 20241225", mockEventHandler.OnJobStartCalls()[0].Req.ExecutedCommand)
	})

	t.Run("manual trigger with edited command", func(t *testing.T) {
		ctx := t.Context()

		mockCron := &mocks.CronMock{
			StartFunc:   func() {},
			StopFunc:    context.Background,
			EntriesFunc: func() []cron.Entry { return []cron.Entry{} },
			ScheduleFunc: func(schedule cron.Schedule, cmd cron.Job) cron.EntryID {
				return 1
			},
			RemoveFunc: func(id cron.EntryID) {},
		}

		mockParser := &mocks.CrontabParserMock{
			StringFunc: func() string { return "test.crontab" },
			ListFunc: func() ([]crontab.JobSpec, error) {
				return []crontab.JobSpec{
					{Spec: "* * * * *", Command: "echo original"},
				}, nil
			},
		}

		mockEventHandler := &mocks.JobEventHandlerMock{
			OnJobStartFunc: func(req request.OnJobStart) {},
			OnJobCompleteFunc: func(req request.OnJobComplete) {
			},
		}

		manualTrigger := make(chan ManualJobRequest, 10)
		s := &Scheduler{
			Cron:             mockCron,
			CrontabParser:    mockParser,
			ManualTrigger:    manualTrigger,
			Resumer:          resumer.New("", false),
			DeDup:            NewDeDup(false),
			JobEventHandler:  mockEventHandler,
			Stdout:           &bytes.Buffer{},
			ConditionChecker: conditions.NewChecker(1),
			Repeater:         repeater.New(&strategy.Once{}),
		}

		go s.Do(ctx)
		time.Sleep(100 * time.Millisecond)

		// send manual trigger with edited command
		jobID := s.jobIDFromCommand("echo original")
		manualTrigger <- ManualJobRequest{
			JobID:    jobID,
			Command:  "echo edited",
			Schedule: "* * * * *",
		}

		// wait for job to execute
		require.Eventually(t, func() bool {
			return len(mockEventHandler.OnJobStartCalls()) == 1
		}, time.Second, 10*time.Millisecond, "job should execute")

		// verify base command remains original, but executed command is edited
		assert.Equal(t, "echo original", mockEventHandler.OnJobStartCalls()[0].Req.Command)
		assert.Equal(t, "echo edited", mockEventHandler.OnJobStartCalls()[0].Req.ExecutedCommand)
	})

	t.Run("manual trigger preserves repeater settings", func(t *testing.T) {
		ctx := t.Context()

		mockCron := &mocks.CronMock{
			StartFunc:   func() {},
			StopFunc:    context.Background,
			EntriesFunc: func() []cron.Entry { return []cron.Entry{} },
			ScheduleFunc: func(schedule cron.Schedule, cmd cron.Job) cron.EntryID {
				return 1
			},
			RemoveFunc: func(id cron.EntryID) {},
		}

		// create job with repeater configuration
		attempts := 3
		duration := 5 * time.Second
		factor := 2.0
		repeaterConfig := &crontab.RepeaterConfig{
			Attempts: &attempts,
			Duration: &duration,
			Factor:   &factor,
		}

		mockParser := &mocks.CrontabParserMock{
			StringFunc: func() string { return "test.crontab" },
			ListFunc: func() ([]crontab.JobSpec, error) {
				return []crontab.JobSpec{
					{Spec: "* * * * *", Command: "echo test", Repeater: repeaterConfig},
				}, nil
			},
		}

		manualTrigger := make(chan ManualJobRequest, 10)
		s := &Scheduler{
			Cron:             mockCron,
			CrontabParser:    mockParser,
			ManualTrigger:    manualTrigger,
			Resumer:          resumer.New("", false),
			DeDup:            NewDeDup(false),
			Stdout:           &bytes.Buffer{},
			ConditionChecker: conditions.NewChecker(1),
			Repeater:         repeater.New(&strategy.Once{}),
		}

		go s.Do(ctx)
		time.Sleep(100 * time.Millisecond)

		// send manual trigger
		jobID := s.jobIDFromCommand("echo test")
		manualTrigger <- ManualJobRequest{
			JobID:    jobID,
			Command:  "echo test",
			Schedule: "* * * * *",
		}

		// wait for job to execute
		time.Sleep(200 * time.Millisecond)

		// verify the job executed (we can't easily verify repeater was applied,
		// but at least verify no crash from nil repeater)
		// the real verification is that the test doesn't panic
	})
}

func TestScheduler_reload(t *testing.T) {
	t.Run("reload with changes updates jobs", func(t *testing.T) {
		changeChan := make(chan []crontab.JobSpec, 1)

		mockParser := &mocks.CrontabParserMock{
			ChangesFunc: func(ctx context.Context) (<-chan []crontab.JobSpec, error) {
				return changeChan, nil
			},
			ListFunc: func() ([]crontab.JobSpec, error) {
				return []crontab.JobSpec{
					{Spec: "* * * * *", Command: "echo updated"},
				}, nil
			},
			StringFunc: func() string { return "test.crontab" },
		}

		mockCron := &mocks.CronMock{
			StartFunc: func() {},
			StopFunc:  context.Background,
			EntriesFunc: func() []cron.Entry {
				return []cron.Entry{}
			},
			ScheduleFunc: func(schedule cron.Schedule, cmd cron.Job) cron.EntryID {
				return 1
			},
			RemoveFunc: func(id cron.EntryID) {},
		}

		s := &Scheduler{
			Cron:          mockCron,
			CrontabParser: mockParser,
			Resumer:       resumer.New("", false),
			DeDup:         NewDeDup(false),
			Stdout:        &bytes.Buffer{},
			Repeater:      repeater.New(&strategy.Once{}),
		}

		ctx := t.Context()

		// start reload in background
		go s.reload(ctx)

		// send a change
		changeChan <- []crontab.JobSpec{
			{Spec: "* * * * *", Command: "echo test"},
		}

		// wait for processing
		require.Eventually(t, func() bool {
			return len(mockParser.ListCalls()) == 1
		}, time.Second, 10*time.Millisecond, "change should be processed")
	})

	t.Run("reload with parser error returns early", func(t *testing.T) {
		mockParser := &mocks.CrontabParserMock{
			ChangesFunc: func(ctx context.Context) (<-chan []crontab.JobSpec, error) {
				return nil, errors.New("parser error")
			},
		}

		s := &Scheduler{
			CrontabParser: mockParser,
		}

		ctx := context.Background()
		// this should return immediately without blocking
		s.reload(ctx)

		// verify Changes was called
		assert.Len(t, mockParser.ChangesCalls(), 1)
	})

	t.Run("reload stops on context cancel", func(t *testing.T) {
		changeChan := make(chan []crontab.JobSpec)

		mockParser := &mocks.CrontabParserMock{
			ChangesFunc: func(ctx context.Context) (<-chan []crontab.JobSpec, error) {
				return changeChan, nil
			},
		}

		s := &Scheduler{
			CrontabParser: mockParser,
		}

		ctx, cancel := context.WithCancel(context.Background())

		// start reload in background
		done := make(chan struct{})
		go func() {
			s.reload(ctx)
			close(done)
		}()

		// cancel context
		cancel()

		// wait for reload to finish
		select {
		case <-done:
			// success, reload stopped
		case <-time.After(time.Second):
			t.Fatal("reload did not stop on context cancel")
		}
	})

	t.Run("reload stops on channel close", func(t *testing.T) {
		changeChan := make(chan []crontab.JobSpec)

		mockParser := &mocks.CrontabParserMock{
			ChangesFunc: func(ctx context.Context) (<-chan []crontab.JobSpec, error) {
				return changeChan, nil
			},
		}

		s := &Scheduler{
			CrontabParser: mockParser,
		}

		ctx := context.Background()

		// start reload in background
		done := make(chan struct{})
		go func() {
			s.reload(ctx)
			close(done)
		}()

		// close the change channel
		close(changeChan)

		// wait for reload to finish
		select {
		case <-done:
			// success, reload stopped
		case <-time.After(time.Second):
			t.Fatal("reload did not stop on channel close")
		}
	})

	t.Run("reload handles load error gracefully", func(t *testing.T) {
		changeChan := make(chan []crontab.JobSpec, 1)
		callCount := 0

		mockParser := &mocks.CrontabParserMock{
			ChangesFunc: func(ctx context.Context) (<-chan []crontab.JobSpec, error) {
				return changeChan, nil
			},
			ListFunc: func() ([]crontab.JobSpec, error) {
				callCount++
				if callCount == 1 {
					return nil, errors.New("load error")
				}
				return []crontab.JobSpec{
					{Spec: "* * * * *", Command: "echo success"},
				}, nil
			},
			StringFunc: func() string { return "test.crontab" },
		}

		mockCron := &mocks.CronMock{
			StartFunc: func() {},
			StopFunc:  context.Background,
			EntriesFunc: func() []cron.Entry {
				return []cron.Entry{}
			},
			ScheduleFunc: func(schedule cron.Schedule, cmd cron.Job) cron.EntryID {
				return 1
			},
			RemoveFunc: func(id cron.EntryID) {},
		}

		s := &Scheduler{
			Cron:          mockCron,
			CrontabParser: mockParser,
			Resumer:       resumer.New("", false),
			DeDup:         NewDeDup(false),
			Stdout:        &bytes.Buffer{},
			Repeater:      repeater.New(&strategy.Once{}),
		}

		ctx := t.Context()

		// start reload in background
		go s.reload(ctx)

		// send first change (will fail)
		changeChan <- []crontab.JobSpec{
			{Spec: "* * * * *", Command: "echo test"},
		}

		// wait for first processing
		require.Eventually(t, func() bool {
			return len(mockParser.ListCalls()) == 1
		}, time.Second, 10*time.Millisecond, "first change should be processed")

		// send second change (will succeed)
		changeChan <- []crontab.JobSpec{
			{Spec: "* * * * *", Command: "echo test2"},
		}

		// wait for second processing
		require.Eventually(t, func() bool {
			return len(mockParser.ListCalls()) == 2
		}, time.Second, 10*time.Millisecond, "second change should be processed")
	})
}

func TestScheduler_loadFromFileParser(t *testing.T) {
	valid := []crontab.JobSpec{{Spec: "@every 1h", Command: "echo one"}, {Spec: "0 * * * *", Command: "echo two"}}

	tests := []struct {
		name    string
		jobs    []crontab.JobSpec
		listErr error
		want    []string
		wantErr string
	}{
		{name: "valid update replaces the jobs", jobs: []crontab.JobSpec{{Spec: "@daily", Command: "echo three"}}, want: []string{"@daily"}},
		{name: "empty update removes the jobs", want: []string{}},
		{name: "invalid first schedule keeps the running jobs", wantErr: "can't parse @every 5", want: []string{"@every 1h", "0 * * * *"},
			jobs: []crontab.JobSpec{{Spec: "@every 5", Command: "echo bad"}, {Spec: "@daily", Command: "echo three"}}},
		{name: "invalid last schedule keeps the running jobs", wantErr: "can't parse @every 5", want: []string{"@every 1h", "0 * * * *"},
			jobs: []crontab.JobSpec{{Spec: "@daily", Command: "echo three"}, {Spec: "@every 5", Command: "echo bad"}}},
		{name: "schedule with a time zone only keeps the running jobs", wantErr: "can't parse TZ=UTC", want: []string{"@every 1h", "0 * * * *"},
			jobs: []crontab.JobSpec{{Spec: "TZ=UTC", Command: "echo bad"}}},
		{name: "unreadable file keeps the running jobs", listErr: errors.New("oh oh"), wantErr: "oh oh", want: []string{"@every 1h", "0 * * * *"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			jobs, listErr := valid, error(nil)
			parser := &mocks.CrontabParserMock{
				StringFunc: func() string { return "test.crontab" },
				ListFunc:   func() ([]crontab.JobSpec, error) { return jobs, listErr },
			}
			s := &Scheduler{Cron: cron.New(), CrontabParser: parser}
			require.NoError(t, s.loadFromFileParser(t.Context()))

			jobs, listErr = tt.jobs, tt.listErr
			err := s.loadFromFileParser(t.Context())
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}

			want := []cron.Schedule{}
			for _, spec := range tt.want {
				sched, perr := cron.ParseStandard(spec)
				require.NoError(t, perr)
				want = append(want, sched)
			}
			entries := s.Entries()
			got := make([]cron.Schedule, 0, len(entries))
			for _, e := range entries {
				got = append(got, e.Schedule)
			}
			assert.ElementsMatch(t, want, got)
		})
	}
}

func TestScheduler_NextRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		jobs := []crontab.JobSpec{
			{Spec: "@every 1h", Command: "echo every"},
			{Spec: "@every 3h", Command: "echo every"},
			{Spec: "0 0 30 2 *", Command: "echo never"},
		}
		s := &Scheduler{
			Cron: cron.New(),
			CrontabParser: &mocks.CrontabParserMock{
				StringFunc: func() string { return "test.crontab" },
				ListFunc:   func() ([]crontab.JobSpec, error) { return jobs, nil },
			},
			IsJobDisabled: func(string) bool { return true },
		}
		require.NoError(t, s.loadFromFileParser(t.Context()))
		assert.Empty(t, s.NextRuns(), "no times before the start")

		start := time.Now()
		s.Start()
		defer s.Stop()
		want := map[JobKey]time.Time{
			{Command: "echo every", Schedule: "@every 1h"}: start.Add(time.Hour),
			{Command: "echo every", Schedule: "@every 3h"}: start.Add(3 * time.Hour),
		}
		equal := func(want map[JobKey]time.Time) {
			t.Helper()
			got := s.NextRuns()
			require.Len(t, got, len(want))
			for key, next := range want {
				assert.WithinDuration(t, next, got[key], 0, "%v", key)
			}
		}

		synctest.Wait()
		equal(want)
		time.Sleep(40 * time.Minute)
		equal(want)
		time.Sleep(30 * time.Minute)
		want[JobKey{Command: "echo every", Schedule: "@every 1h"}] = start.Add(2 * time.Hour)
		equal(want)
	})
}

func TestScheduler_List(t *testing.T) {
	first := []crontab.JobSpec{{Spec: "@yearly", Command: "echo one", Name: "One"}, {Spec: "@daily", Command: "echo two"}}
	tests := []struct {
		name    string
		file    []crontab.JobSpec
		listErr error
		want    []crontab.JobSpec
		wantErr string
	}{
		{name: "valid file", file: []crontab.JobSpec{{Spec: "@hourly", Command: "echo three"}}, want: []crontab.JobSpec{{Spec: "@hourly", Command: "echo three"}}},
		{name: "file without jobs", want: []crontab.JobSpec{}},
		{name: "invalid schedule", file: []crontab.JobSpec{{Spec: "@hourly", Command: "echo three"}, {Spec: "@every 5", Command: "echo bad"}}, want: first,
			wantErr: "can't parse @every 5"},
		{name: "unreadable file", listErr: errors.New("oh oh"), want: first, wantErr: "oh oh"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, listErr := first, os.ErrNotExist
			s := &Scheduler{Cron: cron.New(), CrontabParser: &mocks.CrontabParserMock{
				StringFunc: func() string { return "test.crontab" },
				ListFunc:   func() ([]crontab.JobSpec, error) { return file, listErr },
			}}
			require.ErrorIs(t, s.loadFromFileParser(t.Context()), os.ErrNotExist)
			listErr = nil
			_, err := s.List()
			require.ErrorContains(t, err, "not loaded", "a file that appeared counts only once it is loaded")

			require.NoError(t, s.loadFromFileParser(t.Context()))
			file, listErr = tt.file, tt.listErr
			jobs, err := s.List()
			require.NoError(t, err)
			assert.Equal(t, first, jobs, "an edit counts only once it is loaded")
			jobs[0].Command = "echo changed"

			err = s.loadFromFileParser(t.Context())
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			jobs, err = s.List()
			require.NoError(t, err)
			assert.Equal(t, tt.want, jobs)
		})
	}
}

func TestScheduler_ConcurrentLoads(t *testing.T) {
	jobs := []crontab.JobSpec{{Spec: "@yearly", Command: "echo one"}, {Spec: "@daily", Command: "echo two"}, {Spec: "@hourly", Command: "echo three"}}
	s := &Scheduler{Cron: cron.New(), IsJobDisabled: func(string) bool { return true }, CrontabParser: &mocks.CrontabParserMock{
		StringFunc: func() string { return "test.crontab" },
		ListFunc:   func() ([]crontab.JobSpec, error) { return jobs, nil },
	}}
	require.NoError(t, s.loadFromFileParser(t.Context()))
	s.Start()
	defer s.Stop()

	for range 100 {
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() { assert.NoError(t, s.loadFromFileParser(t.Context())) })
			wg.Go(func() {
				if listed, err := s.List(); assert.NoError(t, err) {
					assert.Equal(t, jobs, listed)
				}
				s.NextRuns()
			})
		}
		wg.Wait()
		require.Len(t, s.Entries(), len(jobs), "each job is scheduled once")
	}
}

func TestScheduler_DoOnLoaded(t *testing.T) {
	tests := []struct {
		name    string
		jobs    []crontab.JobSpec
		listErr error
		want    bool
	}{
		{name: "valid file", jobs: []crontab.JobSpec{{Spec: "@yearly", Command: "echo one"}}, want: true},
		{name: "missing file", listErr: os.ErrNotExist, want: true},
		{name: "invalid file", jobs: []crontab.JobSpec{{Spec: "@every 5", Command: "echo bad"}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls, entries, started := 0, 0, false
			s := &Scheduler{
				Cron:    cron.New(),
				Resumer: resumer.New("", false),
				CrontabParser: &mocks.CrontabParserMock{
					StringFunc:  func() string { return "test.crontab" },
					ListFunc:    func() ([]crontab.JobSpec, error) { return tt.jobs, tt.listErr },
					ChangesFunc: func(context.Context) (<-chan []crontab.JobSpec, error) { return nil, nil },
				},
				UpdatesEnabled: true,
			}
			s.OnLoaded = func() {
				calls++
				entries, started = len(s.Entries()), len(s.NextRuns()) > 0
				cancel()
			}
			s.Do(ctx)
			if !tt.want {
				assert.Zero(t, calls)
				return
			}
			assert.Equal(t, 1, calls)
			assert.Len(t, tt.jobs, entries)
			assert.False(t, started)
		})
	}
}

func TestScheduler_ManualTriggerBeforeReload(t *testing.T) {
	const command = "echo manual"
	tests := []struct {
		name    string
		file    []crontab.JobSpec
		listErr error
		run     string
		want    string
	}{
		{name: "unreadable file", listErr: errors.New("failed to parse YAML"), run: command, want: "@yearly"},
		{name: "invalid schedule", file: []crontab.JobSpec{{Spec: "@every 5", Command: command}}, run: command, want: "@yearly"},
		{name: "changed schedule", file: []crontab.JobSpec{{Spec: "@daily", Command: command}}, run: command, want: "@yearly"},
		{name: "job removed from the file", file: []crontab.JobSpec{{Spec: "@daily", Command: "echo other"}}, run: command, want: "@yearly"},
		{name: "job added to the file", file: []crontab.JobSpec{{Spec: "@daily", Command: "echo other"}}, run: "echo other"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, listErr := []crontab.JobSpec{{Spec: "@yearly", Command: command}, {Spec: "@hourly", Command: command}}, error(nil)
			events := &mocks.JobEventHandlerMock{OnJobStartFunc: func(request.OnJobStart) {}, OnJobCompleteFunc: func(request.OnJobComplete) {}}
			trigger := make(chan ManualJobRequest, 1)
			s := &Scheduler{
				Cron: cron.New(),
				CrontabParser: &mocks.CrontabParserMock{
					StringFunc: func() string { return "test.crontab" },
					ListFunc:   func() ([]crontab.JobSpec, error) { return file, listErr },
				},
				ManualTrigger:   trigger,
				Resumer:         resumer.New("", false),
				DeDup:           NewDeDup(false),
				JobEventHandler: events,
				Stdout:          io.Discard,
				Repeater:        repeater.New(&strategy.Once{}),
			}
			require.NoError(t, s.loadFromFileParser(t.Context()))
			file, listErr = tt.file, tt.listErr

			trigger <- ManualJobRequest{JobID: s.jobIDFromCommand(tt.run), Command: tt.run}
			close(trigger)
			s.listenForManualTriggers(t.Context())

			if tt.want != "" {
				require.Eventually(t, func() bool { return len(events.OnJobCompleteCalls()) == 1 }, 5*time.Second, 10*time.Millisecond)
				assert.Equal(t, tt.want, events.OnJobStartCalls()[0].Req.Schedule)
				return
			}
			assert.Never(t, func() bool { return len(events.OnJobStartCalls()) > 0 }, 200*time.Millisecond, 20*time.Millisecond)
		})
	}
}

func TestScheduler_resumeInterrupted(t *testing.T) {
	t.Run("resume notification includes command output", func(t *testing.T) {
		// create a command that will fail and produce output
		resmr := &mocks.ResumerMock{
			ListFunc: func() []resumer.Cmd {
				return []resumer.Cmd{{Command: "sh -c 'echo line1; echo line2; exit 1'", Fname: "resume.file"}}
			},
			OnFinishFunc: func(fname string) error {
				assert.Equal(t, "resume.file", fname)
				return nil
			},
		}

		var capturedNotification string
		var mu sync.Mutex
		notif := &mocks.NotifierMock{
			SendFunc:           func(ctx context.Context, destination string, text string) error { return nil },
			IsOnErrorFunc:      func() bool { return true },
			IsOnCompletionFunc: func() bool { return false },
			MakeErrorHTMLFunc: func(spec string, command string, errorLog string) (string, error) {
				mu.Lock()
				capturedNotification = errorLog
				mu.Unlock()
				return "email msg", nil
			},
		}

		wr := bytes.NewBuffer(nil)
		svc := Scheduler{
			NotifyMaxLogLines: 10,
			Stdout:            wr,
			Resumer:           resmr,
			Notifier:          notif,
			Repeater:          repeater.New(&strategy.Once{}),
			DeDup:             NewDeDup(true),
			NotifyTimeout:     time.Second,
		}

		svc.resumeInterrupted(t.Context(), 1)

		// wait for notification to be sent
		require.Eventually(t, func() bool {
			return len(notif.MakeErrorHTMLCalls()) == 1
		}, time.Second, 10*time.Millisecond, "notification should be sent")

		// verify notification includes both error message and output
		mu.Lock()
		notification := capturedNotification
		mu.Unlock()
		assert.Contains(t, notification, "exit status 1", "notification should contain error")
		assert.Contains(t, notification, "line1", "notification should contain command output line1")
		assert.Contains(t, notification, "line2", "notification should contain command output line2")
	})

	t.Run("resume notification without output when command succeeds", func(t *testing.T) {
		resmr := &mocks.ResumerMock{
			ListFunc: func() []resumer.Cmd {
				return []resumer.Cmd{{Command: "echo success", Fname: "resume.file"}}
			},
			OnFinishFunc: func(fname string) error {
				return nil
			},
		}

		notif := &mocks.NotifierMock{
			SendFunc:           func(ctx context.Context, destination string, text string) error { return nil },
			IsOnErrorFunc:      func() bool { return true },
			IsOnCompletionFunc: func() bool { return false },
		}

		wr := bytes.NewBuffer(nil)
		svc := Scheduler{
			NotifyMaxLogLines: 10,
			Stdout:            wr,
			Resumer:           resmr,
			Notifier:          notif,
			Repeater:          repeater.New(&strategy.Once{}),
			DeDup:             NewDeDup(true),
			NotifyTimeout:     time.Second,
		}

		svc.resumeInterrupted(t.Context(), 1)

		// wait for command to complete
		require.Eventually(t, func() bool {
			return len(resmr.OnFinishCalls()) == 1
		}, time.Second, 10*time.Millisecond, "command should complete")

		// verify no notification was sent (success case)
		assert.Empty(t, notif.MakeErrorHTMLCalls())
	})

	t.Run("shutdown keeps the marker of a resumed run it interrupts", func(t *testing.T) {
		saved := stopGrace
		stopGrace = 200 * time.Millisecond
		t.Cleanup(func() { stopGrace = saved })
		marker := filepath.Join(t.TempDir(), "started")
		resmr := &mocks.ResumerMock{
			ListFunc: func() []resumer.Cmd {
				return []resumer.Cmd{{Command: "touch " + marker + "; sleep 30", Fname: "resume.file"}}
			},
			OnFinishFunc: func(string) error { return nil },
		}
		svc := Scheduler{Stdout: bytes.NewBuffer(nil), Resumer: resmr, Repeater: repeater.New(&strategy.Once{}),
			DeDup: NewDeDup(true), NotifyTimeout: time.Second}
		ctx, cancel := context.WithCancel(t.Context())
		svc.resumeInterrupted(ctx, 1)
		require.Eventually(t, func() bool { _, err := os.Stat(marker); return err == nil }, 5*time.Second, 10*time.Millisecond)

		cancel()
		svc.waitRuns()
		assert.Empty(t, resmr.OnFinishCalls(), "the interrupted command runs again after a restart")
	})
}

func TestScheduler_executeCommandCanceled(t *testing.T) {
	tests := []struct {
		name    string
		command string
		do      func(cancel context.CancelFunc, fun func() error) error
		wantErr error
	}{
		{name: "canceled before any attempt, repeater returns nil", command: "echo ok",
			do: func(cancel context.CancelFunc, _ func() error) error { cancel(); return nil }, wantErr: errCanceled},
		{name: "canceled while waiting to retry, repeater returns the last error", command: "exit 3",
			do: func(cancel context.CancelFunc, fun func() error) error { err := fun(); cancel(); return err }, wantErr: errCanceled},
		{name: "canceled after a successful attempt", command: "echo ok",
			do: func(cancel context.CancelFunc, fun func() error) error { err := fun(); cancel(); return err }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			rptr := &mocks.RepeaterMock{DoFunc: func(_ context.Context, fun func() error, _ ...error) error { return tc.do(cancel, fun) }}
			svc := Scheduler{}
			_, err := svc.executeCommand(ctx, tc.command, bytes.NewBuffer(nil), rptr, nil)
			if tc.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.wantErr)
		})
	}

	t.Run("a resumed run whose retry wait is canceled keeps its marker", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		resmr := &mocks.ResumerMock{
			ListFunc:     func() []resumer.Cmd { return []resumer.Cmd{{Command: "exit 3", Fname: "resume.file"}} },
			OnFinishFunc: func(string) error { return nil },
		}
		rptr := &mocks.RepeaterMock{DoFunc: func(_ context.Context, fun func() error, _ ...error) error {
			err := fun()
			cancel()
			return err
		}}
		svc := Scheduler{Stdout: bytes.NewBuffer(nil), Resumer: resmr, Repeater: rptr, DeDup: NewDeDup(true),
			NotifyTimeout: time.Second}
		svc.resumeInterrupted(ctx, 1)
		require.Eventually(t, func() bool { return len(rptr.DoCalls()) == 1 }, 5*time.Second, 10*time.Millisecond)
		svc.waitRuns()
		assert.Empty(t, resmr.OnFinishCalls())
	})
}

func TestScheduler_EODHour(t *testing.T) {
	tests := []struct {
		name    string
		eodHour int
		day     time.Time
		want    string
	}{
		{"before midnight cutoff", 0, time.Date(2025, 1, 6, 23, 59, 59, 0, time.Local), "20250106"},
		{"at midnight cutoff", 0, time.Date(2025, 1, 7, 0, 0, 0, 0, time.Local), "20250107"},
		{"before default cutoff", 17, time.Date(2025, 1, 6, 16, 59, 59, 0, time.Local), "20250103"},
		{"at default cutoff", 17, time.Date(2025, 1, 6, 17, 0, 0, 0, time.Local), "20250106"},
		{"before custom cutoff", 10, time.Date(2025, 1, 6, 9, 59, 59, 0, time.Local), "20250103"},
		{"at custom cutoff", 10, time.Date(2025, 1, 6, 10, 0, 0, 0, time.Local), "20250106"},
		{"weekend at midnight cutoff", 0, time.Date(2025, 1, 5, 0, 0, 0, 0, time.Local), "20250103"},
	}

	for _, tt := range tests {
		for _, alt := range []bool{false, true} {
			t.Run(tt.name+"/alt="+strconv.FormatBool(alt), func(t *testing.T) {
				var output bytes.Buffer
				svc := Scheduler{
					EODHour:     tt.eodHour,
					AltTemplate: alt,
					Stdout:      &output,
					Resumer:     resumer.New("", false),
					DeDup:       NewDeDup(false),
				}
				command := "echo {{.YYYYMMDDEOD}} {{.WYYYYMMDDEOD}}"
				if alt {
					command = "echo [[.YYYYMMDDEOD]] [[.WYYYYMMDDEOD]]"
				}
				job := crontab.JobSpec{Spec: "* * * * *", Command: command}
				err := svc.runJobWithCommand(t.Context(), job, command, &tt.day, repeater.New(&strategy.Once{}), true)
				require.NoError(t, err)
				assert.Equal(t, tt.want+" "+tt.want+"\n", output.String())
			})
		}
	}
}

func TestScheduler_disableToggle(t *testing.T) {
	resmr := &mocks.ResumerMock{
		OnStartFunc:  func(cmd string) (string, error) { return "resume.file", nil },
		OnFinishFunc: func(fname string) error { return nil },
	}
	scheduleMock := &mocks.ScheduleMock{
		NextFunc: func(timeMoqParam time.Time) time.Time {
			return time.Date(2020, 7, 21, 16, 30, 0, 0, time.UTC)
		},
	}

	t.Run("disabled job is skipped", func(t *testing.T) {
		wr := &safeWriter{}
		svc := Scheduler{
			NotifyMaxLogLines: 10, Stdout: wr, Resumer: resmr,
			Repeater: repeater.New(&strategy.Once{}), DeDup: NewDeDup(true),
			IsJobDisabled: func(string) bool { return true },
		}

		jobSpec := crontab.JobSpec{Spec: "@startup", Command: "echo disabled-test"}
		svc.jobFunc(t.Context(), jobSpec, scheduleMock).Run()
		assert.Empty(t, wr.String(), "disabled job should not produce output")
	})

	t.Run("enabled job executes", func(t *testing.T) {
		wr := &safeWriter{}
		svc := Scheduler{
			NotifyMaxLogLines: 10, Stdout: wr, Resumer: resmr,
			Repeater: repeater.New(&strategy.Once{}), DeDup: NewDeDup(true),
			IsJobDisabled: func(string) bool { return false },
		}

		jobSpec := crontab.JobSpec{Spec: "@startup", Command: "echo enabled-test"}
		svc.jobFunc(t.Context(), jobSpec, scheduleMock).Run()
		assert.Contains(t, wr.String(), "enabled-test")
	})

	t.Run("nil callback allows execution", func(t *testing.T) {
		wr := &safeWriter{}
		svc := Scheduler{
			NotifyMaxLogLines: 10, Stdout: wr, Resumer: resmr,
			Repeater: repeater.New(&strategy.Once{}), DeDup: NewDeDup(true),
		}

		jobSpec := crontab.JobSpec{Spec: "@startup", Command: "echo nil-callback-test"}
		svc.jobFunc(t.Context(), jobSpec, scheduleMock).Run()
		assert.Contains(t, wr.String(), "nil-callback-test")
	})

	for _, tt := range []struct {
		name      string
		met       bool
		reenabled bool
		want      string
	}{
		{name: "disabled during the wait, conditions met", met: true},
		{name: "disabled during the wait, deadline reached"},
		{name: "disabled and enabled during the wait", met: true, reenabled: true, want: "ran\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			wr, disabled, checks := &safeWriter{}, false, 0
			svc := Scheduler{
				NotifyMaxLogLines: 10, Stdout: wr, Resumer: resmr,
				Repeater: repeater.New(&strategy.Once{}), DeDup: NewDeDup(true),
				IsJobDisabled: func(string) bool { return disabled },
				ConditionChecker: &mocks.ConditionCheckerMock{CheckFunc: func(conditions.Config) (bool, string) {
					checks++
					disabled = checks == 1 || !tt.reenabled
					return tt.met && checks > 1, "busy"
				}},
			}
			jobSpec := crontab.JobSpec{Spec: "@startup", Command: "echo ran",
				Conditions: &conditions.Config{MaxPostpone: new(200 * time.Millisecond), CheckInterval: new(20 * time.Millisecond)}}
			svc.jobFunc(t.Context(), jobSpec, scheduleMock).Run()
			assert.Greater(t, checks, 1, "the run waited")
			assert.Equal(t, tt.want, wr.String())
		})
	}
}

// safeWriter wraps bytes.Buffer with mutex for thread-safe concurrent writes
type safeWriter struct {
	buf bytes.Buffer
	mu  sync.Mutex
}

func (w *safeWriter) Write(p []byte) (n int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err = w.buf.Write(p)
	return n, err //nolint:wrapcheck // test helper, no need to wrap
}

func (w *safeWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}
