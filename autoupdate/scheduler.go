// Package autoupdate manages OS-level background scheduling and run logs for anskills auto-updates.
package autoupdate

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/xchacha20-poly1305/anskills/config"
)

// Backend identifies a system scheduling backend.
type Backend string

const (
	// BackendAuto automatically selects an appropriate scheduler backend for the host OS.
	BackendAuto Backend = "auto"
	// BackendSystemd uses systemd user units and timers on Linux.
	BackendSystemd Backend = "systemd"
	// BackendLaunchd uses macOS LaunchAgents.
	BackendLaunchd Backend = "launchd"
	// BackendCron uses the user's crontab.
	BackendCron Backend = "cron"
)

const (
	systemdServiceName = "anskills-autoupdate.service"
	systemdTimerName   = "anskills-autoupdate.timer"
	launchdLabel       = "com.anskills.autoupdate"
	cronBeginMarker    = "# BEGIN anskills-autoupdate"
	cronEndMarker      = "# END anskills-autoupdate"
	minInterval        = 5 * time.Minute
)

// CommandRunner abstracts command execution and PATH lookups for testability.
type CommandRunner interface {
	Run(ctx context.Context, stdin string, name string, args ...string) (string, error)
	LookPath(file string) (string, error)
}

// OSRunner executes commands against the host operating system.
type OSRunner struct{}

// Run executes name with args and optional stdin, returning combined stdout/stderr output.
func (OSRunner) Run(ctx context.Context, stdin string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		trimmed := strings.TrimSpace(string(out))
		if trimmed != "" {
			return string(out), fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, trimmed)
		}
		return string(out), fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return string(out), nil
}

// LookPath resolves an executable on PATH.
func (OSRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

// Scheduler configures and inspects OS-level auto-update jobs.
type Scheduler struct {
	Paths      config.Paths
	Runner     CommandRunner
	HomeDir    string
	BinaryPath string
	GOOS       string
}

// Status describes the current state of the configured auto-update job.
type Status struct {
	Enabled         bool     `json:"enabled"`
	Active          bool     `json:"active"`
	Backend         Backend  `json:"backend"`
	Interval        string   `json:"interval"`
	IncludeProjects bool     `json:"include_projects"`
	UnitPaths       []string `json:"unit_paths,omitempty"`
	LogFile         string   `json:"log_file,omitempty"`
	LastRun         string   `json:"last_run,omitempty"`
}

// RunResult summarizes the update outcome for a single skill in an auto-update run.
type RunResult struct {
	Name      string `json:"name"`
	Scope     string `json:"scope"`
	Status    string `json:"status"`
	OldCommit string `json:"old_commit,omitempty"`
	NewCommit string `json:"new_commit,omitempty"`
	Error     string `json:"error,omitempty"`
}

type runLogEntry struct {
	Timestamp string      `json:"timestamp"`
	Results   []RunResult `json:"results,omitempty"`
	Error     string      `json:"error,omitempty"`
}

// NewScheduler constructs a Scheduler populated with host defaults.
func NewScheduler(paths config.Paths) (*Scheduler, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolving user home directory: %w", err)
	}
	binPath, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolving executable path: %w", err)
	}
	return &Scheduler{
		Paths:      paths,
		Runner:     OSRunner{},
		HomeDir:    homeDir,
		BinaryPath: binPath,
		GOOS:       runtime.GOOS,
	}, nil
}

// ParseInterval parses named intervals ("hourly", "daily", "weekly") or Go durations >= 5m.
func ParseInterval(interval string) (time.Duration, error) {
	trimmed := strings.TrimSpace(interval)
	if trimmed == "" {
		return 0, errors.New("interval cannot be empty")
	}

	switch strings.ToLower(trimmed) {
	case "hourly":
		return time.Hour, nil
	case "daily":
		return 24 * time.Hour, nil
	case "weekly":
		return 7 * 24 * time.Hour, nil
	}

	duration, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, fmt.Errorf("invalid interval %q: %w", interval, err)
	}
	if duration < minInterval {
		return 0, fmt.Errorf("interval %q must be at least %s", interval, minInterval)
	}
	return duration, nil
}

