package store

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/suite"
	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/discover"
	"github.com/xchacha20-poly1305/anskills/source"
)

type ManagerSuite struct {
	suite.Suite
}

func TestManagerSuite(t *testing.T) {
	suite.Run(t, new(ManagerSuite))
}

func (s *ManagerSuite) TestHashDirDeterminismCRLFExcludedAndSymlinks() {
	dirLF := s.T().TempDir()
	dirCRLF := s.T().TempDir()

	s.writeTestFile(filepath.Join(dirLF, "SKILL.md"), "---\nname: alpha\n---\nline1\nline2\n", 0o644)
	s.writeTestFile(filepath.Join(dirLF, "scripts", "run.sh"), "#!/bin/sh\necho hi\n", 0o755)
	// Binary file with NUL byte must NOT have CRLF normalized.
	binContent := []byte{'A', 0x00, '\r', '\n', 'B'}
	s.Require().NoError(os.WriteFile(filepath.Join(dirLF, "data.bin"), binContent, 0o644))

	s.writeTestFile(filepath.Join(dirCRLF, "SKILL.md"), "---\r\nname: alpha\r\n---\r\nline1\r\nline2\r\n", 0o644)
	s.writeTestFile(filepath.Join(dirCRLF, "scripts", "run.sh"), "#!/bin/sh\r\necho hi\r\n", 0o755)
	s.Require().NoError(os.WriteFile(filepath.Join(dirCRLF, "data.bin"), binContent, 0o644))

	// Excluded dirs/files should not affect the hash.
	s.writeTestFile(filepath.Join(dirCRLF, ".git", "HEAD"), "ref: refs/heads/main\n", 0o644)
	s.writeTestFile(filepath.Join(dirCRLF, ".claude-plugin", "plugin.json"), `{"name":"x"}`, 0o644)
	s.writeTestFile(filepath.Join(dirCRLF, ".codex-plugin", "plugin.json"), `{"name":"x"}`, 0o644)
	s.writeTestFile(filepath.Join(dirCRLF, ".cursor-plugin", "plugin.json"), `{"name":"x"}`, 0o644)
	s.writeTestFile(filepath.Join(dirCRLF, ".grok-plugin", "plugin.json"), `{"name":"x"}`, 0o644)
	s.writeTestFile(filepath.Join(dirCRLF, "__pycache__", "mod.pyc"), "junk", 0o644)
	s.writeTestFile(filepath.Join(dirCRLF, ".DS_Store"), "junk", 0o644)

	// Unsafe symlinks (broken, loop, outside root) should be skipped safely.
	outsideFile := filepath.Join(s.T().TempDir(), "secret.txt")
	s.writeTestFile(outsideFile, "secret", 0o644)
	s.Require().NoError(os.Symlink(outsideFile, filepath.Join(dirCRLF, "escape.txt")))
	s.Require().NoError(os.Symlink(filepath.Join(dirCRLF, "does-not-exist"), filepath.Join(dirCRLF, "broken.txt")))
	s.Require().NoError(os.Symlink(dirCRLF, filepath.Join(dirCRLF, "loopdir")))

	h1, err := HashDir(dirLF)
	s.Require().NoError(err)
	h2, err := HashDir(dirCRLF)
	s.Require().NoError(err)

	s.True(strings.HasPrefix(h1, "sha256:"))
	s.Len(h1, len("sha256:")+64)
	s.Equal(h1, h2, "expected CRLF and excluded files to produce identical hash")

	// Verify binary files keep CRLF distinct from LF.
	dirBinLF := s.T().TempDir()
	s.writeTestFile(filepath.Join(dirBinLF, "SKILL.md"), "---\nname: alpha\n---\nline1\nline2\n", 0o644)
	s.writeTestFile(filepath.Join(dirBinLF, "scripts", "run.sh"), "#!/bin/sh\necho hi\n", 0o755)
	s.Require().NoError(os.WriteFile(filepath.Join(dirBinLF, "data.bin"), []byte{'A', 0x00, '\n', 'B'}, 0o644))

	h3, err := HashDir(dirBinLF)
	s.Require().NoError(err)
	s.NotEqual(h1, h3, "expected binary CRLF change to alter hash")
}

func (s *ManagerSuite) TestCopySkillDirSecurityAndPermissions() {
	src := s.T().TempDir()
	s.writeTestFile(filepath.Join(src, "SKILL.md"), "---\nname: sec\n---\n", 0o644)
	s.writeTestFile(filepath.Join(src, "bin", "tool.sh"), "#!/bin/sh\n", 0o755)
	s.writeTestFile(filepath.Join(src, ".claude-plugin", "plugin.json"), `{}`, 0o644)

	dst := filepath.Join(s.T().TempDir(), "out")
	s.Require().NoError(CopySkillDir(src, dst))

	info, err := os.Stat(filepath.Join(dst, "bin", "tool.sh"))
	s.Require().NoError(err)
	s.NotZero(info.Mode()&0o111, "expected executable bit preserved, got mode %v", info.Mode())

	_, err = os.Stat(filepath.Join(dst, ".claude-plugin"))
	s.ErrorIs(err, os.ErrNotExist)

	// Symlink escaping src must be rejected.
	outside := filepath.Join(s.T().TempDir(), "outside.txt")
	s.writeTestFile(outside, "nope", 0o644)
	s.Require().NoError(os.Symlink(outside, filepath.Join(src, "evil")))
	s.Error(CopySkillDir(src, filepath.Join(s.T().TempDir(), "out2")))
}

func (s *ManagerSuite) TestEnsureSymlinkForceBehavior() {
	dir := s.T().TempDir()
	target1 := filepath.Join(dir, "store1")
	target2 := filepath.Join(dir, "store2")
	s.writeTestFile(filepath.Join(target1, "SKILL.md"), "1", 0o644)
	s.writeTestFile(filepath.Join(target2, "SKILL.md"), "2", 0o644)

	linkPath := filepath.Join(dir, "targets", "my-skill")
	s.Require().NoError(EnsureSymlink(target1, linkPath, false))
	// Idempotent when already pointing to target1.
	s.Require().NoError(EnsureSymlink(target1, linkPath, false))
	// Fails when pointing elsewhere and force=false.
	s.Error(EnsureSymlink(target2, linkPath, false))
	// Succeeds with force=true.
	s.Require().NoError(EnsureSymlink(target2, linkPath, true))

	got, err := os.Readlink(linkPath)
	s.Require().NoError(err)
	s.Equal(target2, got)
}

