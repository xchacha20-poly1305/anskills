package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing/fstest"

	"github.com/xchacha20-poly1305/anskills/config"
)

func (s *ManagerSuite) TestAddTargetsSameScopeGlobalLinkAndCustomPath() {
	ctx := context.Background()
	mgr, paths, home := s.newTestManager()
	customDir := filepath.Join(s.T().TempDir(), "custom-skills")

	skillFS := fstest.MapFS{
		"SKILL.md": {Data: []byte("---\nname: alpha\ndescription: alpha skill\n---\nhello\n")},
	}
	_, err := mgr.InstallBuiltin(ctx, BuiltinInstallRequest{
		Name:    "alpha",
		FS:      skillFS,
		Scope:   config.ScopeGlobal,
		Targets: []string{"agents"},
	})
	s.Require().NoError(err)

	// Add claude-code + custom path to existing global link skill.
	res, err := mgr.AddTargets(ctx, TargetAddRequest{
		Names:       []string{"alpha"},
		Scope:       config.ScopeGlobal,
		Targets:     []string{"claude-code"},
		CustomPaths: []string{customDir},
	})
	s.Require().NoError(err)
	s.Require().Len(res.Items, 1)
	s.Len(res.Items[0].AddedTargets, 2)
	s.Len(res.Items[0].Targets, 3)

	// Verify symlinks point to canonical store.
	state, err := LoadGlobalState(paths.StateFile)
	s.Require().NoError(err)
	s.Require().Len(state.Skills, 1)
	storePath := state.Skills[0].StorePath
	s.NotEmpty(storePath)

	for _, linkPath := range []string{
		filepath.Join(home, ".agents", "skills", "alpha"),
		filepath.Join(home, ".claude", "skills", "alpha"),
		filepath.Join(customDir, "alpha"),
	} {
		target, readErr := os.Readlink(linkPath)
		s.Require().NoError(readErr, "expected symlink at %s", linkPath)
		s.Equal(storePath, target)
	}

	// Re-adding an already attached target is a clean no-op.
	res2, err := mgr.AddTargets(ctx, TargetAddRequest{
		Names:   []string{"alpha"},
		Scope:   config.ScopeGlobal,
		Targets: []string{"claude-code"},
	})
	s.Require().NoError(err)
	s.Require().Len(res2.Items, 1)
	s.Empty(res2.Items[0].AddedTargets)
	s.Len(res2.Items[0].Targets, 3)

	// Conflict detection without --force, and overwrite with --force.
	conflictDir := filepath.Join(home, ".gemini", "config", "skills", "alpha")
	s.writeTestFile(filepath.Join(conflictDir, "SKILL.md"), "manual", 0o644)

	_, err = mgr.AddTargets(ctx, TargetAddRequest{
		Names:   []string{"alpha"},
		Scope:   config.ScopeGlobal,
		Targets: []string{"antigravity"},
	})
	s.Error(err)

	res3, err := mgr.AddTargets(ctx, TargetAddRequest{
		Names:   []string{"alpha"},
		Scope:   config.ScopeGlobal,
		Targets: []string{"antigravity"},
		Force:   true,
	})
	s.Require().NoError(err)
	s.Require().Len(res3.Items, 1)
	s.Len(res3.Items[0].AddedTargets, 1)
	gotLink, err := os.Readlink(conflictDir)
	s.Require().NoError(err)
	s.Equal(storePath, gotLink)
}

