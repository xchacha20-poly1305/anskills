package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xchacha20-poly1305/anskills/builtins"
	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/discover"
	"github.com/xchacha20-poly1305/anskills/source"
)

// Manager coordinates skill discovery, installation, updating, syncing, listing,
// and removal across global, project, and custom scopes.
type Manager struct {
	Config  *config.Config
	Paths   config.Paths
	Verbose io.Writer

	// builtinFS overrides builtins.FS in tests.
	builtinFS func(name string) (fs.FS, error)
}

func (m *Manager) openBuiltinFS(name string) (fs.FS, error) {
	if m != nil && m.builtinFS != nil {
		return m.builtinFS(name)
	}
	return builtins.FS(name)
}

// NewManager constructs a Manager using cfg (defaulting to config.Default if nil),
// resolved storage paths, and an optional verbose output writer.
func NewManager(cfg *config.Config, paths config.Paths, verbose io.Writer) *Manager {
	if cfg == nil {
		cfg = config.Default()
	}
	return &Manager{
		Config:  cfg,
		Paths:   paths,
		Verbose: verbose,
	}
}

// ProvidersMap converts configured providers into source.Provider templates.
func (m *Manager) ProvidersMap() map[string]source.Provider {
	if m == nil || m.Config == nil || len(m.Config.Providers) == 0 {
		return nil
	}
	out := make(map[string]source.Provider, len(m.Config.Providers))
	for name, prov := range m.Config.Providers {
		out[name] = source.Provider{
			HTTPSURL: prov.HTTPSURL,
			SSHURL:   prov.SSHURL,
		}
	}
	return out
}

// DiscoverResult contains the parsed source specification, resolved Git metadata,
// and all discovered skills in the repository.
type DiscoverResult struct {
	Spec        source.Spec
	HeadCommit  string
	ResolvedRef string
	RefKind     source.RefKind
	Skills      []discover.Skill
}

// Discover parses rawSource, opens a temporary repository session, discovers
// available skills, and closes the session before returning.
func (m *Manager) Discover(ctx context.Context, rawSource string, parseOpts source.ParseOptions, discOpts discover.Options) (*DiscoverResult, error) {
	mergedOpts := m.mergeParseOptions(parseOpts)
	spec, err := source.Parse(rawSource, mergedOpts)
	if err != nil {
		return nil, err
	}

	session, err := source.OpenRepo(ctx, spec, m.Verbose)
	if err != nil {
		return nil, err
	}
	defer session.Close()

	if discOpts.Subpath == "" && spec.Subpath != "" {
		discOpts.Subpath = spec.Subpath
	}

	skills, err := discover.Discover(ctx, session, discOpts)
	if err != nil {
		return nil, err
	}

	resolvedRef, refKind := session.ResolvedRef()
	return &DiscoverResult{
		Spec:        spec,
		HeadCommit:  session.HeadCommit(),
		ResolvedRef: resolvedRef,
		RefKind:     refKind,
		Skills:      skills,
	}, nil
}

// DiscoverCommand executes cmdSpec in a temporary staging directory, discovers
// available skills, and cleans up the staging directory before returning.
func (m *Manager) DiscoverCommand(ctx context.Context, cmdSpec source.CommandSpec, discOpts discover.Options) (*DiscoverResult, error) {
	session, err := source.RunCommand(ctx, cmdSpec, m.Verbose)
	if err != nil {
		return nil, err
	}
	defer session.Close()

	skills, err := discover.Discover(ctx, session, discOpts)
	if err != nil {
		return nil, err
	}

	return &DiscoverResult{
		Spec:   session.Command().Spec(),
		Skills: skills,
	}, nil
}

// CommandInstallRequest configures installing one or more skills from a CLI command.
type CommandInstallRequest struct {
	Command     source.CommandSpec
	Skills      []string
	Plugins     []string
	Subpaths    []string
	IncludeAll  bool
	RenameAs    string
	Scope       config.Scope
	ProjectRoot string
	Targets     []string
	CustomPaths []string
	Mode        InstallMode
	Force       bool
}

// InstallRequest configures installing one or more skills from a Git source.
type InstallRequest struct {
	RawSource   string
	Provider    string
	Ref         string
	Skills      []string
	Plugins     []string
	Subpaths    []string
	IncludeAll  bool
	RenameAs    string
	Scope       config.Scope
	ProjectRoot string
	Targets     []string
	CustomPaths []string
	Mode        InstallMode
	Force       bool
}

// BuiltinSkill pairs a skill name with its embedded filesystem.
type BuiltinSkill struct {
	Name string
	FS   fs.FS
}

// BuiltinInstallRequest configures installing one or more built-in skills from fs.FS.
type BuiltinInstallRequest struct {
	Name        string
	FS          fs.FS
	Skills      []BuiltinSkill
	RenameAs    string
	Scope       config.Scope
	ProjectRoot string
	Targets     []string
	CustomPaths []string
	Mode        InstallMode
	Force       bool
}

// InstallResult summarizes the skills installed by Install or InstallBuiltin.
type InstallResult struct {
	Spec   source.Spec   `json:"spec"`
	Commit string        `json:"commit,omitempty"`
	Skills []SkillRecord `json:"skills"`
}

// Install fetches a repository once, selects matching skills, sparsely checks
// out only the selected directories, installs them, and updates state/lockfiles.
func (m *Manager) Install(ctx context.Context, req InstallRequest) (*InstallResult, error) {
	plan, err := m.resolveInstallPlan(req.Scope, req.ProjectRoot, req.Targets, req.CustomPaths, req.Mode)
	if err != nil {
		return nil, err
	}

	parseOpts := m.mergeParseOptions(source.ParseOptions{
		ExplicitProvider: req.Provider,
		Ref:              req.Ref,
	})
	spec, err := source.Parse(req.RawSource, parseOpts)
	if err != nil {
		return nil, err
	}

	session, err := source.OpenRepo(ctx, spec, m.Verbose)
	if err != nil {
		return nil, err
	}
	defer session.Close()

	discOpts := discover.Options{
		IncludeAll: req.IncludeAll,
	}
	if spec.Subpath != "" && len(req.Subpaths) == 0 {
		discOpts.Subpath = spec.Subpath
	}

	discovered, err := discover.Discover(ctx, session, discOpts)
	if err != nil {
		return nil, err
	}
	if len(discovered) == 0 {
		return nil, fmt.Errorf("no skills found in %s", req.RawSource)
	}

	selected, err := discover.Select(discovered, discover.Filter{
		Skills:   req.Skills,
		Plugins:  req.Plugins,
		Subpaths: req.Subpaths,
	})
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("no skills selected from %s", req.RawSource)
	}

	if req.RenameAs != "" && len(selected) != 1 {
		return nil, fmt.Errorf("--as (%q) is only valid when installing a single skill (selected %d)", req.RenameAs, len(selected))
	}

	installNames := make([]string, len(selected))
	usedNames := make(map[string]bool, len(selected))
	subdirs := make([]string, 0, len(selected))
	seenSubdir := make(map[string]bool, len(selected))
	for i, skill := range selected {
		name := skill.Name
		if req.RenameAs != "" {
			name = req.RenameAs
		}
		if err := validateInstallName(name); err != nil {
			return nil, err
		}
		if usedNames[name] {
			return nil, fmt.Errorf("multiple selected skills share install name %q; select a single skill or rename with --as", name)
		}
		usedNames[name] = true
		installNames[i] = name

		if !seenSubdir[skill.Subpath] {
			seenSubdir[skill.Subpath] = true
			subdirs = append(subdirs, skill.Subpath)
		}
	}

	err = session.CheckoutSubdirs(ctx, subdirs)
	if err != nil {
		return nil, err
	}

	resolvedRef, resolvedRefKind := session.ResolvedRef()
	if resolvedRef == "" && spec.Ref != "" {
		resolvedRef = spec.Ref
		resolvedRefKind = spec.RefKind
	}
	headCommit := session.HeadCommit()

	now := time.Now().UTC()
	records := make([]SkillRecord, 0, len(selected))

	recordedCloneURL := spec.CloneURL
	if spec.IsLocal && !strings.HasPrefix(recordedCloneURL, "file://") && !filepath.IsAbs(recordedCloneURL) {
		if absCloneURL, absErr := filepath.Abs(recordedCloneURL); absErr == nil {
			recordedCloneURL = absCloneURL
		}
	}

	for i, skill := range selected {
		installName := installNames[i]
		srcDir := repoSubpathDir(session.Dir(), skill.Subpath)

		srcRec := SourceRecord{
			Provider: spec.Provider,
			Repo:     spec.Repo,
			CloneURL: recordedCloneURL,
			Subpath:  skill.Subpath,
			Ref:      resolvedRef,
			RefKind:  resolvedRefKind,
			Commit:   headCommit,
		}

		rec, err := m.placeSkill(plan, installName, srcRec, now, req.Force, func(dst string) error {
			return CopySkillDir(srcDir, dst)
		})
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}

	err = m.persistInstalledRecords(plan, records)
	if err != nil {
		return nil, err
	}

	return &InstallResult{
		Spec:   spec,
		Commit: headCommit,
		Skills: records,
	}, nil
}

