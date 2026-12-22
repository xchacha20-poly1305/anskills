package source

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type GitSuite struct {
	suite.Suite
}

func TestGitSuite(t *testing.T) {
	suite.Run(t, new(GitSuite))
}

type gitFixture struct {
	bareDir   string
	fileURL   string
	c1        string
	c2        string
	altCommit string
}

func (s *GitSuite) setupGitFixture(allowFilter bool) gitFixture {
	s.T().Helper()

	root := s.T().TempDir()
	bareDir := filepath.Join(root, "bare.git")
	workDir := filepath.Join(root, "work")

	s.runGitTest("", "init", "--bare", bareDir)
	if allowFilter {
		s.runGitTest(bareDir, "config", "uploadpack.allowFilter", "true")
		s.runGitTest(bareDir, "config", "uploadpack.allowAnySHA1InWant", "true")
	}

	s.runGitTest("", "init", workDir)
	s.runGitTest(workDir, "config", "user.email", "test@example.com")
	s.runGitTest(workDir, "config", "user.name", "Test User")
	// Disable quotePath so test verification stays clean, and ensure UTF-8 paths work.
	s.runGitTest(workDir, "checkout", "-b", "main")

	s.writeFixtureFile(workDir, "README.md", "root readme v1\n")
	s.writeFixtureFile(workDir, "skills/pdf/SKILL.md", "# PDF v1\n")
	s.writeFixtureFile(workDir, "skills/pdf/helper.txt", "helper v1\n")
	s.writeFixtureFile(workDir, "skills/go/SKILL.md", "# Go v1\n")
	s.writeFixtureFile(workDir, "skills/with spaces/SKILL.md", "# Spaces v1\n")
	s.writeFixtureFile(workDir, "skills/unicode-文档/SKILL.md", "# Unicode v1\n")

	s.runGitTest(workDir, "add", ".")
	s.runGitTest(workDir, "commit", "-m", "commit 1")
	c1 := strings.TrimSpace(s.runGitTest(workDir, "rev-parse", "HEAD"))

	s.runGitTest(workDir, "tag", "-a", "v1.0", "-m", "release v1.0")
	s.runGitTest(workDir, "tag", "v1.0-light")

	// Branch feature/alt from c1.
	s.runGitTest(workDir, "checkout", "-b", "feature/alt")
	s.writeFixtureFile(workDir, "skills/alt/SKILL.md", "# Alt\n")
	s.runGitTest(workDir, "add", ".")
	s.runGitTest(workDir, "commit", "-m", "alt branch")
	altCommit := strings.TrimSpace(s.runGitTest(workDir, "rev-parse", "HEAD"))

	// Advance main to c2.
	s.runGitTest(workDir, "checkout", "main")
	s.writeFixtureFile(workDir, "skills/pdf/SKILL.md", "# PDF v2\n")
	s.writeFixtureFile(workDir, "skills/rust/SKILL.md", "# Rust v2\n")
	s.runGitTest(workDir, "add", ".")
	s.runGitTest(workDir, "commit", "-m", "commit 2")
	c2 := strings.TrimSpace(s.runGitTest(workDir, "rev-parse", "HEAD"))

	s.runGitTest(workDir, "push", bareDir, "main", "feature/alt", "--tags")
	s.runGitTest(bareDir, "symbolic-ref", "HEAD", "refs/heads/main")

	return gitFixture{
		bareDir:   bareDir,
		fileURL:   "file://" + bareDir,
		c1:        c1,
		c2:        c2,
		altCommit: altCommit,
	}
}

func (s *GitSuite) runGitTest(dir string, args ...string) string {
	s.T().Helper()
	var fullArgs []string
	if dir != "" {
		fullArgs = append(fullArgs, "-C", dir)
	}
	fullArgs = append(fullArgs, args...)
	cmd := exec.Command("git", fullArgs...)
	out, err := cmd.CombinedOutput()
	s.Require().NoError(err, "git %v failed:\n%s", fullArgs, out)
	return string(out)
}

func (s *GitSuite) writeFixtureFile(root, rel, content string) {
	s.T().Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	s.Require().NoError(os.MkdirAll(filepath.Dir(full), 0o755))
	s.Require().NoError(os.WriteFile(full, []byte(content), 0o644))
}

func (s *GitSuite) assertFileContent(path, want string) {
	s.T().Helper()
	got, err := os.ReadFile(path)
	s.Require().NoError(err)
	s.Equal(want, string(got))
}

