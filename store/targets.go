package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xchacha20-poly1305/anskills/config"
)

// AmbiguousSkillError is returned when a skill name matches multiple installed
// records across scopes and cannot be uniquely identified without --scope or an ID.
type AmbiguousSkillError struct {
	Name    string
	Matches []SkillRecord
}

func (e *AmbiguousSkillError) Error() string {
	labels := make([]string, 0, len(e.Matches))
	for _, rec := range e.Matches {
		labels = append(labels, skillIdentifier(rec))
	}
	return fmt.Errorf("skill %q matches multiple records (%s); specify --scope or use a skill ID", e.Name, strings.Join(labels, ", ")).Error()
}

// TargetAddRequest configures adding targets or custom paths to installed skills,
// optionally deploying them to a different scope.
type TargetAddRequest struct {
	Names       []string
	Scope       config.Scope
	ToScope     config.Scope
	ProjectRoot string
	Targets     []string
	CustomPaths []string
	Mode        InstallMode
	Force       bool
}

// TargetRemoveRequest configures removing specific targets or custom paths from
// installed skills without uninstalling any skill completely.
type TargetRemoveRequest struct {
	Names       []string
	Scope       config.Scope
	ProjectRoot string
	Targets     []string
	CustomPaths []string
}

// TargetSetRequest configures replacing the target list of installed skills with
// an exact set of named targets and/or custom paths.
type TargetSetRequest struct {
	Names       []string
	Scope       config.Scope
	ProjectRoot string
	Targets     []string
	CustomPaths []string
	Force       bool
}

// TargetManageItem summarizes the target changes applied to one skill record.
type TargetManageItem struct {
	ID             string         `json:"id,omitempty"`
	Name           string         `json:"name"`
	Scope          config.Scope   `json:"scope,omitempty"`
	SourceScope    config.Scope   `json:"source_scope,omitempty"`
	AddedTargets   []TargetRecord `json:"added_targets,omitempty"`
	RemovedTargets []TargetRecord `json:"removed_targets,omitempty"`
	Targets        []TargetRecord `json:"targets"`
}

// TargetManageResult holds all per-skill outcomes from target management operations.
type TargetManageResult struct {
	Items []TargetManageItem `json:"items"`
}

type matchedSkillRef struct {
	isProject   bool
	index       int
	projectRoot string
	record      SkillRecord
}