func (s *ManagerSuite) TestGlobalInstallLinkModeAndListAndRemove() {
	mgr, paths, _ := s.newTestManager()
	_, bareDir := s.initBareSkillRepo(map[string]string{
		"skills/alpha/SKILL.md":       "---\nname: alpha\ndescription: Alpha skill\n---\n# Alpha\n",
		"skills/alpha/scripts/run.sh": "#!/bin/sh\necho alpha\n",
		"skills/beta/SKILL.md":        "---\nname: beta\ndescription: Beta skill\n---\n# Beta\n",
	})

	ctx := context.Background()
	res, err := mgr.Install(ctx, InstallRequest{
		RawSource: bareDir,
		Skills:    []string{"alpha"},
		Scope:     config.ScopeGlobal,
		Targets:   []string{"agents", "antigravity", "claude-code"},
	})
	s.Require().NoError(err)
	s.Require().Len(res.Skills, 1)

	rec := res.Skills[0]
	s.Equal(ModeLink, rec.Mode)
	s.Equal("global:alpha", rec.ID)
	s.Require().Len(rec.Targets, 3)

	for _, tr := range rec.Targets {
		info, err := os.Lstat(tr.Path)
		s.Require().NoError(err)
		s.NotZero(info.Mode()&os.ModeSymlink, "expected symlink at %s", tr.Path)

		target, err := os.Readlink(tr.Path)
		s.Require().NoError(err)
		s.Equal(rec.StorePath, target)
	}

	// List clean.
	statuses, err := mgr.List(ctx, ListRequest{Scope: config.ScopeGlobal, CheckDirty: true})
	s.Require().NoError(err)
	s.Require().Len(statuses, 1)
	s.False(statuses[0].Dirty)
	s.False(statuses[0].Missing)

	// Edit canonical store file -> Dirty=true.
	s.writeTestFile(filepath.Join(rec.StorePath, "extra.txt"), "modified", 0o644)
	statuses, err = mgr.List(ctx, ListRequest{Scope: config.ScopeGlobal, CheckDirty: true})
	s.Require().NoError(err)
	s.Require().Len(statuses, 1)
	s.True(statuses[0].Dirty)

	// Partial target removal keeps store dir and remaining targets.
	remPartial, err := mgr.Remove(ctx, RemoveRequest{
		Names:   []string{"alpha"},
		Scope:   config.ScopeGlobal,
		Targets: []string{"claude-code"},
	})
	s.Require().NoError(err)
	s.Require().Len(remPartial.Items, 1)
	s.False(remPartial.Items[0].RemovedFull)
	s.DirExists(rec.StorePath)

	// Full removal cleans up remaining targets and store dir.
	remFull, err := mgr.Remove(ctx, RemoveRequest{
		Names: []string{"alpha"},
		Scope: config.ScopeGlobal,
	})
	s.Require().NoError(err)
	s.Require().Len(remFull.Items, 1)
	s.True(remFull.Items[0].RemovedFull)
	s.True(remFull.Items[0].RemovedStore)

	_, err = os.Stat(rec.StorePath)
	s.ErrorIs(err, os.ErrNotExist)

	st, err := LoadGlobalState(paths.StateFile)
	s.Require().NoError(err)
	s.Empty(st.Skills)
}

func (s *ManagerSuite) TestProjectInstallDeduplicationSyncAndFrozen() {
	mgr, paths, _ := s.newTestManager()
	_, bareDir := s.initBareSkillRepo(map[string]string{
		"skills/gamma/SKILL.md": "---\nname: gamma\ndescription: Gamma\n---\n# Gamma\n",
	})

	projectDir := s.T().TempDir()
	ctx := context.Background()

	// Both "agents" and "antigravity" resolve to ".agents/skills" in project scope!
	res, err := mgr.Install(ctx, InstallRequest{
		RawSource:   bareDir,
		Skills:      []string{"gamma"},
		Scope:       config.ScopeProject,
		ProjectRoot: projectDir,
		Targets:     []string{"agents", "antigravity", "claude-code"},
	})
	s.Require().NoError(err)
	s.Require().Len(res.Skills, 1)

	rec := res.Skills[0]
	s.Equal(ModeCopy, rec.Mode)
	s.Require().Len(rec.Targets, 2)
	s.Equal(".agents/skills/gamma", rec.Targets[0].Path)
	s.Equal(".claude/skills/gamma", rec.Targets[1].Path)

	// Verify project was registered in state.json.
	st, err := LoadGlobalState(paths.StateFile)
	s.Require().NoError(err)
	s.Contains(st.Projects, filepath.Clean(projectDir))

	// Delete target directories on disk, leaving only anskills.lock.json, and Sync.
	s.Require().NoError(os.RemoveAll(filepath.Join(projectDir, ".agents")))
	s.Require().NoError(os.RemoveAll(filepath.Join(projectDir, ".claude")))

	syncRes, err := mgr.Sync(ctx, SyncRequest{
		ProjectRoot: projectDir,
		Frozen:      true,
	})
	s.Require().NoError(err)
	s.Require().Len(syncRes.Items, 1)
	s.Equal(rec.ContentHash, syncRes.Items[0].ContentHash)
	s.FileExists(filepath.Join(projectDir, ".agents", "skills", "gamma", "SKILL.md"))
	s.FileExists(filepath.Join(projectDir, ".claude", "skills", "gamma", "SKILL.md"))

	// Tamper with lockfile hash -> Sync --frozen must return integrity error.
	lock, err := LoadProjectLock(projectDir)
	s.Require().NoError(err)
	s.Require().Len(lock.Skills, 1)
	lock.Skills[0].ContentHash = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	s.Require().NoError(SaveProjectLock(projectDir, lock))

	_, err = mgr.Sync(ctx, SyncRequest{ProjectRoot: projectDir, Frozen: true})
	s.Error(err)
}

