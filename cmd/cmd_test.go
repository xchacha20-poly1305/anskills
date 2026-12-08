package cmd

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
	"github.com/xchacha20-poly1305/anskills/autoupdate"
	"github.com/xchacha20-poly1305/anskills/builtins"
	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/store"
)

type CmdSuite struct {
	suite.Suite
}

func TestCmdSuite(t *testing.T) {
	suite.Run(t, new(CmdSuite))
}

func (s *CmdSuite) setupTestEnv() (homeDir, configHome, dataHome, workProjDir string) {
	s.T().Helper()
	base := s.T().TempDir()
	homeDir = filepath.Join(base, "home")
	configHome = filepath.Join(base, "config")
	dataHome = filepath.Join(base, "data")
	workProjDir = filepath.Join(base, "project")

	for _, dir := range []string{homeDir, configHome, dataHome, workProjDir} {
		s.Require().NoError(os.MkdirAll(dir, 0o755))
	}

	s.T().Setenv("HOME", homeDir)
	s.T().Setenv("XDG_CONFIG_HOME", configHome)
	s.T().Setenv("XDG_DATA_HOME", dataHome)
	s.T().Setenv("ANSKILLS_DATA_DIR", "")
	s.T().Setenv("CLAUDE_CONFIG_DIR", "")
	s.T().Chdir(workProjDir)

	return homeDir, configHome, dataHome, workProjDir
}

func (s *CmdSuite) runCLI(args ...string) (stdout, stderr string, err error) {
	s.T().Helper()
	root := NewRootCmd()
	var outBuf, errBuf bytes.Buffer
	root.SetOut(&outBuf)
	root.SetErr(&errBuf)
	root.SetArgs(args)
	err = root.ExecuteContext(context.Background())
	return outBuf.String(), errBuf.String(), err
}

func (s *CmdSuite) mustRunCLI(args ...string) string {
	s.T().Helper()
	out, errOut, err := s.runCLI(args...)
	s.Require().NoError(err, "anskills %v failed\nstdout:\n%s\nstderr:\n%s", args, out, errOut)
	return out
}

func (s *CmdSuite) initTestBareRepo(files map[string]string) (workDir, bareDir string) {
	s.T().Helper()
	base := s.T().TempDir()
	bareDir = filepath.Join(base, "skills-repo.git")
	workDir = filepath.Join(base, "work")

	s.runGitCmd(base, "init", "--bare", bareDir)
	s.runGitCmd(base, "clone", bareDir, workDir)
	s.runGitCmd(workDir, "config", "user.name", "Test User")
	s.runGitCmd(workDir, "config", "user.email", "test@example.com")
	s.runGitCmd(workDir, "checkout", "-b", "main")

	for rel, content := range files {
		path := filepath.Join(workDir, filepath.FromSlash(rel))
		s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
		s.Require().NoError(os.WriteFile(path, []byte(content), 0o644))
	}

	s.runGitCmd(workDir, "add", ".")
	s.runGitCmd(workDir, "commit", "-m", "initial commit")
	s.runGitCmd(workDir, "push", "-u", "origin", "main")
	s.runGitCmd(bareDir, "symbolic-ref", "HEAD", "refs/heads/main")
	return workDir, bareDir
}

func (s *CmdSuite) runGitCmd(dir string, args ...string) {
	s.T().Helper()
	command := exec.Command("git", args...)
	command.Dir = dir
	out, err := command.CombinedOutput()
	s.Require().NoError(err, "git %v in %s failed:\n%s", args, dir, string(out))
}

func (s *CmdSuite) TestConfigCommands() {
	_, configHome, dataHome, _ := s.setupTestEnv()

	// config path --json
	pathOut := s.mustRunCLI("config", "path", "--json")
	var paths pathsOutput
	s.Require().NoError(json.Unmarshal([]byte(pathOut), &paths), "output:\n%s", pathOut)

	wantCfg := filepath.Join(configHome, "anskills", "config.json")
	wantData := filepath.Join(dataHome, "anskills")
	s.Equal(wantCfg, paths.ConfigFile)
	s.Equal(wantData, paths.DataDir)

	// config init
	initOut := s.mustRunCLI("config", "init")
	s.Contains(initOut, wantCfg)
	_, _, err := s.runCLI("config", "init")
	s.Error(err, "expected second config init without --force to fail")

	// config show
	showOut := s.mustRunCLI("config", "show")
	s.Contains(showOut, `"default_provider": "github"`)

	// config provider add / list / remove
	s.mustRunCLI("config", "provider", "add", "mygit", "--https", "https://git.example.com/%s.git", "--ssh", "git@git.example.com:%s.git")
	provListOut := s.mustRunCLI("config", "provider", "list", "--json")
	var providers map[string]config.ProviderConfig
	s.Require().NoError(json.Unmarshal([]byte(provListOut), &providers))
	s.Equal("https://git.example.com/%s.git", providers["mygit"].HTTPSURL)

	s.mustRunCLI("config", "provider", "remove", "mygit")
	provListOut2 := s.mustRunCLI("config", "provider", "list", "--json")
	providers2 := map[string]config.ProviderConfig{}
	s.Require().NoError(json.Unmarshal([]byte(provListOut2), &providers2))
	s.NotContains(providers2, "mygit")

	// config target add / list / remove
	s.mustRunCLI("config", "target", "add", "cursor", "--project", ".cursor/skills", "--global", "~/.cursor/skills")
	targetListOut := s.mustRunCLI("config", "target", "list", "--json")
	var targets map[string]config.TargetConfig
	s.Require().NoError(json.Unmarshal([]byte(targetListOut), &targets))
	s.Equal(".cursor/skills", targets["cursor"].ProjectDir)

	s.mustRunCLI("config", "target", "remove", "cursor")
	targetListOut2 := s.mustRunCLI("config", "target", "list", "--json")
	targets2 := map[string]config.TargetConfig{}
	s.Require().NoError(json.Unmarshal([]byte(targetListOut2), &targets2))
	s.NotContains(targets2, "cursor")
}