// AddTargets attaches additional targets or custom paths to already-installed
// skills using their local on-disk files. When ToScope differs from a matched
// skill's scope, an independent record is created or merged in the destination scope.
func (m *Manager) AddTargets(_ context.Context, req TargetAddRequest) (*TargetManageResult, error) {
	if len(req.Names) == 0 {
		return nil, errors.New("at least one skill name is required")
	}
	if len(req.Targets) == 0 && len(req.CustomPaths) == 0 {
		return nil, errors.New("at least one --target or --path is required")
	}
	if err := validateOptionalScope(req.Scope); err != nil {
		return nil, err
	}
	if err := validateOptionalScope(req.ToScope); err != nil {
		return nil, fmt.Errorf("invalid destination scope %q", req.ToScope)
	}
	if req.Mode != "" && req.Mode != ModeLink && req.Mode != ModeCopy {
		return nil, fmt.Errorf("invalid install mode %q (expected %q or %q)", req.Mode, ModeLink, ModeCopy)
	}
	if (req.Scope == config.ScopeProject || req.ToScope == config.ScopeProject) && strings.TrimSpace(req.ProjectRoot) == "" {
		return nil, errors.New("project root is required for project scope")
	}

	absProjectRoot, err := resolveOptionalAbsPath(req.ProjectRoot)
	if err != nil {
		return nil, fmt.Errorf("resolving project root %q: %w", req.ProjectRoot, err)
	}

	state, err := LoadGlobalState(m.Paths.StateFile)
	if err != nil {
		return nil, err
	}

	var lock *ProjectLock
	if absProjectRoot != "" && (req.Scope == "" || req.Scope == config.ScopeProject || req.ToScope == config.ScopeProject) {
		lock, err = LoadProjectLock(absProjectRoot)
		if err != nil {
			return nil, err
		}
	}

	matched, err := resolveMatchedSkills(req.Names, req.Scope, state, lock, absProjectRoot)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	var result TargetManageResult
	globalModified := false
	lockModified := false

	for _, ref := range matched {
		srcRec := ref.record
		srcScope := effectiveScope(srcRec)
		dstScope := cmp.Or(req.ToScope, srcScope)

		if dstScope == config.ScopeCustom && len(req.Targets) > 0 {
			return nil, errors.New("named --target cannot be used with custom scope; use --path")
		}
		if dstScope == config.ScopeProject && absProjectRoot == "" {
			return nil, errors.New("project root is required for project scope")
		}

		srcDiskPath, err := resolveSourceDiskPath(srcRec, ref.projectRoot)
		if err != nil {
			return nil, err
		}

		if dstScope == srcScope {
			if req.Mode != "" && req.Mode != srcRec.Mode {
				return nil, fmt.Errorf("cannot change install mode of %q within %s scope (current: %s, requested: %s); use --to-scope for cross-scope deployment", srcRec.Name, srcScope, srcRec.Mode, req.Mode)
			}

			desired, err := m.resolveExplicitTargets(dstScope, absProjectRoot, req.Targets, req.CustomPaths)
			if err != nil {
				return nil, err
			}

			var recPtr *SkillRecord
			if ref.isProject {
				recPtr = &lock.Skills[ref.index]
			} else {
				recPtr = &state.Skills[ref.index]
			}

			added, err := m.attachTargetsToRecord(recPtr, dstScope, ref.projectRoot, srcDiskPath, desired, req.Force)
			if err != nil {
				return nil, err
			}
			if len(added) > 0 {
				recPtr.Targets = sortTargets(mergeTargetRecords(recPtr.Targets, added))
				recPtr.UpdatedAt = now
				if ref.isProject {
					lockModified = true
				} else {
					globalModified = true
				}
			}

			result.Items = append(result.Items, TargetManageItem{
				ID:           recPtr.ID,
				Name:         recPtr.Name,
				Scope:        dstScope,
				SourceScope:  srcScope,
				AddedTargets: added,
				Targets:      slices.Clone(recPtr.Targets),
			})
			continue
		}

		// Cross-scope deployment: create or upsert an independent record in dstScope.
		plan, err := m.resolveInstallPlan(dstScope, absProjectRoot, req.Targets, req.CustomPaths, req.Mode)
		if err != nil {
			return nil, err
		}

		newRec, err := m.placeSkill(plan, srcRec.Name, srcRec.Source, now, req.Force, func(dst string) error {
			if filepath.Clean(srcDiskPath) == filepath.Clean(dst) {
				return nil
			}
			return CopySkillDir(srcDiskPath, dst)
		})
		if err != nil {
			return nil, err
		}

		var finalRec SkillRecord
		if dstScope == config.ScopeProject {
			if lock == nil {
				lock, err = LoadProjectLock(absProjectRoot)
				if err != nil {
					return nil, err
				}
			}
			upsertProjectSkill(&lock.Skills, newRec)
			lockModified = true
			finalRec = findProjectSkill(lock.Skills, newRec.Name)
		} else {
			upsertGlobalSkill(&state.Skills, newRec)
			globalModified = true
			finalRec = findGlobalSkill(state.Skills, newRec.ID)
		}

		result.Items = append(result.Items, TargetManageItem{
			ID:           finalRec.ID,
			Name:         finalRec.Name,
			Scope:        dstScope,
			SourceScope:  srcScope,
			AddedTargets: slices.Clone(newRec.Targets),
			Targets:      slices.Clone(finalRec.Targets),
		})
	}

	if globalModified {
		if err := SaveGlobalState(m.Paths.StateFile, state); err != nil {
			return nil, err
		}
	}
	if lockModified {
		if err := SaveProjectLock(absProjectRoot, lock); err != nil {
			return nil, err
		}
		if err := m.registerProject(absProjectRoot); err != nil {
			return nil, err
		}
	}

	return &result, nil
}