func (s *ManagerSuite) TestCustomPathInstallModeOverridesAndPluginExtraction() {
	mgr, _, _ := s.newTestManager()
	_, bareDir := s.initBareSkillRepo(map[string]string{
		".claude-plugin/marketplace.json":                         `{"name":"mkt","plugins":[{"name":"suite","source":"./plugins/suite"}]}`,
		"plugins/suite/.claude-plugin/plugin.json":                `{"name":"suite","skills":["./skills/my-skill"]}`,
		"plugins/suite/skills/my-skill/SKILL.md":                  "---\nname: my-skill\n---\n# My Skill\n",
		"plugins/suite/skills/my-skill/.codex-plugin/plugin.json": `{"strip":"me"}`,
	})

	ctx := context.Background()
	customCopyDir := filepath.Join(s.T().TempDir(), "custom-copy")
	resCopy, err := mgr.Install(ctx, InstallRequest{
		RawSource:   bareDir,
		Plugins:     []string{"suite"},
		RenameAs:    "renamed-skill",
		CustomPaths: []string{customCopyDir},
	})
	s.Require().NoError(err)
	s.Require().Len(resCopy.Skills, 1)
	s.Equal(config.ScopeCustom, resCopy.Skills[0].Scope)
	s.Equal(ModeCopy, resCopy.Skills[0].Mode)

	installedSkillDir := filepath.Join(customCopyDir, "renamed-skill")
	s.FileExists(filepath.Join(installedSkillDir, "SKILL.md"))
	_, err = os.Stat(filepath.Join(installedSkillDir, ".codex-plugin"))
	s.ErrorIs(err, os.ErrNotExist)

	// Custom path with --link override.
	customLinkDir := filepath.Join(s.T().TempDir(), "custom-link")
	resLink, err := mgr.Install(ctx, InstallRequest{
		RawSource:   bareDir,
		Plugins:     []string{"suite"},
		CustomPaths: []string{customLinkDir},
		Mode:        ModeLink,
	})
	s.Require().NoError(err)
	s.Require().Len(resLink.Skills, 1)
	s.Equal(ModeLink, resLink.Skills[0].Mode)

	linkPath := filepath.Join(customLinkDir, "my-skill")
	info, err := os.Lstat(linkPath)
	s.Require().NoError(err)
	s.NotZero(info.Mode()&os.ModeSymlink, "expected symlink at %s", linkPath)
}

func (s *ManagerSuite) TestUpdateFlows() {
	mgr, _, _ := s.newTestManager()
	workDir, bareDir := s.initBareSkillRepo(map[string]string{
		"skills/up/SKILL.md":  "---\nname: up\n---\nv1\n",
		"skills/pin/SKILL.md": "---\nname: pin\n---\nv1\n",
	})
	s.runGit(workDir, "tag", "v1.0.0")
	s.runGit(bareDir, "fetch", workDir, "refs/tags/v1.0.0:refs/tags/v1.0.0")

	ctx := context.Background()

	// Install "up" on default branch and "pin" pinned to tag v1.0.0.
	resUp, err := mgr.Install(ctx, InstallRequest{
		RawSource: bareDir,
		Skills:    []string{"up"},
		Scope:     config.ScopeGlobal,
		Targets:   []string{"agents"},
	})
	s.Require().NoError(err)
	s.Require().Len(resUp.Skills, 1)

	_, err = mgr.Install(ctx, InstallRequest{
		RawSource: bareDir,
		Ref:       "v1.0.0",
		Skills:    []string{"pin"},
		Scope:     config.ScopeGlobal,
		Targets:   []string{"agents"},
	})
	s.Require().NoError(err)

	// Install a builtin skill too.
	_, err = mgr.InstallBuiltin(ctx, BuiltinInstallRequest{
		Name:    "helper",
		FS:      fstest.MapFS{"SKILL.md": &fstest.MapFile{Data: []byte("---\nname: helper\n---\n"), Mode: 0o644}},
		Scope:   config.ScopeGlobal,
		Targets: []string{"agents"},
	})
	s.Require().NoError(err)

	// Up-to-date check (no new commits).
	upd1, err := mgr.Update(ctx, UpdateRequest{Scope: config.ScopeGlobal})
	s.Require().NoError(err)
	statusByName := map[string]UpdateStatus{}
	for _, it := range upd1.Items {
		statusByName[it.Name] = it.Status
	}
	s.Equal(StatusUpToDate, statusByName["up"])
	s.Equal(StatusPinned, statusByName["pin"])
	s.Equal(StatusSkippedBuiltin, statusByName["helper"])

	// Push a new commit updating both skills + move v2.0.0 tag.
	s.writeTestFile(filepath.Join(workDir, "skills", "up", "SKILL.md"), "---\nname: up\n---\nv2\n", 0o644)
	s.writeTestFile(filepath.Join(workDir, "skills", "pin", "SKILL.md"), "---\nname: pin\n---\nv2\n", 0o644)
	s.runGit(workDir, "add", ".")
	s.runGit(workDir, "commit", "-m", "v2")
	s.runGit(workDir, "tag", "v2.0.0")
	s.runGit(workDir, "push", "origin", "HEAD", "--tags")

	// DryRun reports update_available without mutating disk.
	updDry, err := mgr.Update(ctx, UpdateRequest{
		Names:  []string{"up"},
		Scope:  config.ScopeGlobal,
		DryRun: true,
	})
	s.Require().NoError(err)
	s.Require().Len(updDry.Items, 1)
	s.Equal(StatusUpdateAvailable, updDry.Items[0].Status)

	dataAfterDry, err := os.ReadFile(filepath.Join(resUp.Skills[0].StorePath, "SKILL.md"))
	s.Require().NoError(err)
	s.Contains(string(dataAfterDry), "v1")

	// Dirty local edit causes Update to skip with StatusDirty unless Force=true.
	s.writeTestFile(filepath.Join(resUp.Skills[0].StorePath, "SKILL.md"), "---\nname: up\n---\nlocal-edit\n", 0o644)
	updDirty, err := mgr.Update(ctx, UpdateRequest{Names: []string{"up"}, Scope: config.ScopeGlobal})
	s.Require().NoError(err)
	s.Require().Len(updDirty.Items, 1)
	s.Equal(StatusDirty, updDirty.Items[0].Status)

	// Force=true updates dirty skill to v2.
	updForce, err := mgr.Update(ctx, UpdateRequest{Names: []string{"up"}, Scope: config.ScopeGlobal, Force: true})
	s.Require().NoError(err)
	s.Require().Len(updForce.Items, 1)
	s.Equal(StatusUpdated, updForce.Items[0].Status)

	dataAfterForce, err := os.ReadFile(filepath.Join(resUp.Skills[0].StorePath, "SKILL.md"))
	s.Require().NoError(err)
	s.Contains(string(dataAfterForce), "v2")

	// RefOverride updates pinned skill to v2.0.0.
	updRef, err := mgr.Update(ctx, UpdateRequest{
		Names:       []string{"pin"},
		Scope:       config.ScopeGlobal,
		RefOverride: "v2.0.0",
	})
	s.Require().NoError(err)
	s.Require().Len(updRef.Items, 1)
	s.Equal(StatusUpdated, updRef.Items[0].Status)
}