func (s *GitSuite) TestResolveRemoteRef() {
	fix := s.setupGitFixture(false)
	ctx := s.T().Context()

	s.Run("default branch", func() {
		commit, kind, resolved, err := ResolveRemoteRef(ctx, fix.fileURL, "")
		s.Require().NoError(err)
		s.Equal(fix.c2, commit)
		s.Equal(RefBranch, kind)
		s.Equal("main", resolved)
	})

	s.Run("named branch", func() {
		commit, kind, resolved, err := ResolveRemoteRef(ctx, fix.fileURL, "feature/alt")
		s.Require().NoError(err)
		s.Equal(fix.altCommit, commit)
		s.Equal(RefBranch, kind)
		s.Equal("feature/alt", resolved)
	})

	s.Run("annotated tag resolves to peeled commit", func() {
		commit, kind, resolved, err := ResolveRemoteRef(ctx, fix.fileURL, "v1.0")
		s.Require().NoError(err)
		s.Equal(fix.c1, commit)
		s.Equal(RefTag, kind)
		s.Equal("v1.0", resolved)
	})

	s.Run("lightweight tag", func() {
		commit, kind, resolved, err := ResolveRemoteRef(ctx, fix.fileURL, "v1.0-light")
		s.Require().NoError(err)
		s.Equal(fix.c1, commit)
		s.Equal(RefTag, kind)
		s.Equal("v1.0-light", resolved)
	})

	s.Run("commit SHA", func() {
		commit, kind, resolved, err := ResolveRemoteRef(ctx, fix.fileURL, fix.c1[:7])
		s.Require().NoError(err)
		s.Equal(fix.c1[:7], commit)
		s.Equal(RefCommit, kind)
		s.Equal(fix.c1[:7], resolved)
	})

	s.Run("HEAD short commit SHA expands", func() {
		commit, kind, resolved, err := ResolveRemoteRef(ctx, fix.fileURL, fix.c2[:7])
		s.Require().NoError(err)
		s.Equal(fix.c2, commit)
		s.Equal(RefCommit, kind)
		s.Equal(fix.c2, resolved)
	})

	s.Run("nonexistent ref returns error", func() {
		_, _, _, err := ResolveRemoteRef(ctx, fix.fileURL, "does-not-exist")
		s.Error(err)
	})
}

func (s *GitSuite) TestOpenRepoTreeReadAndCheckout() {
	for _, allowFilter := range []bool{true, false} {
		name := "no_filter"
		if allowFilter {
			name = "partial_clone_filter"
		}
		s.Run(name, func() {
			fix := s.setupGitFixture(allowFilter)
			ctx := s.T().Context()

			spec, err := Parse(fix.fileURL, ParseOptions{})
			s.Require().NoError(err)

			var verbose bytes.Buffer
			sess, err := OpenRepo(ctx, spec, &verbose)
			s.Require().NoError(err)
			dir := sess.Dir()
			defer func() {
				s.NoError(sess.Close())
				_, statErr := os.Stat(dir)
				s.ErrorIs(statErr, os.ErrNotExist)
				// Second Close must be a safe no-op.
				s.NoError(sess.Close())
			}()

			s.Equal(fix.c2, sess.HeadCommit())
			ref, kind := sess.ResolvedRef()
			s.Equal("main", ref)
			s.Equal(RefBranch, kind)

			tree, err := sess.ListTree(ctx)
			s.Require().NoError(err)
			wantTree := []string{
				"README.md",
				"skills/go/SKILL.md",
				"skills/pdf/SKILL.md",
				"skills/pdf/helper.txt",
				"skills/rust/SKILL.md",
				"skills/unicode-文档/SKILL.md",
				"skills/with spaces/SKILL.md",
			}
			slices.Sort(tree)
			slices.Sort(wantTree)
			s.Equal(wantTree, tree)

			// Verify working tree has NOT been checked out yet.
			_, statErr := os.Stat(filepath.Join(dir, "README.md"))
			s.Require().ErrorIs(statErr, os.ErrNotExist)

			// ReadFiles without checking out working tree.
			files, err := sess.ReadFiles(ctx, []string{
				"skills/pdf/SKILL.md",
				"skills/with spaces/SKILL.md",
				"skills/unicode-文档/SKILL.md",
				"skills/missing/SKILL.md",
			})
			s.Require().NoError(err)
			s.Equal("# PDF v2\n", string(files["skills/pdf/SKILL.md"]))
			s.Equal("# Spaces v1\n", string(files["skills/with spaces/SKILL.md"]))
			s.Equal("# Unicode v1\n", string(files["skills/unicode-文档/SKILL.md"]))
			s.NotContains(files, "skills/missing/SKILL.md")

			// Sparse checkout of selected subdirs only.
			s.Require().NoError(sess.CheckoutSubdirs(ctx, []string{"skills/pdf", "skills/with spaces"}))
			s.assertFileContent(filepath.Join(dir, "skills/pdf/SKILL.md"), "# PDF v2\n")
			s.assertFileContent(filepath.Join(dir, "skills/pdf/helper.txt"), "helper v1\n")
			s.assertFileContent(filepath.Join(dir, "skills/with spaces/SKILL.md"), "# Spaces v1\n")

			for _, excluded := range []string{"README.md", "skills/go/SKILL.md", "skills/rust/SKILL.md", "skills/unicode-文档/SKILL.md"} {
				_, exclErr := os.Stat(filepath.Join(dir, filepath.FromSlash(excluded)))
				s.ErrorIs(exclErr, os.ErrNotExist, "expected %s NOT to be checked out", excluded)
			}

			// Full checkout with "." restores everything.
			s.Require().NoError(sess.CheckoutSubdirs(ctx, []string{"."}))
			s.assertFileContent(filepath.Join(dir, "README.md"), "root readme v1\n")
			s.assertFileContent(filepath.Join(dir, "skills/go/SKILL.md"), "# Go v1\n")
			s.assertFileContent(filepath.Join(dir, "skills/rust/SKILL.md"), "# Rust v2\n")
		})
	}
}