// DetectBackend validates preferred or detects the best scheduler backend for the host OS.
func (s *Scheduler) DetectBackend(ctx context.Context, preferred Backend) (Backend, error) {
	if preferred != "" && preferred != BackendAuto {
		switch preferred {
		case BackendSystemd, BackendLaunchd, BackendCron:
			return preferred, nil
		default:
			return "", fmt.Errorf("unsupported scheduler backend %q", preferred)
		}
	}

	goos := s.effectiveGOOS()
	runner := s.effectiveRunner()

	switch goos {
	case "linux":
		_, err := runner.LookPath("systemctl")
		if err == nil {
			_, err := runner.Run(ctx, "", "systemctl", "--user", "show-environment")
			if err == nil {
				return BackendSystemd, nil
			}
		}
		_, err = runner.LookPath("crontab")
		if err == nil {
			return BackendCron, nil
		}
		return BackendCron, nil
	case "darwin":
		return BackendLaunchd, nil
	default:
		return BackendCron, nil
	}
}

// Enable installs and activates the scheduled auto-update job using cfg.
func (s *Scheduler) Enable(ctx context.Context, cfg config.AutoUpdateConfig) (Status, error) {
	interval, err := ParseInterval(cfg.Interval)
	if err != nil {
		return Status{}, err
	}

	backend, err := s.DetectBackend(ctx, Backend(cfg.Backend))
	if err != nil {
		return Status{}, err
	}

	binPath, err := s.effectiveBinaryPath()
	if err != nil {
		return Status{}, err
	}

	var unitPaths []string
	switch backend {
	case BackendSystemd:
		unitPaths, err = s.enableSystemd(ctx, binPath, interval)
	case BackendLaunchd:
		unitPaths, err = s.enableLaunchd(ctx, binPath, interval)
	case BackendCron:
		err = s.enableCron(ctx, binPath, cfg.Interval, interval)
	default:
		return Status{}, fmt.Errorf("unsupported scheduler backend %q", backend)
	}
	if err != nil {
		return Status{}, err
	}

	return Status{
		Enabled:         true,
		Active:          true,
		Backend:         backend,
		Interval:        cfg.Interval,
		IncludeProjects: cfg.IncludeProjects,
		UnitPaths:       unitPaths,
		LogFile:         s.Paths.LogFile,
		LastRun:         lastLogLine(s.Paths.LogFile),
	}, nil
}

// Disable stops and removes the scheduled auto-update job for the detected or preferred backend.
func (s *Scheduler) Disable(ctx context.Context, preferred Backend) error {
	backend, err := s.DetectBackend(ctx, preferred)
	if err != nil {
		return err
	}

	switch backend {
	case BackendSystemd:
		return s.disableSystemd(ctx)
	case BackendLaunchd:
		return s.disableLaunchd(ctx)
	case BackendCron:
		return s.disableCron(ctx)
	default:
		return fmt.Errorf("unsupported scheduler backend %q", backend)
	}
}

// Status inspects the current installation and runtime state of the auto-update schedule.
func (s *Scheduler) Status(ctx context.Context, cfg config.AutoUpdateConfig) (Status, error) {
	backend, err := s.DetectBackend(ctx, Backend(cfg.Backend))
	if err != nil {
		return Status{}, err
	}

	status := Status{
		Backend:         backend,
		Interval:        cfg.Interval,
		IncludeProjects: cfg.IncludeProjects,
		LogFile:         s.Paths.LogFile,
		LastRun:         lastLogLine(s.Paths.LogFile),
	}

	runner := s.effectiveRunner()

	switch backend {
	case BackendSystemd:
		servicePath, timerPath, err := s.systemdUnitPaths()
		if err != nil {
			return Status{}, err
		}
		var existing []string
		if fileExists(servicePath) {
			existing = append(existing, servicePath)
		}
		if fileExists(timerPath) {
			existing = append(existing, timerPath)
		}
		status.UnitPaths = existing
		status.Enabled = fileExists(servicePath) && fileExists(timerPath)
		if status.Enabled {
			out, err := runner.Run(ctx, "", "systemctl", "--user", "is-active", systemdTimerName)
			if err == nil && strings.TrimSpace(out) == "active" {
				status.Active = true
			}
		}
	case BackendLaunchd:
		plistPath, err := s.launchdPlistPath()
		if err != nil {
			return Status{}, err
		}
		if fileExists(plistPath) {
			status.UnitPaths = []string{plistPath}
			status.Enabled = true
			if _, err := runner.Run(ctx, "", "launchctl", "list", launchdLabel); err == nil {
				status.Active = true
			}
		}
	case BackendCron:
		out, err := s.readCrontab(ctx)
		if err != nil {
			return Status{}, err
		}
		if hasCronBlock(out) {
			status.Enabled = true
			status.Active = true
		}
	default:
		return Status{}, fmt.Errorf("unsupported scheduler backend %q", backend)
	}

	return status, nil
}

