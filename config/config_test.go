package config

import (
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type ConfigSuite struct {
	suite.Suite
}

func TestConfigSuite(t *testing.T) {
	suite.Run(t, new(ConfigSuite))
}

func (s *ConfigSuite) TestExpandPath() {
	fakeHome := filepath.Join(s.T().TempDir(), "home", "alice")
	s.T().Setenv("HOME", fakeHome)

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "relative", in: "foo/bar", want: "foo/bar"},
		{name: "absolute", in: "/etc/anskills", want: "/etc/anskills"},
		{name: "tilde only", in: "~", want: fakeHome},
		{name: "tilde slash", in: "~/.config/anskills", want: filepath.Join(fakeHome, ".config", "anskills")},
		{name: "tilde username unchanged", in: "~bob/.config", want: "~bob/.config"},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			got, err := ExpandPath(tt.in)
			s.Require().NoError(err)
			s.Equal(tt.want, got)
		})
	}
}

func (s *ConfigSuite) TestResolvePaths() {
	fakeHome := filepath.Join(s.T().TempDir(), "home")

	tests := []struct {
		name           string
		xdgConfigHome  string
		xdgDataHome    string
		anskillsData   string
		overrideConfig string
		want           Paths
	}{
		{
			name: "defaults",
			want: Paths{
				ConfigFile: filepath.Join(fakeHome, ".config", "anskills", "config.json"),
				DataDir:    filepath.Join(fakeHome, ".local", "share", "anskills"),
				StoreDir:   filepath.Join(fakeHome, ".local", "share", "anskills", "store"),
				StateFile:  filepath.Join(fakeHome, ".local", "share", "anskills", "state.json"),
				LogFile:    filepath.Join(fakeHome, ".local", "share", "anskills", "auto-update.log"),
			},
		},
		{
			name:          "custom XDG vars",
			xdgConfigHome: "/custom/cfg",
			xdgDataHome:   "/custom/data",
			want: Paths{
				ConfigFile: "/custom/cfg/anskills/config.json",
				DataDir:    "/custom/data/anskills",
				StoreDir:   "/custom/data/anskills/store",
				StateFile:  "/custom/data/anskills/state.json",
				LogFile:    "/custom/data/anskills/auto-update.log",
			},
		},
		{
			name:           "ANSKILLS_DATA_DIR and overrideConfigFile win",
			xdgConfigHome:  "/ignored/cfg",
			xdgDataHome:    "/ignored/data",
			anskillsData:   "~/my-anskills-data",
			overrideConfig: "~/override/my.json",
			want: Paths{
				ConfigFile: filepath.Join(fakeHome, "override", "my.json"),
				DataDir:    filepath.Join(fakeHome, "my-anskills-data"),
				StoreDir:   filepath.Join(fakeHome, "my-anskills-data", "store"),
				StateFile:  filepath.Join(fakeHome, "my-anskills-data", "state.json"),
				LogFile:    filepath.Join(fakeHome, "my-anskills-data", "auto-update.log"),
			},
		},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			s.T().Setenv("HOME", fakeHome)
			s.T().Setenv("XDG_CONFIG_HOME", tt.xdgConfigHome)
			s.T().Setenv("XDG_DATA_HOME", tt.xdgDataHome)
			s.T().Setenv("ANSKILLS_DATA_DIR", tt.anskillsData)

			got, err := ResolvePaths(tt.overrideConfig)
			s.Require().NoError(err)
			s.Equal(tt.want, got)
		})
	}
}

func (s *ConfigSuite) TestDefault() {
	cfg := Default()
	s.Equal("github", cfg.DefaultProvider)
	s.Equal(ScopeGlobal, cfg.DefaultScope)
	s.Equal([]string{"agents"}, cfg.DefaultTargets)
	s.Equal("https", cfg.GitProtocol)

	for _, p := range []string{"github", "gitlab", "gitea"} {
		pc, ok := cfg.Providers[p]
		s.Assert().True(ok, "missing built-in provider %q", p)
		if ok {
			s.NotEmpty(pc.HTTPSURL, "provider %q HTTPSURL", p)
			s.NotEmpty(pc.SSHURL, "provider %q SSHURL", p)
		}
	}

	for _, tgt := range []string{"agents", "claude-code", "antigravity", "alma"} {
		tc, ok := cfg.Targets[tgt]
		s.Assert().True(ok, "missing built-in target %q", tgt)
		if ok {
			s.NotEmpty(tc.ProjectDir, "target %q ProjectDir", tgt)
			s.NotEmpty(tc.GlobalDir, "target %q GlobalDir", tgt)
		}
	}

	s.Equal(AutoUpdateConfig{
		Enabled:         false,
		Interval:        "daily",
		IncludeProjects: false,
		Backend:         "auto",
	}, cfg.AutoUpdate)
}