func (s *GitSuite) TestOpenRepoRefs() {
	fix := s.setupGitFixture(true)
	ctx := s.T().Context()

	s.Run("branch", func() {
		spec, err := Parse(fix.fileURL+"@feature/alt", ParseOptions{})
		s.Require().NoError(err)
		sess, err := OpenRepo(ctx, spec, nil)
		s.Require().NoError(err)
		defer sess.Close()

		s.Equal(fix.altCommit, sess.HeadCommit())
		ref, kind := sess.ResolvedRef()
		s.Equal("feature/alt", ref)
		s.Equal(RefBranch, kind)

		files, err := sess.ReadFiles(ctx, []string{"skills/alt/SKILL.md"})
		s.Require().NoError(err)
		s.Equal("# Alt\n", string(files["skills/alt/SKILL.md"]))
	})

	s.Run("annotated tag", func() {
		spec, err := Parse(fix.fileURL+"@v1.0", ParseOptions{})
		s.Require().NoError(err)
		sess, err := OpenRepo(ctx, spec, nil)
		s.Require().NoError(err)
		defer sess.Close()

		s.Equal(fix.c1, sess.HeadCommit())
		ref, kind := sess.ResolvedRef()
		s.Equal("v1.0", ref)
		s.Equal(RefTag, kind)

		files, err := sess.ReadFiles(ctx, []string{"skills/pdf/SKILL.md"})
		s.Require().NoError(err)
		s.Equal("# PDF v1\n", string(files["skills/pdf/SKILL.md"]))
	})

	s.Run("full commit SHA", func() {
		spec, err := Parse(fix.fileURL+"@"+fix.c1, ParseOptions{})
		s.Require().NoError(err)
		sess, err := OpenRepo(ctx, spec, nil)
		s.Require().NoError(err)
		defer sess.Close()

		s.Equal(fix.c1, sess.HeadCommit())
		ref, kind := sess.ResolvedRef()
		s.Equal(fix.c1, ref)
		s.Equal(RefCommit, kind)

		files, err := sess.ReadFiles(ctx, []string{"skills/pdf/SKILL.md", "skills/rust/SKILL.md"})
		s.Require().NoError(err)
		s.Equal("# PDF v1\n", string(files["skills/pdf/SKILL.md"]))
		s.NotContains(files, "skills/rust/SKILL.md")

		s.Require().NoError(sess.CheckoutSubdirs(ctx, []string{"skills/pdf"}))
		s.assertFileContent(filepath.Join(sess.Dir(), "skills/pdf/SKILL.md"), "# PDF v1\n")
		_, goErr := os.Stat(filepath.Join(sess.Dir(), "skills/go/SKILL.md"))
		s.ErrorIs(goErr, os.ErrNotExist)
	})

	s.Run("short commit SHA", func() {
		spec, err := Parse(fix.fileURL+"@"+fix.c1[:7], ParseOptions{})
		s.Require().NoError(err)
		sess, err := OpenRepo(ctx, spec, nil)
		s.Require().NoError(err)
		defer sess.Close()

		s.Equal(fix.c1, sess.HeadCommit())
		_, kind := sess.ResolvedRef()
		s.Equal(RefCommit, kind)
	})

	s.Run("plain local directory path", func() {
		spec, err := Parse(fix.bareDir, ParseOptions{})
		s.Require().NoError(err)
		sess, err := OpenRepo(ctx, spec, nil)
		s.Require().NoError(err)
		defer sess.Close()

		s.Equal(fix.c2, sess.HeadCommit())
	})

	s.Run("empty ReadFiles and invalid CheckoutSubdirs", func() {
		spec, err := Parse(fix.fileURL, ParseOptions{})
		s.Require().NoError(err)
		sess, err := OpenRepo(ctx, spec, nil)
		s.Require().NoError(err)
		defer sess.Close()

		empty, err := sess.ReadFiles(ctx, nil)
		s.Require().NoError(err)
		s.Empty(empty)
		s.Error(sess.CheckoutSubdirs(ctx, []string{"../escape"}))
	})

	s.Run("nonexistent ref returns error", func() {
		spec, err := Parse(fix.fileURL+"@missing-branch", ParseOptions{})
		s.Require().NoError(err)
		_, err = OpenRepo(ctx, spec, nil)
		s.Error(err)
	})
}