// InstallCommand executes req.Command in a temporary staging directory, selects
// matching skills, installs them, and updates state/lockfiles.
func (m *Manager) InstallCommand(ctx context.Context, req CommandInstallRequest) (*InstallResult, error) {
	plan, err := m.resolveInstallPlan(req.Scope, req.ProjectRoot, req.Targets, req.CustomPaths, req.Mode)
	if err != nil {
		return nil, err
	}

	session, err := source.RunCommand(ctx, req.Command, m.Verbose)
	if err != nil {
		return nil, err
	}
	defer session.Close()

	normCmd := session.Command()
	spec := normCmd.Spec()

	discovered, err := discover.Discover(ctx, session, discover.Options{
		IncludeAll: req.IncludeAll,
	})
	if err != nil {
		return nil, err
	}
	if len(discovered) == 0 {
		return nil, fmt.Errorf("no skills found in output of command %q", normCmd.DisplayName())
	}

	selected, err := discover.Select(discovered, discover.Filter{
		Skills:   req.Skills,
		Plugins:  req.Plugins,
		Subpaths: req.Subpaths,
	})
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("no skills selected from command %q", normCmd.DisplayName())
	}

	if req.RenameAs != "" && len(selected) != 1 {
		return nil, fmt.Errorf("--as (%q) is only valid when installing a single skill (selected %d)", req.RenameAs, len(selected))
	}

	if normCmd.Mode == source.CommandModeStdout && req.RenameAs == "" {
		rawSkillMD, readErr := os.ReadFile(filepath.Join(session.Dir(), "SKILL.md"))
		if readErr == nil {
			fm, fmErr := discover.ParseFrontmatter(rawSkillMD)
			if fmErr == nil && strings.TrimSpace(fm.Name) == "" {
				return nil, errors.New("command stdout has no YAML frontmatter name; specify --as <name>")
			}
		}
	}

	installNames := make([]string, len(selected))
	usedNames := make(map[string]bool, len(selected))
	for i, skill := range selected {
		name := skill.Name
		if req.RenameAs != "" {
			name = req.RenameAs
		}
		if err := validateInstallName(name); err != nil {
			return nil, err
		}
		if usedNames[name] {
			return nil, fmt.Errorf("multiple selected skills share install name %q; select a single skill or rename with --as", name)
		}
		usedNames[name] = true
		installNames[i] = name
	}

	now := time.Now().UTC()
	records := make([]SkillRecord, 0, len(selected))

	for i, skill := range selected {
		installName := installNames[i]
		srcDir := repoSubpathDir(session.Dir(), skill.Subpath)

		cmdCopy := normCmd.Normalized()
		srcRec := SourceRecord{
			Provider: "command",
			Repo:     cmdCopy.DisplayName(),
			Subpath:  skill.Subpath,
			Command:  &cmdCopy,
		}

		rec, err := m.placeSkill(plan, installName, srcRec, now, req.Force, func(dst string) error {
			return CopySkillDir(srcDir, dst)
		})
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}

	if err := m.persistInstalledRecords(plan, records); err != nil {
		return nil, err
	}

	return &InstallResult{
		Spec:   spec,
		Skills: records,
	}, nil
}

// InstallBuiltin installs embedded skill(s) from fs.FS into the requested scope
// and targets, recording entries with provider "builtin".
func (m *Manager) InstallBuiltin(_ context.Context, req BuiltinInstallRequest) (*InstallResult, error) {
	items := slices.Clone(req.Skills)
	if len(items) == 0 && req.FS != nil {
		items = []BuiltinSkill{{Name: req.Name, FS: req.FS}}
	}
	if len(items) == 0 {
		return nil, errors.New("at least one builtin skill filesystem must be provided")
	}

	if req.RenameAs != "" && len(items) != 1 {
		return nil, fmt.Errorf("--as (%q) is only valid when installing a single builtin skill (got %d)", req.RenameAs, len(items))
	}

	plan, err := m.resolveInstallPlan(req.Scope, req.ProjectRoot, req.Targets, req.CustomPaths, req.Mode)
	if err != nil {
		return nil, err
	}

	for i := range items {
		if items[i].FS == nil {
			return nil, fmt.Errorf("builtin skill %q has nil filesystem", items[i].Name)
		}
		if items[i].Name == "" {
			raw, readErr := fs.ReadFile(items[i].FS, "SKILL.md")
			if readErr == nil {
				if fm, fmErr := discover.ParseFrontmatter(raw); fmErr == nil && fm.Name != "" {
					items[i].Name = fm.Name
				}
			}
		}
		if err := validateInstallName(items[i].Name); err != nil {
			return nil, fmt.Errorf("invalid builtin skill name %q: %w", items[i].Name, err)
		}
	}

	installNames := make([]string, len(items))
	usedNames := make(map[string]bool, len(items))
	for i, item := range items {
		installName := item.Name
		if req.RenameAs != "" {
			installName = req.RenameAs
		}
		if err := validateInstallName(installName); err != nil {
			return nil, err
		}
		if usedNames[installName] {
			return nil, fmt.Errorf("duplicate builtin install name %q", installName)
		}
		usedNames[installName] = true
		installNames[i] = installName
	}

	now := time.Now().UTC()
	records := make([]SkillRecord, 0, len(items))
	for i, item := range items {
		sourceRecord := SourceRecord{
			Provider: "builtin",
			Repo:     "anskills/builtin",
			Subpath:  item.Name,
		}
		record, err := m.placeSkill(plan, installNames[i], sourceRecord, now, req.Force, func(dst string) error {
			return CopyFromFS(item.FS, dst)
		})
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}

	err = m.persistInstalledRecords(plan, records)
	if err != nil {
		return nil, err
	}

	return &InstallResult{
		Spec: source.Spec{
			Provider: "builtin",
			Repo:     "anskills/builtin",
		},
		Skills: records,
	}, nil
}

// UpdateStatus classifies the outcome for a single skill during Update.
type UpdateStatus string

const (
	StatusUpdated         UpdateStatus = "updated"
	StatusUpToDate        UpdateStatus = "up_to_date"
	StatusUpdateAvailable UpdateStatus = "update_available"
	StatusDirty           UpdateStatus = "dirty"
	StatusPinned          UpdateStatus = "pinned"
	StatusSkippedBuiltin  UpdateStatus = "skipped_builtin"
)

// UpdateRequest configures checking and updating installed skills.
type UpdateRequest struct {
	Names       []string
	Scope       config.Scope
	ProjectRoot string
	AllProjects bool
	RefOverride string
	Force       bool
	DryRun      bool
}

// UpdateItem reports the update result for a single skill record.
type UpdateItem struct {
	ID        string       `json:"id,omitempty"`
	Name      string       `json:"name"`
	Scope     config.Scope `json:"scope,omitempty"`
	Location  string       `json:"location,omitempty"`
	Status    UpdateStatus `json:"status"`
	OldCommit string       `json:"old_commit,omitempty"`
	NewCommit string       `json:"new_commit,omitempty"`
	OldHash   string       `json:"old_hash,omitempty"`
	NewHash   string       `json:"new_hash,omitempty"`
}

// UpdateResult holds all per-skill outcomes from Update.
type UpdateResult struct {
	Items []UpdateItem `json:"items"`
}

type updateCandidate struct {
	location    string // "global", "custom", or absProjectRoot
	projectRoot string
	recordIndex int
	record      *SkillRecord
	itemIndex   int
}

type updateGroupKey struct {
	cloneURL string
	ref      string
}

type updateGroup struct {
	key        updateGroupKey
	candidates []*updateCandidate
}