// RemoveTargets removes specified targets or custom paths from installed skills.
// Unlike Remove, it refuses to remove the last remaining target of any skill.
func (m *Manager) RemoveTargets(_ context.Context, req TargetRemoveRequest) (*TargetManageResult, error) {
	if len(req.Names) == 0 {
		return nil, errors.New("at least one skill name is required")
	}
	if len(req.Targets) == 0 && len(req.CustomPaths) == 0 {
		return nil, errors.New("at least one --target or --path is required")
	}
	if err := validateOptionalScope(req.Scope); err != nil {
		return nil, err
	}
	if req.Scope == config.ScopeProject && strings.TrimSpace(req.ProjectRoot) == "" {
		return nil, errors.New("project root is required for project scope")
	}

	absProjectRoot, err := resolveOptionalAbsPath(req.ProjectRoot)
	if err != nil {
		return nil, fmt.Errorf("resolving project root %q: %w", req.ProjectRoot, err)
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

	matched, err := resolveMatchedSkills(req.Names, req.Scope, state, lock, absProjectRoot)
	if err != nil {
		return nil, err
	}

	matcher, err := m.newTargetMatcher(req.Targets, req.CustomPaths)
	if err != nil {
		return nil, err
	}

	type removalPlan struct {
		ref       matchedSkillRef
		toRemove  []TargetRecord
		remaining []TargetRecord
	}

	// Pre-flight check so no files are deleted if any skill would be left with zero targets.
	plans := make([]removalPlan, 0, len(matched))
	for _, ref := range matched {
		var toRemove, remaining []TargetRecord
		for _, t := range ref.record.Targets {
			if matcher(ref.record, t, ref.projectRoot) {
				toRemove = append(toRemove, t)
			} else {
				remaining = append(remaining, t)
			}
		}
		if len(remaining) == 0 {
			return nil, fmt.Errorf("cannot remove the last target of skill %q; use 'anskills remove %s' to uninstall it", ref.record.Name, ref.record.Name)
		}
		plans = append(plans, removalPlan{
			ref:       ref,
			toRemove:  toRemove,
			remaining: remaining,
		})
	}

	now := time.Now().UTC()
	var result TargetManageResult
	globalModified := false
	lockModified := false

	for _, p := range plans {
		var recPtr *SkillRecord
		if p.ref.isProject {
			recPtr = &lock.Skills[p.ref.index]
		} else {
			recPtr = &state.Skills[p.ref.index]
		}
		recScope := effectiveScope(*recPtr)

		for _, t := range p.toRemove {
			absTarget := resolveRecordTargetAbsPath(t.Path, recPtr.Scope, p.ref.projectRoot)
			if err := os.RemoveAll(absTarget); err != nil {
				return nil, fmt.Errorf("removing target %s: %w", absTarget, err)
			}
		}

		if len(p.toRemove) > 0 {
			recPtr.Targets = sortTargets(p.remaining)
			recPtr.UpdatedAt = now
			if p.ref.isProject {
				lockModified = true
			} else {
				globalModified = true
			}
		}

		result.Items = append(result.Items, TargetManageItem{
			ID:             recPtr.ID,
			Name:           recPtr.Name,
			Scope:          recScope,
			RemovedTargets: p.toRemove,
			Targets:        slices.Clone(recPtr.Targets),
		})
	}

	if globalModified {
		if err := SaveGlobalState(m.Paths.StateFile, state); err != nil {
			return nil, err
		}
	}
	if lockModified {
		if err := SaveProjectLock(absProjectRoot, lock); err != nil {
			return nil, err
		}
	}

	return &result, nil
}

// SetTargets replaces the target list of each matched skill with the exact set
// of targets and/or custom paths specified in req.
func (m *Manager) SetTargets(_ context.Context, req TargetSetRequest) (*TargetManageResult, error) {
	if len(req.Names) == 0 {
		return nil, errors.New("at least one skill name is required")
	}
	if len(req.Targets) == 0 && len(req.CustomPaths) == 0 {
		return nil, errors.New("cannot set empty target list; specify at least one --target or --path, or use 'anskills remove' to uninstall")
	}
	if err := validateOptionalScope(req.Scope); err != nil {
		return nil, err
	}
	if req.Scope == config.ScopeProject && strings.TrimSpace(req.ProjectRoot) == "" {
		return nil, errors.New("project root is required for project scope")
	}

	absProjectRoot, err := resolveOptionalAbsPath(req.ProjectRoot)
	if err != nil {
		return nil, fmt.Errorf("resolving project root %q: %w", req.ProjectRoot, err)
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

	matched, err := resolveMatchedSkills(req.Names, req.Scope, state, lock, absProjectRoot)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	var result TargetManageResult
	globalModified := false
	lockModified := false

	for _, ref := range matched {
		var recPtr *SkillRecord
		if ref.isProject {
			recPtr = &lock.Skills[ref.index]
		} else {
			recPtr = &state.Skills[ref.index]
		}
		recScope := effectiveScope(*recPtr)

		if recScope == config.ScopeCustom && len(req.Targets) > 0 {
			return nil, errors.New("named --target cannot be used with custom scope; use --path")
		}

		desired, err := m.resolveExplicitTargets(recScope, ref.projectRoot, req.Targets, req.CustomPaths)
		if err != nil {
			return nil, err
		}

		desiredByAbs := make(map[string]resolvedTarget, len(desired))
		for _, d := range desired {
			desiredByAbs[filepath.Join(d.absBaseDir, recPtr.Name)] = d
		}

		existingByAbs := make(map[string]TargetRecord, len(recPtr.Targets))
		var kept, toRemove []TargetRecord
		for _, t := range recPtr.Targets {
			absPath := resolveRecordTargetAbsPath(t.Path, recPtr.Scope, ref.projectRoot)
			existingByAbs[absPath] = t
			if _, want := desiredByAbs[absPath]; want {
				kept = append(kept, t)
			} else {
				toRemove = append(toRemove, t)
			}
		}

		var toAdd []resolvedTarget
		for _, d := range desired {
			dstPath := filepath.Join(d.absBaseDir, recPtr.Name)
			if _, exists := existingByAbs[dstPath]; !exists {
				toAdd = append(toAdd, d)
			}
		}

		// Place new targets before removing old ones so ModeCopy skills keep a live source.
		var added []TargetRecord
		if len(toAdd) > 0 {
			srcDiskPath, err := resolveSourceDiskPath(*recPtr, ref.projectRoot)
			if err != nil {
				return nil, err
			}
			added, err = m.attachTargetsToRecord(recPtr, recScope, ref.projectRoot, srcDiskPath, toAdd, req.Force)
			if err != nil {
				return nil, err
			}
		}

		for _, t := range toRemove {
			absTarget := resolveRecordTargetAbsPath(t.Path, recPtr.Scope, ref.projectRoot)
			if err := os.RemoveAll(absTarget); err != nil {
				return nil, fmt.Errorf("removing target %s: %w", absTarget, err)
			}
		}

		if len(added) > 0 || len(toRemove) > 0 {
			recPtr.Targets = sortTargets(append(kept, added...))
			recPtr.UpdatedAt = now
			if ref.isProject {
				lockModified = true
			} else {
				globalModified = true
			}
		}

		result.Items = append(result.Items, TargetManageItem{
			ID:             recPtr.ID,
			Name:           recPtr.Name,
			Scope:          recScope,
			AddedTargets:   added,
			RemovedTargets: toRemove,
			Targets:        slices.Clone(recPtr.Targets),
		})
	}

	if globalModified {
		if err := SaveGlobalState(m.Paths.StateFile, state); err != nil {
			return nil, err
		}
	}
	if lockModified {
		if err := SaveProjectLock(absProjectRoot, lock); err != nil {
			return nil, err
		}
	}

	return &result, nil
}

func (m *Manager) attachTargetsToRecord(
	rec *SkillRecord,
	scope config.Scope,
	projectRoot string,
	srcDiskPath string,
	desired []resolvedTarget,
	force bool,
) ([]TargetRecord, error) {
	existingAbs := make(map[string]bool, len(rec.Targets))
	for _, t := range rec.Targets {
		existingAbs[resolveRecordTargetAbsPath(t.Path, rec.Scope, projectRoot)] = true
	}

	var pending []resolvedTarget
	for _, d := range desired {
		dstSkillDir := filepath.Join(d.absBaseDir, rec.Name)
		if existingAbs[dstSkillDir] {
			continue
		}
		pending = append(pending, d)
	}
	if len(pending) == 0 {
		return nil, nil
	}

	// Pre-flight check so multi-target operations fail atomically when !force.
	if !force {
		for _, target := range pending {
			dstSkillDir := filepath.Join(target.absBaseDir, rec.Name)
			info, err := os.Lstat(dstSkillDir)
			if err == nil {
				if rec.Mode == ModeLink && info.Mode()&os.ModeSymlink != 0 {
					existing, readErr := os.Readlink(dstSkillDir)
					if readErr == nil && filepath.Clean(existing) == filepath.Clean(rec.StorePath) {
						continue
					}
				}
				return nil, fmt.Errorf("target path %s already exists (pass --force to overwrite)", dstSkillDir)
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("checking target path %s: %w", dstSkillDir, err)
			}
		}
	}

	added := make([]TargetRecord, 0, len(pending))
	for _, target := range pending {
		dstSkillDir := filepath.Join(target.absBaseDir, rec.Name)
		if rec.Mode == ModeLink {
			if err := EnsureSymlink(rec.StorePath, dstSkillDir, force); err != nil {
				return nil, err
			}
		} else {
			if err := CopySkillDir(srcDiskPath, dstSkillDir); err != nil {
				return nil, fmt.Errorf("copying skill %q to %s: %w", rec.Name, dstSkillDir, err)
			}
		}
		added = append(added, TargetRecord{
			Target: target.targetName,
			Path:   formatTargetRecordPath(dstSkillDir, scope, projectRoot),
			Mode:   rec.Mode,
		})
	}
	return added, nil
}

func (m *Manager) resolveExplicitTargets(scope config.Scope, absProjectRoot string, targets, customPaths []string) ([]resolvedTarget, error) {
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

	for _, tName := range targets {
		dir, err := m.Config.ResolveTargetDir(tName, scope, absProjectRoot)
		if err != nil {
			return nil, err
		}
		if err := addTarget(tName, dir); err != nil {
			return nil, err
		}
	}
	for _, customPath := range customPaths {
		if err := addTarget("custom", customPath); err != nil {
			return nil, err
		}
	}
	if len(resolved) == 0 {
		return nil, errors.New("no installation targets resolved")
	}
	return resolved, nil
}

func (m *Manager) newTargetMatcher(targets, customPaths []string) (func(SkillRecord, TargetRecord, string) bool, error) {
	targetNameFilter := make(map[string]bool, len(targets))
	for _, t := range targets {
		targetNameFilter[t] = true
	}
	customBaseDirs := make(map[string]bool, len(customPaths))
	for _, customPath := range customPaths {
		absCP, err := expandAndAbsPath(customPath)
		if err != nil {
			return nil, fmt.Errorf("resolving custom path %q: %w", customPath, err)
		}
		customBaseDirs[absCP] = true
	}

	return func(rec SkillRecord, t TargetRecord, projRoot string) bool {
		if targetNameFilter[t.Target] {
			return true
		}
		absPath := resolveRecordTargetAbsPath(t.Path, rec.Scope, projRoot)
		baseDir := filepath.Dir(absPath)
		if customBaseDirs[baseDir] || customBaseDirs[absPath] {
			return true
		}
		recScope := effectiveScope(rec)
		if recScope == config.ScopeGlobal || recScope == config.ScopeProject {
			for tName := range targetNameFilter {
				if dir, err := m.Config.ResolveTargetDir(tName, recScope, projRoot); err == nil {
					if absDir, err := expandAndAbsPath(dir); err == nil && absDir == baseDir {
						return true
					}
				}
			}
		}
		return false
	}, nil
}

func resolveMatchedSkills(
	names []string,
	scope config.Scope,
	state *GlobalState,
	lock *ProjectLock,
	absProjectRoot string,
) ([]matchedSkillRef, error) {
	var all []matchedSkillRef
	if scope == "" || scope == config.ScopeGlobal || scope == config.ScopeCustom {
		for i, rec := range state.Skills {
			if scope != "" && rec.Scope != scope {
				continue
			}
			all = append(all, matchedSkillRef{
				isProject: false,
				index:     i,
				record:    rec,
			})
		}
	}
	if lock != nil && (scope == "" || scope == config.ScopeProject) {
		for i, rec := range lock.Skills {
			all = append(all, matchedSkillRef{
				isProject:   true,
				index:       i,
				projectRoot: absProjectRoot,
				record:      rec,
			})
		}
	}

	type refKey struct {
		isProject bool
		index     int
	}
	seen := make(map[refKey]bool)
	var matched []matchedSkillRef
	var missing []string

	for _, query := range names {
		var exactIDMatches []matchedSkillRef
		var nameMatches []matchedSkillRef

		for _, ref := range all {
			if (ref.record.ID != "" && ref.record.ID == query) || skillIdentifier(ref.record) == query {
				exactIDMatches = append(exactIDMatches, ref)
			} else if ref.record.Name == query {
				nameMatches = append(nameMatches, ref)
			}
		}

		candidates := exactIDMatches
		if len(candidates) == 0 {
			candidates = nameMatches
		}

		switch len(candidates) {
		case 0:
			missing = append(missing, query)
		case 1:
			key := refKey{isProject: candidates[0].isProject, index: candidates[0].index}
			if !seen[key] {
				seen[key] = true
				matched = append(matched, candidates[0])
			}
		default:
			records := make([]SkillRecord, 0, len(candidates))
			for _, c := range candidates {
				records = append(records, c.record)
			}
			return nil, &AmbiguousSkillError{Name: query, Matches: records}
		}
	}

	if len(missing) > 0 {
		return nil, fmt.Errorf("skill(s) not found: %s", strings.Join(missing, ", "))
	}
	return matched, nil
}

func resolveSourceDiskPath(rec SkillRecord, projectRoot string) (string, error) {
	if rec.Mode == ModeLink {
		if rec.StorePath == "" {
			return "", fmt.Errorf("skill %q has no store path configured; reinstall or run anskills sync", rec.Name)
		}
		info, err := os.Stat(rec.StorePath)
		if err != nil || !info.IsDir() {
			return "", fmt.Errorf("skill %q store directory %s is missing on disk; reinstall or run anskills sync", rec.Name, rec.StorePath)
		}
		return rec.StorePath, nil
	}

	for _, t := range rec.Targets {
		absPath := resolveRecordTargetAbsPath(t.Path, rec.Scope, projectRoot)
		if info, err := os.Stat(absPath); err == nil && info.IsDir() {
			return absPath, nil
		}
	}
	return "", fmt.Errorf("skill %q files are missing on disk; reinstall or run anskills sync", rec.Name)
}

func validateOptionalScope(scope config.Scope) error {
	if scope == "" || scope == config.ScopeGlobal || scope == config.ScopeProject || scope == config.ScopeCustom {
		return nil
	}
	return fmt.Errorf("invalid scope %q", scope)
}

func resolveOptionalAbsPath(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	return expandAndAbsPath(raw)
}

func effectiveScope(rec SkillRecord) config.Scope {
	return cmp.Or(rec.Scope, config.ScopeProject)
}

func skillIdentifier(rec SkillRecord) string {
	if rec.ID != "" {
		return rec.ID
	}
	return string(effectiveScope(rec)) + ":" + rec.Name
}

func findGlobalSkill(skills []SkillRecord, id string) SkillRecord {
	for _, rec := range skills {
		if rec.ID == id {
			return rec
		}
	}
	return SkillRecord{}
}

func findProjectSkill(skills []SkillRecord, name string) SkillRecord {
	for _, rec := range skills {
		if rec.Name == name {
			return rec
		}
	}
	return SkillRecord{}
}