func (s *ConfigSuite) TestLoad() {
	tests := []struct {
		name     string
		jsonBody string // empty means file does not exist
		env      map[string]string
		wantErr  bool
		check    func(cfg *Config)
	}{
		{
			name: "missing file returns defaults",
			check: func(cfg *Config) {
				s.Equal(Default(), cfg)
			},
		},
		{
			name: "missing file applies env overrides",
			env: map[string]string{
				"ANSKILLS_DEFAULT_PROVIDER": "gitlab",
				"ANSKILLS_GIT_PROTOCOL":     "ssh",
				"ANSKILLS_DEFAULT_SCOPE":    "project",
			},
			check: func(cfg *Config) {
				s.Equal("gitlab", cfg.DefaultProvider)
				s.Equal("ssh", cfg.GitProtocol)
				s.Equal(ScopeProject, cfg.DefaultScope)
			},
		},
		{
			name: "partial JSON merges custom providers and targets without wiping built-ins",
			jsonBody: `{
  "git_protocol": "ssh",
  "providers": {
    "corp": {
      "https_url": "https://git.corp.example/%s.git",
      "ssh_url": "git@git.corp.example:%s.git"
    },
    "github": {
      "https_url": "https://gh.corp.example/%s.git",
      "ssh_url": "git@gh.corp.example:%s.git"
    }
  },
  "targets": {
    "mytool": {
      "project_dir": ".mytool/skills",
      "global_dir": "~/.mytool/skills"
    }
  },
  "auto_update": {
    "enabled": true
  }
}`,
			check: func(cfg *Config) {
				s.Equal("github", cfg.DefaultProvider)
				s.Equal("ssh", cfg.GitProtocol)
				s.Contains(cfg.Providers, "gitlab")
				s.Equal("git@git.corp.example:%s.git", cfg.Providers["corp"].SSHURL)
				s.Equal("https://gh.corp.example/%s.git", cfg.Providers["github"].HTTPSURL)
				s.Contains(cfg.Targets, "agents")
				s.Equal("~/.mytool/skills", cfg.Targets["mytool"].GlobalDir)
				s.True(cfg.AutoUpdate.Enabled)
				s.Equal("daily", cfg.AutoUpdate.Interval)
				s.Equal("auto", cfg.AutoUpdate.Backend)
			},
		},
		{
			name: "env overrides override JSON values",
			jsonBody: `{
  "default_provider": "codeberg",
  "git_protocol": "https",
  "default_scope": "global"
}`,
			env: map[string]string{
				"ANSKILLS_DEFAULT_PROVIDER": "bitbucket",
				"ANSKILLS_GIT_PROTOCOL":     "ssh",
				"ANSKILLS_DEFAULT_SCOPE":    "project",
			},
			check: func(cfg *Config) {
				s.Equal("bitbucket", cfg.DefaultProvider)
				s.Equal("ssh", cfg.GitProtocol)
				s.Equal(ScopeProject, cfg.DefaultScope)
			},
		},
		{
			name:     "invalid JSON returns error",
			jsonBody: `{"default_provider": [unclosed}`,
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			s.T().Setenv("ANSKILLS_DEFAULT_PROVIDER", tt.env["ANSKILLS_DEFAULT_PROVIDER"])
			s.T().Setenv("ANSKILLS_GIT_PROTOCOL", tt.env["ANSKILLS_GIT_PROTOCOL"])
			s.T().Setenv("ANSKILLS_DEFAULT_SCOPE", tt.env["ANSKILLS_DEFAULT_SCOPE"])

			cfgPath := filepath.Join(s.T().TempDir(), "config.json")
			if tt.jsonBody != "" {
				s.Require().NoError(os.WriteFile(cfgPath, []byte(tt.jsonBody), 0o644))
			}

			cfg, err := Load(cfgPath)
			if tt.wantErr {
				s.Require().Error(err)
				return
			}
			s.Require().NoError(err)
			if tt.check != nil {
				tt.check(cfg)
			}
		})
	}
}