// Update checks installed skills for upstream changes and applies updates
// atomically, grouping checks and clones by (CloneURL, effectiveRef).
func (m *Manager) Update(ctx context.Context, req UpdateRequest) (*UpdateResult, error) {
	if req.Scope != "" && req.Scope != config.ScopeGlobal && req.Scope != config.ScopeProject && req.Scope != config.ScopeCustom {
		return nil, fmt.Errorf("invalid scope %q", req.Scope)
	}

	state, err := LoadGlobalState(m.Paths.StateFile)
	if err != nil {
		return nil, err
	}

	projectRoots, err := m.resolveUpdateProjects(req, state)
	if err != nil {
		return nil, err
	}

	locks := make(map[string]*ProjectLock, len(projectRoots))
	for _, root := range projectRoots {
		lock, err := LoadProjectLock(root)
		if err != nil {
			return nil, err
		}
		locks[root] = lock
	}

	nameFilter := make(map[string]bool, len(req.Names))
	matchedNames := make(map[string]bool, len(req.Names))
	for _, n := range req.Names {
		nameFilter[n] = true
	}
	matchesFilter := func(rec SkillRecord) bool {
		if len(nameFilter) == 0 {
			return true
		}
		matched := false
		if nameFilter[rec.Name] {
			matchedNames[rec.Name] = true
			matched = true
		}
		if rec.ID != "" && nameFilter[rec.ID] {
			matchedNames[rec.ID] = true
			matched = true
		}
		return matched
	}

	var result UpdateResult
	var candidates []*updateCandidate

	if req.Scope == "" || req.Scope == config.ScopeGlobal || req.Scope == config.ScopeCustom {
		for i := range state.Skills {
			rec := &state.Skills[i]
			if req.Scope != "" && rec.Scope != req.Scope {
				continue
			}
			if !matchesFilter(*rec) {
				continue
			}
			idx := len(result.Items)
			result.Items = append(result.Items, UpdateItem{
				ID:        rec.ID,
				Name:      rec.Name,
				Scope:     rec.Scope,
				Location:  string(rec.Scope),
				OldCommit: rec.Source.Commit,
				OldHash:   rec.ContentHash,
			})
			candidates = append(candidates, &updateCandidate{
				location:    string(rec.Scope),
				recordIndex: i,
				record:      rec,
				itemIndex:   idx,
			})
		}
	}

	if req.Scope == "" || req.Scope == config.ScopeProject {
		for _, root := range projectRoots {
			lock := locks[root]
			for i := range lock.Skills {
				rec := &lock.Skills[i]
				if !matchesFilter(*rec) {
					continue
				}
				idx := len(result.Items)
				result.Items = append(result.Items, UpdateItem{
					ID:        rec.ID,
					Name:      rec.Name,
					Scope:     config.ScopeProject,
					Location:  root,
					OldCommit: rec.Source.Commit,
					OldHash:   rec.ContentHash,
				})
				candidates = append(candidates, &updateCandidate{
					location:    root,
					projectRoot: root,
					recordIndex: i,
					record:      rec,
					itemIndex:   idx,
				})
			}
		}
	}

	if len(req.Names) > 0 {
		var missing []string
		for _, n := range req.Names {
			if !matchedNames[n] {
				missing = append(missing, n)
			}
		}
		if len(missing) > 0 {
			return nil, fmt.Errorf("skill(s) not found: %s", strings.Join(missing, ", "))
		}
	}

	// Group non-builtin, non-pinned skills by (CloneURL, effectiveRef) for Git
	// sources, or by Command.CanonicalKey() for command sources.
	type commandUpdateGroup struct {
		key        string
		spec       source.CommandSpec
		candidates []*updateCandidate
	}
	type localDirUpdateCandidate struct {
		candidate *updateCandidate
		localDir  string
	}
	var builtinCandidates []*updateCandidate
	var localDirCandidates []localDirUpdateCandidate
	var groups []*updateGroup
	groupByKey := make(map[updateGroupKey]*updateGroup)
	var cmdGroups []*commandUpdateGroup
	cmdGroupByKey := make(map[string]*commandUpdateGroup)

	for _, cand := range candidates {
		rec := cand.record
		item := &result.Items[cand.itemIndex]

		if rec.Source.Provider == "builtin" {
			builtinCandidates = append(builtinCandidates, cand)
			continue
		}

		if rec.Source.Provider == "command" {
			if rec.Source.Command == nil {
				return nil, fmt.Errorf("skill %q has command provider but missing command specification", rec.Name)
			}
			key := rec.Source.Command.CanonicalKey()
			grp, ok := cmdGroupByKey[key]
			if !ok {
				grp = &commandUpdateGroup{
					key:  key,
					spec: rec.Source.Command.Normalized(),
				}
				cmdGroupByKey[key] = grp
				cmdGroups = append(cmdGroups, grp)
			}
			grp.candidates = append(grp.candidates, cand)
			continue
		}

		if rec.Source.Provider == "local" {
			if localDir, ok := source.ResolveLocalDir(rec.Source.CloneURL); ok {
				localDirCandidates = append(localDirCandidates, localDirUpdateCandidate{
					candidate: cand,
					localDir:  localDir,
				})
				continue
			}
			if rec.Source.Commit == "" && rec.Source.Ref == "" {
				return nil, fmt.Errorf("local directory %s for skill %q does not exist", rec.Source.CloneURL, rec.Name)
			}
		}

		if req.RefOverride == "" && (rec.Source.RefKind == source.RefTag || rec.Source.RefKind == source.RefCommit) && !req.Force {
			item.Status = StatusPinned
			continue
		}

		effectiveRef := rec.Source.Ref
		if req.RefOverride != "" {
			effectiveRef = req.RefOverride
		}

		key := updateGroupKey{
			cloneURL: rec.Source.CloneURL,
			ref:      effectiveRef,
		}
		grp, ok := groupByKey[key]
		if !ok {
			grp = &updateGroup{key: key}
			groupByKey[key] = grp
			groups = append(groups, grp)
		}
		grp.candidates = append(grp.candidates, cand)
	}

	globalModified := false
	modifiedLocks := make(map[string]bool)

	if len(builtinCandidates) > 0 {
		now := time.Now().UTC()
		for _, candidate := range builtinCandidates {
			record := candidate.record
			item := &result.Items[candidate.itemIndex]

			builtinName := cmp.Or(record.Source.Subpath, record.Name)
			subFS, err := m.openBuiltinFS(builtinName)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					item.Status = StatusSkippedBuiltin
					continue
				}
				return nil, fmt.Errorf("loading builtin skill %q for update: %w", builtinName, err)
			}

			newHash, err := HashFS(subFS)
			if err != nil {
				return nil, fmt.Errorf("hashing builtin skill %q: %w", record.Name, err)
			}

			if newHash == record.ContentHash && !req.Force {
				item.Status = StatusUpToDate
				item.NewHash = record.ContentHash
				continue
			}

			if !req.Force {
				checkPath := primarySkillDiskPath(*record, candidate.projectRoot)
				if checkPath != "" && record.ContentHash != "" {
					if diskHash, hashErr := HashDir(checkPath); hashErr == nil && diskHash != record.ContentHash {
						item.Status = StatusDirty
						continue
					}
				}
			}

			if req.DryRun {
				item.Status = StatusUpdateAvailable
				item.NewHash = newHash
				continue
			}

			appliedHash, err := m.applyUpdatedSkill(record, candidate.projectRoot, func(dst string) error {
				return CopyFromFS(subFS, dst)
			}, req.Force)
			if err != nil {
				return nil, fmt.Errorf("updating builtin skill %q: %w", record.Name, err)
			}

			record.ContentHash = appliedHash
			record.UpdatedAt = now

			item.Status = StatusUpdated
			item.NewHash = appliedHash

			if candidate.projectRoot != "" {
				modifiedLocks[candidate.projectRoot] = true
			} else {
				globalModified = true
			}
		}
	}

	if len(localDirCandidates) > 0 {
		now := time.Now().UTC()
		for _, entry := range localDirCandidates {
			candidate := entry.candidate
			record := candidate.record
			item := &result.Items[candidate.itemIndex]

			if req.RefOverride != "" {
				return nil, fmt.Errorf("cannot override ref for local directory skill %q (not a git repository)", record.Name)
			}

			srcDir := repoSubpathDir(entry.localDir, record.Source.Subpath)
			newHash, err := HashDir(srcDir)
			if err != nil {
				return nil, fmt.Errorf("hashing local skill %q at %s: %w", record.Name, srcDir, err)
			}

			if newHash == record.ContentHash && !req.Force {
				item.Status = StatusUpToDate
				item.NewHash = record.ContentHash
				continue
			}

			if !req.Force {
				checkPath := primarySkillDiskPath(*record, candidate.projectRoot)
				if checkPath != "" && record.ContentHash != "" {
					if diskHash, hashErr := HashDir(checkPath); hashErr == nil && diskHash != record.ContentHash {
						item.Status = StatusDirty
						continue
					}
				}
			}

			if req.DryRun {
				item.Status = StatusUpdateAvailable
				item.NewHash = newHash
				continue
			}

			appliedHash, err := m.applyUpdatedSkill(record, candidate.projectRoot, func(dst string) error {
				return CopySkillDir(srcDir, dst)
			}, req.Force)
			if err != nil {
				return nil, fmt.Errorf("updating local skill %q: %w", record.Name, err)
			}

			record.ContentHash = appliedHash
			record.UpdatedAt = now

			item.Status = StatusUpdated
			item.NewHash = appliedHash

			if candidate.projectRoot != "" {
				modifiedLocks[candidate.projectRoot] = true
			} else {
				globalModified = true
			}
		}
	}

	for _, group := range groups {
		remoteCommit, resolvedKind, resolvedRef, err := source.ResolveRemoteRef(ctx, group.key.cloneURL, group.key.ref)
		if err != nil {
			return nil, fmt.Errorf("checking updates for %s: %w", group.key.cloneURL, err)
		}

		var toFetch []*updateCandidate
		for _, candidate := range group.candidates {
			rec := candidate.record
			item := &result.Items[candidate.itemIndex]

			sameCommit := remoteCommit == rec.Source.Commit
			if resolvedKind == source.RefCommit && rec.Source.Commit != "" && strings.HasPrefix(rec.Source.Commit, remoteCommit) {
				sameCommit = true
			}
			if sameCommit && !req.Force {
				item.Status = StatusUpToDate
				item.NewCommit = rec.Source.Commit
				item.NewHash = rec.ContentHash
				continue
			}

			if !req.Force {
				checkPath := primarySkillDiskPath(*rec, candidate.projectRoot)
				if checkPath != "" && rec.ContentHash != "" {
					if diskHash, hashErr := HashDir(checkPath); hashErr == nil && diskHash != rec.ContentHash {
						item.Status = StatusDirty
						continue
					}
				}
			}

			if req.DryRun {
				item.Status = StatusUpdateAvailable
				item.NewCommit = remoteCommit
				continue
			}

			toFetch = append(toFetch, candidate)
		}

		if len(toFetch) == 0 {
			continue
		}

		spec := source.Spec{
			CloneURL: group.key.cloneURL,
			Ref:      group.key.ref,
			RefKind:  resolvedKind,
		}
		if req.RefOverride != "" && source.IsCommitSHA(req.RefOverride) {
			spec.RefKind = source.RefCommit
		}

		session, err := source.OpenRepo(ctx, spec, m.Verbose)
		if err != nil {
			return nil, err
		}

		subdirs := make([]string, 0, len(toFetch))
		seenSub := make(map[string]bool, len(toFetch))
		for _, candidate := range toFetch {
			sub := candidate.record.Source.Subpath
			if !seenSub[sub] {
				seenSub[sub] = true
				subdirs = append(subdirs, sub)
			}
		}

		err = session.CheckoutSubdirs(ctx, subdirs)
		if err != nil {
			_ = session.Close()
			return nil, err
		}

		headCommit := session.HeadCommit()
		sessRef, sessRefKind := session.ResolvedRef()
		now := time.Now().UTC()

		for _, candidate := range toFetch {
			record := candidate.record
			item := &result.Items[candidate.itemIndex]
			srcDir := repoSubpathDir(session.Dir(), record.Source.Subpath)

			newHash, err := m.applyUpdatedSkill(record, candidate.projectRoot, func(dst string) error {
				return CopySkillDir(srcDir, dst)
			}, req.Force)
			if err != nil {
				_ = session.Close()
				return nil, fmt.Errorf("updating skill %q: %w", record.Name, err)
			}

			record.Source.Commit = headCommit
			if req.RefOverride != "" {
				if sessRef != "" {
					record.Source.Ref = sessRef
					record.Source.RefKind = sessRefKind
				} else {
					record.Source.Ref = resolvedRef
					record.Source.RefKind = resolvedKind
				}
			}
			record.ContentHash = newHash
			record.UpdatedAt = now

			item.Status = StatusUpdated
			item.NewCommit = headCommit
			item.NewHash = newHash

			if candidate.projectRoot != "" {
				modifiedLocks[candidate.projectRoot] = true
			} else {
				globalModified = true
			}
		}

		err = session.Close()
		if err != nil {
			return nil, err
		}
	}

	for _, group := range cmdGroups {
		var runnable []*updateCandidate
		for _, candidate := range group.candidates {
			rec := candidate.record
			item := &result.Items[candidate.itemIndex]
			if !req.Force {
				checkPath := primarySkillDiskPath(*rec, candidate.projectRoot)
				if checkPath != "" && rec.ContentHash != "" {
					if diskHash, hashErr := HashDir(checkPath); hashErr == nil && diskHash != rec.ContentHash {
						item.Status = StatusDirty
						continue
					}
				}
			}
			runnable = append(runnable, candidate)
		}
		if len(runnable) == 0 {
			continue
		}

		session, err := source.RunCommand(ctx, group.spec, m.Verbose)
		if err != nil {
			return nil, fmt.Errorf("updating skills from command %q: %w", group.spec.DisplayName(), err)
		}

		now := time.Now().UTC()
		for _, candidate := range runnable {
			record := candidate.record
			item := &result.Items[candidate.itemIndex]

			srcDir, resolvedSubpath, err := resolveCommandSkillDir(ctx, session, record.Source.Subpath, record.Name)
			if err != nil {
				_ = session.Close()
				return nil, fmt.Errorf("updating skill %q: %w", record.Name, err)
			}

			newHash, err := HashDir(srcDir)
			if err != nil {
				_ = session.Close()
				return nil, fmt.Errorf("hashing updated skill %q: %w", record.Name, err)
			}

			if newHash == record.ContentHash && !req.Force {
				item.Status = StatusUpToDate
				item.NewHash = record.ContentHash
				continue
			}

			if req.DryRun {
				item.Status = StatusUpdateAvailable
				item.NewHash = newHash
				continue
			}

			appliedHash, err := m.applyUpdatedSkill(record, candidate.projectRoot, func(dst string) error {
				return CopySkillDir(srcDir, dst)
			}, req.Force)
			if err != nil {
				_ = session.Close()
				return nil, fmt.Errorf("updating skill %q: %w", record.Name, err)
			}

			record.Source.Subpath = resolvedSubpath
			record.ContentHash = appliedHash
			record.UpdatedAt = now

			item.Status = StatusUpdated
			item.NewHash = appliedHash

			if candidate.projectRoot != "" {
				modifiedLocks[candidate.projectRoot] = true
			} else {
				globalModified = true
			}
		}

		if err := session.Close(); err != nil {
			return nil, err
		}
	}

	if globalModified {
		err := SaveGlobalState(m.Paths.StateFile, state)
		if err != nil {
			return nil, err
		}
	}
	for root := range modifiedLocks {
		err = SaveProjectLock(root, locks[root])
		if err != nil {
			return nil, err
		}
	}

	return &result, nil
}

