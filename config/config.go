// Package config manages anskills configuration, filesystem paths, and target resolution.
package config

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
)

// Scope identifies where a skill is installed.
type Scope string

const (
	// ScopeGlobal installs skills into a user-wide target directory.
	ScopeGlobal Scope = "global"
	// ScopeProject installs skills into a project-local target directory.
	ScopeProject Scope = "project"
	// ScopeCustom installs skills into an explicit caller-supplied directory.
	ScopeCustom Scope = "custom"
)

// Paths holds the resolved configuration and data paths for anskills.
type Paths struct {
	ConfigFile string
	DataDir    string
	StoreDir   string
	StateFile  string
	LogFile    string
}

// ProviderConfig defines clone URL templates for a Git hosting provider.
// Each template receives the repository path via fmt.Sprintf.
type ProviderConfig struct {
	HTTPSURL string `json:"https_url"`
	SSHURL   string `json:"ssh_url"`
}

// TargetConfig defines project-local and global skill directories for a target tool.
type TargetConfig struct {
	ProjectDir string `json:"project_dir"`
	GlobalDir  string `json:"global_dir"`
}

// AutoUpdateConfig controls background skill update behavior.
type AutoUpdateConfig struct {
	Enabled         bool   `json:"enabled"`
	Interval        string `json:"interval"`
	IncludeProjects bool   `json:"include_projects"`
	Backend         string `json:"backend"`
}

// Config represents the persisted and runtime configuration for anskills.
type Config struct {
	DefaultProvider string                    `json:"default_provider"`
	DefaultScope    Scope                     `json:"default_scope"`
	DefaultTargets  []string                  `json:"default_targets"`
	GitProtocol     string                    `json:"git_protocol"`
	Providers       map[string]ProviderConfig `json:"providers"`
	Targets         map[string]TargetConfig   `json:"targets"`
	AutoUpdate      AutoUpdateConfig          `json:"auto_update"`
}

// Default returns a Config populated with built-in defaults.
func Default() *Config {
	return &Config{
		DefaultProvider: "github",
		DefaultScope:    ScopeGlobal,
		DefaultTargets:  []string{"agents"},
		GitProtocol:     "https",
		Providers: map[string]ProviderConfig{
			"github": {
				HTTPSURL: "https://github.com/%s.git",
				SSHURL:   "git@github.com:%s.git",
			},
			"gitlab": {
				HTTPSURL: "https://gitlab.com/%s.git",
				SSHURL:   "git@gitlab.com:%s.git",
			},
			"gitea": {
				HTTPSURL: "https://gitea.com/%s.git",
				SSHURL:   "git@gitea.com:%s.git",
			},
		},
		Targets: map[string]TargetConfig{
			"agents": {
				ProjectDir: ".agents/skills",
				GlobalDir:  "~/.agents/skills",
			},
			"claude-code": {
				ProjectDir: ".claude/skills",
				GlobalDir:  "$CLAUDE_CONFIG_DIR/skills",
			},
			"antigravity": {
				ProjectDir: ".agents/skills",
				GlobalDir:  "~/.gemini/config/skills",
			},
			"alma": {
				ProjectDir: ".alma/skills",
				GlobalDir:  "~/.config/alma/skills",
			},
		},
		AutoUpdate: AutoUpdateConfig{
			Enabled:         false,
			Interval:        "daily",
			IncludeProjects: false,
			Backend:         "auto",
		},
	}
}

// ExpandPath expands a leading "~" or "~/" using os.UserHomeDir.
func ExpandPath(path string) (string, error) {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving user home directory: %w", err)
	}
	if path == "~" {
		return home, nil
	}
	return filepath.Join(home, path[2:]), nil
}

