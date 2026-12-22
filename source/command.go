package source

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// CommandMode determines how a command source's output is captured into a
// staging directory for skill discovery.
type CommandMode string

const (
	// CommandModeDir runs the command with cwd set to a temp staging directory,
	// substitutes {dir} and exports ANSKILLS_DIR, and recursively discovers SKILL.md
	// files (falling back to extracting .zip archives if no SKILL.md is found).
	CommandModeDir CommandMode = "dir"
	// CommandModeStdout captures the command's stdout as a single SKILL.md file.
	CommandModeStdout CommandMode = "stdout"
	// CommandModeHome isolates HOME and CLAUDE_CONFIG_DIR to the temp staging
	// directory in addition to CommandModeDir behavior.
	CommandModeHome CommandMode = "home"

	// DefaultCommandTimeout is the default execution timeout for command sources.
	DefaultCommandTimeout = 2 * time.Minute

	maxCommandErrorOutput = 4096
	maxExtractedArchive   = 64 << 20 // 64 MiB per archive safety limit
	maxExtractedFiles     = 4096
)

// CommandSpec describes a CLI command that generates or installs skills.
type CommandSpec struct {
	Shell   string            `json:"shell,omitempty"`
	Argv    []string          `json:"argv,omitempty"`
	Mode    CommandMode       `json:"mode,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Timeout string            `json:"timeout,omitempty"`
}

// Validate checks that the command specification is well-formed.
func (s CommandSpec) Validate() error {
	hasShell := strings.TrimSpace(s.Shell) != ""
	hasArgv := len(s.Argv) > 0

	if hasShell && hasArgv {
		return errors.New("command spec cannot set both shell and argv")
	}
	if !hasShell && !hasArgv {
		return errors.New("command spec requires either a shell command or argv")
	}
	if hasArgv && strings.TrimSpace(s.Argv[0]) == "" {
		return errors.New("command executable name must not be empty")
	}

	switch s.Mode {
	case "", CommandModeDir, CommandModeStdout, CommandModeHome:
	default:
		return fmt.Errorf("unsupported command mode %q (supported: dir, stdout, home)", s.Mode)
	}

	if _, err := s.ParsedTimeout(); err != nil {
		return err
	}

	for key := range s.Env {
		if key == "" || strings.Contains(key, "=") {
			return fmt.Errorf("invalid environment variable name %q", key)
		}
	}

	return nil
}

// NormalizedMode returns the effective capture mode, defaulting to CommandModeDir.
func (s CommandSpec) NormalizedMode() CommandMode {
	return cmp.Or(s.Mode, CommandModeDir)
}

// ParsedTimeout parses s.Timeout, returning DefaultCommandTimeout when empty.
func (s CommandSpec) ParsedTimeout() (time.Duration, error) {
	raw := strings.TrimSpace(s.Timeout)
	if raw == "" {
		return DefaultCommandTimeout, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid command timeout %q: %w", raw, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("command timeout must be positive: %s", raw)
	}
	return d, nil
}

// Normalized returns a cleaned copy of s with default mode applied and cloned collections.
func (s CommandSpec) Normalized() CommandSpec {
	out := CommandSpec{
		Shell:   strings.TrimSpace(s.Shell),
		Argv:    slices.Clone(s.Argv),
		Mode:    s.NormalizedMode(),
		Timeout: strings.TrimSpace(s.Timeout),
	}
	if len(s.Env) > 0 {
		out.Env = maps.Clone(s.Env)
	}
	return out
}

// DisplayName returns a concise human-readable representation of the command.
func (s CommandSpec) DisplayName() string {
	if trimmed := strings.TrimSpace(s.Shell); trimmed != "" {
		return trimmed
	}
	if len(s.Argv) == 0 {
		return ""
	}
	parts := make([]string, len(s.Argv))
	for i, arg := range s.Argv {
		parts[i] = formatDisplayArg(arg)
	}
	return strings.Join(parts, " ")
}

// CanonicalKey returns a deterministic key identifying the command execution
// parameters for grouping multiple skills installed from the same command.
func (s CommandSpec) CanonicalKey() string {
	norm := s.Normalized()
	type envPair struct {
		K string `json:"k"`
		V string `json:"v"`
	}
	var envPairs []envPair
	if len(norm.Env) > 0 {
		keys := slices.Sorted(maps.Keys(norm.Env))
		envPairs = make([]envPair, 0, len(keys))
		for _, k := range keys {
			envPairs = append(envPairs, envPair{K: k, V: norm.Env[k]})
		}
	}
	payload := struct {
		Shell   string      `json:"shell,omitempty"`
		Argv    []string    `json:"argv,omitempty"`
		Mode    CommandMode `json:"mode"`
		Env     []envPair   `json:"env,omitempty"`
		Timeout string      `json:"timeout,omitempty"`
	}{
		Shell:   norm.Shell,
		Argv:    norm.Argv,
		Mode:    norm.Mode,
		Env:     envPairs,
		Timeout: norm.Timeout,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Sprintf("%s|%s|%q|%s", norm.Mode, norm.Shell, norm.Argv, norm.Timeout)
	}
	return string(data)
}

// Spec converts the command specification into a source.Spec for reporting.
func (s CommandSpec) Spec() Spec {
	display := s.DisplayName()
	return Spec{
		Provider: "command",
		Repo:     display,
		CloneURL: display,
	}
}

// CommandSession represents a temporary staging directory populated by running
// a CommandSpec. It implements discover.RepoReader.
type CommandSession struct {
	dir  string
	spec CommandSpec
}

// Dir returns the temporary staging directory path.
func (s *CommandSession) Dir() string {
	return s.dir
}

// Command returns the normalized CommandSpec that produced this session.
func (s *CommandSession) Command() CommandSpec {
	return s.spec
}

// Close removes the temporary staging directory.
func (s *CommandSession) Close() error {
	if s == nil || s.dir == "" {
		return nil
	}
	dir := s.dir
	s.dir = ""
	return os.RemoveAll(dir)
}

// RunCommand executes spec in an isolated temporary staging directory and
// returns a CommandSession ready for skill discovery.
func RunCommand(ctx context.Context, spec CommandSpec, verbose io.Writer) (*CommandSession, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	norm := spec.Normalized()

	stagingDir, err := os.MkdirTemp("", "anskills-cmd-*")
	if err != nil {
		return nil, fmt.Errorf("creating command staging directory: %w", err)
	}

	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			_ = os.RemoveAll(stagingDir)
		}
	}()

	timeout, err := norm.ParsedTimeout()
	if err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := buildExecCmd(runCtx, norm, stagingDir)
	cmd.Dir = stagingDir
	cmd.Env = buildCommandEnv(norm, stagingDir)

	if verbose != nil {
		fmt.Fprintf(verbose, "+ [command:%s] %s\n", norm.Mode, norm.DisplayName())
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	switch norm.Mode {
	case CommandModeStdout:
		cmd.Stdout = &stdoutBuf
		if verbose != nil {
			cmd.Stderr = io.MultiWriter(&stderrBuf, verbose)
		} else {
			cmd.Stderr = &stderrBuf
		}
	default:
		if verbose != nil {
			cmd.Stdout = io.MultiWriter(&stdoutBuf, verbose)
			cmd.Stderr = io.MultiWriter(&stderrBuf, verbose)
		} else {
			cmd.Stdout = &stdoutBuf
			cmd.Stderr = &stderrBuf
		}
	}

	if err := cmd.Run(); err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("command %q timed out after %s", norm.DisplayName(), timeout)
		}
		detail := formatCommandFailureOutput(stderrBuf.String(), stdoutBuf.String())
		if detail != "" {
			return nil, fmt.Errorf("command %q failed: %w\n%s", norm.DisplayName(), err, detail)
		}
		return nil, fmt.Errorf("command %q failed: %w", norm.DisplayName(), err)
	}

	switch norm.Mode {
	case CommandModeStdout:
		content := stdoutBuf.Bytes()
		if len(bytes.TrimSpace(content)) == 0 {
			return nil, fmt.Errorf("command %q produced empty stdout", norm.DisplayName())
		}
		skillPath := filepath.Join(stagingDir, "SKILL.md")
		if err := os.WriteFile(skillPath, content, 0o644); err != nil {
			return nil, fmt.Errorf("writing captured SKILL.md: %w", err)
		}
	case CommandModeDir, CommandModeHome:
		hasSkill, err := stagingHasSkillMD(stagingDir)
		if err != nil {
			return nil, err
		}
		if !hasSkill {
			if err := extractZipArchivesFallback(stagingDir); err != nil {
				return nil, err
			}
		}
	}

	cleanupOnErr = false
	return &CommandSession{
		dir:  stagingDir,
		spec: norm,
	}, nil
}

// ListTree walks the staging directory and returns slash-separated relative file
// paths. Symlinks whose resolved targets point inside the staging directory are
// skipped so tools that write a canonical skill directory plus a symlinked copy
// (e.g. .agents/skills/<name> and .claude/skills/<name>) are discovered once.
func (s *CommandSession) ListTree(ctx context.Context) ([]string, error) {
	if s == nil || s.dir == "" {
		return nil, errors.New("command session is closed")
	}
	files, err := listDirTree(ctx, s.dir)
	if err != nil {
		return nil, fmt.Errorf("walking command staging directory: %w", err)
	}
	return files, nil
}

// ReadFiles reads the requested relative paths from the staging directory.
func (s *CommandSession) ReadFiles(ctx context.Context, paths []string) (map[string][]byte, error) {
	if s == nil || s.dir == "" {
		return nil, errors.New("command session is closed")
	}
	return readDirFiles(ctx, s.dir, paths, false)
}

func listDirTree(ctx context.Context, rootDir string) ([]string, error) {
	rootReal, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		rootReal = filepath.Clean(rootDir)
	}

	visitedRealDirs := map[string]bool{
		rootReal: true,
	}

	var files []string
	var walkDir func(absDir, relPrefix string) error

	walkDir = func(absDir, relPrefix string) error {
		if err := ctx.Err(); err != nil {
			return err
		}

		entries, err := os.ReadDir(absDir)
		if err != nil {
			return err
		}

		// Process real entries before symlinks so canonical directories win
		// over symlinks pointing to them.
		var realEntries, linkEntries []fs.DirEntry
		for _, entry := range entries {
			if entry.Name() == ".git" {
				continue
			}
			if entry.Type()&fs.ModeSymlink != 0 {
				linkEntries = append(linkEntries, entry)
			} else {
				realEntries = append(realEntries, entry)
			}
		}

		for _, entry := range realEntries {
			absPath := filepath.Join(absDir, entry.Name())
			relPath := entry.Name()
			if relPrefix != "" {
				relPath = relPrefix + "/" + entry.Name()
			}
			if entry.IsDir() {
				if realPath, evalErr := filepath.EvalSymlinks(absPath); evalErr == nil {
					visitedRealDirs[realPath] = true
				}
				if err := walkDir(absPath, relPath); err != nil {
					return err
				}
				continue
			}
			files = append(files, relPath)
		}

		for _, entry := range linkEntries {
			absPath := filepath.Join(absDir, entry.Name())
			relPath := entry.Name()
			if relPrefix != "" {
				relPath = relPrefix + "/" + entry.Name()
			}
			realPath, evalErr := filepath.EvalSymlinks(absPath)
			if evalErr != nil {
				// Ignore dangling symlinks.
				continue
			}
			// Skip symlinks pointing inside rootDir to avoid duplicate skill discovery.
			if isPathWithin(realPath, rootReal) {
				continue
			}
			info, statErr := os.Stat(realPath)
			if statErr != nil {
				continue
			}
			if info.IsDir() {
				if visitedRealDirs[realPath] {
					continue
				}
				visitedRealDirs[realPath] = true
				if err := walkDir(absPath, relPath); err != nil {
					return err
				}
				continue
			}
			files = append(files, relPath)
		}

		return nil
	}

	if err := walkDir(rootDir, ""); err != nil {
		return nil, err
	}

	slices.Sort(files)
	return files, nil
}

func readDirFiles(ctx context.Context, rootDir string, paths []string, ignoreMissing bool) (map[string][]byte, error) {
	out := make(map[string][]byte, len(paths))
	for _, raw := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cleanRel := path.Clean(strings.ReplaceAll(raw, "\\", "/"))
		if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") || strings.HasPrefix(cleanRel, "/") {
			return nil, fmt.Errorf("invalid file path %q", raw)
		}
		absPath := filepath.Join(rootDir, filepath.FromSlash(cleanRel))
		data, err := os.ReadFile(absPath)
		if err != nil {
			if ignoreMissing && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("reading file %q: %w", raw, err)
		}
		out[raw] = data
	}
	return out, nil
}

func buildExecCmd(ctx context.Context, spec CommandSpec, stagingDir string) *exec.Cmd {
	if spec.Shell != "" {
		expanded := strings.ReplaceAll(spec.Shell, "{dir}", quoteForShell(stagingDir))
		if runtime.GOOS == "windows" {
			return exec.CommandContext(ctx, "cmd", "/C", expanded)
		}
		return exec.CommandContext(ctx, "sh", "-c", expanded)
	}

	argv := make([]string, len(spec.Argv))
	for i, arg := range spec.Argv {
		argv[i] = strings.ReplaceAll(arg, "{dir}", stagingDir)
	}
	return exec.CommandContext(ctx, argv[0], argv[1:]...)
}

func buildCommandEnv(spec CommandSpec, stagingDir string) []string {
	env := os.Environ()
	env = setEnvVar(env, "ANSKILLS_DIR", stagingDir)
	if spec.Mode == CommandModeHome {
		env = setEnvVar(env, "HOME", stagingDir)
		env = setEnvVar(env, "CLAUDE_CONFIG_DIR", filepath.Join(stagingDir, ".claude"))
		if runtime.GOOS == "windows" {
			env = setEnvVar(env, "USERPROFILE", stagingDir)
		}
	}
	if len(spec.Env) > 0 {
		for _, k := range slices.Sorted(maps.Keys(spec.Env)) {
			env = setEnvVar(env, k, spec.Env[k])
		}
	}
	return env
}

func setEnvVar(env []string, key, value string) []string {
	prefix := key + "="
	entry := prefix + value
	for i, existing := range env {
		if strings.HasPrefix(existing, prefix) {
			env[i] = entry
			return env
		}
	}
	return append(env, entry)
}

func quoteForShell(value string) string {
	if runtime.GOOS == "windows" {
		if !strings.ContainsAny(value, " \t\"") {
			return value
		}
		return `"` + strings.ReplaceAll(value, `"`, `\"`) + `"`
	}
	if value != "" && isSafePOSIXWord(value) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func isSafePOSIXWord(s string) bool {
	for i := 0; i < len(s); i++ {
		char := s[i]
		ok := (char >= 'a' && char <= 'z') ||
			(char >= 'A' && char <= 'Z') ||
			(char >= '0' && char <= '9') ||
			char == '/' || char == '.' || char == '_' || char == '-' || char == ':' || char == '+' || char == '@'
		if !ok {
			return false
		}
	}
	return true
}

func formatDisplayArg(arg string) string {
	if arg == "" {
		return `""`
	}
	if strings.ContainsAny(arg, " \t\n\"'") {
		return fmt.Sprintf("%q", arg)
	}
	return arg
}

func formatCommandFailureOutput(stderr, stdout string) string {
	text := strings.TrimSpace(stderr)
	if text == "" {
		text = strings.TrimSpace(stdout)
	}
	if len(text) > maxCommandErrorOutput {
		text = text[:maxCommandErrorOutput] + "\n... (truncated)"
	}
	return text
}

func stagingHasSkillMD(stagingDir string) (bool, error) {
	found := false
	err := filepath.WalkDir(stagingDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.IsDir() && d.Name() == "SKILL.md" {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("scanning command staging directory: %w", err)
	}
	return found, nil
}

func extractZipArchivesFallback(stagingDir string) error {
	var zips []string
	err := filepath.WalkDir(stagingDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(d.Name()), ".zip") {
			zips = append(zips, p)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("scanning staging directory for zip archives: %w", err)
	}
	if len(zips) == 0 {
		return nil
	}

	slices.Sort(zips)
	extractRoot := filepath.Join(stagingDir, ".anskills-extracted")
	for i, zipPath := range zips {
		base := strings.TrimSuffix(filepath.Base(zipPath), filepath.Ext(zipPath))
		if base == "" {
			base = fmt.Sprintf("archive-%d", i)
		}
		dstDir := filepath.Join(extractRoot, fmt.Sprintf("%02d-%s", i, base))
		if err := extractZipSafely(zipPath, dstDir); err != nil {
			return fmt.Errorf("extracting archive %s: %w", filepath.Base(zipPath), err)
		}
	}
	return nil
}

func extractZipSafely(zipPath, dstDir string) error {
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer reader.Close()

	if len(reader.File) > maxExtractedFiles {
		return fmt.Errorf("archive contains too many entries (%d > %d)", len(reader.File), maxExtractedFiles)
	}

	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	cleanDst := filepath.Clean(dstDir)

	var totalWritten int64
	for _, file := range reader.File {
		rel := path.Clean(strings.ReplaceAll(file.Name, "\\", "/"))
		if rel == "." || rel == "" {
			continue
		}
		if strings.HasPrefix(rel, "/") || rel == ".." || strings.HasPrefix(rel, "../") {
			return fmt.Errorf("archive entry %q escapes destination directory", file.Name)
		}
		targetPath := filepath.Join(cleanDst, filepath.FromSlash(rel))
		if !isPathWithin(targetPath, cleanDst) {
			return fmt.Errorf("archive entry %q escapes destination directory", file.Name)
		}

		// Skip symlinks inside zip archives for safety.
		if file.Mode()&fs.ModeSymlink != 0 {
			continue
		}

		if file.FileInfo().IsDir() {
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				return err
			}
			continue
		}

		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return err
		}

		rc, err := file.Open()
		if err != nil {
			return err
		}

		perm := cmp.Or(file.Mode().Perm(), 0o644)
		out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
		if err != nil {
			_ = rc.Close()
			return err
		}

		remaining := max(maxExtractedArchive-totalWritten, 0)
		n, copyErr := io.Copy(out, io.LimitReader(rc, remaining+1))
		closeErr := out.Close()
		rcErr := rc.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if rcErr != nil {
			return rcErr
		}
		totalWritten += n
		if totalWritten > maxExtractedArchive {
			return fmt.Errorf("archive exceeds maximum extracted size (%d bytes)", maxExtractedArchive)
		}
	}

	return nil
}

func isPathWithin(candidate, root string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