func (s *CmdSuite) TestBuiltinCommands() {
	homeDir, _, _, _ := s.setupTestEnv()

	// builtin list --json
	listOut := s.mustRunCLI("builtin", "list", "--json")
	var listed []builtins.Skill
	s.Require().NoError(json.Unmarshal([]byte(listOut), &listed))
	s.GreaterOrEqual(len(listed), 2)

	// builtin show anskills-guide
	showOut := s.mustRunCLI("builtin", "show", "anskills-guide")
	s.Contains(showOut, "name: anskills-guide")

	// builtin install -g --target agents -y --json
	instOut := s.mustRunCLI("builtin", "install", "-g", "--target", "agents", "-y", "--json")
	var instRes store.InstallResult
	s.Require().NoError(json.Unmarshal([]byte(instOut), &instRes), "output:\n%s", instOut)
	s.GreaterOrEqual(len(instRes.Skills), 2)
	s.FileExists(filepath.Join(homeDir, ".agents", "skills", "anskills-guide", "SKILL.md"))

	// update -g --json checks embedded builtin skills instead of skipping them
	updOut := s.mustRunCLI("update", "-g", "--json")
	var updRes store.UpdateResult
	s.Require().NoError(json.Unmarshal([]byte(updOut), &updRes), "output:\n%s", updOut)
	s.GreaterOrEqual(len(updRes.Items), 2)
	for _, item := range updRes.Items {
		s.Equal(store.StatusUpToDate, item.Status, "expected builtin skill %s to be up_to_date", item.Name)
	}
}

func (s *CmdSuite) TestAddListUpdateRemoveLifecycle() {
	homeDir, _, _, _ := s.setupTestEnv()

	workDir, bareDir := s.initTestBareRepo(map[string]string{
		"skills/alpha/SKILL.md": "---\nname: alpha\ndescription: Alpha skill\n---\nalpha v1\n",
		"skills/beta/SKILL.md":  "---\nname: beta\ndescription: Beta skill\n---\nbeta v1\n",
	})

	// add --list --json
	discOut := s.mustRunCLI("add", bareDir, "--list", "--json")
	var disc discoverListOutput
	s.Require().NoError(json.Unmarshal([]byte(discOut), &disc), "output:\n%s", discOut)
	s.Len(disc.Skills, 2)

	// Multiple skills in non-interactive mode without -y/--all/--skill must error cleanly.
	_, _, err := s.runCLI("add", bareDir, "--no-interactive", "-g", "--target", "agents")
	s.Error(err)

	// Install alpha globally to agents
	addOut := s.mustRunCLI("add", bareDir, "--skill", "alpha", "-g", "--target", "agents", "-y", "--json")
	var addRes store.InstallResult
	s.Require().NoError(json.Unmarshal([]byte(addOut), &addRes), "output:\n%s", addOut)
	s.Require().Len(addRes.Skills, 1)
	s.Equal("alpha", addRes.Skills[0].Name)

	// list --json --check-dirty
	listOut := s.mustRunCLI("list", "--json", "--check-dirty")
	var statuses []store.SkillStatus
	s.Require().NoError(json.Unmarshal([]byte(listOut), &statuses), "output:\n%s", listOut)
	s.Require().Len(statuses, 1)
	s.Equal("alpha", statuses[0].Record.Name)
	s.False(statuses[0].Dirty)
	s.False(statuses[0].Missing)

	// Push v2 of alpha to bare repo
	alphaFile := filepath.Join(workDir, "skills", "alpha", "SKILL.md")
	s.Require().NoError(os.WriteFile(alphaFile, []byte("---\nname: alpha\ndescription: Alpha skill\n---\nalpha v2\n"), 0o644))
	s.runGitCmd(workDir, "add", ".")
	s.runGitCmd(workDir, "commit", "-m", "alpha v2")
	s.runGitCmd(workDir, "push", "origin", "main")

	// update --json
	updOut := s.mustRunCLI("update", "--json")
	var updRes store.UpdateResult
	s.Require().NoError(json.Unmarshal([]byte(updOut), &updRes), "output:\n%s", updOut)
	s.Require().Len(updRes.Items, 1)
	s.Equal(store.StatusUpdated, updRes.Items[0].Status)

	installedContent, err := os.ReadFile(filepath.Join(homeDir, ".agents", "skills", "alpha", "SKILL.md"))
	s.Require().NoError(err)
	s.Contains(string(installedContent), "alpha v2")

	// remove alpha -y --json
	rmOut := s.mustRunCLI("remove", "alpha", "-y", "--json")
	var rmRes store.RemoveResult
	s.Require().NoError(json.Unmarshal([]byte(rmOut), &rmRes), "output:\n%s", rmOut)
	s.Require().Len(rmRes.Items, 1)
	s.True(rmRes.Items[0].RemovedFull)

	_, err = os.Lstat(filepath.Join(homeDir, ".agents", "skills", "alpha"))
	s.ErrorIs(err, os.ErrNotExist)
}