// ResolvePaths computes config and data paths from environment variables and defaults.
// When overrideConfigFile is non-empty, it is expanded and used as ConfigFile.
func ResolvePaths(overrideConfigFile string) (Paths, error) {
	var configFile string
	if overrideConfigFile != "" {
		expanded, err := ExpandPath(overrideConfigFile)
		if err != nil {
			return Paths{}, fmt.Errorf("expanding config path %q: %w", overrideConfigFile, err)
		}
		configFile = filepath.Clean(expanded)
	} else {
		xdgConfig := os.Getenv("XDG_CONFIG_HOME")
		if xdgConfig == "" {
			xdgConfig = "~/.config"
		}
		expandedConfigHome, err := ExpandPath(xdgConfig)
		if err != nil {
			return Paths{}, fmt.Errorf("expanding XDG_CONFIG_HOME %q: %w", xdgConfig, err)
		}
		configFile = filepath.Join(expandedConfigHome, "anskills", "config.json")
	}

	var dataDir string
	if envDataDir := os.Getenv("ANSKILLS_DATA_DIR"); envDataDir != "" {
		expanded, err := ExpandPath(envDataDir)
		if err != nil {
			return Paths{}, fmt.Errorf("expanding ANSKILLS_DATA_DIR %q: %w", envDataDir, err)
		}
		dataDir = filepath.Clean(expanded)
	} else {
		xdgData := os.Getenv("XDG_DATA_HOME")
		if xdgData == "" {
			xdgData = "~/.local/share"
		}
		expandedDataHome, err := ExpandPath(xdgData)
		if err != nil {
			return Paths{}, fmt.Errorf("expanding XDG_DATA_HOME %q: %w", xdgData, err)
		}
		dataDir = filepath.Join(expandedDataHome, "anskills")
	}

	return Paths{
		ConfigFile: configFile,
		DataDir:    dataDir,
		StoreDir:   filepath.Join(dataDir, "store"),
		StateFile:  filepath.Join(dataDir, "state.json"),
		LogFile:    filepath.Join(dataDir, "auto-update.log"),
	}, nil
}

// Load reads configuration from configFile on top of built-in defaults and applies
// environment variable overrides. Missing files return defaults without error.
func Load(configFile string) (*Config, error) {
	config := Default()

	resolvedPath, err := ExpandPath(configFile)
	if err != nil {
		return nil, fmt.Errorf("expanding config path %q: %w", configFile, err)
	}

	data, err := os.ReadFile(resolvedPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			applyEnvOverrides(config)
			return config, nil
		}
		return nil, fmt.Errorf("reading config file %s: %w", resolvedPath, err)
	}

	// Decode file maps separately so user-defined entries extend rather than replace built-ins.
	defaultProviders := config.Providers
	defaultTargets := config.Targets
	config.Providers = nil
	config.Targets = nil

	err = json.Unmarshal(data, config)
	if err != nil {
		return nil, fmt.Errorf("decoding config file %s: %w", resolvedPath, err)
	}

	maps.Copy(defaultProviders, config.Providers)
	config.Providers = defaultProviders
	maps.Copy(defaultTargets, config.Targets)
	config.Targets = defaultTargets

	applyEnvOverrides(config)
	return config, nil
}

func applyEnvOverrides(config *Config) {
	config.DefaultProvider = cmp.Or(os.Getenv("ANSKILLS_DEFAULT_PROVIDER"), config.DefaultProvider)
	config.GitProtocol = cmp.Or(os.Getenv("ANSKILLS_GIT_PROTOCOL"), config.GitProtocol)
	config.DefaultScope = cmp.Or(Scope(os.Getenv("ANSKILLS_DEFAULT_SCOPE")), config.DefaultScope)
}