func (s *ManagerSuite) TestAddTargetsCrossScopeGlobalProjectCustom() {
	ctx := context.Background()
	mgr, paths, home := s.newTestManager()
	projRoot := s.T().TempDir()
	customDir := filepath.Join(s.T().TempDir(), "ext-skills")

	skillFS := fstest.MapFS{
		"SKILL.md": {Data: []byte("---\nname: beta\ndescription: beta skill\n---\nv1\n")},
	}
	_, err := mgr.InstallBuiltin(ctx, BuiltinInstallRequest{
		Name:    "beta",
		FS:      skillFS,
		Scope:   config.ScopeGlobal,
		Targets: []string{"agents"},
	})
	s.Require().NoError(err)

	// Deploy global -> project (creates anskills.lock.json and copies files locally).
	resProj, err := mgr.AddTargets(ctx, TargetAddRequest{
		Names:       []string{"beta"},
		Scope:       config.ScopeGlobal,
		ToScope:     config.ScopeProject,
		ProjectRoot: projRoot,
		Targets:     []string{"claude-code"},
	})
	s.Require().NoError(err)
	s.Require().Len(resProj.Items, 1)
	s.Equal(config.ScopeGlobal, resProj.Items[0].SourceScope)
	s.Equal(config.ScopeProject, resProj.Items[0].Scope)
	s.Len(resProj.Items[0].Targets, 1)

	projSkillFile := filepath.Join(projRoot, ".claude", "skills", "beta", "SKILL.md")
	data, err := os.ReadFile(projSkillFile)
	s.Require().NoError(err)
	s.Contains(string(data), "name: beta")

	lock, err := LoadProjectLock(projRoot)
	s.Require().NoError(err)
	s.Require().Len(lock.Skills, 1)
	s.Equal(ModeCopy, lock.Skills[0].Mode)
	s.Equal("builtin", lock.Skills[0].Source.Provider)

	// Project should be registered in global state.json.
	state, err := LoadGlobalState(paths.StateFile)
	s.Require().NoError(err)
	s.Contains(state.Projects, filepath.Clean(projRoot))

	// Deploy global -> custom.
	resCustom, err := mgr.AddTargets(ctx, TargetAddRequest{
		Names:       []string{"beta"},
		Scope:       config.ScopeGlobal,
		ToScope:     config.ScopeCustom,
		CustomPaths: []string{customDir},
	})
	s.Require().NoError(err)
	s.Require().Len(resCustom.Items, 1)
	s.Equal(config.ScopeCustom, resCustom.Items[0].Scope)
	_, err = os.Stat(filepath.Join(customDir, "beta", "SKILL.md"))
	s.NoError(err)

	// Deploy project -> global for a project-only skill.
	projOnlyFS := fstest.MapFS{
		"SKILL.md": {Data: []byte("---\nname: gamma\n---\nproj\n")},
	}
	_, err = mgr.InstallBuiltin(ctx, BuiltinInstallRequest{
		Name:        "gamma",
		FS:          projOnlyFS,
		Scope:       config.ScopeProject,
		ProjectRoot: projRoot,
		Targets:     []string{"agents"},
	})
	s.Require().NoError(err)

	resGlobal, err := mgr.AddTargets(ctx, TargetAddRequest{
		Names:       []string{"gamma"},
		Scope:       config.ScopeProject,
		ToScope:     config.ScopeGlobal,
		ProjectRoot: projRoot,
		Targets:     []string{"claude-code"},
	})
	s.Require().NoError(err)
	s.Require().Len(resGlobal.Items, 1)
	s.Equal(config.ScopeGlobal, resGlobal.Items[0].Scope)
	info, err := os.Lstat(filepath.Join(home, ".claude", "skills", "gamma"))
	s.Require().NoError(err)
	s.NotZero(info.Mode() & os.ModeSymlink)
}

func (s *ManagerSuite) TestRemoveTargetsAndZeroTargetProtection() {
	ctx := context.Background()
	mgr, paths, home := s.newTestManager()

	skillFS := fstest.MapFS{
		"SKILL.md": {Data: []byte("---\nname: delta\n---\nhi\n")},
	}
	_, err := mgr.InstallBuiltin(ctx, BuiltinInstallRequest{
		Name:    "delta",
		FS:      skillFS,
		Scope:   config.ScopeGlobal,
		Targets: []string{"agents", "claude-code"},
	})
	s.Require().NoError(err)

	// Remove claude-code target, keeping agents.
	res, err := mgr.RemoveTargets(ctx, TargetRemoveRequest{
		Names:   []string{"delta"},
		Scope:   config.ScopeGlobal,
		Targets: []string{"claude-code"},
	})
	s.Require().NoError(err)
	s.Require().Len(res.Items, 1)
	s.Len(res.Items[0].RemovedTargets, 1)
	s.Len(res.Items[0].Targets, 1)
	s.Equal("agents", res.Items[0].Targets[0].Target)

	_, err = os.Lstat(filepath.Join(home, ".claude", "skills", "delta"))
	s.ErrorIs(err, os.ErrNotExist)
	_, err = os.Lstat(filepath.Join(home, ".agents", "skills", "delta"))
	s.NoError(err)

	// Attempting to remove the last remaining target must fail and keep files intact.
	_, err = mgr.RemoveTargets(ctx, TargetRemoveRequest{
		Names:   []string{"delta"},
		Scope:   config.ScopeGlobal,
		Targets: []string{"agents"},
	})
	s.Error(err)
	s.Contains(err.Error(), "cannot remove the last target")

	_, err = os.Lstat(filepath.Join(home, ".agents", "skills", "delta"))
	s.NoError(err)

	state, err := LoadGlobalState(paths.StateFile)
	s.Require().NoError(err)
	s.Require().Len(state.Skills, 1)
	s.Len(state.Skills[0].Targets, 1)
}