func (s *ConfigSuite) TestSaveRoundTrip() {
	s.T().Setenv("ANSKILLS_DEFAULT_PROVIDER", "")
	s.T().Setenv("ANSKILLS_GIT_PROTOCOL", "")
	s.T().Setenv("ANSKILLS_DEFAULT_SCOPE", "")

	dir := s.T().TempDir()
	cfgPath := filepath.Join(dir, "nested", "anskills", "config.json")

	want := Default()
	want.DefaultProvider = "gitlab"
	want.DefaultScope = ScopeProject
	want.DefaultTargets = []string{"agents", "claude-code"}
	want.GitProtocol = "ssh"
	want.Providers["corp"] = ProviderConfig{
		HTTPSURL: "https://git.corp/%s.git",
		SSHURL:   "git@git.corp:%s.git",
	}
	want.Targets["custom-tool"] = TargetConfig{
		ProjectDir: ".custom/skills",
		GlobalDir:  "~/.custom/skills",
	}
	want.AutoUpdate = AutoUpdateConfig{
		Enabled:         true,
		Interval:        "weekly",
		IncludeProjects: true,
		Backend:         "systemd",
	}

	s.Require().NoError(Save(cfgPath, want))

	entries, err := os.ReadDir(filepath.Dir(cfgPath))
	s.Require().NoError(err)
	for _, entry := range entries {
		s.False(strings.HasSuffix(entry.Name(), ".tmp"), "found leftover temp file %q after Save", entry.Name())
	}

	got, err := Load(cfgPath)
	s.Require().NoError(err)
	s.Equal(want, got)

	s.Error(Save(filepath.Join(dir, "nil.json"), nil))
	s.Error(Save("", want))
}

func (s *ConfigSuite) TestConfigJSONTags() {
	cfg := Default()
	data, err := json.Marshal(cfg)
	s.Require().NoError(err)

	var decoded Config
	s.Require().NoError(json.Unmarshal(data, &decoded))
	s.Equal(cfg, &decoded)
}

func (s *ConfigSuite) TestResolveTargetDir() {
	fakeHome := filepath.Join(s.T().TempDir(), "home")
	projectRoot := filepath.Join(s.T().TempDir(), "myproject")

	cfg := Default()
	cfg.Targets["custom-env"] = TargetConfig{
		ProjectDir: ".custom/skills",
		GlobalDir:  "$CUSTOM_TOOL_DIR/skills",
	}
	cfg.Targets["custom-claude-prefix"] = TargetConfig{
		ProjectDir: ".ccp/skills",
		GlobalDir:  "$CLAUDE_CONFIG_DIR/alt-skills",
	}

	tests := []struct {
		name           string
		target         string
		scope          Scope
		projectRoot    string
		claudeDir      string
		customToolDir  string
		want           string
		wantErrContain string
	}{
		{
			name:   "agents global",
			target: "agents",
			scope:  ScopeGlobal,
			want:   filepath.Join(fakeHome, ".agents", "skills"),
		},
		{
			name:        "agents project",
			target:      "agents",
			scope:       ScopeProject,
			projectRoot: projectRoot,
			want:        filepath.Join(projectRoot, ".agents", "skills"),
		},
		{
			name:   "claude-code global fallback without CLAUDE_CONFIG_DIR",
			target: "claude-code",
			scope:  ScopeGlobal,
			want:   filepath.Join(fakeHome, ".claude", "skills"),
		},
		{
			name:      "claude-code global with CLAUDE_CONFIG_DIR",
			target:    "claude-code",
			scope:     ScopeGlobal,
			claudeDir: "/opt/claude-cfg/",
			want:      "/opt/claude-cfg/skills",
		},
		{
			name:      "claude-code global with tilde CLAUDE_CONFIG_DIR",
			target:    "claude-code",
			scope:     ScopeGlobal,
			claudeDir: "~/my-claude",
			want:      filepath.Join(fakeHome, "my-claude", "skills"),
		},
		{
			name:        "claude-code project",
			target:      "claude-code",
			scope:       ScopeProject,
			projectRoot: projectRoot,
			want:        filepath.Join(projectRoot, ".claude", "skills"),
		},
		{
			name:   "antigravity global",
			target: "antigravity",
			scope:  ScopeGlobal,
			want:   filepath.Join(fakeHome, ".gemini", "config", "skills"),
		},
		{
			name:        "antigravity project",
			target:      "antigravity",
			scope:       ScopeProject,
			projectRoot: projectRoot,
			want:        filepath.Join(projectRoot, ".agents", "skills"),
		},
		{
			name:   "alma global",
			target: "alma",
			scope:  ScopeGlobal,
			want:   filepath.Join(fakeHome, ".config", "alma", "skills"),
		},
		{
			name:        "alma project",
			target:      "alma",
			scope:       ScopeProject,
			projectRoot: projectRoot,
			want:        filepath.Join(projectRoot, ".alma", "skills"),
		},
		{
			name:          "custom target with env var",
			target:        "custom-env",
			scope:         ScopeGlobal,
			customToolDir: "/srv/tool",
			want:          "/srv/tool/skills",
		},
		{
			name:   "custom target using $CLAUDE_CONFIG_DIR fallback",
			target: "custom-claude-prefix",
			scope:  ScopeGlobal,
			want:   filepath.Join(fakeHome, ".claude", "alt-skills"),
		},
		{
			name:           "unknown target",
			target:         "nonexistent",
			scope:          ScopeGlobal,
			wantErrContain: "unknown target",
		},
		{
			name:           "project scope missing root",
			target:         "agents",
			scope:          ScopeProject,
			projectRoot:    "",
			wantErrContain: "project root is required",
		},
		{
			name:           "custom scope invalid for target resolution",
			target:         "agents",
			scope:          ScopeCustom,
			wantErrContain: "invalid scope",
		},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			s.T().Setenv("HOME", fakeHome)
			s.T().Setenv("CLAUDE_CONFIG_DIR", tt.claudeDir)
			s.T().Setenv("CUSTOM_TOOL_DIR", tt.customToolDir)

			got, err := cfg.ResolveTargetDir(tt.target, tt.scope, tt.projectRoot)
			if tt.wantErrContain != "" {
				s.Require().Error(err)
				s.Contains(err.Error(), tt.wantErrContain)
				return
			}
			s.Require().NoError(err)
			s.Equal(tt.want, got)
		})
	}
}