// RecordRunLog appends a timestamped JSON line describing an auto-update run to logFile.
func RecordRunLog(logFile string, results []RunResult, runErr error) error {
	if strings.TrimSpace(logFile) == "" {
		return errors.New("log file path cannot be empty")
	}

	err := os.MkdirAll(filepath.Dir(logFile), 0o755)
	if err != nil {
		return fmt.Errorf("creating log directory %s: %w", filepath.Dir(logFile), err)
	}

	entry := runLogEntry{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Results:   results,
	}
	if runErr != nil {
		entry.Error = runErr.Error()
	}

	data, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("marshaling run log entry: %w", err)
	}
	data = append(data, '\n')

	f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("opening log file %s: %w", logFile, err)
	}
	defer f.Close()

	_, err = f.Write(data)
	if err != nil {
		return fmt.Errorf("writing log file %s: %w", logFile, err)
	}
	return nil
}

// ReadLogs returns up to maxLines trailing non-empty lines from logFile.
// If logFile does not exist, it returns nil, nil.
func ReadLogs(logFile string, maxLines int) ([]string, error) {
	if strings.TrimSpace(logFile) == "" {
		return nil, nil
	}

	data, err := os.ReadFile(logFile)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading log file %s: %w", logFile, err)
	}

	var lines []string
	for line := range strings.SplitSeq(string(data), "\n") {
		trimmed := strings.TrimRight(line, "\r")
		if trimmed == "" {
			continue
		}
		lines = append(lines, trimmed)
	}

	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return lines, nil
}

func (s *Scheduler) effectiveGOOS() string {
	if s.GOOS != "" {
		return s.GOOS
	}
	return runtime.GOOS
}

func (s *Scheduler) effectiveRunner() CommandRunner {
	if s.Runner != nil {
		return s.Runner
	}
	return OSRunner{}
}

func (s *Scheduler) effectiveHomeDir() (string, error) {
	if s.HomeDir != "" {
		return s.HomeDir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving user home directory: %w", err)
	}
	return home, nil
}

func (s *Scheduler) effectiveBinaryPath() (string, error) {
	if s.BinaryPath != "" {
		return s.BinaryPath, nil
	}
	binPath, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolving executable path: %w", err)
	}
	return binPath, nil
}

func (s *Scheduler) systemdUnitPaths() (string, string, error) {
	configBase := os.Getenv("XDG_CONFIG_HOME")
	if configBase != "" {
		expanded, err := config.ExpandPath(configBase)
		if err != nil {
			return "", "", fmt.Errorf("expanding XDG_CONFIG_HOME %q: %w", configBase, err)
		}
		configBase = expanded
	} else {
		home, err := s.effectiveHomeDir()
		if err != nil {
			return "", "", err
		}
		configBase = filepath.Join(home, ".config")
	}

	unitDir := filepath.Join(configBase, "systemd", "user")
	return filepath.Join(unitDir, systemdServiceName), filepath.Join(unitDir, systemdTimerName), nil
}

func (s *Scheduler) launchdPlistPath() (string, error) {
	home, err := s.effectiveHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist"), nil
}

func (s *Scheduler) enableSystemd(ctx context.Context, binPath string, dur time.Duration) ([]string, error) {
	servicePath, timerPath, err := s.systemdUnitPaths()
	if err != nil {
		return nil, err
	}
	err = os.MkdirAll(filepath.Dir(servicePath), 0o755)
	if err != nil {
		return nil, fmt.Errorf("creating systemd user directory: %w", err)
	}

	execStart := formatSystemdExecStart(binPath)
	serviceContent := fmt.Sprintf(`[Unit]
Description=anskills automatic skill updater

[Service]
Type=oneshot
ExecStart=%s

[Install]
WantedBy=default.target
`, execStart)

	timerContent := fmt.Sprintf(`[Unit]
Description=anskills automatic skill update timer

[Timer]
OnBootSec=5m
OnUnitActiveSec=%s
Persistent=true

[Install]
WantedBy=timers.target
`, formatSystemdDuration(dur))

	err = os.WriteFile(servicePath, []byte(serviceContent), 0o644)
	if err != nil {
		return nil, fmt.Errorf("writing systemd service %s: %w", servicePath, err)
	}
	err = os.WriteFile(timerPath, []byte(timerContent), 0o644)
	if err != nil {
		return nil, fmt.Errorf("writing systemd timer %s: %w", timerPath, err)
	}

	runner := s.effectiveRunner()
	_, err = runner.Run(ctx, "", "systemctl", "--user", "daemon-reload")
	if err != nil {
		return nil, err
	}
	_, err = runner.Run(ctx, "", "systemctl", "--user", "enable", "--now", systemdTimerName)
	if err != nil {
		return nil, err
	}
	return []string{servicePath, timerPath}, nil
}