// Save atomically writes cfg as JSON to configFile, creating parent directories as needed.
func Save(configFile string, config *Config) error {
	if config == nil {
		return errors.New("config cannot be nil")
	}
	if configFile == "" {
		return errors.New("config file path cannot be empty")
	}

	resolvedPath, err := ExpandPath(configFile)
	if err != nil {
		return fmt.Errorf("expanding config path %q: %w", configFile, err)
	}

	dir := filepath.Dir(resolvedPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating config directory %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".config-*.json.tmp")
	if err != nil {
		return fmt.Errorf("creating temporary config file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	encoded, err := json.Marshal(config, jsontext.WithIndent("  "))
	if err != nil {
		return fmt.Errorf("encoding config to %s: %w", tmpName, err)
	}
	encoded = append(encoded, '\n')
	_, err = tmp.Write(encoded)
	if err != nil {
		return fmt.Errorf("writing config to %s: %w", tmpName, err)
	}
	err = tmp.Sync()
	if err != nil {
		return fmt.Errorf("syncing temporary config file %s: %w", tmpName, err)
	}
	err = tmp.Close()
	if err != nil {
		return fmt.Errorf("closing temporary config file %s: %w", tmpName, err)
	}
	err = os.Chmod(tmpName, 0o644)
	if err != nil {
		return fmt.Errorf("setting permissions on %s: %w", tmpName, err)
	}
	err = os.Rename(tmpName, resolvedPath)
	if err != nil {
		return fmt.Errorf("renaming %s to %s: %w", tmpName, resolvedPath, err)
	}
	committed = true
	return nil
}

// ResolveTargetDir resolves the skill directory for targetName under scope.
// ScopeProject requires a non-empty projectRoot.
func (c *Config) ResolveTargetDir(targetName string, scope Scope, projectRoot string) (string, error) {
	if c == nil {
		return "", errors.New("config cannot be nil")
	}

	target, loaded := c.Targets[targetName]
	if !loaded {
		return "", fmt.Errorf("unknown target %q", targetName)
	}

	switch scope {
	case ScopeGlobal:
		if target.GlobalDir == "" {
			return "", fmt.Errorf("target %q has no global_dir configured", targetName)
		}
		return resolveGlobalDir(target.GlobalDir)
	case ScopeProject:
		if projectRoot == "" {
			return "", fmt.Errorf("project root is required for scope %q (target %q)", scope, targetName)
		}
		if target.ProjectDir == "" {
			return "", fmt.Errorf("target %q has no project_dir configured", targetName)
		}
		expandedRoot, err := ExpandPath(projectRoot)
		if err != nil {
			return "", fmt.Errorf("expanding project root %q: %w", projectRoot, err)
		}
		return filepath.Join(expandedRoot, target.ProjectDir), nil
	default:
		return "", fmt.Errorf("invalid scope %q for target directory resolution (expected %q or %q)", scope, ScopeGlobal, ScopeProject)
	}
}

func resolveGlobalDir(raw string) (string, error) {
	resolved := replaceClaudeConfigDir(raw)
	resolved = os.ExpandEnv(resolved)
	expanded, err := ExpandPath(resolved)
	if err != nil {
		return "", fmt.Errorf("expanding global target directory %q: %w", raw, err)
	}
	return filepath.Clean(expanded), nil
}

func replaceClaudeConfigDir(raw string) string {
	const (
		varPlain = "$CLAUDE_CONFIG_DIR"
		varBrace = "${CLAUDE_CONFIG_DIR}"
	)
	var rest string
	switch {
	case raw == varPlain || strings.HasPrefix(raw, varPlain+"/"):
		rest = strings.TrimPrefix(raw, varPlain)
	case raw == varBrace || strings.HasPrefix(raw, varBrace+"/"):
		rest = strings.TrimPrefix(raw, varBrace)
	default:
		return raw
	}

	// Empty CLAUDE_CONFIG_DIR falls back to ~/.claude before os.ExpandEnv runs.
	base := os.Getenv("CLAUDE_CONFIG_DIR")
	if base == "" {
		base = "~/.claude"
	}
	return base + rest
}

// FindProjectRoot walks upward from startDir looking for anskills.lock.json or .git.
// If found, it returns that directory and true; otherwise it returns startDir and false.
func FindProjectRoot(startDir string) (string, bool) {
	if startDir == "" {
		return startDir, false
	}
	dir, err := filepath.Abs(startDir)
	if err != nil {
		return startDir, false
	}

	for {
		if pathExists(filepath.Join(dir, "anskills.lock.json")) || pathExists(filepath.Join(dir, ".git")) {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return startDir, false
		}
		dir = parent
	}
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
