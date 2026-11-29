package builtins

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type EmbedSuite struct {
	suite.Suite
}

func TestEmbedSuite(t *testing.T) {
	suite.Run(t, new(EmbedSuite))
}

func (s *EmbedSuite) TestList() {
	skills, err := List()
	s.Require().NoError(err)

	wantNames := []string{"anskills-guide", "anskills-migrate"}
	s.Require().Len(skills, len(wantNames))

	gotNames := make([]string, len(skills))
	for i, sk := range skills {
		gotNames[i] = sk.Name
		s.NotEmpty(sk.Name, "skill[%d] has empty Name", i)
		s.NotEmpty(sk.Description, "skill %q has empty Description", sk.Name)
		s.NotEmpty(strings.TrimSpace(sk.Content), "skill %q has empty Content", sk.Name)
		s.Contains(sk.Content, "# ", "skill %q Content does not look like markdown", sk.Name)
	}

	s.Equal(wantNames, gotNames)
}

func (s *EmbedSuite) TestGet() {
	tests := []struct {
		name    string
		wantErr bool
	}{
		{name: "anskills-guide", wantErr: false},
		{name: "anskills-migrate", wantErr: false},
		{name: "does-not-exist", wantErr: true},
		{name: "", wantErr: true},
		{name: "../anskills-guide", wantErr: true},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			skill, err := Get(tt.name)
			if tt.wantErr {
				s.Require().Error(err)
				return
			}
			s.Require().NoError(err)
			s.Equal(tt.name, skill.Name)
			s.NotEmpty(skill.Description)
			s.NotEmpty(skill.Content)
		})
	}
}

func (s *EmbedSuite) TestFS() {
	sub, err := FS("anskills-guide")
	s.Require().NoError(err)

	data, err := fs.ReadFile(sub, "SKILL.md")
	s.Require().NoError(err)
	s.NotEmpty(data, "SKILL.md in FS is empty")

	_, err = FS("unknown-skill")
	s.Require().Error(err)
}

func (s *EmbedSuite) TestExtractTo() {
	s.Run("existing temp dir", func() {
		dst := s.T().TempDir()
		s.Require().NoError(ExtractTo("anskills-guide", dst))

		skill, err := Get("anskills-guide")
		s.Require().NoError(err)

		got, err := os.ReadFile(filepath.Join(dst, "SKILL.md"))
		s.Require().NoError(err)
		s.Equal(skill.Content, string(got))
	})

	s.Run("new nested dir and replaces stale files", func() {
		dst := filepath.Join(s.T().TempDir(), "nested", "anskills-migrate")
		s.Require().NoError(os.MkdirAll(dst, 0o755))

		staleFile := filepath.Join(dst, "stale.txt")
		s.Require().NoError(os.WriteFile(staleFile, []byte("old"), 0o644))

		s.Require().NoError(ExtractTo("anskills-migrate", dst))

		_, err := os.Stat(staleFile)
		s.ErrorIs(err, os.ErrNotExist)
		s.FileExists(filepath.Join(dst, "SKILL.md"))
	})

	s.Run("unknown skill", func() {
		s.Require().Error(ExtractTo("nonexistent", s.T().TempDir()))
	})
}