func (s *Scheduler) disableSystemd(ctx context.Context) error {
	servicePath, timerPath, err := s.systemdUnitPaths()
	if err != nil {
		return err
	}

	runner := s.effectiveRunner()
	_, _ = runner.Run(ctx, "", "systemctl", "--user", "disable", "--now", systemdTimerName)

	removed := false
	for _, path := range []string{timerPath, servicePath} {
		err := os.Remove(path)
		if err == nil {
			removed = true
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("removing systemd unit %s: %w", path, err)
		}
	}

	if removed {
		_, err := runner.Run(ctx, "", "systemctl", "--user", "daemon-reload")
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Scheduler) enableLaunchd(ctx context.Context, binPath string, dur time.Duration) ([]string, error) {
	plistPath, err := s.launchdPlistPath()
	if err != nil {
		return nil, err
	}
	err = os.MkdirAll(filepath.Dir(plistPath), 0o755)
	if err != nil {
		return nil, fmt.Errorf("creating LaunchAgents directory: %w", err)
	}

	logPath := s.Paths.LogFile
	if logPath == "" {
		home, err := s.effectiveHomeDir()
		if err != nil {
			return nil, err
		}
		logPath = filepath.Join(home, ".local", "share", "anskills", "auto-update.log")
	}
	err = os.MkdirAll(filepath.Dir(logPath), 0o755)
	if err != nil {
		return nil, fmt.Errorf("creating launchd log directory: %w", err)
	}

	plistContent, err := renderLaunchdPlist(binPath, logPath, int(dur.Seconds()))
	if err != nil {
		return nil, err
	}
	err = os.WriteFile(plistPath, []byte(plistContent), 0o644)
	if err != nil {
		return nil, fmt.Errorf("writing launchd plist %s: %w", plistPath, err)
	}

	runner := s.effectiveRunner()
	_, _ = runner.Run(ctx, "", "launchctl", "unload", plistPath)
	_, err = runner.Run(ctx, "", "launchctl", "load", "-w", plistPath)
	if err != nil {
		return nil, err
	}
	return []string{plistPath}, nil
}

func (s *Scheduler) disableLaunchd(ctx context.Context) error {
	plistPath, err := s.launchdPlistPath()
	if err != nil {
		return err
	}

	runner := s.effectiveRunner()
	_, _ = runner.Run(ctx, "", "launchctl", "unload", plistPath)

	err = os.Remove(plistPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("removing launchd plist %s: %w", plistPath, err)
	}
	return nil
}

func (s *Scheduler) enableCron(ctx context.Context, binPath string, rawInterval string, dur time.Duration) error {
	existing, err := s.readCrontab(ctx)
	if err != nil {
		return err
	}

	schedule := formatCronSchedule(rawInterval, dur)
	block := fmt.Sprintf("%s\n%s %q auto-update run --no-interactive\n%s",
		cronBeginMarker, schedule, binPath, cronEndMarker)

	updated := upsertCronBlock(existing, block)
	runner := s.effectiveRunner()
	_, err = runner.Run(ctx, updated, "crontab", "-")
	if err != nil {
		return err
	}
	return nil
}

func (s *Scheduler) disableCron(ctx context.Context) error {
	existing, err := s.readCrontab(ctx)
	if err != nil {
		return err
	}
	if !hasCronBlock(existing) {
		return nil
	}

	updated := removeCronBlock(existing)
	runner := s.effectiveRunner()
	_, err = runner.Run(ctx, updated, "crontab", "-")
	if err != nil {
		return err
	}
	return nil
}

func (s *Scheduler) readCrontab(ctx context.Context) (string, error) {
	runner := s.effectiveRunner()
	out, err := runner.Run(ctx, "", "crontab", "-l")
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", err
		}
		// crontab -l exits non-zero when the user has no crontab yet.
		lower := strings.ToLower(out + " " + err.Error())
		if strings.Contains(lower, "no crontab") || strings.TrimSpace(out) == "" {
			return "", nil
		}
		return "", err
	}
	return out, nil
}