func (s *CmdSuite) TestProjectAddAndFrozenSync() {
	_, _, _, projDir := s.setupTestEnv()

	_, bareDir := s.initTestBareRepo(map[string]string{
		"skills/proj-one/SKILL.md": "---\nname: proj-one\ndescription: Project skill\n---\nhello\n",
	})

	s.mustRunCLI("add", bareDir, "--skill", "proj-one", "-p", "--target", "agents", "-y")

	installedDir := filepath.Join(projDir, ".agents", "skills", "proj-one")
	s.FileExists(filepath.Join(installedDir, "SKILL.md"))

	// Delete installed dir, then restore via sync --frozen --json
	s.Require().NoError(os.RemoveAll(installedDir))
	syncOut := s.mustRunCLI("sync", "--frozen", "--json")
	var syncRes store.SyncResult
	s.Require().NoError(json.Unmarshal([]byte(syncOut), &syncRes), "output:\n%s", syncOut)
	s.Require().Len(syncRes.Items, 1)
	s.Equal("proj-one", syncRes.Items[0].Name)
	s.FileExists(filepath.Join(installedDir, "SKILL.md"))
}

func (s *CmdSuite) TestAddMissingSourceNoInteractiveError() {
	s.setupTestEnv()

	_, _, err := s.runCLI("add", "--no-interactive")
	s.Require().Error(err)
	s.Contains(err.Error(), "missing required source")
}

func (s *CmdSuite) TestAutoUpdateStatusRunAndLogs() {
	s.setupTestEnv()

	// Provide a stub crontab in PATH so status works cleanly even in environments
	// without systemd user dbus or system crontab.
	binDir := s.T().TempDir()
	crontabStub := filepath.Join(binDir, "crontab")
	s.Require().NoError(os.WriteFile(crontabStub, []byte("#!/bin/sh\necho \"no crontab for test\" >&2\nexit 1\n"), 0o755))
	s.T().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// auto-update status --json
	statusOut := s.mustRunCLI("auto-update", "status", "--json")
	var st autoupdate.Status
	s.Require().NoError(json.Unmarshal([]byte(statusOut), &st), "output:\n%s", statusOut)
	s.False(st.Enabled)

	// Install a skill, update upstream, then run auto-update run --json
	workDir, bareDir := s.initTestBareRepo(map[string]string{
		"skills/gamma/SKILL.md": "---\nname: gamma\n---\nv1\n",
	})
	s.mustRunCLI("add", bareDir, "--skill", "gamma", "-g", "--target", "agents", "-y")

	s.Require().NoError(os.WriteFile(filepath.Join(workDir, "skills", "gamma", "SKILL.md"), []byte("---\nname: gamma\n---\nv2\n"), 0o644))
	s.runGitCmd(workDir, "add", ".")
	s.runGitCmd(workDir, "commit", "-m", "v2")
	s.runGitCmd(workDir, "push", "origin", "main")

	runOut := s.mustRunCLI("auto-update", "run", "--json")
	var runResults []autoupdate.RunResult
	s.Require().NoError(json.Unmarshal([]byte(runOut), &runResults), "output:\n%s", runOut)
	s.Require().Len(runResults, 1)
	s.Equal("gamma", runResults[0].Name)
	s.Equal(string(store.StatusUpdated), runResults[0].Status)

	// auto-update logs
	logsOut := s.mustRunCLI("auto-update", "logs")
	s.Contains(logsOut, `"gamma"`)
}