// SyncRequest configures restoring project-scoped skills from anskills.lock.json.
type SyncRequest struct {
	ProjectRoot   string
	Frozen        bool
	Force         bool
	AllowCommands bool
}

// SyncItem reports the outcome for a single skill restored by Sync.
type SyncItem struct {
	Name        string         `json:"name"`
	Commit      string         `json:"commit,omitempty"`
	ContentHash string         `json:"content_hash,omitempty"`
	Targets     []TargetRecord `json:"targets"`
}

// SyncResult summarizes all skills restored from anskills.lock.json.
type SyncResult struct {
	ProjectRoot string     `json:"project_root"`
	Items       []SyncItem `json:"items"`
}

type syncGroupKey struct {
	cloneURL string
	ref      string
	refKind  source.RefKind
}

type syncGroup struct {
	key     syncGroupKey
	records []SkillRecord
}

// Sync restores every skill recorded in projectRoot/anskills.lock.json, fetching
// each (CloneURL, Commit) once. If Frozen is true, computed content hashes must
// match the lockfile's ContentHash.
func (m *Manager) Sync(ctx context.Context, req SyncRequest) (*SyncResult, error) {
	if strings.TrimSpace(req.ProjectRoot) == "" {
		return nil, errors.New("project root is required for sync")
	}
	absRoot, err := expandAndAbsPath(req.ProjectRoot)
	if err != nil {
		return nil, fmt.Errorf("resolving project root %q: %w", req.ProjectRoot, err)
	}

	lock, err := LoadProjectLock(absRoot)
	if err != nil {
		return nil, err
	}

	syncResult := &SyncResult{
		ProjectRoot: absRoot,
		Items:       make([]SyncItem, 0, len(lock.Skills)),
	}
	if len(lock.Skills) == 0 {
		return syncResult, nil
	}

	type commandSyncGroup struct {
		key     string
		spec    source.CommandSpec
		records []SkillRecord
	}

	var builtinRecords []SkillRecord
	var gitGroups []*syncGroup
	groupMap := make(map[syncGroupKey]*syncGroup)
	var cmdGroups []*commandSyncGroup
	cmdGroupMap := make(map[string]*commandSyncGroup)

	for _, rec := range lock.Skills {
		if rec.Source.Provider == "builtin" {
			builtinRecords = append(builtinRecords, rec)
			continue
		}
		if rec.Source.Provider == "command" {
			if rec.Source.Command == nil {
				return nil, fmt.Errorf("locked skill %q has command provider but missing command specification", rec.Name)
			}
			key := rec.Source.Command.CanonicalKey()
			grp, loaded := cmdGroupMap[key]
			if !loaded {
				grp = &commandSyncGroup{
					key:  key,
					spec: rec.Source.Command.Normalized(),
				}
				cmdGroupMap[key] = grp
				cmdGroups = append(cmdGroups, grp)
			}
			grp.records = append(grp.records, rec)
			continue
		}

		ref := rec.Source.Commit
		refKind := source.RefCommit
		if ref == "" {
			ref = rec.Source.Ref
			refKind = rec.Source.RefKind
		}

		key := syncGroupKey{
			cloneURL: rec.Source.CloneURL,
			ref:      ref,
			refKind:  refKind,
		}
		grp, loaded := groupMap[key]
		if !loaded {
			grp = &syncGroup{key: key}
			groupMap[key] = grp
			gitGroups = append(gitGroups, grp)
		}
		grp.records = append(grp.records, rec)
	}

	if len(cmdGroups) > 0 && !req.AllowCommands {
		var names []string
		for _, grp := range cmdGroups {
			for _, rec := range grp.records {
				names = append(names, fmt.Sprintf("%s (%s)", rec.Name, grp.spec.DisplayName()))
			}
		}
		return nil, fmt.Errorf(
			"lockfile contains command-sourced skill(s) [%s]; re-run with --allow-commands to allow executing them",
			strings.Join(names, ", "),
		)
	}

	for _, record := range builtinRecords {
		builtinName := cmp.Or(record.Source.Subpath, record.Name)
		subFS, err := m.openBuiltinFS(builtinName)
		if err != nil {
			return nil, fmt.Errorf("loading builtin skill %q for sync: %w", builtinName, err)
		}
		actualHash, err := m.restoreLockedSkill(record, absRoot, req.Frozen, req.Force, func(dst string) error {
			return CopyFromFS(subFS, dst)
		})
		if err != nil {
			return nil, err
		}
		syncResult.Items = append(syncResult.Items, SyncItem{
			Name:        record.Name,
			Commit:      record.Source.Commit,
			ContentHash: actualHash,
			Targets:     slices.Clone(record.Targets),
		})
	}

	for _, group := range gitGroups {
		spec := source.Spec{
			CloneURL: group.key.cloneURL,
			Ref:      group.key.ref,
			RefKind:  group.key.refKind,
		}
		session, err := source.OpenRepo(ctx, spec, m.Verbose)
		if err != nil {
			return nil, err
		}

		subdirs := make([]string, 0, len(group.records))
		seenSub := make(map[string]bool, len(group.records))
		for _, rec := range group.records {
			if !seenSub[rec.Source.Subpath] {
				seenSub[rec.Source.Subpath] = true
				subdirs = append(subdirs, rec.Source.Subpath)
			}
		}

		if err := session.CheckoutSubdirs(ctx, subdirs); err != nil {
			_ = session.Close()
			return nil, err
		}

		for _, rec := range group.records {
			srcDir := repoSubpathDir(session.Dir(), rec.Source.Subpath)
			if req.Frozen && rec.ContentHash != "" {
				computed, hashErr := HashDir(srcDir)
				if hashErr != nil {
					_ = session.Close()
					return nil, fmt.Errorf("hashing skill %q during frozen sync: %w", rec.Name, hashErr)
				}
				if computed != rec.ContentHash {
					_ = session.Close()
					return nil, fmt.Errorf("integrity mismatch for skill %q: expected %s, got %s", rec.Name, rec.ContentHash, computed)
				}
			}

			actualHash, err := m.restoreLockedSkill(rec, absRoot, req.Frozen, req.Force, func(dst string) error {
				return CopySkillDir(srcDir, dst)
			})
			if err != nil {
				_ = session.Close()
				return nil, err
			}

			syncResult.Items = append(syncResult.Items, SyncItem{
				Name:        rec.Name,
				Commit:      rec.Source.Commit,
				ContentHash: actualHash,
				Targets:     slices.Clone(rec.Targets),
			})
		}

		err = session.Close()
		if err != nil {
			return nil, err
		}
	}

	for _, group := range cmdGroups {
		session, err := source.RunCommand(ctx, group.spec, m.Verbose)
		if err != nil {
			return nil, fmt.Errorf("running command %q for sync: %w", group.spec.DisplayName(), err)
		}

		for _, rec := range group.records {
			srcDir, _, err := resolveCommandSkillDir(ctx, session, rec.Source.Subpath, rec.Name)
			if err != nil {
				_ = session.Close()
				return nil, fmt.Errorf("restoring command skill %q: %w", rec.Name, err)
			}
			if req.Frozen && rec.ContentHash != "" {
				computed, hashErr := HashDir(srcDir)
				if hashErr != nil {
					_ = session.Close()
					return nil, fmt.Errorf("hashing skill %q during frozen sync: %w", rec.Name, hashErr)
				}
				if computed != rec.ContentHash {
					_ = session.Close()
					return nil, fmt.Errorf("integrity mismatch for skill %q: expected %s, got %s", rec.Name, rec.ContentHash, computed)
				}
			}

			actualHash, err := m.restoreLockedSkill(rec, absRoot, req.Frozen, req.Force, func(dst string) error {
				return CopySkillDir(srcDir, dst)
			})
			if err != nil {
				_ = session.Close()
				return nil, err
			}

			syncResult.Items = append(syncResult.Items, SyncItem{
				Name:        rec.Name,
				Commit:      rec.Source.Commit,
				ContentHash: actualHash,
				Targets:     slices.Clone(rec.Targets),
			})
		}

		if err := session.Close(); err != nil {
			return nil, err
		}
	}

	err = m.registerProject(absRoot)
	if err != nil {
		return nil, err
	}

	return syncResult, nil
}

