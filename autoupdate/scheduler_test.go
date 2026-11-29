package autoupdate

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	"github.com/xchacha20-poly1305/anskills/config"
)

type SchedulerSuite struct {
	suite.Suite
}

func TestSchedulerSuite(t *testing.T) {
	suite.Run(t, new(SchedulerSuite))
}

type recordedCall struct {
	stdin string
	name  string
	args  []string
}

type mockRunner struct {
	lookPathErr map[string]error
	calls       []recordedCall
	runFn       func(ctx context.Context, stdin string, name string, args ...string) (string, error)
}

func (m *mockRunner) LookPath(file string) (string, error) {
	if err, loaded := m.lookPathErr[file]; loaded {
		return "", err
	}
	return "/usr/bin/" + file, nil
}

func (m *mockRunner) Run(ctx context.Context, stdin string, name string, args ...string) (string, error) {
	m.calls = append(m.calls, recordedCall{
		stdin: stdin,
		name:  name,
		args:  append([]string(nil), args...),
	})
	if m.runFn != nil {
		return m.runFn(ctx, stdin, name, args...)
	}
	return "", nil
}

func (s *SchedulerSuite) newTestScheduler(goos string, runner CommandRunner) (*Scheduler, string) {
	s.T().Helper()
	s.T().Setenv("XDG_CONFIG_HOME", "")
	tmp := s.T().TempDir()
	dataDir := filepath.Join(tmp, "data")
	sched := &Scheduler{
		Paths: config.Paths{
			ConfigFile: filepath.Join(tmp, ".config", "anskills", "config.json"),
			DataDir:    dataDir,
			StoreDir:   filepath.Join(dataDir, "store"),
			StateFile:  filepath.Join(dataDir, "state.json"),
			LogFile:    filepath.Join(dataDir, "auto-update.log"),
		},
		Runner:     runner,
		HomeDir:    tmp,
		BinaryPath: "/usr/local/bin/anskills",
		GOOS:       goos,
	}
	return sched, tmp
}

func (s *SchedulerSuite) TestParseInterval() {
	tests := []struct {
		input   string
		want    time.Duration
		wantErr bool
	}{
		{input: "hourly", want: time.Hour},
		{input: "DAILY", want: 24 * time.Hour},
		{input: " weekly ", want: 7 * 24 * time.Hour},
		{input: "12h", want: 12 * time.Hour},
		{input: "30m", want: 30 * time.Minute},
		{input: "5m", want: 5 * time.Minute},
		{input: "4m59s", wantErr: true},
		{input: "1m", wantErr: true},
		{input: "", wantErr: true},
		{input: "   ", wantErr: true},
		{input: "sometimes", wantErr: true},
	}

	for _, tt := range tests {
		got, err := ParseInterval(tt.input)
		if tt.wantErr {
			s.Error(err, "ParseInterval(%q)", tt.input)
			continue
		}
		s.Require().NoError(err, "ParseInterval(%q)", tt.input)
		s.Equal(tt.want, got, "ParseInterval(%q)", tt.input)
	}
}

func (s *SchedulerSuite) TestDetectBackend() {
	s.Run("explicit preferred backend", func() {
		sched, _ := s.newTestScheduler("linux", &mockRunner{})
		got, err := sched.DetectBackend(s.T().Context(), BackendCron)
		s.Require().NoError(err)
		s.Equal(BackendCron, got)
	})

	s.Run("invalid preferred backend", func() {
		sched, _ := s.newTestScheduler("linux", &mockRunner{})
		_, err := sched.DetectBackend(s.T().Context(), Backend("bogus"))
		s.Error(err)
	})

	s.Run("linux prefers systemd when user bus active", func() {
		runner := &mockRunner{
			runFn: func(_ context.Context, _ string, name string, args ...string) (string, error) {
				if name == "systemctl" && len(args) == 2 && args[0] == "--user" && args[1] == "show-environment" {
					return "HOME=/tmp\n", nil
				}
				return "", errors.New("unexpected command")
			},
		}
		sched, _ := s.newTestScheduler("linux", runner)
		got, err := sched.DetectBackend(s.T().Context(), BackendAuto)
		s.Require().NoError(err)
		s.Equal(BackendSystemd, got)
	})

	s.Run("linux falls back to cron when systemctl unavailable or inactive", func() {
		runner := &mockRunner{
			runFn: func(_ context.Context, _ string, name string, args ...string) (string, error) {
				if name == "systemctl" {
					return "", errors.New("Failed to connect to bus")
				}
				return "", nil
			},
		}
		sched, _ := s.newTestScheduler("linux", runner)
		got, err := sched.DetectBackend(s.T().Context(), BackendAuto)
		s.Require().NoError(err)
		s.Equal(BackendCron, got)

		runner2 := &mockRunner{
			lookPathErr: map[string]error{"systemctl": exec.ErrNotFound},
		}
		sched2, _ := s.newTestScheduler("linux", runner2)
		got2, err2 := sched2.DetectBackend(s.T().Context(), BackendAuto)
		s.Require().NoError(err2)
		s.Equal(BackendCron, got2)
	})

	s.Run("darwin selects launchd", func() {
		sched, _ := s.newTestScheduler("darwin", &mockRunner{})
		got, err := sched.DetectBackend(s.T().Context(), BackendAuto)
		s.Require().NoError(err)
		s.Equal(BackendLaunchd, got)
	})
}