func formatSystemdExecStart(binPath string) string {
	if strings.ContainsAny(binPath, " \t") {
		return fmt.Sprintf("%q auto-update run --no-interactive", binPath)
	}
	return binPath + " auto-update run --no-interactive"
}

func formatSystemdDuration(dur time.Duration) string {
	if dur%(24*time.Hour) == 0 {
		days := int(dur / (24 * time.Hour))
		if days >= 7 && days%7 == 0 {
			return fmt.Sprintf("%dw", days/7)
		}
		return fmt.Sprintf("%dd", days)
	}
	if dur%time.Hour == 0 {
		return fmt.Sprintf("%dh", int(dur/time.Hour))
	}
	if dur%time.Minute == 0 {
		return fmt.Sprintf("%dm", int(dur/time.Minute))
	}
	return dur.String()
}

func renderLaunchdPlist(binPath, logPath string, intervalSeconds int) (string, error) {
	escBin, err := xmlEscape(binPath)
	if err != nil {
		return "", err
	}
	escLog, err := xmlEscape(logPath)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>auto-update</string>
		<string>run</string>
		<string>--no-interactive</string>
	</array>
	<key>StartInterval</key>
	<integer>%s</integer>
	<key>StandardOutPath</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
</dict>
</plist>
`, launchdLabel, escBin, strconv.Itoa(intervalSeconds), escLog, escLog), nil
}

func xmlEscape(s string) (string, error) {
	var buf bytes.Buffer
	err := xml.EscapeText(&buf, []byte(s))
	if err != nil {
		return "", err
	}
	return buf.String(), nil
}

func formatCronSchedule(rawInterval string, duration time.Duration) string {
	switch strings.ToLower(strings.TrimSpace(rawInterval)) {
	case "hourly":
		return "0 * * * *"
	case "daily":
		return "0 4 * * *"
	case "weekly":
		return "0 4 * * 0"
	}

	if duration == time.Hour {
		return "0 * * * *"
	}
	if duration == 24*time.Hour {
		return "0 4 * * *"
	}
	if duration == 7*24*time.Hour {
		return "0 4 * * 0"
	}

	if duration < time.Hour {
		mins := max(int(duration/time.Minute), 1)
		return fmt.Sprintf("*/%d * * * *", mins)
	}
	if duration < 24*time.Hour {
		hours := max(int(duration/time.Hour), 1)
		return fmt.Sprintf("0 */%d * * *", hours)
	}
	days := min(max(int(duration/(24*time.Hour)), 1), 31)
	return fmt.Sprintf("0 4 */%d * *", days)
}

func hasCronBlock(crontab string) bool {
	inBlock := false
	for line := range strings.SplitSeq(crontab, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == cronBeginMarker {
			inBlock = true
		} else if trimmed == cronEndMarker && inBlock {
			return true
		}
	}
	return false
}

func upsertCronBlock(existing, block string) string {
	cleaned := strings.TrimRight(removeCronBlock(existing), "\n")
	if cleaned == "" {
		return block + "\n"
	}
	return cleaned + "\n" + block + "\n"
}

func removeCronBlock(existing string) string {
	var kept []string
	inBlock := false
	for line := range strings.SplitSeq(strings.ReplaceAll(existing, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == cronBeginMarker {
			inBlock = true
			continue
		}
		if trimmed == cronEndMarker && inBlock {
			inBlock = false
			continue
		}
		if !inBlock {
			kept = append(kept, line)
		}
	}

	// Trim trailing blank lines left over from splitting/removal.
	for len(kept) > 0 && kept[len(kept)-1] == "" {
		kept = kept[:len(kept)-1]
	}
	if len(kept) == 0 {
		return ""
	}
	return strings.Join(kept, "\n") + "\n"
}

func lastLogLine(logFile string) string {
	lines, err := ReadLogs(logFile, 1)
	if err != nil || len(lines) == 0 {
		return ""
	}
	return lines[0]
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
