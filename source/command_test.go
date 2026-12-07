package source_test

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
	"github.com/xchacha20-poly1305/anskills/discover"
	"github.com/xchacha20-poly1305/anskills/source"
)

type CommandSuite struct {
	suite.Suite
}

func TestCommandSuite(t *testing.T) {
	suite.Run(t, new(CommandSuite))
}

func (s *CommandSuite) TestCommandSpecValidate() {
	tests := []struct {
		name    string
		spec    source.CommandSpec
		wantErr string
	}{
		{
			name: "valid shell default mode",
			spec: source.CommandSpec{Shell: "echo hi"},
		},
		{
			name: "valid argv stdout mode",
			spec: source.CommandSpec{Argv: []string{"echo", "hi"}, Mode: source.CommandModeStdout},
		},
		{
			name: "valid home mode with env and timeout",
			spec: source.CommandSpec{
				Shell:   "echo hi",
				Mode:    source.CommandModeHome,
				Env:     map[string]string{"FOO": "bar"},
				Timeout: "5s",
			},
		},
		{
			name:    "empty spec",
			spec:    source.CommandSpec{},
			wantErr: "requires either a shell command or argv",
		},
		{
			name:    "both shell and argv",
			spec:    source.CommandSpec{Shell: "echo hi", Argv: []string{"echo", "hi"}},
			wantErr: "cannot set both shell and argv",
		},
		{
			name:    "empty executable in argv",
			spec:    source.CommandSpec{Argv: []string{"   ", "arg"}},
			wantErr: "executable name must not be empty",
		},
		{
			name:    "invalid mode",
			spec:    source.CommandSpec{Shell: "echo hi", Mode: "bogus"},
			wantErr: "unsupported command mode",
		},
		{
			name:    "negative timeout",
			spec:    source.CommandSpec{Shell: "echo hi", Timeout: "-1s"},
			wantErr: "must be positive",
		},
		{
			name:    "invalid env key",
			spec:    source.CommandSpec{Shell: "echo hi", Env: map[string]string{"A=B": "1"}},
			wantErr: "invalid environment variable name",
		},
	}

	for _, tc := range tests {
		s.Run(tc.name, func() {
			err := tc.spec.Validate()
			if tc.wantErr != "" {
				s.Require().Error(err)
				s.Assert().Contains(err.Error(), tc.wantErr)
			} else {
				s.Require().NoError(err)
			}
		})
	}
}

func (s *CommandSuite) TestCanonicalKeyDeterministic() {
	a := source.CommandSpec{
		Shell: "nlm skill show",
		Env:   map[string]string{"B": "2", "A": "1"},
	}
	b := source.CommandSpec{
		Shell: "  nlm skill show  ",
		Mode:  source.CommandModeDir,
		Env:   map[string]string{"A": "1", "B": "2"},
	}
	s.Assert().Equal(a.CanonicalKey(), b.CanonicalKey())

	c := source.CommandSpec{
		Shell: "nlm skill show",
		Mode:  source.CommandModeStdout,
		Env:   map[string]string{"A": "1", "B": "2"},
	}
	s.Assert().NotEqual(a.CanonicalKey(), c.CanonicalKey())
}

func (s *CommandSuite) TestRunCommandDirPlaceholderAndArgv() {
	ctx := context.Background()

	s.Run("shell with {dir} placeholder", func() {
		spec := source.CommandSpec{
			Shell: `mkdir -p {dir}/skills/demo && printf '%s\n' '---' 'name: demo-skill' 'description: from dir' '---' '# Demo' > {dir}/skills/demo/SKILL.md`,
		}
		sess, err := source.RunCommand(ctx, spec, nil)
		s.Require().NoError(err)
		defer sess.Close()

		skills, err := discover.Discover(ctx, sess, discover.Options{})
		s.Require().NoError(err)
		s.Require().Len(skills, 1)
		s.Assert().Equal("demo-skill", skills[0].Name)
		s.Assert().Equal("skills/demo", skills[0].Subpath)
	})

	s.Run("argv with {dir} placeholder", func() {
		spec := source.CommandSpec{
			Argv: []string{
				"sh", "-c",
				`mkdir -p "$1/my-skill" && printf '%s\n' '---' 'name: argv-skill' '---' '# Argv' > "$1/my-skill/SKILL.md"`,
				"_", "{dir}",
			},
		}
		sess, err := source.RunCommand(ctx, spec, nil)
		s.Require().NoError(err)
		defer sess.Close()

		skills, err := discover.Discover(ctx, sess, discover.Options{})
		s.Require().NoError(err)
		s.Require().Len(skills, 1)
		s.Assert().Equal("argv-skill", skills[0].Name)
		s.Assert().Equal("my-skill", skills[0].Subpath)
	})

	s.Run("cwd without placeholder", func() {
		spec := source.CommandSpec{
			Shell: `mkdir -p .agents/skills/cwd-skill && printf '%s\n' '---' 'name: cwd-skill' '---' '# CWD' > .agents/skills/cwd-skill/SKILL.md`,
		}
		sess, err := source.RunCommand(ctx, spec, nil)
		s.Require().NoError(err)
		defer sess.Close()

		skills, err := discover.Discover(ctx, sess, discover.Options{})
		s.Require().NoError(err)
		s.Require().Len(skills, 1)
		s.Assert().Equal("cwd-skill", skills[0].Name)
		s.Assert().Equal(".agents/skills/cwd-skill", skills[0].Subpath)
	})
}