// RemoveRequest configures removing installed skills or specific targets.
type RemoveRequest struct {
	Names       []string
	Scope       config.Scope
	ProjectRoot string
	Targets     []string
	CustomPaths []string
}

// RemoveItem summarizes the removal outcome for one skill record.
type RemoveItem struct {
	ID             string         `json:"id,omitempty"`
	Name           string         `json:"name"`
	Scope          config.Scope   `json:"scope,omitempty"`
	RemovedTargets []TargetRecord `json:"removed_targets"`
	RemovedFull    bool           `json:"removed_full"`
	RemovedStore   bool           `json:"removed_store"`
}

// RemoveResult holds all items removed by Remove.
type RemoveResult struct {
	Items []RemoveItem `json:"items"`
}

// Remove deletes matching skills (or only the specified targets) from disk and
// updates state.json / anskills.lock.json.
func (m *Manager) Remove(_ context.Context, req RemoveRequest) (*RemoveResult, error) {
	if len(req.Names) == 0 {
		return nil, errors.New("at least one skill name is required for remove")
	}
	if req.Scope != "" && req.Scope != config.ScopeGlobal && req.Scope != config.ScopeProject && req.Scope != config.ScopeCustom {
		return nil, fmt.Errorf("invalid scope %q", req.Scope)
	}
	if req.Scope == config.ScopeProject && strings.TrimSpace(req.ProjectRoot) == "" {
		return nil, errors.New("project root is required for project scope remove")
	}

	var absProjectRoot string
	if strings.TrimSpace(req.ProjectRoot) != "" {
		var err error
		absProjectRoot, err = expandAndAbsPath(req.ProjectRoot)
		if err != nil {
			return nil, fmt.Errorf("resolving project root %q: %w", req.ProjectRoot, err)
		}
	}

	state, err := LoadGlobalState(m.Paths.StateFile)
	if err != nil {
		return nil, err
	}

	var lock *ProjectLock
	if absProjectRoot != "" && (req.Scope == "" || req.Scope == config.ScopeProject) {
		lock, err = LoadProjectLock(absProjectRoot)
		if err != nil {
			return nil, err
		}
	}

	nameSet := make(map[string]bool, len(req.Names))
	matchedNames := make(map[string]bool, len(req.Names))
	for _, n := range req.Names {
		nameSet[n] = true
	}
	matchesRecord := func(rec SkillRecord) bool {
		matched := false
		if nameSet[rec.Name] {
			matchedNames[rec.Name] = true
			matched = true
		}
		if rec.ID != "" && nameSet[rec.ID] {
			matchedNames[rec.ID] = true
			matched = true
		}
		return matched
	}

	hasTargetFilter := len(req.Targets) > 0 || len(req.CustomPaths) > 0
	targetNameFilter := make(map[string]bool, len(req.Targets))
	for _, t := range req.Targets {
		targetNameFilter[t] = true
	}
	customBaseDirs := make(map[string]bool, len(req.CustomPaths))
	for _, customPath := range req.CustomPaths {
		absCP, err := expandAndAbsPath(customPath)
		if err != nil {
			return nil, fmt.Errorf("resolving custom path %q: %w", customPath, err)
		}
		customBaseDirs[absCP] = true
	}

	shouldRemoveTarget := func(rec SkillRecord, t TargetRecord, projRoot string) bool {
		if !hasTargetFilter {
			return true
		}
		if targetNameFilter[t.Target] {
			return true
		}
		absPath := resolveRecordTargetAbsPath(t.Path, rec.Scope, projRoot)
		baseDir := filepath.Dir(absPath)
		if customBaseDirs[baseDir] || customBaseDirs[absPath] {
			return true
		}
		if rec.Scope == config.ScopeGlobal || rec.Scope == config.ScopeProject {
			for tName := range targetNameFilter {
				if dir, err := m.Config.ResolveTargetDir(tName, rec.Scope, projRoot); err == nil {
					if absDir, err := expandAndAbsPath(dir); err == nil && absDir == baseDir {
						return true
					}
				}
			}
		}
		return false
	}

	var result RemoveResult
	globalModified := false
	lockModified := false
	now := time.Now().UTC()

	// Track candidate store paths to remove if unreferenced after processing.
	var candidateStorePaths []string

	if req.Scope == "" || req.Scope == config.ScopeGlobal || req.Scope == config.ScopeCustom {
		kept := make([]SkillRecord, 0, len(state.Skills))
		for _, rec := range state.Skills {
			if (req.Scope != "" && rec.Scope != req.Scope) || !matchesRecord(rec) {
				kept = append(kept, rec)
				continue
			}

			var removed, remaining []TargetRecord
			for _, t := range rec.Targets {
				if shouldRemoveTarget(rec, t, "") {
					absTarget := resolveRecordTargetAbsPath(t.Path, rec.Scope, "")
					if err := os.RemoveAll(absTarget); err != nil {
						return nil, fmt.Errorf("removing target %s: %w", absTarget, err)
					}
					removed = append(removed, t)
				} else {
					remaining = append(remaining, t)
				}
			}

			if len(removed) == 0 {
				kept = append(kept, rec)
				continue
			}

			globalModified = true
			item := RemoveItem{
				ID:             rec.ID,
				Name:           rec.Name,
				Scope:          rec.Scope,
				RemovedTargets: removed,
				RemovedFull:    len(remaining) == 0,
			}

			if len(remaining) == 0 {
				if rec.Mode == ModeLink && rec.StorePath != "" {
					candidateStorePaths = append(candidateStorePaths, rec.StorePath)
				}
			} else {
				rec.Targets = remaining
				rec.UpdatedAt = now
				kept = append(kept, rec)
			}
			result.Items = append(result.Items, item)
		}
		state.Skills = kept
	}

	if lock != nil && (req.Scope == "" || req.Scope == config.ScopeProject) {
		kept := make([]SkillRecord, 0, len(lock.Skills))
		for _, rec := range lock.Skills {
			if !matchesRecord(rec) {
				kept = append(kept, rec)
				continue
			}

			var removed, remaining []TargetRecord
			for _, t := range rec.Targets {
				if shouldRemoveTarget(rec, t, absProjectRoot) {
					absTarget := resolveRecordTargetAbsPath(t.Path, config.ScopeProject, absProjectRoot)
					if err := os.RemoveAll(absTarget); err != nil {
						return nil, fmt.Errorf("removing target %s: %w", absTarget, err)
					}
					removed = append(removed, t)
				} else {
					remaining = append(remaining, t)
				}
			}

			if len(removed) == 0 {
				kept = append(kept, rec)
				continue
			}

			lockModified = true
			item := RemoveItem{
				ID:             rec.ID,
				Name:           rec.Name,
				Scope:          config.ScopeProject,
				RemovedTargets: removed,
				RemovedFull:    len(remaining) == 0,
			}

			if len(remaining) == 0 {
				if rec.Mode == ModeLink && rec.StorePath != "" {
					candidateStorePaths = append(candidateStorePaths, rec.StorePath)
				}
			} else {
				rec.Targets = remaining
				rec.UpdatedAt = now
				kept = append(kept, rec)
			}
			result.Items = append(result.Items, item)
		}
		lock.Skills = kept
	}

	var missing []string
	for _, name := range req.Names {
		if !matchedNames[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("skill(s) not found: %s", strings.Join(missing, ", "))
	}

	// Clean up store paths that are no longer referenced by any remaining skill.
	referencedStore := make(map[string]bool)
	for _, rec := range state.Skills {
		if rec.StorePath != "" {
			referencedStore[filepath.Clean(rec.StorePath)] = true
		}
	}
	if lock != nil {
		for _, skillRecord := range lock.Skills {
			if skillRecord.StorePath != "" {
				referencedStore[filepath.Clean(skillRecord.StorePath)] = true
			}
		}
	}
	for _, storePath := range candidateStorePaths {
		cleanSP := filepath.Clean(storePath)
		if !referencedStore[cleanSP] {
			if err := os.RemoveAll(cleanSP); err != nil {
				return nil, fmt.Errorf("removing store directory %s: %w", cleanSP, err)
			}
			for i := range result.Items {
				if result.Items[i].RemovedFull {
					result.Items[i].RemovedStore = true
				}
			}
		}
	}

	if globalModified {
		err := SaveGlobalState(m.Paths.StateFile, state)
		if err != nil {
			return nil, err
		}
	}
	if lockModified {
		err := SaveProjectLock(absProjectRoot, lock)
		if err != nil {
			return nil, err
		}
	}

	return &result, nil
}

// ListRequest configures listing managed skills across scopes.
type ListRequest struct {
	Scope       config.Scope
	ProjectRoot string
	CheckDirty  bool
}

// SkillStatus represents a managed skill record plus optional on-disk health flags.
type SkillStatus struct {
	Record      SkillRecord `json:"record"`
	ProjectRoot string      `json:"project_root,omitempty"`
	Dirty       bool        `json:"dirty"`
	Missing     bool        `json:"missing"`
}

// List returns managed skills filtered by scope, optionally verifying on-disk
// presence and content hashes.
func (m *Manager) List(_ context.Context, req ListRequest) ([]SkillStatus, error) {
	scope := req.Scope
	if scope == "all" {
		scope = ""
	}
	if scope != "" && scope != config.ScopeGlobal && scope != config.ScopeProject && scope != config.ScopeCustom {
		return nil, fmt.Errorf("invalid scope %q", req.Scope)
	}
	if scope == config.ScopeProject && strings.TrimSpace(req.ProjectRoot) == "" {
		return nil, errors.New("project root is required for project scope list")
	}

	var statuses []SkillStatus

	if scope == "" || scope == config.ScopeGlobal || scope == config.ScopeCustom {
		state, err := LoadGlobalState(m.Paths.StateFile)
		if err != nil {
			return nil, err
		}
		for _, skillRecord := range state.Skills {
			if scope != "" && skillRecord.Scope != scope {
				continue
			}
			status := SkillStatus{Record: skillRecord}
			if req.CheckDirty {
				status.Dirty, status.Missing = inspectSkillHealth(skillRecord, "")
			}
			statuses = append(statuses, status)
		}
	}

	if (scope == "" || scope == config.ScopeProject) && strings.TrimSpace(req.ProjectRoot) != "" {
		absRoot, err := expandAndAbsPath(req.ProjectRoot)
		if err != nil {
			return nil, fmt.Errorf("resolving project root %q: %w", req.ProjectRoot, err)
		}
		lock, err := LoadProjectLock(absRoot)
		if err != nil {
			return nil, err
		}
		for _, skillRecord := range lock.Skills {
			if skillRecord.Scope == "" {
				skillRecord.Scope = config.ScopeProject
			}
			status := SkillStatus{
				Record:      skillRecord,
				ProjectRoot: absRoot,
			}
			if req.CheckDirty {
				status.Dirty, status.Missing = inspectSkillHealth(skillRecord, absRoot)
			}
			statuses = append(statuses, status)
		}
	}

	return statuses, nil
}

type resolvedTarget struct {
	targetName string
	absBaseDir string
}

type installPlan struct {
	scope       config.Scope
	mode        InstallMode
	projectRoot string
	targets     []resolvedTarget
}

func (m *Manager) resolveInstallPlan(scope config.Scope, projectRoot string, targets, customPaths []string, mode InstallMode) (installPlan, error) {
	if len(customPaths) > 0 && scope == "" {
		scope = config.ScopeCustom
	}
	scope = cmp.Or(scope, m.Config.DefaultScope, config.ScopeGlobal)

	switch scope {
	case config.ScopeGlobal, config.ScopeProject, config.ScopeCustom:
	default:
		return installPlan{}, fmt.Errorf("invalid install scope %q", scope)
	}

	var absProjectRoot string
	if scope == config.ScopeProject {
		if strings.TrimSpace(projectRoot) == "" {
			return installPlan{}, errors.New("project root is required for project scope")
		}
		var err error
		absProjectRoot, err = expandAndAbsPath(projectRoot)
		if err != nil {
			return installPlan{}, fmt.Errorf("resolving project root %q: %w", projectRoot, err)
		}
	}

	if scope == config.ScopeCustom && len(customPaths) == 0 {
		return installPlan{}, errors.New("at least one --path is required for custom scope")
	}

	if mode == "" {
		if scope == config.ScopeGlobal {
			mode = ModeLink
		} else {
			mode = ModeCopy
		}
	}
	if mode != ModeLink && mode != ModeCopy {
		return installPlan{}, fmt.Errorf("invalid install mode %q (expected %q or %q)", mode, ModeLink, ModeCopy)
	}

	var resolved []resolvedTarget
	seenDir := make(map[string]bool)
	addTarget := func(name, rawDir string) error {
		absDir, err := expandAndAbsPath(rawDir)
		if err != nil {
			return fmt.Errorf("resolving target %q directory %q: %w", name, rawDir, err)
		}
		if seenDir[absDir] {
			return nil
		}
		seenDir[absDir] = true
		resolved = append(resolved, resolvedTarget{
			targetName: name,
			absBaseDir: absDir,
		})
		return nil
	}

	if scope == config.ScopeCustom {
		for _, customPath := range customPaths {
			if err := addTarget("custom", customPath); err != nil {
				return installPlan{}, err
			}
		}
	} else {
		targetList := targets
		if len(targetList) == 0 && len(customPaths) == 0 {
			targetList = m.Config.DefaultTargets
		}
		if len(targetList) == 0 && len(customPaths) == 0 {
			targetList = []string{"agents"}
		}
		for _, tName := range targetList {
			dir, err := m.Config.ResolveTargetDir(tName, scope, absProjectRoot)
			if err != nil {
				return installPlan{}, err
			}
			if err := addTarget(tName, dir); err != nil {
				return installPlan{}, err
			}
		}
		for _, customPath := range customPaths {
			if err := addTarget("custom", customPath); err != nil {
				return installPlan{}, err
			}
		}
	}

	if len(resolved) == 0 {
		return installPlan{}, errors.New("no installation targets resolved")
	}

	return installPlan{
		scope:       scope,
		mode:        mode,
		projectRoot: absProjectRoot,
		targets:     resolved,
	}, nil
}

func (m *Manager) placeSkill(plan installPlan, installName string, src SourceRecord, now time.Time, force bool, copyFn func(dst string) error) (SkillRecord, error) {
	var storePath string
	if plan.mode == ModeLink {
		if m.Paths.StoreDir == "" {
			return SkillRecord{}, errors.New("store directory path is not configured")
		}
		storePath = filepath.Join(m.Paths.StoreDir, sanitizeStoreKey(src.Provider, src.Repo, src.Subpath, installName))
	}

	// Pre-flight check so multi-target installs don't leave partial results when !force.
	if !force {
		for _, target := range plan.targets {
			dstSkillDir := filepath.Join(target.absBaseDir, installName)
			info, err := os.Lstat(dstSkillDir)
			if err == nil {
				if plan.mode == ModeLink && info.Mode()&os.ModeSymlink != 0 {
					existing, readErr := os.Readlink(dstSkillDir)
					if readErr == nil && filepath.Clean(existing) == filepath.Clean(storePath) {
						continue
					}
				}
				return SkillRecord{}, fmt.Errorf("target path %s already exists (pass --force to overwrite)", dstSkillDir)
			} else if !errors.Is(err, os.ErrNotExist) {
				return SkillRecord{}, fmt.Errorf("checking target path %s: %w", dstSkillDir, err)
			}
		}
	}

	targetRecords := make([]TargetRecord, 0, len(plan.targets))
	var contentHash string

	if plan.mode == ModeLink {
		err := copyFn(storePath)
		if err != nil {
			return SkillRecord{}, fmt.Errorf("copying skill %q to store: %w", installName, err)
		}
		contentHash, err = HashDir(storePath)
		if err != nil {
			return SkillRecord{}, fmt.Errorf("hashing skill %q in store: %w", installName, err)
		}
		for _, t := range plan.targets {
			dstSkillDir := filepath.Join(t.absBaseDir, installName)
			if err := EnsureSymlink(storePath, dstSkillDir, force); err != nil {
				return SkillRecord{}, err
			}
			targetRecords = append(targetRecords, TargetRecord{
				Target: t.targetName,
				Path:   formatTargetRecordPath(dstSkillDir, plan.scope, plan.projectRoot),
				Mode:   ModeLink,
			})
		}
	} else {
		for i, target := range plan.targets {
			dstSkillDir := filepath.Join(target.absBaseDir, installName)
			if err := copyFn(dstSkillDir); err != nil {
				return SkillRecord{}, fmt.Errorf("copying skill %q to %s: %w", installName, dstSkillDir, err)
			}
			if i == 0 {
				var err error
				contentHash, err = HashDir(dstSkillDir)
				if err != nil {
					return SkillRecord{}, fmt.Errorf("hashing installed skill %q: %w", installName, err)
				}
			}
			targetRecords = append(targetRecords, TargetRecord{
				Target: target.targetName,
				Path:   formatTargetRecordPath(dstSkillDir, plan.scope, plan.projectRoot),
				Mode:   ModeCopy,
			})
		}
	}

	var id string
	switch plan.scope {
	case config.ScopeGlobal:
		id = "global:" + installName
	case config.ScopeCustom:
		paths := make([]string, 0, len(targetRecords))
		for _, tr := range targetRecords {
			paths = append(paths, tr.Path)
		}
		slices.Sort(paths)
		sha256sum := sha256.Sum256([]byte(strings.Join(paths, "\x00")))
		id = fmt.Sprintf("custom:%s:%s", installName, hex.EncodeToString(sha256sum[:4]))
	case config.ScopeProject:
		id = ""
	}

	scopeField := plan.scope
	if plan.scope == config.ScopeProject {
		scopeField = ""
	}

	return SkillRecord{
		ID:          id,
		Name:        installName,
		Scope:       scopeField,
		Source:      src,
		StorePath:   storePath,
		Mode:        plan.mode,
		Targets:     targetRecords,
		ContentHash: contentHash,
		InstalledAt: now,
		UpdatedAt:   now,
	}, nil
}

func (m *Manager) persistInstalledRecords(plan installPlan, records []SkillRecord) error {
	if plan.scope == config.ScopeProject {
		lock, err := LoadProjectLock(plan.projectRoot)
		if err != nil {
			return err
		}
		for _, record := range records {
			upsertProjectSkill(&lock.Skills, record)
		}
		if err := SaveProjectLock(plan.projectRoot, lock); err != nil {
			return err
		}
		return m.registerProject(plan.projectRoot)
	}

	state, err := LoadGlobalState(m.Paths.StateFile)
	if err != nil {
		return err
	}
	for _, rec := range records {
		upsertGlobalSkill(&state.Skills, rec)
	}
	return SaveGlobalState(m.Paths.StateFile, state)
}

func (m *Manager) registerProject(absProjectRoot string) error {
	if m.Paths.StateFile == "" || absProjectRoot == "" {
		return nil
	}
	state, err := LoadGlobalState(m.Paths.StateFile)
	if err != nil {
		return err
	}
	cleanRoot := filepath.Clean(absProjectRoot)
	if !slices.Contains(state.Projects, cleanRoot) {
		state.Projects = append(state.Projects, cleanRoot)
		return SaveGlobalState(m.Paths.StateFile, state)
	}
	return nil
}

func upsertGlobalSkill(skills *[]SkillRecord, incoming SkillRecord) {
	for i := range *skills {
		if (*skills)[i].ID == incoming.ID {
			incoming.InstalledAt = (*skills)[i].InstalledAt
			if (*skills)[i].Mode == incoming.Mode && (*skills)[i].Source == incoming.Source && (*skills)[i].StorePath == incoming.StorePath {
				incoming.Targets = mergeTargetRecords((*skills)[i].Targets, incoming.Targets)
			}
			(*skills)[i] = incoming
			return
		}
	}
	*skills = append(*skills, incoming)
}

func upsertProjectSkill(skills *[]SkillRecord, incoming SkillRecord) {
	for i := range *skills {
		if (*skills)[i].Name == incoming.Name {
			incoming.InstalledAt = (*skills)[i].InstalledAt
			if (*skills)[i].Mode == incoming.Mode && (*skills)[i].Source == incoming.Source && (*skills)[i].StorePath == incoming.StorePath {
				incoming.Targets = mergeTargetRecords((*skills)[i].Targets, incoming.Targets)
			}
			(*skills)[i] = incoming
			return
		}
	}
	*skills = append(*skills, incoming)
}

func mergeTargetRecords(existing, incoming []TargetRecord) []TargetRecord {
	merged := slices.Clone(existing)
	indexByPath := make(map[string]int, len(merged))
	for i, targetRecord := range merged {
		indexByPath[targetRecord.Path] = i
	}
	for _, targetRecord := range incoming {
		if index, loaded := indexByPath[targetRecord.Path]; loaded {
			merged[index] = targetRecord
		} else {
			indexByPath[targetRecord.Path] = len(merged)
			merged = append(merged, targetRecord)
		}
	}
	return merged
}

func (m *Manager) resolveUpdateProjects(req UpdateRequest, st *GlobalState) ([]string, error) {
	if req.Scope != "" && req.Scope != config.ScopeProject {
		return nil, nil
	}
	if req.Scope == config.ScopeProject && strings.TrimSpace(req.ProjectRoot) == "" && !req.AllProjects {
		return nil, errors.New("project root is required for project scope update (or set AllProjects)")
	}

	seen := make(map[string]bool)
	var roots []string
	addRoot := func(r string) error {
		if strings.TrimSpace(r) == "" {
			return nil
		}
		abs, err := expandAndAbsPath(r)
		if err != nil {
			return err
		}
		if !seen[abs] {
			seen[abs] = true
			roots = append(roots, abs)
		}
		return nil
	}

	err := addRoot(req.ProjectRoot)
	if err != nil {
		return nil, fmt.Errorf("resolving project root %q: %w", req.ProjectRoot, err)
	}
	if req.AllProjects {
		for _, project := range st.Projects {
			_, err := os.Stat(project)
			if err != nil {
				continue
			}
			err = addRoot(project)
			if err != nil {
				return nil, err
			}
		}
	}
	slices.Sort(roots)
	return roots, nil
}

type managedLinkAction struct {
	absPath      string
	forceSymlink bool
}

// checkManagedLinkTarget inspects absTarget before updating or restoring a ModeLink skill.
// When absTarget has been turned into a regular directory whose content hash matches
// expectedHash (for example, an external tool dereferenced the managed symlink into an
// unmodified copy), it marks the target safe to replace with a symlink without --force.
func checkManagedLinkTarget(storePath, absTarget, expectedHash string, force bool) (managedLinkAction, error) {
	if force {
		return managedLinkAction{absPath: absTarget, forceSymlink: true}, nil
	}

	info, err := os.Lstat(absTarget)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return managedLinkAction{absPath: absTarget}, nil
		}
		return managedLinkAction{}, fmt.Errorf("inspecting target path %s: %w", absTarget, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		existingTarget, readErr := os.Readlink(absTarget)
		if readErr == nil && filepath.Clean(existingTarget) == filepath.Clean(storePath) {
			return managedLinkAction{absPath: absTarget}, nil
		}
		return managedLinkAction{}, fmt.Errorf("target path %s already exists (pass --force to overwrite)", absTarget)
	}

	if info.IsDir() && expectedHash != "" {
		if diskHash, hashErr := HashDir(absTarget); hashErr == nil && diskHash == expectedHash {
			return managedLinkAction{absPath: absTarget, forceSymlink: true}, nil
		}
	}

	return managedLinkAction{}, fmt.Errorf("target path %s already exists (pass --force to overwrite)", absTarget)
}