func (s *ManagerSuite) TestInstallBuiltinFromMapFS() {
	mgr, _, _ := s.newTestManager()
	ctx := context.Background()

	memFS := fstest.MapFS{
		"SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: built-in-one\ndescription: Embedded\n---\n# Builtin\n"),
			Mode: 0o644,
		},
		"scripts/check.sh": &fstest.MapFile{
			Data: []byte("#!/bin/sh\nexit 0\n"),
			Mode: 0o755,
		},
	}

	projectDir := s.T().TempDir()
	res, err := mgr.InstallBuiltin(ctx, BuiltinInstallRequest{
		Name:        "built-in-one",
		FS:          memFS,
		Scope:       config.ScopeProject,
		ProjectRoot: projectDir,
		Targets:     []string{"agents"},
	})
	s.Require().NoError(err)
	s.Require().Len(res.Skills, 1)
	s.Equal("builtin", res.Skills[0].Source.Provider)

	scriptInfo, err := os.Stat(filepath.Join(projectDir, ".agents", "skills", "built-in-one", "scripts", "check.sh"))
	s.Require().NoError(err)
	s.NotZero(scriptInfo.Mode()&0o111, "expected executable bit preserved, got mode %v", scriptInfo.Mode())

	statuses, err := mgr.List(ctx, ListRequest{
		Scope:       config.ScopeProject,
		ProjectRoot: projectDir,
		CheckDirty:  true,
	})
	s.Require().NoError(err)
	s.Require().Len(statuses, 1)
	s.False(statuses[0].Dirty)
	s.False(statuses[0].Missing)
}

func (s *ManagerSuite) TestHashFSMatchesHashDir() {
	memFS := fstest.MapFS{
		"SKILL.md": &fstest.MapFile{
			Data: []byte("---\r\nname: alpha\r\n---\r\nline1\r\nline2\r\n"),
			Mode: 0o644,
		},
		"scripts/run.sh": &fstest.MapFile{
			Data: []byte("#!/bin/sh\necho hi\n"),
			Mode: 0o755,
		},
		"data.bin": &fstest.MapFile{
			Data: []byte{'A', 0x00, '\r', '\n', 'B'},
			Mode: 0o644,
		},
		".DS_Store": &fstest.MapFile{
			Data: []byte("ignored"),
			Mode: 0o644,
		},
		"__pycache__/cache.pyc": &fstest.MapFile{
			Data: []byte("ignored"),
			Mode: 0o644,
		},
	}

	fsHash, err := HashFS(memFS)
	s.Require().NoError(err)

	dst := filepath.Join(s.T().TempDir(), "alpha")
	s.Require().NoError(CopyFromFS(memFS, dst))

	dirHash, err := HashDir(dst)
	s.Require().NoError(err)
	s.Equal(dirHash, fsHash)
}