func (s *CmdSuite) TestFlagValidationErrors() {
	s.setupTestEnv()

	_, _, err := s.runCLI("add", "owner/repo", "-g", "-p", "--no-interactive")
	s.Error(err)

	_, _, err = s.runCLI("add", "owner/repo", "--link", "--copy", "--no-interactive")
	s.Error(err)

	_, _, err = s.runCLI("remove", "--no-interactive")
	s.Error(err)

	_, _, err = s.runCLI("sync", "--no-interactive")
	s.Error(err)
}

func (s *CmdSuite) TestCommandSourceLifecycleAndValidation() {
	_, _, _, _ = s.setupTestEnv()

	// Validation errors.
	_, _, err := s.runCLI("add", "--no-interactive", "owner/repo", "--cmd", "echo hi")
	s.Require().Error(err)
	s.Contains(err.Error(), "cannot specify both")

	_, _, err = s.runCLI("add", "--no-interactive", "--cmd", "echo hi", "--", "echo", "hi")
	s.Require().Error(err)
	s.Contains(err.Error(), "mutually exclusive")

	_, _, err = s.runCLI("add", "--no-interactive", "--stdout", "--cmd-mode", "home", "--cmd", "echo hi")
	s.Require().Error(err)
	s.Contains(err.Error(), "conflicts")

	_, _, err = s.runCLI("add", "--no-interactive", "--ref", "main", "--cmd", "echo hi")
	s.Require().Error(err)
	s.Contains(err.Error(), "--provider and --ref")

	_, _, err = s.runCLI("add", "--no-interactive", "--stdout", "owner/repo")
	s.Require().Error(err)
	s.Contains(err.Error(), "only be used with --cmd")

	// --list with --stdout and -- argv.
	out, _, err := s.runCLI(
		"add", "--no-interactive", "--stdout", "--list", "--json", "--",
		"sh", "-c", `printf '%s\n' '---' 'name: cli-stdout-skill' 'description: hello' '---' '# Body'`,
	)
	s.Require().NoError(err)
	var discOut discoverListOutput
	s.Require().NoError(json.Unmarshal([]byte(out), &discOut))
	s.Equal("command", discOut.Provider)
	s.Require().Len(discOut.Skills, 1)
	s.Equal("cli-stdout-skill", discOut.Skills[0].Name)

	// Install globally via --stdout --cmd with --cmd-env.
	out, _, err = s.runCLI(
		"add", "--no-interactive", "-g", "-t", "agents", "--stdout",
		"--cmd-env", "SKILL_TITLE=env-skill",
		"--cmd", `printf '%s\n' '---' "name: $SKILL_TITLE" '---' '# Hello'`,
	)
	s.Require().NoError(err)
	s.Contains(out, "env-skill")

	// List displays cmd:... source.
	listOut, _, err := s.runCLI("list", "--no-interactive", "--scope", "global")
	s.Require().NoError(err)
	s.Contains(listOut, "env-skill")
	s.Contains(listOut, "cmd:")

	// Project-scoped install via -- <argv...>, update, and sync security gate.
	projectDir := filepath.Join(s.T().TempDir(), "proj")
	s.Require().NoError(os.MkdirAll(projectDir, 0o755))
	s.T().Chdir(projectDir)

	versionFile := filepath.Join(s.T().TempDir(), "ver.txt")
	s.Require().NoError(os.WriteFile(versionFile, []byte("v1"), 0o644))

	_, _, err = s.runCLI(
		"add", "--no-interactive", "-p", "-t", "agents", "--",
		"sh", "-c", `mkdir -p "$1/my-tool" && printf '%s\n' '---' 'name: my-tool' '---' "$(cat "$2")" > "$1/my-tool/SKILL.md"`,
		"_", "{dir}", versionFile,
	)
	s.Require().NoError(err)

	// Update: up-to-date first.
	updOut, _, err := s.runCLI("update", "--no-interactive", "-p")
	s.Require().NoError(err)
	s.Contains(updOut, "my-tool (project): up-to-date")

	// Change upstream output -> update applies.
	s.Require().NoError(os.WriteFile(versionFile, []byte("v2"), 0o644))
	updOut, _, err = s.runCLI("update", "--no-interactive", "-p")
	s.Require().NoError(err)
	s.Contains(updOut, "my-tool (project): updated")

	// Sync without --allow-commands fails.
	_, _, err = s.runCLI("sync", "--no-interactive")
	s.Require().Error(err)
	s.Contains(err.Error(), "--allow-commands")

	// Sync with --allow-commands --frozen --force succeeds.
	syncOut, _, err := s.runCLI("sync", "--no-interactive", "--allow-commands", "--frozen", "--force")
	s.Require().NoError(err)
	s.Contains(syncOut, "Synced 1 skill(s)")
}
