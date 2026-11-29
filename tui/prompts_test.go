package tui

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/discover"
)

type PromptsSuite struct {
	suite.Suite
}

func TestPromptsSuite(t *testing.T) {
	suite.Run(t, new(PromptsSuite))
}

func (s *PromptsSuite) TestTruncate() {
	tests := []struct {
		in   string
		max  int
		want string
	}{
		{in: "hello", max: 10, want: "hello"},
		{in: "hello", max: 5, want: "hello"},
		{in: "hello world", max: 8, want: "hello..."},
		{in: "hello", max: 3, want: "hel"},
		{in: "hello", max: 0, want: ""},
		{in: "hello", max: -1, want: ""},
		{in: "日本語テスト", max: 5, want: "日本..."},
	}

	for _, tc := range tests {
		s.Equal(tc.want, Truncate(tc.in, tc.max), "Truncate(%q, %d)", tc.in, tc.max)
	}
}

func (s *PromptsSuite) TestFormatSkillLabel() {
	s1 := discover.Skill{
		Name:        "go-expert",
		Subpath:     "skills/go-expert",
		Plugin:      "core-tools",
		Description: "Idiomatic Go\n  helper skill for writing clean code and comprehensive tests",
	}
	got1 := FormatSkillLabel(s1)
	s.True(strings.HasPrefix(got1, "go-expert  [plugin: core-tools]  (skills/go-expert) — "), "got %q", got1)
	s.NotContains(got1, "\n")
	s.True(strings.HasSuffix(got1, "..."), "got %q", got1)

	s2 := discover.Skill{
		Name:        "simple-skill",
		Subpath:     ".",
		Description: "Short desc",
	}
	s.Equal("simple-skill  (.) — Short desc", FormatSkillLabel(s2))

	s3 := discover.Skill{
		Name: "no-desc",
	}
	s.Equal("no-desc  (.)", FormatSkillLabel(s3))
}

func (s *PromptsSuite) TestFormatInstalledLabel() {
	item := InstalledItem{
		ID:      "global:go",
		Name:    "go",
		Scope:   "global",
		Source:  "github.com/example/skills",
		Targets: "agents, claude-code",
		Dirty:   true,
	}
	got := FormatInstalledLabel(item)
	for _, want := range []string{"go", "[global]", "github.com/example/skills", "-> agents, claude-code", "[modified]"} {
		s.Contains(got, want)
	}

	clean := InstalledItem{
		ID:    "only-id",
		Scope: "project",
	}
	s.Equal("only-id  [project]", FormatInstalledLabel(clean))
}

func (s *PromptsSuite) TestFormatTargetLabel() {
	tc := config.TargetConfig{
		ProjectDir: ".agents/skills",
		GlobalDir:  "~/.gemini/config/skills",
	}
	s.Equal("agents (.agents/skills)", FormatTargetLabel("agents", tc, config.ScopeProject))
	s.Equal("antigravity (~/.gemini/config/skills)", FormatTargetLabel("antigravity", tc, config.ScopeGlobal))
	s.Equal("empty", FormatTargetLabel("empty", config.TargetConfig{}, config.ScopeGlobal))
}

func (s *PromptsSuite) TestParseCommaPaths() {
	tests := []struct {
		raw  string
		want []string
	}{
		{raw: "", want: nil},
		{raw: "  ,  , ", want: nil},
		{raw: " ./a , ~/b, ./a , /tmp/c ", want: []string{"./a", "~/b", "/tmp/c"}},
		{raw: "/one/path", want: []string{"/one/path"}},
	}

	for _, tc := range tests {
		s.Equal(tc.want, ParseCommaPaths(tc.raw), "ParseCommaPaths(%q)", tc.raw)
	}
}

func (s *PromptsSuite) TestDefaultScopeForPrompt() {
	s.Equal(config.ScopeGlobal, defaultScopeForPrompt(config.ScopeProject, false))
	s.Equal(config.ScopeProject, defaultScopeForPrompt(config.ScopeProject, true))
	s.Equal(config.ScopeCustom, defaultScopeForPrompt(config.ScopeCustom, true))
	s.Equal(config.ScopeGlobal, defaultScopeForPrompt("", true))
}