func (s *ManagerSuite) TestSetTargetsModeCopyAndModeLink() {
	ctx := context.Background()
	mgr, _, _ := s.newTestManager()
	projRoot := s.T().TempDir()

	skillFS := fstest.MapFS{
		"SKILL.md": {Data: []byte("---\nname: epsilon\n---\nbody\n")},
	}
	// Install in project scope (ModeCopy) to agents only.
	_, err := mgr.InstallBuiltin(ctx, BuiltinInstallRequest{
		Name:        "epsilon",
		FS:          skillFS,
		Scope:       config.ScopeProject,
		ProjectRoot: projRoot,
		Targets:     []string{"agents"},
	})
	s.Require().NoError(err)

	// Replace agents with claude-code (completely disjoint set on ModeCopy skill!).
	res, err := mgr.SetTargets(ctx, TargetSetRequest{
		Names:       []string{"epsilon"},
		Scope:       config.ScopeProject,
		ProjectRoot: projRoot,
		Targets:     []string{"claude-code"},
	})
	s.Require().NoError(err)
	s.Require().Len(res.Items, 1)
	s.Len(res.Items[0].AddedTargets, 1)
	s.Len(res.Items[0].RemovedTargets, 1)
	s.Len(res.Items[0].Targets, 1)
	s.Equal("claude-code", res.Items[0].Targets[0].Target)

	// Verify old dir removed and new dir copied properly.
	_, err = os.Stat(filepath.Join(projRoot, ".agents", "skills", "epsilon"))
	s.ErrorIs(err, os.ErrNotExist)
	data, err := os.ReadFile(filepath.Join(projRoot, ".claude", "skills", "epsilon", "SKILL.md"))
	s.Require().NoError(err)
	s.Contains(string(data), "name: epsilon")

	// Empty SetTargets must fail.
	_, err = mgr.SetTargets(ctx, TargetSetRequest{
		Names:       []string{"epsilon"},
		Scope:       config.ScopeProject,
		ProjectRoot: projRoot,
	})
	s.Error(err)
}

func (s *ManagerSuite) TestAmbiguousSkillNameAndMissingSourceDisk() {
	ctx := context.Background()
	mgr, paths, _ := s.newTestManager()
	projRoot := s.T().TempDir()

	skillFS := fstest.MapFS{
		"SKILL.md": {Data: []byte("---\nname: shared\n---\nhi\n")},
	}
	_, err := mgr.InstallBuiltin(ctx, BuiltinInstallRequest{
		Name:    "shared",
		FS:      skillFS,
		Scope:   config.ScopeGlobal,
		Targets: []string{"agents"},
	})
	s.Require().NoError(err)
	_, err = mgr.InstallBuiltin(ctx, BuiltinInstallRequest{
		Name:        "shared",
		FS:          skillFS,
		Scope:       config.ScopeProject,
		ProjectRoot: projRoot,
		Targets:     []string{"agents"},
	})
	s.Require().NoError(err)

	// Ambiguous without Scope or ID.
	_, err = mgr.AddTargets(ctx, TargetAddRequest{
		Names:       []string{"shared"},
		ProjectRoot: projRoot,
		Targets:     []string{"claude-code"},
	})
	ambErr, ok := errors.AsType[*AmbiguousSkillError](err)
	s.Require().True(ok, "expected AmbiguousSkillError, got %v", err)
	s.Equal("shared", ambErr.Name)
	s.Len(ambErr.Matches, 2)

	// Disambiguate using project:shared ID.
	res, err := mgr.AddTargets(ctx, TargetAddRequest{
		Names:       []string{"project:shared"},
		ProjectRoot: projRoot,
		Targets:     []string{"claude-code"},
	})
	s.Require().NoError(err)
	s.Require().Len(res.Items, 1)
	s.Equal(config.ScopeProject, res.Items[0].Scope)
	s.Len(res.Items[0].Targets, 2)

	// Delete global store directory on disk and verify AddTargets fails cleanly.
	state, err := LoadGlobalState(paths.StateFile)
	s.Require().NoError(err)
	s.Require().NoError(os.RemoveAll(state.Skills[0].StorePath))

	_, err = mgr.AddTargets(ctx, TargetAddRequest{
		Names:   []string{"global:shared"},
		Targets: []string{"claude-code"},
	})
	s.Error(err)
	s.Contains(err.Error(), "missing on disk")
}