func (m *Manager) applyUpdatedSkill(rec *SkillRecord, projectRoot string, copyFn func(dst string) error, force bool) (string, error) {
	if rec.Mode == ModeLink {
		storePath := rec.StorePath
		if storePath == "" {
			storePath = filepath.Join(m.Paths.StoreDir, sanitizeStoreKey(rec.Source.Provider, rec.Source.Repo, rec.Source.Subpath, rec.Name))
		}

		// Pre-flight check targets before mutating storePath so a failing target
		// does not leave storePath ahead of persisted state.
		actions := make([]managedLinkAction, 0, len(rec.Targets))
		for _, target := range rec.Targets {
			absTarget := resolveRecordTargetAbsPath(target.Path, rec.Scope, projectRoot)
			action, err := checkManagedLinkTarget(storePath, absTarget, rec.ContentHash, force)
			if err != nil {
				return "", err
			}
			actions = append(actions, action)
		}

		rec.StorePath = storePath
		err := copyFn(storePath)
		if err != nil {
			return "", err
		}
		newHash, err := HashDir(storePath)
		if err != nil {
			return "", err
		}
		for _, action := range actions {
			if err := EnsureSymlink(storePath, action.absPath, action.forceSymlink); err != nil {
				return "", err
			}
		}
		return newHash, nil
	}

	var newHash string
	for i, target := range rec.Targets {
		absTarget := resolveRecordTargetAbsPath(target.Path, rec.Scope, projectRoot)
		err := copyFn(absTarget)
		if err != nil {
			return "", err
		}
		if i == 0 {
			newHash, err = HashDir(absTarget)
			if err != nil {
				return "", err
			}
		}
	}
	return newHash, nil
}

