# AGENTS.md

## Overview

`anskills` is a Go CLI tool for discovering, installing, updating, syncing, and removing AI agent skills (`SKILL.md` directories and plugin bundles) from Git repositories and local paths across global stores and project-local target directories.

- **Module:** `github.com/xchacha20-poly1305/anskills`
- **Go version:** `1.27` (see `go.mod`)
- **Entrypoint:** `main.go` -> `cmd.Execute(ctx)`

## Common Commands

```bash
# Run all tests (disable cache and enable race detector)
go test -race -count=1 ./...

# Run a single package's tests
go test -v -race -count=1 ./config

# Static analysis (includes stdversion check in Go 1.27)
go vet ./...

# Build the binary
go build -o anskills .
```

## Package Layout

Flat, one-level domain packages (no `internal/` layering):

| Package | Responsibility |
| --- | --- |
| `main.go` | Signal-aware `context.Context` setup and `cmd.Execute(ctx)` entrypoint. |
| `cmd/` | Cobra CLI commands (`add`, `list`, `update`, `remove`, `sync`, `builtin`, `autoupdate`, `config`) and JSON/human output formatting. |
| `config/` | Config schema, XDG/`ANSKILLS_*` path resolution, JSON load/save, env overrides, target dir expansion (`~`, `$CLAUDE_CONFIG_DIR`), and project root detection (`anskills.lock.json` / `.git`). |
| `source/` | Parsing source specs (`owner/repo@ref`, `provider:owner/repo`, HTTPS/SSH URLs, local paths) and Git repository operations (`git.go`). |
| `discover/` | Discovering `SKILL.md` skills, parsing YAML frontmatter, and reading plugin manifests via the `RepoReader` interface. |
| `store/` | Core installation engine (`Manager`): global canonical store + symlinks, project-local copies, SHA-256 content hashing / dirty detection, global `state.json`, and project `anskills.lock.json`. |
| `builtins/` | Embedded built-in skills (`//go:embed all:skills`: `anskills-guide`, `anskills-migrate`). |
| `autoupdate/` | OS-level background auto-update scheduling (e.g., systemd/launchd/cron) and log handling. |
| `tui/` | Inline interactive prompts and menus built with `charmbracelet/huh` and `lipgloss`. |

## Key Conventions & Patterns

- **Go 1.27 standard library:** Prefer stdlib packages already used in the repo: `encoding/json/v2` + `encoding/json/jsontext`, `cmp.Or`, `slices`, `maps`, and `//go:embed`.
- **Config precedence:** Environment variables (`ANSKILLS_DEFAULT_PROVIDER`, `ANSKILLS_GIT_PROTOCOL`, `ANSKILLS_DEFAULT_SCOPE`) override JSON config values, which override `config.Default()`. When using `cmp.Or`, always put higher-precedence values first.
- **Default settings:** `default_provider = "github"`, `default_scope = "global"`, `default_targets = ["agents"]`, `git_protocol = "https"`.
- **Isolated CLI state:** `cmd.NewRootCmd()` creates a fresh `appContext` per invocation without package-level mutable flag state. Keep new commands wired through `*appContext` so `cmd` tests can execute commands in memory.
- **Interactive vs. non-interactive mode:** Respect `--no-interactive`, `-y`/`--yes`, `--json`, and `appContext.interactiveOverride` (used in tests instead of mutating `os.Stdin`).
- **Atomic persistence:** Config (`config.Save`) and state/lock files (`store/state.go`) write to a temp file in the target directory, `Sync`, `Chmod`, and `os.Rename` into place. Preserve this pattern when modifying persistence code.
- **Testing style:** Tests use `github.com/stretchr/testify/suite` with table-driven subtests (`s.Run`), `s.T().TempDir()`, and `s.T().Setenv(...)`. Always run `go vet ./...` and `go test -race -count=1 ./...` before finishing changes.