func (s *ManagerSuite) TestUpdateBuiltinSkills() {
	mgr, _, _ := s.newTestManager()
	ctx := context.Background()

	embedded := map[string]fstest.MapFS{
		"guide": {
			"SKILL.md": &fstest.MapFile{
				Data: []byte("---\nname: guide\n---\nv1\n"),
				Mode: 0o644,
			},
		},
	}
	mgr.builtinFS = func(name string) (fs.FS, error) {
		sub, ok := embedded[name]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return sub, nil
	}

	// Install globally (link mode) and in a project (copy mode), plus a removed builtin.
	resGlobal, err := mgr.InstallBuiltin(ctx, BuiltinInstallRequest{
		Name:    "guide",
		FS:      embedded["guide"],
		Scope:   config.ScopeGlobal,
		Targets: []string{"agents"},
	})
	s.Require().NoError(err)
	s.Require().Len(resGlobal.Skills, 1)

	projectDir := s.T().TempDir()
	resProj, err := mgr.InstallBuiltin(ctx, BuiltinInstallRequest{
		Name:        "guide",
		FS:          embedded["guide"],
		Scope:       config.ScopeProject,
		ProjectRoot: projectDir,
		Targets:     []string{"agents"},
	})
	s.Require().NoError(err)
	s.Require().Len(resProj.Skills, 1)

	_, err = mgr.InstallBuiltin(ctx, BuiltinInstallRequest{
		Name:    "legacy-removed",
		FS:      fstest.MapFS{"SKILL.md": &fstest.MapFile{Data: []byte("---\nname: legacy-removed\n---\n"), Mode: 0o644}},
		Scope:   config.ScopeGlobal,
		Targets: []string{"agents"},
	})
	s.Require().NoError(err)

	// Unchanged builtin reports up_to_date; missing builtin reports skipped_builtin.
	updSame, err := mgr.Update(ctx, UpdateRequest{Scope: config.ScopeGlobal})
	s.Require().NoError(err)
	statusByName := map[string]UpdateStatus{}
	for _, it := range updSame.Items {
		statusByName[it.Name] = it.Status
	}
	s.Equal(StatusUpToDate, statusByName["guide"])
	s.Equal(StatusSkippedBuiltin, statusByName["legacy-removed"])

	// Simulate an upgraded binary with v2 of "guide".
	embedded["guide"] = fstest.MapFS{
		"SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: guide\n---\nv2\n"),
			Mode: 0o644,
		},
	}
	v2Hash, err := HashFS(embedded["guide"])
	s.Require().NoError(err)

	// DryRun reports update_available without mutating disk.
	updDry, err := mgr.Update(ctx, UpdateRequest{
		Names:  []string{"guide"},
		Scope:  config.ScopeGlobal,
		DryRun: true,
	})
	s.Require().NoError(err)
	s.Require().Len(updDry.Items, 1)
	s.Equal(StatusUpdateAvailable, updDry.Items[0].Status)
	s.Equal(v2Hash, updDry.Items[0].NewHash)

	globalContent, err := os.ReadFile(filepath.Join(resGlobal.Skills[0].StorePath, "SKILL.md"))
	s.Require().NoError(err)
	s.Contains(string(globalContent), "v1")

	// Local edit on global skill triggers dirty skip unless Force=true.
	s.writeTestFile(filepath.Join(resGlobal.Skills[0].StorePath, "SKILL.md"), "---\nname: guide\n---\nlocal edit\n", 0o644)
	updDirty, err := mgr.Update(ctx, UpdateRequest{
		Names: []string{"guide"},
		Scope: config.ScopeGlobal,
	})
	s.Require().NoError(err)
	s.Require().Len(updDirty.Items, 1)
	s.Equal(StatusDirty, updDirty.Items[0].Status)

	// Force overwrites dirty global skill and persists updated hash.
	updForce, err := mgr.Update(ctx, UpdateRequest{
		Names: []string{"guide"},
		Scope: config.ScopeGlobal,
		Force: true,
	})
	s.Require().NoError(err)
	s.Require().Len(updForce.Items, 1)
	s.Equal(StatusUpdated, updForce.Items[0].Status)
	s.Equal(v2Hash, updForce.Items[0].NewHash)

	globalContent, err = os.ReadFile(filepath.Join(resGlobal.Skills[0].StorePath, "SKILL.md"))
	s.Require().NoError(err)
	s.Contains(string(globalContent), "v2")

	state, err := LoadGlobalState(mgr.Paths.StateFile)
	s.Require().NoError(err)
	var globalRec *SkillRecord
	for i := range state.Skills {
		if state.Skills[i].Name == "guide" {
			globalRec = &state.Skills[i]
		}
	}
	s.Require().NotNil(globalRec)
	s.Equal(v2Hash, globalRec.ContentHash)

	// Clean project-scoped builtin skill updates without Force and updates lockfile.
	updProj, err := mgr.Update(ctx, UpdateRequest{
		Scope:       config.ScopeProject,
		ProjectRoot: projectDir,
	})
	s.Require().NoError(err)
	s.Require().Len(updProj.Items, 1)
	s.Equal(StatusUpdated, updProj.Items[0].Status)
	s.Equal(v2Hash, updProj.Items[0].NewHash)

	projContent, err := os.ReadFile(filepath.Join(projectDir, ".agents", "skills", "guide", "SKILL.md"))
	s.Require().NoError(err)
	s.Contains(string(projContent), "v2")

	lock, err := LoadProjectLock(projectDir)
	s.Require().NoError(err)
	s.Require().Len(lock.Skills, 1)
	s.Equal(v2Hash, lock.Skills[0].ContentHash)
}

func (s *ManagerSuite) TestDiscoverAndAllProjectsAndCommitPinUpdate() {
	mgr, _, _ := s.newTestManager()
	workDir, bareDir := s.initBareSkillRepo(map[string]string{
		"skills/proj-skill/SKILL.md": "---\nname: proj-skill\n---\nv1\n",
		"skills/pin-sha/SKILL.md":    "---\nname: pin-sha\n---\nv1\n",
	})
	firstCommit := strings.TrimSpace(s.runGitOutput(workDir, "rev-parse", "HEAD"))

	ctx := context.Background()
	disc, err := mgr.Discover(ctx, bareDir, source.ParseOptions{}, discover.Options{})
	s.Require().NoError(err)
	s.Equal(firstCommit, disc.HeadCommit)
	s.Len(disc.Skills, 2)

	projDir := s.T().TempDir()
	_, err = mgr.Install(ctx, InstallRequest{
		RawSource:   bareDir,
		Skills:      []string{"proj-skill"},
		Scope:       config.ScopeProject,
		ProjectRoot: projDir,
		Targets:     []string{"agents"},
	})
	s.Require().NoError(err)

	_, err = mgr.Install(ctx, InstallRequest{
		RawSource: bareDir,
		Ref:       firstCommit[:7],
		Skills:    []string{"pin-sha"},
		Scope:     config.ScopeGlobal,
		Targets:   []string{"agents"},
	})
	s.Require().NoError(err)

	// Push commit v2.
	s.writeTestFile(filepath.Join(workDir, "skills", "proj-skill", "SKILL.md"), "---\nname: proj-skill\n---\nv2\n", 0o644)
	s.writeTestFile(filepath.Join(workDir, "skills", "pin-sha", "SKILL.md"), "---\nname: pin-sha\n---\nv2\n", 0o644)
	s.runGit(workDir, "add", ".")
	s.runGit(workDir, "commit", "-m", "v2")
	s.runGit(workDir, "push", "origin", "HEAD")

	upd, err := mgr.Update(ctx, UpdateRequest{AllProjects: true})
	s.Require().NoError(err)
	byName := make(map[string]UpdateStatus)
	for _, it := range upd.Items {
		byName[it.Name] = it.Status
	}
	s.Equal(StatusUpdated, byName["proj-skill"])
	s.Equal(StatusPinned, byName["pin-sha"])
}

