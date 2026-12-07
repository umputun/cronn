package main

import (
	"context"
	"net"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/natefinch/lumberjack.v2"
)

func Test_listenerMultipathTCPOff(t *testing.T) {
	// regression: go install of a tagged version ignores go.mod godebug lines and left MPTCP on
	assert.False(t, (&net.ListenConfig{}).MultipathTCP())
}

func Test_makeHostName(t *testing.T) {
	opts.Notify.HostName = "test"
	assert.Equal(t, "test", makeHostName())

	opts.Notify.HostName = ""
	exp, err := os.Hostname()
	require.NoError(t, err)
	assert.Equal(t, exp, makeHostName())
}

func Test_makeNotifier(t *testing.T) {
	opts.Notify.EnabledCompletion, opts.Notify.EnabledError = false, false
	opts.Notify.FromEmail = ""
	opts.Notify.ToEmails = []string{"test@example.com"}
	assert.Nil(t, makeNotifier())

	opts.Notify.EnabledCompletion = true
	notif := makeNotifier()
	require.NotNil(t, notif)
	assert.Equal(t, "cronn@"+makeHostName(), opts.Notify.FromEmail,
		"side effect of creating notifier with empty From "+
			"is setting the From based on hostname")
}

func Test_setupLogsWithLogsDisabled(t *testing.T) {
	opts.Log.Enabled = false
	assert.Equal(t, os.Stdout, setupLogs())
}

func Test_setupLogsToFile(t *testing.T) {
	tmpfile, err := os.CreateTemp("", "")
	require.NoError(t, err)

	opts.Log.Enabled = true
	opts.Log.Filename = tmpfile.Name()
	opts.Log.MaxSize = 100
	opts.Log.MaxBackups = 7
	opts.Log.MaxAge = 0
	opts.Log.EnabledCompress = false

	out := setupLogs()
	assert.IsType(t, &lumberjack.Logger{}, out)

	logger := out.(*lumberjack.Logger)
	assert.Equal(t, tmpfile.Name(), logger.Filename)
	assert.Equal(t, 100, logger.MaxSize)
	assert.Equal(t, 7, logger.MaxBackups)
	assert.Equal(t, 0, logger.MaxAge)
	assert.False(t, logger.Compress)
}

func Test_validateBaseURL(t *testing.T) {
	tests := []struct{ name, input, want string }{
		{"empty string", "", ""},
		{"root path", "/", ""},
		{"path without trailing slash", "/cronn", "/cronn"},
		{"path with trailing slash", "/cronn/", "/cronn"},
		{"multi-segment path", "/app/cronn", "/app/cronn"},
		{"multi-segment with trailing slash", "/app/cronn/", "/app/cronn"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, validateBaseURL(tt.input))
		})
	}
}

func Test_validateEODHour(t *testing.T) {
	tests := []struct {
		name string
		hour int
		err  string
	}{
		{name: "negative", hour: -1, err: "end-of-day hour must be between 0 and 23, got -1"},
		{name: "midnight", hour: 0},
		{name: "default", hour: 17},
		{name: "last hour", hour: 23},
		{name: "out of range", hour: 24, err: "end-of-day hour must be between 0 and 23, got 24"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateEODHour(tt.hour)
			if tt.err != "" {
				require.EqualError(t, err, tt.err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func Test_resolveHostname(t *testing.T) {
	assert.Equal(t, "test-host", resolveHostname("test-host"))

	exp, err := os.Hostname()
	require.NoError(t, err)
	assert.Equal(t, exp, resolveHostname(""))
}

func TestSignals_TerminateAfterUnreadHup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows delivers no SIGHUP or SIGTERM to a process")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hupCh := signals(cancel)
	self, err := os.FindProcess(os.Getpid())
	require.NoError(t, err)

	require.NoError(t, self.Signal(syscall.SIGHUP))
	require.Eventually(t, func() bool { return len(hupCh) == 1 }, 5*time.Second, 10*time.Millisecond, "first SIGHUP queued")
	require.NoError(t, self.Signal(syscall.SIGHUP))
	require.NoError(t, self.Signal(syscall.SIGTERM))
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("SIGTERM after an unread SIGHUP did not cancel")
	}
	assert.Len(t, hupCh, 1, "an unread reload request is kept once")
}