func (s *CommandSuite) TestRunCommandStdoutMode() {
	ctx := context.Background()

	s.Run("captures stdout as SKILL.md", func() {
		spec := source.CommandSpec{
			Shell: `printf '%s\n' '---' 'name: stdout-skill' 'description: printed' '---' '# Body'`,
			Mode:  source.CommandModeStdout,
		}
		sess, err := source.RunCommand(ctx, spec, nil)
		s.Require().NoError(err)
		defer sess.Close()

		skills, err := discover.Discover(ctx, sess, discover.Options{})
		s.Require().NoError(err)
		s.Require().Len(skills, 1)
		s.Assert().Equal("stdout-skill", skills[0].Name)
		s.Assert().Equal(".", skills[0].Subpath)
	})

	s.Run("rejects empty stdout", func() {
		spec := source.CommandSpec{
			Shell: `true`,
			Mode:  source.CommandModeStdout,
		}
		_, err := source.RunCommand(ctx, spec, nil)
		s.Require().Error(err)
		s.Assert().Contains(err.Error(), "empty stdout")
	})
}

func (s *CommandSuite) TestRunCommandHomeModeAndEnv() {
	ctx := context.Background()

	spec := source.CommandSpec{
		Shell: `mkdir -p "$HOME/.agents/skills/home-skill" && printf '%s\n' '---' "name: $CUSTOM_NAME" '---' '# Home' > "$HOME/.agents/skills/home-skill/SKILL.md"`,
		Mode:  source.CommandModeHome,
		Env:   map[string]string{"CUSTOM_NAME": "isolated-home-skill"},
	}
	sess, err := source.RunCommand(ctx, spec, nil)
	s.Require().NoError(err)
	defer sess.Close()

	skills, err := discover.Discover(ctx, sess, discover.Options{})
	s.Require().NoError(err)
	s.Require().Len(skills, 1)
	s.Assert().Equal("isolated-home-skill", skills[0].Name)
	s.Assert().Equal(".agents/skills/home-skill", skills[0].Subpath)
}

func (s *CommandSuite) TestRunCommandDeduplicatesInternalSymlinks() {
	ctx := context.Background()

	// Simulates CLIs like `hf skills add` that write to .agents/skills/<name>
	// and also symlink .claude/skills/<name> -> ../../.agents/skills/<name>.
	spec := source.CommandSpec{
		Shell: `mkdir -p .agents/skills/hf-cli .claude/skills && printf '%s\n' '---' 'name: hf-cli' '---' '# HF' > .agents/skills/hf-cli/SKILL.md && ln -s ../../.agents/skills/hf-cli .claude/skills/hf-cli`,
	}
	sess, err := source.RunCommand(ctx, spec, nil)
	s.Require().NoError(err)
	defer sess.Close()

	skills, err := discover.Discover(ctx, sess, discover.Options{})
	s.Require().NoError(err)
	s.Require().Len(skills, 1)
	s.Assert().Equal("hf-cli", skills[0].Name)
	s.Assert().Equal(".agents/skills/hf-cli", skills[0].Subpath)
}

func (s *CommandSuite) TestRunCommandZipFallback() {
	ctx := context.Background()

	zipDir := s.T().TempDir()
	goodZip := filepath.Join(zipDir, "good.zip")
	s.createZip(goodZip, map[string]string{
		"nlm-skill/SKILL.md": "---\nname: nlm-zip\n---\n# NLM\n",
		"nlm-skill/ref.txt":  "hello",
	})

	s.Run("extracts zip when no SKILL.md found directly", func() {
		spec := source.CommandSpec{
			Argv: []string{"cp", goodZip, "{dir}/nlm-skill.zip"},
		}
		sess, err := source.RunCommand(ctx, spec, nil)
		s.Require().NoError(err)
		defer sess.Close()

		skills, err := discover.Discover(ctx, sess, discover.Options{})
		s.Require().NoError(err)
		s.Require().Len(skills, 1)
		s.Assert().Equal("nlm-zip", skills[0].Name)
		s.Assert().Equal(".anskills-extracted/00-nlm-skill/nlm-skill", skills[0].Subpath)
	})

	s.Run("rejects zip slip traversal", func() {
		badZip := filepath.Join(zipDir, "bad.zip")
		s.createZip(badZip, map[string]string{
			"../escape.txt": "nope",
		})
		spec := source.CommandSpec{
			Argv: []string{"cp", badZip, "{dir}/bad.zip"},
		}
		_, err := source.RunCommand(ctx, spec, nil)
		s.Require().Error(err)
		s.Assert().Contains(err.Error(), "escapes destination directory")
	})
}

func (s *CommandSuite) TestRunCommandTimeout() {
	ctx := context.Background()
	spec := source.CommandSpec{
		Shell:   "sleep 5",
		Timeout: "100ms",
	}
	_, err := source.RunCommand(ctx, spec, nil)
	s.Require().Error(err)
	s.Assert().Contains(err.Error(), "timed out")
}

func (s *CommandSuite) createZip(zipPath string, entries map[string]string) {
	f, err := os.Create(zipPath)
	s.Require().NoError(err)
	defer f.Close()

	zw := zip.NewWriter(f)
	for name, body := range entries {
		w, err := zw.Create(name)
		s.Require().NoError(err)
		_, err = w.Write([]byte(body))
		s.Require().NoError(err)
	}
	s.Require().NoError(zw.Close())
}
