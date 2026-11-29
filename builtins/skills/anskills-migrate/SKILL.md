---
name: anskills-migrate
description: >
  Playbook for auditing existing unmanaged skills and migrating them cleanly to be
  managed by anskills. Activate when a user asks to migrate skills from vercel-labs/skills
  or manual installs, consolidate duplicate skill folders, or bring existing global/project
  skills under anskills management.
---

# Migrating Existing Skills to `anskills`

Follow this step-by-step workflow to inventory unmanaged skills, verify their upstream Git provenance, protect local-only or edited skills, and migrate safely.

---

## Step 1: Inventory Existing Skill Directories

1. Collect what `anskills` already manages and check configured targets:

```bash
anskills list --json
anskills config target list
```

If an active tool directory (such as `~/.codex/skills`) is not yet registered, add it first:

```bash
anskills config target add codex --project ".codex/skills" --global "~/.codex/skills"
```

2. Scan standard **global** skill directories (plus any custom directories the user specifies):
   - `~/.agents/skills`
   - `~/.claude/skills` (or `$CLAUDE_CONFIG_DIR/skills` if `CLAUDE_CONFIG_DIR` is set)
   - `~/.codex/skills`
   - `~/.gemini/config/skills`
3. Scan standard **project** skill directories (when inside a repository):
   - `.agents/skills`
   - `.claude/skills`
4. Exclude tool-internal/hidden directories (such as `~/.claude/skills/synced`, `~/.codex/skills/.system`, or dot-prefixed folders) and third-party app-managed skills (for example, skills containing markers such as `<!-- alma-managed-skill: ... -->`).
5. Diff the remaining discovered skill folders against `anskills list --json`. Everything not present in `anskills list --json` is **unmanaged**.

---

## Step 2: Identify Upstream Git Source for Each Unmanaged Skill

Determine where each unmanaged skill came from before touching anything on disk.

### A. Check existing lockfiles (`vercel-labs/skills`)

Look for legacy lockfiles:
- Global: `~/.agents/.skill-lock.json`
- Project: `./skills-lock.json`

Read these JSON files to extract each skill's original repository URL / `owner/repo`, `ref`, and subpath.

### B. Inspect the skill folder, manifests, and local tool metadata

For skills not listed in a lockfile, check local evidence before hitting external search APIs:
- **Symlink target**: `readlink -f <skill-dir>` (may point into a cloned repo or another tool's cache).
- **Embedded Git repo**: check if `<skill-dir>/.git` (or an ancestor repo) exists and run `git -C <dir> remote -v`.
- **Metadata & plugin manifests**: check for `metadata.json`, `.claude-plugin/plugin.json`, `.codex-plugin/plugin.json`, and tool plugin registries (such as `~/.claude/plugins/installed_plugins.json`, `known_marketplaces.json`, or `import_manifest.json`).
- **Frontmatter & body hints**: read `SKILL.md` for repository URLs, author names, or source links; if the author is the current GitHub user or a local checkout exists, check `gh repo list <owner>` or local workspace folders.

### C. Search GitHub when provenance is unknown

If no local metadata identifies the source:

1. Search GitHub using `gh` (prefer `gh search repos` first, and avoid rapid bursts of `gh search code` which hits strict API rate limits; avoid `name: <skill-name>` with a colon in code search because exact phrase matching often returns empty results):

```bash
gh search repos "<skill-name> <unique-phrase>" --sort stars --limit 10
gh search code '"<skill-name>" filename:SKILL.md' --limit 5
```

2. Verify candidate repositories without modifying anything:

```bash
anskills add <candidate-repo> --list --json
```

3. If multiple candidates match or the match is uncertain, **confirm with the user before replacing**.

### D. Protect local-only and app-managed skills

If a skill was authored locally by the user and has no upstream Git repository, classify it as **local-only**. If a skill or folder is managed by another tool or application (such as `alma-managed-skill` headers or `.system` / `synced` directories), classify it as **app-managed**.

> **CRITICAL:** NEVER overwrite, force-replace, or delete local-only custom skills or app-managed skills. Leave them untouched (or only report them in the audit summary).

---

## Step 3: Check for Local Edits, Renames, and Back Up Before Replacing

Before migrating any skill that has a verified upstream Git source:

1. Compare the local skill directory against the upstream source (for example, shallow-clone upstream with `git clone --depth=1` to a temporary directory and `diff -ru`).
2. Check for non-trivial differences and confirm with the user:
   - **Local edits**: show the diff or summarize the changes before overwriting with `--force`.
   - **Directory name vs. `SKILL.md` `name` mismatch** (e.g., `my-skill-dev` from an archive vs. upstream `my-skill`): confirm whether to preserve the old directory name with `--as` or install the canonical name and clean up the old directory and symlinks.
   - **Upstream splits or refactors** (e.g., upstream turned `SKILL.md` into a wrapper calling a companion skill): confirm whether to install the companion skill as well or keep the local standalone version.
3. **Create a full backup snapshot** before modifying any target directories (preserving symlinks and permissions):

```bash
tar -czpf "/tmp/anskills-backup-$(date +%Y%m%d-%H%M%S).tar.gz" -C "$HOME" \
  .agents/skills .claude/skills .codex/skills .gemini/config/skills
```

Include `~/.agents/.skill-lock.json` (or project `skills-lock.json`) in the archive if present.

---

## Step 4: Migrate Cleanly with `anskills add --force`

Once provenance is verified, backups are taken, and target distribution is confirmed (link across all targets uniformly vs. preserve each skill's existing per-tool target presence, e.g. when another tool already loads the skill from a plugin):

- For **global** skills (replace duplicate copies across targets with one canonical store + symlinks):

```bash
anskills add <source> --skill <name> --scope global --target <targets> --force -y --json
```

- When `--list --json` reports multiple skills with the same `name` at different paths in a repo, pass `--subpath <exact-subpath>` to disambiguate instead of `--skill` alone:

```bash
anskills add <source> --subpath <exact-subpath> --scope global --target <targets> --force -y --json
```

- For **project** skills:

```bash
anskills add <source> --skill <name> --scope project --target <targets> --force -y --json
```

- For **custom directories**:

```bash
anskills add <source> --skill <name> --path <dir> --force -y --json
```

Note: A single global install with multiple `--target` flags (for example `--target agents --target claude-code --target antigravity --target codex`) stores one canonical copy and symlinks it into every target, eliminating duplicate unmanaged directories. If a skill's directory name changed (for example `foo-dev` -> `foo`), remove the obsolete directory and its old symlinks after confirming the new install succeeded.

---

## Step 5: Post-Migration Verification

1. Verify all migrated skills are tracked and clean:

```bash
anskills list --check-dirty
```

2. Inspect the target directories (`ls -la` / `readlink`) and check for dangling symlinks (`find <target-dir> -xtype l`) to confirm symlinks (global) or files (project) point to the expected locations, no duplicate unmanaged copies remain, and local-only / app-managed skills are still intact.
3. **Legacy lockfiles**: Do NOT delete `~/.agents/.skill-lock.json` or `./skills-lock.json` automatically. Only archive or remove legacy lockfiles if the user explicitly confirms.