func (s *SchedulerSuite) TestSystemdLifecycle() {
	active := false
	runner := &mockRunner{}
	runner.runFn = func(_ context.Context, _ string, name string, args ...string) (string, error) {
		if name != "systemctl" {
			return "", errors.New("unexpected command")
		}
		joined := strings.Join(args, " ")
		switch joined {
		case "--user show-environment":
			return "PATH=/usr/bin", nil
		case "--user daemon-reload":
			return "", nil
		case "--user enable --now anskills-autoupdate.timer":
			active = true
			return "", nil
		case "--user disable --now anskills-autoupdate.timer":
			active = false
			return "", nil
		case "--user is-active anskills-autoupdate.timer":
			if active {
				return "active\n", nil
			}
			return "inactive\n", errors.New("exit status 3")
		default:
			return "", errors.New("unexpected systemctl args: " + joined)
		}
	}

	sched, home := s.newTestScheduler("linux", runner)
	cfg := config.AutoUpdateConfig{
		Enabled:         true,
		Interval:        "12h",
		IncludeProjects: true,
		Backend:         "auto",
	}

	st, err := sched.Enable(s.T().Context(), cfg)
	s.Require().NoError(err)
	s.True(st.Enabled)
	s.True(st.Active)
	s.Equal(BackendSystemd, st.Backend)
	s.True(st.IncludeProjects)

	servicePath := filepath.Join(home, ".config", "systemd", "user", systemdServiceName)
	timerPath := filepath.Join(home, ".config", "systemd", "user", systemdTimerName)

	serviceData, err := os.ReadFile(servicePath)
	s.Require().NoError(err)
	s.Contains(string(serviceData), "ExecStart=/usr/local/bin/anskills auto-update run --no-interactive")

	timerData, err := os.ReadFile(timerPath)
	s.Require().NoError(err)
	s.Contains(string(timerData), "OnUnitActiveSec=12h")
	s.Contains(string(timerData), "Persistent=true")

	status, err := sched.Status(s.T().Context(), cfg)
	s.Require().NoError(err)
	s.True(status.Enabled)
	s.True(status.Active)
	s.Len(status.UnitPaths, 2)

	s.Require().NoError(sched.Disable(s.T().Context(), BackendAuto))
	s.False(fileExists(servicePath))
	s.False(fileExists(timerPath))

	statusAfter, err := sched.Status(s.T().Context(), cfg)
	s.Require().NoError(err)
	s.False(statusAfter.Enabled)
	s.False(statusAfter.Active)
}

func (s *SchedulerSuite) TestLaunchdLifecycle() {
	loaded := false
	runner := &mockRunner{}
	runner.runFn = func(_ context.Context, _ string, name string, args ...string) (string, error) {
		if name != "launchctl" {
			return "", errors.New("unexpected command")
		}
		if len(args) >= 1 && args[0] == "unload" {
			if !loaded {
				return "Could not find specified service", errors.New("exit status 113")
			}
			loaded = false
			return "", nil
		}
		if len(args) >= 2 && args[0] == "load" && args[1] == "-w" {
			loaded = true
			return "", nil
		}
		if len(args) == 2 && args[0] == "list" && args[1] == launchdLabel {
			if !loaded {
				return "", errors.New("not loaded")
			}
			return "123 0 com.anskills.autoupdate", nil
		}
		return "", errors.New("unexpected launchctl call")
	}

	sched, home := s.newTestScheduler("darwin", runner)
	cfg := config.AutoUpdateConfig{
		Enabled:  true,
		Interval: "daily",
		Backend:  "auto",
	}

	st, err := sched.Enable(s.T().Context(), cfg)
	s.Require().NoError(err)
	s.True(st.Enabled)
	s.True(st.Active)
	s.Equal(BackendLaunchd, st.Backend)

	plistPath := filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist")
	plistData, err := os.ReadFile(plistPath)
	s.Require().NoError(err)
	content := string(plistData)
	for _, want := range []string{
		"<string>com.anskills.autoupdate</string>",
		"<string>/usr/local/bin/anskills</string>",
		"<string>auto-update</string>",
		"<string>run</string>",
		"<string>--no-interactive</string>",
		"<integer>86400</integer>",
		sched.Paths.LogFile,
	} {
		s.Contains(content, want)
	}

	status, err := sched.Status(s.T().Context(), cfg)
	s.Require().NoError(err)
	s.True(status.Enabled)
	s.True(status.Active)
	s.Len(status.UnitPaths, 1)

	s.Require().NoError(sched.Disable(s.T().Context(), BackendLaunchd))
	s.False(fileExists(plistPath))

	statusAfter, err := sched.Status(s.T().Context(), cfg)
	s.Require().NoError(err)
	s.False(statusAfter.Enabled)
	s.False(statusAfter.Active)
}