func (s *ManagerSuite) TestCommandInstallUpdateAndSync() {
	ctx := context.Background()
	mgr, _, _ := s.newTestManager()

	// Create a script that generates two skills from a version file so we can
	// verify single grouped execution, update detection, and sync security.
	scriptDir := s.T().TempDir()
	versionFile := filepath.Join(scriptDir, "version.txt")
	counterFile := filepath.Join(scriptDir, "runs.txt")
	s.writeTestFile(versionFile, "v1", 0o644)

	genScript := filepath.Join(scriptDir, "gen.sh")
	s.writeTestFile(genScript, `#!/bin/sh
set -e
out="$1"
ver=$(cat "`+versionFile+`")
echo x >> "`+counterFile+`"
mkdir -p "$out/skills/alpha" "$out/skills/beta"
printf '%s\n' '---' 'name: alpha' '---' "alpha $ver" > "$out/skills/alpha/SKILL.md"
printf '%s\n' '---' 'name: beta' '---' "beta $ver" > "$out/skills/beta/SKILL.md"
`, 0o755)

	cmdSpec := source.CommandSpec{
		Argv: []string{genScript, "{dir}"},
		Mode: source.CommandModeDir,
	}

	disc, err := mgr.DiscoverCommand(ctx, cmdSpec, discover.Options{})
	s.Require().NoError(err)
	s.Require().Len(disc.Skills, 2)
	s.Equal("command", disc.Spec.Provider)

	// Install both skills into project scope.
	projectRoot := filepath.Join(s.T().TempDir(), "proj")
	s.Require().NoError(os.MkdirAll(projectRoot, 0o755))

	inst, err := mgr.InstallCommand(ctx, CommandInstallRequest{
		Command:     cmdSpec,
		Scope:       config.ScopeProject,
		ProjectRoot: projectRoot,
		Targets:     []string{"agents"},
	})
	s.Require().NoError(err)
	s.Require().Len(inst.Skills, 2)
	s.Equal("command", inst.Skills[0].Source.Provider)
	s.Require().NotNil(inst.Skills[0].Source.Command)

	// Reset counter, then run Update (should be up-to-date, executed ONCE for both skills).
	s.Require().NoError(os.Remove(counterFile))
	upd, err := mgr.Update(ctx, UpdateRequest{Scope: config.ScopeProject, ProjectRoot: projectRoot})
	s.Require().NoError(err)
	s.Require().Len(upd.Items, 2)
	for _, it := range upd.Items {
		s.Equal(StatusUpToDate, it.Status)
	}
	runsData, err := os.ReadFile(counterFile)
	s.Require().NoError(err)
	s.Equal(1, strings.Count(string(runsData), "\n"), "grouped command skills should execute command once")

	// Bump version -> dry-run reports update-available.
	s.writeTestFile(versionFile, "v2", 0o644)
	dryUpd, err := mgr.Update(ctx, UpdateRequest{Scope: config.ScopeProject, ProjectRoot: projectRoot, DryRun: true})
	s.Require().NoError(err)
	for _, it := range dryUpd.Items {
		s.Equal(StatusUpdateAvailable, it.Status)
	}

	// Dirty one skill -> dirty skipped, the other updated.
	alphaPath := filepath.Join(projectRoot, ".agents", "skills", "alpha", "SKILL.md")
	s.writeTestFile(alphaPath, "locally modified\n", 0o644)

	realUpd, err := mgr.Update(ctx, UpdateRequest{Scope: config.ScopeProject, ProjectRoot: projectRoot})
	s.Require().NoError(err)
	byName := make(map[string]UpdateStatus)
	for _, it := range realUpd.Items {
		byName[it.Name] = it.Status
	}
	s.Equal(StatusDirty, byName["alpha"])
	s.Equal(StatusUpdated, byName["beta"])

	// Sync without AllowCommands must refuse.
	_, err = mgr.Sync(ctx, SyncRequest{ProjectRoot: projectRoot})
	s.Require().Error(err)
	s.Contains(err.Error(), "--allow-commands")

	// Sync with AllowCommands and Force succeeds (even when alpha was v1 in lockfile, let's test frozen mismatch first).
	_, err = mgr.Sync(ctx, SyncRequest{ProjectRoot: projectRoot, AllowCommands: true, Frozen: true, Force: true})
	s.Require().Error(err)
	s.Contains(err.Error(), "integrity mismatch")

	// Sync with AllowCommands + Force (non-frozen) restores both skills.
	syncRes, err := mgr.Sync(ctx, SyncRequest{ProjectRoot: projectRoot, AllowCommands: true, Force: true})
	s.Require().NoError(err)
	s.Require().Len(syncRes.Items, 2)
}

func (s *ManagerSuite) TestCommandStdoutNamelessRequiresAs() {
	ctx := context.Background()
	mgr, _, _ := s.newTestManager()

	cmdSpec := source.CommandSpec{
		Shell: `printf '# Plain markdown without frontmatter\n'`,
		Mode:  source.CommandModeStdout,
	}

	_, err := mgr.InstallCommand(ctx, CommandInstallRequest{
		Command: cmdSpec,
		Scope:   config.ScopeGlobal,
		Targets: []string{"agents"},
	})
	s.Require().Error(err)
	s.Contains(err.Error(), "--as")

	inst, err := mgr.InstallCommand(ctx, CommandInstallRequest{
		Command:  cmdSpec,
		RenameAs: "custom-stdout",
		Scope:    config.ScopeGlobal,
		Targets:  []string{"agents"},
	})
	s.Require().NoError(err)
	s.Require().Len(inst.Skills, 1)
	s.Equal("custom-stdout", inst.Skills[0].Name)
}