func (s *GitSuite) TestOpenRepoLocalNonGitDir() {
	ctx := s.T().Context()
	localDir := filepath.Join(s.T().TempDir(), "plain-skills")
	s.writeFixtureFile(localDir, "SKILL.md", "---\nname: root-skill\n---\nRoot v1\n")
	s.writeFixtureFile(localDir, "skills/sub/SKILL.md", "---\nname: sub-skill\n---\nSub v1\n")

	s.Run("plain directory path", func() {
		spec, err := Parse(localDir, ParseOptions{})
		s.Require().NoError(err)

		sess, err := OpenRepo(ctx, spec, nil)
		s.Require().NoError(err)
		s.True(sess.IsLocalDir())
		s.Equal(localDir, sess.Dir())
		s.Empty(sess.HeadCommit())
		ref, kind := sess.ResolvedRef()
		s.Empty(ref)
		s.Equal(RefDefault, kind)

		tree, err := sess.ListTree(ctx)
		s.Require().NoError(err)
		s.Equal([]string{"SKILL.md", "skills/sub/SKILL.md"}, tree)

		files, err := sess.ReadFiles(ctx, []string{"SKILL.md", "skills/sub/SKILL.md", "missing.txt"})
		s.Require().NoError(err)
		s.Contains(string(files["SKILL.md"]), "Root v1")
		s.Contains(string(files["skills/sub/SKILL.md"]), "Sub v1")
		s.NotContains(files, "missing.txt")

		s.NoError(sess.CheckoutSubdirs(ctx, []string{".", "skills/sub"}))
		s.Error(sess.CheckoutSubdirs(ctx, []string{"../escape"}))

		// Close must NOT delete the user's directory.
		s.NoError(sess.Close())
		s.NoError(sess.Close())
		s.assertFileContent(filepath.Join(localDir, "SKILL.md"), "---\nname: root-skill\n---\nRoot v1\n")
	})

	s.Run("file URL", func() {
		spec, err := Parse("file://"+localDir, ParseOptions{})
		s.Require().NoError(err)
		sess, err := OpenRepo(ctx, spec, nil)
		s.Require().NoError(err)
		defer sess.Close()
		s.True(sess.IsLocalDir())
		s.Equal(localDir, sess.Dir())
	})

	s.Run("ref on non-git local dir returns error", func() {
		spec, err := Parse(localDir, ParseOptions{Ref: "main"})
		s.Require().NoError(err)
		_, err = OpenRepo(ctx, spec, nil)
		s.Require().Error(err)
		s.Contains(err.Error(), "not a git repository")
	})

	s.Run("ResolveLocalDir distinguishes git repos and nested subdirs", func() {
		fix := s.setupGitFixture(false)
		_, ok := ResolveLocalDir(fix.bareDir)
		s.False(ok, "bare git repo must not be treated as non-git dir")
		_, ok = ResolveLocalDir("https://github.com/owner/repo.git")
		s.False(ok, "remote URL must not be treated as local dir")

		// A plain subdirectory inside a git repo is not itself a git repo root.
		workDir := filepath.Join(s.T().TempDir(), "repo")
		s.runGitTest("", "init", workDir)
		subDir := filepath.Join(workDir, "nested-skill")
		s.writeFixtureFile(subDir, "SKILL.md", "# Nested\n")

		_, ok = ResolveLocalDir(workDir)
		s.False(ok, "git working tree root must not be treated as non-git dir")
		gotDir, ok := ResolveLocalDir(subDir)
		s.True(ok, "subdirectory inside git repo should be treated as local non-git dir")
		s.Equal(subDir, gotDir)
	})
}