func (s *SchedulerSuite) TestCronLifecycleAndIdempotency() {
	crontabContent := "MAILTO=user@example.com\n15 2 * * * /usr/bin/backup.sh\n"
	hasCrontab := true

	runner := &mockRunner{}
	runner.runFn = func(_ context.Context, stdin string, name string, args ...string) (string, error) {
		if name != "crontab" || len(args) != 1 {
			return "", errors.New("unexpected command")
		}
		switch args[0] {
		case "-l":
			if !hasCrontab {
				return "", errors.New("no crontab for testuser")
			}
			return crontabContent, nil
		case "-":
			hasCrontab = true
			crontabContent = stdin
			return "", nil
		default:
			return "", errors.New("unexpected crontab arg")
		}
	}

	sched, _ := s.newTestScheduler("linux", runner)

	// Enable hourly.
	cfgHourly := config.AutoUpdateConfig{Enabled: true, Interval: "hourly", Backend: "cron"}
	st, err := sched.Enable(s.T().Context(), cfgHourly)
	s.Require().NoError(err)
	s.True(st.Enabled)
	s.True(st.Active)
	s.Equal(BackendCron, st.Backend)
	s.Contains(crontabContent, "15 2 * * * /usr/bin/backup.sh")
	s.Contains(crontabContent, `0 * * * * "/usr/local/bin/anskills" auto-update run --no-interactive`)

	// Idempotent update to 30m should replace existing block rather than duplicating.
	cfg30m := config.AutoUpdateConfig{Enabled: true, Interval: "30m", Backend: "cron"}
	_, err = sched.Enable(s.T().Context(), cfg30m)
	s.Require().NoError(err)
	s.Equal(1, strings.Count(crontabContent, cronBeginMarker))
	s.Contains(crontabContent, `*/30 * * * * "/usr/local/bin/anskills" auto-update run --no-interactive`)
	s.Contains(crontabContent, "MAILTO=user@example.com")

	status, err := sched.Status(s.T().Context(), cfg30m)
	s.Require().NoError(err)
	s.True(status.Enabled)
	s.True(status.Active)

	// Disable should remove only our fenced block and keep user's lines.
	s.Require().NoError(sched.Disable(s.T().Context(), BackendCron))
	s.NotContains(crontabContent, cronBeginMarker)
	s.NotContains(crontabContent, "anskills")
	s.Contains(crontabContent, "15 2 * * * /usr/bin/backup.sh")

	// Empty crontab on initial Enable should work smoothly.
	hasCrontab = false
	crontabContent = ""
	cfgWeekly := config.AutoUpdateConfig{Enabled: true, Interval: "weekly", Backend: "cron"}
	_, err = sched.Enable(s.T().Context(), cfgWeekly)
	s.Require().NoError(err)
	s.Contains(crontabContent, `0 4 * * 0 "/usr/local/bin/anskills" auto-update run --no-interactive`)
}

func (s *SchedulerSuite) TestRecordRunLogAndReadLogs() {
	tmp := s.T().TempDir()
	logFile := filepath.Join(tmp, "logs", "auto-update.log")

	// Missing file returns empty slice without error.
	lines, err := ReadLogs(logFile, 10)
	s.Require().NoError(err)
	s.Empty(lines)

	s.Require().NoError(RecordRunLog(logFile, []RunResult{
		{Name: "go", Scope: "global", Status: "updated", OldCommit: "abc", NewCommit: "def"},
	}, nil))
	s.Require().NoError(RecordRunLog(logFile, []RunResult{
		{Name: "rust", Scope: "project", Status: "unchanged"},
	}, nil))
	s.Require().NoError(RecordRunLog(logFile, nil, errors.New("network unreachable")))

	allLines, err := ReadLogs(logFile, 0)
	s.Require().NoError(err)
	s.Len(allLines, 3)

	lastTwo, err := ReadLogs(logFile, 2)
	s.Require().NoError(err)
	s.Require().Len(lastTwo, 2)

	var parsed runLogEntry
	s.Require().NoError(json.Unmarshal([]byte(lastTwo[1]), &parsed))
	s.Equal("network unreachable", parsed.Error)
	s.NotEmpty(parsed.Timestamp)
}