func (s *ManagerSuite) TestLocalNonGitDirLifecycle() {
	ctx := context.Background()
	mgr, _, _ := s.newTestManager()

	localDir := filepath.Join(s.T().TempDir(), "local-skills")
	s.writeTestFile(filepath.Join(localDir, "SKILL.md"), "---\nname: root-local\ndescription: root skill\n---\n# Root v1\n", 0o644)
	s.writeTestFile(filepath.Join(localDir, "skills", "child", "SKILL.md"), "---\nname: child-local\ndescription: child skill\n---\n# Child v1\n", 0o644)

	// Discover finds both skills without requiring a git repository.
	disc, err := mgr.Discover(ctx, localDir, source.ParseOptions{}, discover.Options{})
	s.Require().NoError(err)
	s.Empty(disc.HeadCommit)
	s.Require().Len(disc.Skills, 2)

	// Install globally.
	inst, err := mgr.Install(ctx, InstallRequest{
		RawSource: localDir,
		Skills:    []string{"child-local"},
		Scope:     config.ScopeGlobal,
		Targets:   []string{"agents"},
	})
	s.Require().NoError(err)
	s.Require().Len(inst.Skills, 1)
	s.Equal("child-local", inst.Skills[0].Name)
	s.Equal("local", inst.Skills[0].Source.Provider)
	s.Empty(inst.Skills[0].Source.Commit)
	s.Equal(localDir, inst.Skills[0].Source.CloneURL)

	// Update with no changes reports up-to-date.
	upd1, err := mgr.Update(ctx, UpdateRequest{Scope: config.ScopeGlobal})
	s.Require().NoError(err)
	s.Require().Len(upd1.Items, 1)
	s.Equal(StatusUpToDate, upd1.Items[0].Status)

	// RefOverride on a non-git local directory returns an error.
	_, err = mgr.Update(ctx, UpdateRequest{Scope: config.ScopeGlobal, RefOverride: "main"})
	s.Require().Error(err)
	s.Contains(err.Error(), "not a git repository")

	// Modify source file -> DryRun reports update available.
	s.writeTestFile(filepath.Join(localDir, "skills", "child", "SKILL.md"), "---\nname: child-local\ndescription: child skill\n---\n# Child v2\n", 0o644)
	updDry, err := mgr.Update(ctx, UpdateRequest{Scope: config.ScopeGlobal, DryRun: true})
	s.Require().NoError(err)
	s.Require().Len(updDry.Items, 1)
	s.Equal(StatusUpdateAvailable, updDry.Items[0].Status)

	// Dirty local installation is skipped unless Force=true.
	installedFile := filepath.Join(inst.Skills[0].StorePath, "SKILL.md")
	s.writeTestFile(installedFile, "locally edited\n", 0o644)
	updDirty, err := mgr.Update(ctx, UpdateRequest{Scope: config.ScopeGlobal})
	s.Require().NoError(err)
	s.Require().Len(updDirty.Items, 1)
	s.Equal(StatusDirty, updDirty.Items[0].Status)

	// Force update applies v2.
	updForce, err := mgr.Update(ctx, UpdateRequest{Scope: config.ScopeGlobal, Force: true})
	s.Require().NoError(err)
	s.Require().Len(updForce.Items, 1)
	s.Equal(StatusUpdated, updForce.Items[0].Status)

	gotContent, err := os.ReadFile(installedFile)
	s.Require().NoError(err)
	s.Contains(string(gotContent), "Child v2")

	// Project-scoped install + Sync (including frozen integrity check).
	projectRoot := filepath.Join(s.T().TempDir(), "proj")
	s.Require().NoError(os.MkdirAll(projectRoot, 0o755))

	projInst, err := mgr.Install(ctx, InstallRequest{
		RawSource:   localDir,
		Skills:      []string{"child-local"},
		Scope:       config.ScopeProject,
		ProjectRoot: projectRoot,
		Targets:     []string{"agents"},
	})
	s.Require().NoError(err)
	s.Require().Len(projInst.Skills, 1)

	// Remove target and restore via frozen Sync.
	targetPath := filepath.Join(projectRoot, filepath.FromSlash(projInst.Skills[0].Targets[0].Path))
	s.Require().NoError(os.RemoveAll(targetPath))
	syncRes, err := mgr.Sync(ctx, SyncRequest{ProjectRoot: projectRoot, Frozen: true})
	s.Require().NoError(err)
	s.Require().Len(syncRes.Items, 1)

	syncedContent, err := os.ReadFile(filepath.Join(targetPath, "SKILL.md"))
	s.Require().NoError(err)
	s.Contains(string(syncedContent), "Child v2")

	// Mutating source directory causes frozen Sync to fail integrity check.
	s.writeTestFile(filepath.Join(localDir, "skills", "child", "SKILL.md"), "---\nname: child-local\ndescription: child skill\n---\n# Child v3\n", 0o644)
	_, err = mgr.Sync(ctx, SyncRequest{ProjectRoot: projectRoot, Frozen: true, Force: true})
	s.Require().Error(err)
	s.Contains(err.Error(), "integrity mismatch")
}

func (s *ManagerSuite) newTestManager() (*Manager, config.Paths, string) {
	s.T().Helper()
	root := s.T().TempDir()
	home := filepath.Join(root, "home")
	dataDir := filepath.Join(root, "data")
	paths := config.Paths{
		ConfigFile: filepath.Join(root, "config.json"),
		DataDir:    dataDir,
		StoreDir:   filepath.Join(dataDir, "store"),
		StateFile:  filepath.Join(dataDir, "state.json"),
		LogFile:    filepath.Join(dataDir, "auto-update.log"),
	}
	cfg := config.Default()
	cfg.Targets = map[string]config.TargetConfig{
		"agents": {
			ProjectDir: ".agents/skills",
			GlobalDir:  filepath.Join(home, ".agents", "skills"),
		},
		"claude-code": {
			ProjectDir: ".claude/skills",
			GlobalDir:  filepath.Join(home, ".claude", "skills"),
		},
		"antigravity": {
			ProjectDir: ".agents/skills",
			GlobalDir:  filepath.Join(home, ".gemini", "config", "skills"),
		},
	}
	return NewManager(cfg, paths, nil), paths, home
}