func (m *Manager) restoreLockedSkill(rec SkillRecord, absRoot string, frozen, force bool, copyFn func(dst string) error) (string, error) {
	if rec.Mode == ModeLink {
		storePath := rec.StorePath
		if storePath == "" {
			storePath = filepath.Join(m.Paths.StoreDir, sanitizeStoreKey(rec.Source.Provider, rec.Source.Repo, rec.Source.Subpath, rec.Name))
		}

		actions := make([]managedLinkAction, 0, len(rec.Targets))
		for _, target := range rec.Targets {
			absTarget := resolveRecordTargetAbsPath(target.Path, config.ScopeProject, absRoot)
			action, err := checkManagedLinkTarget(storePath, absTarget, rec.ContentHash, force)
			if err != nil {
				return "", err
			}
			actions = append(actions, action)
		}

		err := copyFn(storePath)
		if err != nil {
			return "", fmt.Errorf("restoring skill %q into store: %w", rec.Name, err)
		}
		actualHash, err := HashDir(storePath)
		if err != nil {
			return "", fmt.Errorf("hashing restored skill %q: %w", rec.Name, err)
		}
		if frozen && rec.ContentHash != "" && actualHash != rec.ContentHash {
			return "", fmt.Errorf("integrity mismatch for skill %q: expected %s, got %s", rec.Name, rec.ContentHash, actualHash)
		}
		for _, action := range actions {
			if err := EnsureSymlink(storePath, action.absPath, action.forceSymlink); err != nil {
				return "", err
			}
		}
		return actualHash, nil
	}

	var actualHash string
	for i, target := range rec.Targets {
		absTarget := resolveRecordTargetAbsPath(target.Path, config.ScopeProject, absRoot)
		err := copyFn(absTarget)
		if err != nil {
			return "", fmt.Errorf("restoring skill %q to %s: %w", rec.Name, absTarget, err)
		}
		if i == 0 {
			actualHash, err = HashDir(absTarget)
			if err != nil {
				return "", fmt.Errorf("hashing restored skill %q: %w", rec.Name, err)
			}
			if frozen && rec.ContentHash != "" && actualHash != rec.ContentHash {
				return "", fmt.Errorf("integrity mismatch for skill %q: expected %s, got %s", rec.Name, rec.ContentHash, actualHash)
			}
		}
	}
	return actualHash, nil
}