func (s *ConfigSuite) TestFindProjectRoot() {
	s.Run("finds anskills.lock.json in ancestor", func() {
		root := s.T().TempDir()
		s.Require().NoError(os.WriteFile(filepath.Join(root, "anskills.lock.json"), []byte("{}"), 0o644))
		deep := filepath.Join(root, "a", "b", "c")
		s.Require().NoError(os.MkdirAll(deep, 0o755))

		got, ok := FindProjectRoot(deep)
		s.True(ok)
		s.Equal(root, got)
	})

	s.Run("finds .git directory in ancestor", func() {
		root := s.T().TempDir()
		s.Require().NoError(os.Mkdir(filepath.Join(root, ".git"), 0o755))
		sub := filepath.Join(root, "pkg", "sub")
		s.Require().NoError(os.MkdirAll(sub, 0o755))

		got, ok := FindProjectRoot(sub)
		s.True(ok)
		s.Equal(root, got)
	})

	s.Run("prefers nearest marker over parent .git", func() {
		outer := s.T().TempDir()
		s.Require().NoError(os.Mkdir(filepath.Join(outer, ".git"), 0o755))
		inner := filepath.Join(outer, "workspace")
		sub := filepath.Join(inner, "nested")
		s.Require().NoError(os.MkdirAll(sub, 0o755))
		s.Require().NoError(os.WriteFile(filepath.Join(inner, "anskills.lock.json"), []byte("{}"), 0o644))

		got, ok := FindProjectRoot(sub)
		s.True(ok)
		s.Equal(inner, got)
	})

	s.Run("returns startDir and false when not found", func() {
		// Create a directory under a temp root that has neither .git nor anskills.lock.json.
		// On typical Linux /tmp has no .git or anskills.lock.json.
		isolated := filepath.Join(s.T().TempDir(), "plain", "dir")
		s.Require().NoError(os.MkdirAll(isolated, 0o755))

		got, ok := FindProjectRoot(isolated)
		s.False(ok)
		s.Equal(isolated, got)
	})

	s.Run("empty startDir returns empty and false", func() {
		got, ok := FindProjectRoot("")
		s.False(ok)
		s.Empty(got)
	})
}