func (s *ManagerSuite) TestUpdateDereferencedLinkTarget() {
	mgr, _, home := s.newTestManager()
	workDir, bareDir := s.initBareSkillRepo(map[string]string{
		"go/SKILL.md": "---\nname: go\n---\nv1\n",
	})
	ctx := context.Background()

	res, err := mgr.Install(ctx, InstallRequest{
		RawSource: bareDir,
		Scope:     config.ScopeGlobal,
		Targets:   []string{"agents", "antigravity"},
	})
	s.Require().NoError(err)
	s.Require().Len(res.Skills, 1)

	storePath := res.Skills[0].StorePath
	agTarget := filepath.Join(home, ".gemini", "config", "skills", "go")

	// Simulate an external tool dereferencing the antigravity symlink into an unmodified copy.
	s.Require().NoError(os.Remove(agTarget))
	s.Require().NoError(CopySkillDir(storePath, agTarget))

	info, err := os.Lstat(agTarget)
	s.Require().NoError(err)
	s.Zero(info.Mode()&os.ModeSymlink, "precondition: antigravity target should be a regular directory")

	// Push v2 upstream.
	s.writeTestFile(filepath.Join(workDir, "go", "SKILL.md"), "---\nname: go\n---\nv2\n", 0o644)
	s.runGit(workDir, "add", ".")
	s.runGit(workDir, "commit", "-m", "v2")
	s.runGit(workDir, "push", "origin", "main")

	// Update without --force should recognize the unmodified copy and restore the symlink.
	upd, err := mgr.Update(ctx, UpdateRequest{
		Names: []string{"go"},
		Scope: config.ScopeGlobal,
	})
	s.Require().NoError(err)
	s.Require().Len(upd.Items, 1)
	s.Equal(StatusUpdated, upd.Items[0].Status)

	info, err = os.Lstat(agTarget)
	s.Require().NoError(err)
	s.NotZero(info.Mode()&os.ModeSymlink, "antigravity target should be restored to a symlink")
	linkTarget, err := os.Readlink(agTarget)
	s.Require().NoError(err)
	s.Equal(storePath, linkTarget)

	content, err := os.ReadFile(filepath.Join(agTarget, "SKILL.md"))
	s.Require().NoError(err)
	s.Contains(string(content), "v2")

	// Now replace the symlink with a locally modified directory and push v3.
	s.Require().NoError(os.Remove(agTarget))
	s.Require().NoError(CopySkillDir(storePath, agTarget))
	s.writeTestFile(filepath.Join(agTarget, "SKILL.md"), "---\nname: go\n---\nlocal edit\n", 0o644)

	s.writeTestFile(filepath.Join(workDir, "go", "SKILL.md"), "---\nname: go\n---\nv3\n", 0o644)
	s.runGit(workDir, "add", ".")
	s.runGit(workDir, "commit", "-m", "v3")
	s.runGit(workDir, "push", "origin", "main")

	// Update without --force must fail and must NOT mutate storePath ahead of state.json.
	_, err = mgr.Update(ctx, UpdateRequest{
		Names: []string{"go"},
		Scope: config.ScopeGlobal,
	})
	s.Require().Error(err)
	s.Contains(err.Error(), "already exists (pass --force to overwrite)")

	storeContent, err := os.ReadFile(filepath.Join(storePath, "SKILL.md"))
	s.Require().NoError(err)
	s.Contains(string(storeContent), "v2", "storePath must remain untouched when target pre-flight fails")

	// Update with --force should overwrite the modified directory and update to v3.
	updForce, err := mgr.Update(ctx, UpdateRequest{
		Names: []string{"go"},
		Scope: config.ScopeGlobal,
		Force: true,
	})
	s.Require().NoError(err)
	s.Require().Len(updForce.Items, 1)
	s.Equal(StatusUpdated, updForce.Items[0].Status)

	info, err = os.Lstat(agTarget)
	s.Require().NoError(err)
	s.NotZero(info.Mode()&os.ModeSymlink)
	content, err = os.ReadFile(filepath.Join(agTarget, "SKILL.md"))
	s.Require().NoError(err)
	s.Contains(string(content), "v3")
}

func (s *ManagerSuite) initBareSkillRepo(files map[string]string) (workDir, bareDir string) {
	s.T().Helper()
	base := s.T().TempDir()
	bareDir = filepath.Join(base, "remote.git")
	workDir = filepath.Join(base, "work")

	s.runGit(base, "init", "--bare", bareDir)
	s.runGit(base, "clone", bareDir, workDir)
	s.runGit(workDir, "config", "user.name", "Test User")
	s.runGit(workDir, "config", "user.email", "test@example.com")
	s.runGit(workDir, "checkout", "-b", "main")

	for rel, content := range files {
		mode := os.FileMode(0o644)
		if strings.HasSuffix(rel, ".sh") {
			mode = 0o755
		}
		s.writeTestFile(filepath.Join(workDir, filepath.FromSlash(rel)), content, mode)
	}

	s.runGit(workDir, "add", ".")
	s.runGit(workDir, "commit", "-m", "initial commit")
	s.runGit(workDir, "push", "-u", "origin", "main")
	s.runGit(bareDir, "symbolic-ref", "HEAD", "refs/heads/main")
	return workDir, bareDir
}

func (s *ManagerSuite) writeTestFile(path, content string, mode os.FileMode) {
	s.T().Helper()
	s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
	s.Require().NoError(os.WriteFile(path, []byte(content), mode))
	s.Require().NoError(os.Chmod(path, mode))
}

func (s *ManagerSuite) runGit(dir string, args ...string) {
	s.T().Helper()
	_ = s.runGitOutput(dir, args...)
}

func (s *ManagerSuite) runGitOutput(dir string, args ...string) string {
	s.T().Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	s.Require().NoError(cmd.Run(), "git %v in %s failed:\n%s", args, dir, out.String())
	return out.String()
}