func inspectSkillHealth(rec SkillRecord, projectRoot string) (dirty, missing bool) {
	if rec.Mode == ModeLink {
		if rec.StorePath == "" {
			missing = true
		} else if info, err := os.Stat(rec.StorePath); err != nil || !info.IsDir() {
			missing = true
		} else if rec.ContentHash != "" {
			if h, err := HashDir(rec.StorePath); err == nil && h != rec.ContentHash {
				dirty = true
			}
		}

		for _, target := range rec.Targets {
			absTarget := resolveRecordTargetAbsPath(target.Path, rec.Scope, projectRoot)
			if _, err := os.Lstat(absTarget); err != nil {
				missing = true
				continue
			}
			if _, err := os.Stat(absTarget); err != nil {
				// Broken symlink or unreadable target.
				missing = true
			}
		}
		return dirty, missing
	}

	for _, target := range rec.Targets {
		absTarget := resolveRecordTargetAbsPath(target.Path, rec.Scope, projectRoot)
		info, err := os.Stat(absTarget)
		if err != nil || !info.IsDir() {
			missing = true
			continue
		}
		if rec.ContentHash != "" {
			if hash, err := HashDir(absTarget); err == nil && hash != rec.ContentHash {
				dirty = true
			}
		}
	}
	return dirty, missing
}

func primarySkillDiskPath(rec SkillRecord, projectRoot string) string {
	if rec.Mode == ModeLink {
		return rec.StorePath
	}
	if len(rec.Targets) == 0 {
		return ""
	}
	return resolveRecordTargetAbsPath(rec.Targets[0].Path, rec.Scope, projectRoot)
}

func resolveRecordTargetAbsPath(p string, scope config.Scope, projectRoot string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	if (scope == config.ScopeProject || projectRoot != "") && projectRoot != "" {
		return filepath.Join(projectRoot, filepath.FromSlash(p))
	}
	return filepath.Clean(p)
}

func formatTargetRecordPath(absTargetPath string, scope config.Scope, absProjectRoot string) string {
	cleanAbs := filepath.Clean(absTargetPath)
	if scope != config.ScopeProject || absProjectRoot == "" {
		return cleanAbs
	}
	rel, err := filepath.Rel(absProjectRoot, cleanAbs)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(cleanAbs)
}

func (m *Manager) mergeParseOptions(opts source.ParseOptions) source.ParseOptions {
	if opts.DefaultProvider == "" && m.Config != nil {
		opts.DefaultProvider = m.Config.DefaultProvider
	}
	if opts.Protocol == "" && m.Config != nil {
		opts.Protocol = m.Config.GitProtocol
	}
	cfgProviders := m.ProvidersMap()
	if len(cfgProviders) > 0 {
		if len(opts.Providers) == 0 {
			opts.Providers = cfgProviders
		} else {
			merged := make(map[string]source.Provider, len(cfgProviders)+len(opts.Providers))
			maps.Copy(merged, cfgProviders)
			maps.Copy(merged, opts.Providers)
			opts.Providers = merged
		}
	}
	return opts
}

func repoSubpathDir(repoDir, subpath string) string {
	if subpath == "" || subpath == "." {
		return repoDir
	}
	return filepath.Join(repoDir, filepath.FromSlash(subpath))
}

func validateInstallName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, 0) || path.Clean(name) != name {
		return fmt.Errorf("invalid skill install name %q", name)
	}
	return nil
}

func expandAndAbsPath(p string) (string, error) {
	expanded, err := config.ExpandPath(p)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func sanitizeStoreKey(provider, repo, subpath, installName string) string {
	sha256sum := sha256.Sum256([]byte(provider + "\x00" + repo + "\x00" + subpath + "\x00" + installName))
	short := hex.EncodeToString(sha256sum[:4])
	return fmt.Sprintf("%s__%s__%s-%s",
		sanitizeKeyPart(provider),
		sanitizeKeyPart(repo),
		sanitizeKeyPart(installName),
		short,
	)
}

func sanitizeKeyPart(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	lastDash := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if isAlphaNum || c == '_' || c == '.' {
			b.WriteByte(c)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "-.")
	if len(out) > 80 {
		out = strings.TrimRight(out[:80], "-.")
	}
	if out == "" {
		return "item"
	}
	return cmp.Or(out, "item")
}

func resolveCommandSkillDir(ctx context.Context, session *source.CommandSession, recordedSubpath, skillName string) (string, string, error) {
	srcDir := repoSubpathDir(session.Dir(), recordedSubpath)
	if info, err := os.Stat(filepath.Join(srcDir, "SKILL.md")); err == nil && !info.IsDir() {
		return srcDir, recordedSubpath, nil
	}

	discovered, err := discover.Discover(ctx, session, discover.Options{IncludeAll: true})
	if err != nil {
		return "", "", err
	}
	for _, skill := range discovered {
		if skill.Name == skillName {
			return repoSubpathDir(session.Dir(), skill.Subpath), skill.Subpath, nil
		}
	}
	if len(discovered) == 1 {
		return repoSubpathDir(session.Dir(), discovered[0].Subpath), discovered[0].Subpath, nil
	}
	return "", "", fmt.Errorf("skill %q (subpath %q) not found in command output", skillName, recordedSubpath)
}
