package cmd

import (
	"encoding/json/v2"
	"os"
	"path/filepath"

	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/store"
)

func (s *CmdSuite) TestTargetAddRemoveSetAndCrossScopeCLI() {
	homeDir, _, _, projDir := s.setupTestEnv()
	customDir := filepath.Join(s.T().TempDir(), "custom-out")

	// Install a built-in skill globally to agents only.
	s.mustRunCLI("builtin", "install", "anskills-guide", "-g", "-t", "agents", "-y", "--json")

	// 1. target add: add claude-code and custom path in global scope.
	addOut := s.mustRunCLI("target", "add", "anskills-guide", "-g", "-t", "claude-code", "--path", customDir, "--json")
	var addRes store.TargetManageResult
	s.Require().NoError(json.Unmarshal([]byte(addOut), &addRes), "output:\n%s", addOut)
	s.Require().Len(addRes.Items, 1)
	s.Len(addRes.Items[0].AddedTargets, 2)
	s.Len(addRes.Items[0].Targets, 3)

	_, err := os.Lstat(filepath.Join(homeDir, ".claude", "skills", "anskills-guide"))
	s.NoError(err)
	_, err = os.Lstat(filepath.Join(customDir, "anskills-guide"))
	s.NoError(err)

	// 2. target add --all: add antigravity to all global skills.
	allOut := s.mustRunCLI("target", "add", "--all", "-g", "-t", "antigravity", "--json")
	var allRes store.TargetManageResult
	s.Require().NoError(json.Unmarshal([]byte(allOut), &allRes))
	s.Require().Len(allRes.Items, 1)
	s.Len(allRes.Items[0].Targets, 4)

	// 3. target remove: remove custom path and antigravity.
	rmOut := s.mustRunCLI("target", "rm", "anskills-guide", "-g", "-t", "antigravity", "--path", customDir, "--json")
	var rmRes store.TargetManageResult
	s.Require().NoError(json.Unmarshal([]byte(rmOut), &rmRes))
	s.Require().Len(rmRes.Items, 1)
	s.Len(rmRes.Items[0].RemovedTargets, 2)
	s.Len(rmRes.Items[0].Targets, 2)

	// 4. target set: replace targets with only claude-code.
	setOut := s.mustRunCLI("target", "set", "anskills-guide", "-g", "-t", "claude-code", "--json")
	var setRes store.TargetManageResult
	s.Require().NoError(json.Unmarshal([]byte(setOut), &setRes))
	s.Require().Len(setRes.Items, 1)
	s.Len(setRes.Items[0].Targets, 1)
	s.Equal("claude-code", setRes.Items[0].Targets[0].Target)

	// 5. Removing the last remaining target fails with a helpful message.
	_, _, err = s.runCLI("target", "remove", "anskills-guide", "-g", "-t", "claude-code", "--no-interactive")
	s.Require().Error(err)
	s.Contains(err.Error(), "cannot remove the last target")

	// 6. Cross-scope deploy: global -> project.
	crossOut := s.mustRunCLI("target", "add", "anskills-guide", "-g", "--to-scope", "project", "-t", "agents", "--json")
	var crossRes store.TargetManageResult
	s.Require().NoError(json.Unmarshal([]byte(crossOut), &crossRes))
	s.Require().Len(crossRes.Items, 1)
	s.Equal(config.ScopeGlobal, crossRes.Items[0].SourceScope)
	s.Equal(config.ScopeProject, crossRes.Items[0].Scope)

	_, err = os.Stat(filepath.Join(projDir, ".agents", "skills", "anskills-guide", "SKILL.md"))
	s.NoError(err)
	_, err = os.Stat(filepath.Join(projDir, store.ProjectLockFile))
	s.NoError(err)

	// 7. Ambiguous name without --scope fails in non-interactive mode.
	_, _, err = s.runCLI("target", "add", "anskills-guide", "-t", "claude-code", "--no-interactive")
	s.Require().Error(err)
	s.Contains(err.Error(), "matches multiple records")

	// Disambiguate with project:<name> ID.
	disambOut := s.mustRunCLI("target", "add", "project:anskills-guide", "-t", "claude-code", "--json")
	var disambRes store.TargetManageResult
	s.Require().NoError(json.Unmarshal([]byte(disambOut), &disambRes))
	s.Require().Len(disambRes.Items, 1)
	s.Equal(config.ScopeProject, disambRes.Items[0].Scope)
	s.Len(disambRes.Items[0].Targets, 2)

	// 8. Non-interactive `anskills target` prints help without error.
	helpOut := s.mustRunCLI("target", "--no-interactive")
	s.Contains(helpOut, "Manage target directories for installed skills")
}
