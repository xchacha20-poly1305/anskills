---
name: anskills-guide
description: >
  Guide for using the anskills CLI to find, inspect, install, extract, update, sync,
  remove, and auto-update agent skills across global and project targets. Activate when
  helping a user search for skills, install partial skills or plugins from git repos,
  manage lockfiles, configure auto-update, or set up custom providers and targets.
---

# `anskills` CLI Guide

`anskills` manages agent skills from Git repositories across global stores and project-local directories.

When running `anskills` as an agent, **always pass `-y` / `--no-interactive` and `--json`** on commands that support them so nothing blocks on interactive prompts and output stays machine-readable.

---

## 1. Finding & Inspecting Skills

### Discover candidate repositories

Use `gh` to search GitHub repositories and inspect repository trees before cloning or installing (prefer `gh search repos` first and avoid rapid bursts of `gh search code` due to strict API rate limits; omit `name:` with a colon in code search):

```bash
gh search repos "SKILL.md <topic>" --sort stars --limit 10
gh search code '"<skill-name>" filename:SKILL.md' --limit 5
gh api repos/<owner>/<repo>/git/trees/HEAD?recursive=1 --jq '.tree[].path'
```

### Preview skills inside any Git repo without installing

```bash
anskills add <source> --list --json
```

`--list` discovers available skills and plugins in the repository without modifying your filesystem.

### Source syntax & providers

- **Omitted host** defaults to GitHub: `owner/repo` resolves to GitHub.
- **Provider prefix**: `gitlab:owner/repo` targets GitLab (or any configured provider prefix).
- **Explicit provider flag**: `anskills add owner/repo --provider <name> --list --json`.
- **Full URLs**: HTTPS (`https://github.com/owner/repo.git`) and SSH (`git@github.com:owner/repo.git`) URLs work directly.

---

## 2. Installing & Extracting Partial Skills

### Non-interactive execution (required for agents)

Always include `-y` (or `--no-interactive`) and `--json`:

```bash
anskills add <source> --skill <name> -g -y --json
```

### Selecting specific skills, plugins, or subpaths

- **Single or multiple skills**: `--skill <name>` (repeatable or comma-separated depending on invocation; pass one flag per skill to be explicit).
- **Whole plugin group**: `--plugin <name>` installs all skills bundled under that plugin manifest.
- **Exact directory subpath**: `--subpath <dir>` extracts directly from a specific folder in the repo (useful for monorepos, non-standard layouts, or disambiguating when multiple paths in a repo expose skills with the same `name`).
- **Rename on collision**: `--as <new-name>` installs the skill under a different local name to avoid overwriting an existing skill.
- **Overwrite existing target**: `-f` / `--force` replaces existing target directories, files, or symlinks.

Example extracting a single skill with rename:

```bash
anskills add owner/monorepo --subpath packages/skills --skill reviewer --as team-reviewer -g -y --json
```

### Choosing scope, targets, and link mode

- **Global scope** (`-g` / `--scope global`):
  - Installs into the canonical global store and symlinks into each selected target directory.
  - Eliminates duplicate copies across tools.
- **Project scope** (`-p` / `--scope project`):
  - Copies files directly into the project target directory and records exact state in `anskills.lock.json`.
- **Preset targets**:
  - `--target agents`
  - `--target claude-code`
  - `--target antigravity`
  - `--target alma`
  - Combine multiple `--target` flags to install into several tools at once; custom targets added via `anskills config target add` (such as `codex`) work here too.
- **Custom target directory**: `--path <dir>` installs directly to a custom path instead of a preset target.
- **Install mode overrides**:
  - `--link` forces symlinking from the canonical store.
  - `--copy` forces copying files instead of symlinking.

### Installing from CLI commands (`--cmd` or `-- <argv...>`)

Skills generated or installed by local CLI tools (such as `gh`, `nlm`, `uvx hf`, or `android`) can be added directly using either a shell command (`--cmd`) or direct argv (`-- <prog> [args...]`):

- **Directory / cwd mode (default, `--cmd-mode dir`)**: runs the command in a temporary staging directory (`cwd` = staging dir, `ANSKILLS_DIR` = staging dir, `{dir}` placeholder replaced with the staging path), recursively discovers `SKILL.md` files (deduplicating internal symlinks), and falls back to extracting `.zip` archives if no `SKILL.md` is found directly.
- **Stdout mode (`--stdout` or `--cmd-mode stdout`)**: captures stdout as `SKILL.md`. If stdout has no YAML frontmatter `name`, pass `--as <name>`.
- **Isolated HOME mode (`--cmd-mode home`)**: overrides `HOME` and `CLAUDE_CONFIG_DIR` to the staging directory for CLIs that only install to user-level directories.
- **Extra options**: `--cmd-env KEY=VALUE` (repeatable, persisted for updates/sync) and `--cmd-timeout <duration>` (default `2m`).

Examples:

```bash
# CLI accepting a target directory ({dir} placeholder)
anskills add -g -y --json -- gh skill install owner/repo my-skill --dir {dir} --force
anskills add -g -y --json -- uvx hf skills add --dest {dir} --force
anskills add -g -y --json -- android skills add android-cli --project={dir}

# CLI installing into current working directory (cwd)
anskills add -g -y --json -- nlm skill install agents --level project

# CLI printing SKILL.md to stdout
anskills add --stdout -g -y --json -- nlm skill show
anskills add --stdout -g -y --json -- uvx hf skills preview

# Shell command with .zip fallback or isolated HOME
anskills add -g -y --json --cmd 'nlm skill package --output {dir}'
anskills add --cmd-mode home -g -y --json --cmd 'my-cli skills install'
```

### Version pinning

Pin a branch, tag, or commit using `@<ref>` on the source or via `--ref`:

```bash
anskills add owner/repo@v1.2.0 --skill my-skill -g -y --json
anskills add owner/repo@main --skill my-skill -p --target claude-code -y --json
anskills add owner/repo@a1b2c3d --skill my-skill -g -y --json
anskills add owner/repo --ref v1.2.0 --skill my-skill -g -y --json
```

---

## 3. Listing, Updating, Syncing & Removing

### List installed skills and check for local edits

```bash
anskills list --json --check-dirty
```

Use `--check-dirty` to detect locally modified skills before running updates.

### Update installed skills

```bash
anskills update --json
anskills update <name1> <name2> --json
```

Important update behaviors:
- **Dirty-edit protection**: skills with local modifications are skipped by default so user edits are not lost. Pass `--force` to overwrite local changes.
- **Tag & commit pinning**: skills pinned to an immutable tag or commit are kept at their pinned ref unless you explicitly pass `--ref <new-ref>` (or `--force` when appropriate).

### Restore project skills from `anskills.lock.json`

```bash
anskills sync --frozen
```

Use `--frozen` in CI or fresh checkouts to reproduce the exact locked commits/hashes recorded in `anskills.lock.json` without drifting. If the lockfile contains `command`-sourced skills, `anskills sync` refuses to execute them by default for safety; pass `--allow-commands` explicitly (or approve interactively) to run them.

### Manage target directories for installed skills

Add, remove, or replace target directories on already-installed skills without re-fetching from Git:

```bash
# Add another tool target or custom path in the same scope
anskills target add <name> -g -t claude-code --json
anskills target add <name> -g --path ~/my-skills --json

# Apply to all global skills at once
anskills target add --all -g -t claude-code --json

# Deploy an installed global skill into the current project (creates a project lock entry)
anskills target add <name> -g --to-scope project -t agents --json

# Replace a skill's targets with an exact set
anskills target set <name> -g -t agents -t claude-code --json

# Remove a specific target without uninstalling the skill
anskills target remove <name> -g -t claude-code --json
```

Notes:
- `--scope` / `-g` / `-p` locates the source skill; `--to-scope <global|project|custom>` deploys to a different scope.
- `target remove` and `target set` refuse to leave a skill with zero targets (use `anskills remove` to uninstall).
- When a skill name exists in multiple scopes, pass `--scope` or the full ID (e.g. `global:<name>`, `project:<name>`).

### Remove a skill

```bash
anskills remove <name> -y
```

---

## 4. Installing Built-in Skills

`anskills` embeds built-in skills (such as `anskills-guide` and `anskills-migrate`) directly in the binary:

```bash
anskills builtin list --json
anskills builtin show anskills-guide
anskills builtin install -g --target agents --target claude-code --force -y --json
anskills builtin install anskills-migrate -g --force -y --json
```

`builtin install` installs all embedded skills when no names are given, and supports `--scope` (`-g`/`-p`), `--target`, `--path`, `--link`, `--copy`, and `--force`.

---

## 5. Configuring Auto-Update

Enable scheduled background updates for global skills (and optionally tracked projects):

```bash
anskills auto-update enable --interval daily --backend auto
anskills auto-update enable --interval daily --include-projects --backend systemd
```

Supported `--backend` values: `auto`, `systemd`, `launchd`, `cron`.

Manage and inspect auto-updates:

```bash
anskills auto-update status --json
anskills auto-update logs
anskills auto-update run
anskills auto-update disable
```

---

## 6. Custom Providers & Targets

Inspect configuration, initialize a config file, and check config/data paths:

```bash
anskills config show
anskills config path
anskills config init [--force]
```

Register a custom Git provider (e.g., self-hosted GitLab/Gitea) or a custom target directory:

```bash
anskills config provider add corp --https "https://git.corp.internal/%s.git" --ssh "git@git.corp.internal:%s.git"
anskills config provider list
anskills config target add codex --project ".codex/skills" --global "~/.codex/skills"
anskills config target list
```
