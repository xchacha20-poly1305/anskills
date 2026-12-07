package store

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/source"
)

// ProjectLockFile is the filename used to store project-scoped skill state.
const ProjectLockFile = "anskills.lock.json"

// InstallMode determines how a skill is placed into target directories.
type InstallMode string

const (
	// ModeLink copies the skill to the canonical store and symlinks targets to it.
	ModeLink InstallMode = "link"
	// ModeCopy copies the skill directly into each target directory.
	ModeCopy InstallMode = "copy"
)

// SourceRecord describes the upstream source of an installed skill.
type SourceRecord struct {
	Provider string              `json:"provider"`
	Repo     string              `json:"repo"`
	CloneURL string              `json:"clone_url"`
	Subpath  string              `json:"subpath"`
	Ref      string              `json:"ref,omitempty"`
	RefKind  source.RefKind      `json:"ref_kind,omitempty"`
	Commit   string              `json:"commit"`
	Command  *source.CommandSpec `json:"command,omitempty"`
}

// TargetRecord describes a single installed target location for a skill.
type TargetRecord struct {
	Target string      `json:"target"`
	Path   string      `json:"path"`
	Mode   InstallMode `json:"mode"`
}

// SkillRecord represents a managed skill entry in state.json or anskills.lock.json.
type SkillRecord struct {
	ID          string         `json:"id,omitempty"`
	Name        string         `json:"name"`
	Scope       config.Scope   `json:"scope,omitempty"`
	Source      SourceRecord   `json:"source"`
	StorePath   string         `json:"store_path,omitempty"`
	Mode        InstallMode    `json:"mode"`
	Targets     []TargetRecord `json:"targets"`
	ContentHash string         `json:"content_hash"`
	InstalledAt time.Time      `json:"installed_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

const GlobalStateVersion = 1

// GlobalState persists global and custom skill installations and known project roots.
type GlobalState struct {
	Version  int           `json:"version"`
	Skills   []SkillRecord `json:"skills"`
	Projects []string      `json:"projects,omitempty"`
}

const ProjectLockVersion = 1

// ProjectLock persists project-scoped skill installations in anskills.lock.json.
type ProjectLock struct {
	Version int           `json:"version"`
	Skills  []SkillRecord `json:"skills"`
}

// LoadGlobalState reads GlobalState from path, returning an empty v1 state if
// the file does not exist.
func LoadGlobalState(path string) (*GlobalState, error) {
	if path == "" {
		return nil, errors.New("state file path must not be empty")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return &GlobalState{
				Version: GlobalStateVersion,
				Skills:  []SkillRecord{},
			}, nil
		}
		return nil, fmt.Errorf("reading global state %s: %w", path, err)
	}

	var state GlobalState
	err = json.Unmarshal(data, &state)
	if err != nil {
		return nil, fmt.Errorf("decoding global state %s: %w", path, err)
	}
	state.Version = cmp.Or(state.Version, GlobalStateVersion)
	if state.Skills == nil {
		state.Skills = []SkillRecord{}
	}
	return &state, nil
}

// SaveGlobalState atomically writes st to path.
func SaveGlobalState(path string, state *GlobalState) error {
	if path == "" {
		return errors.New("state file path must not be empty")
	}
	if state == nil {
		return errors.New("global state must not be nil")
	}

	out := GlobalState{
		Version:  cmp.Or(state.Version, GlobalStateVersion),
		Skills:   slices.Clone(state.Skills),
		Projects: dedupeSortedStrings(state.Projects),
	}
	if out.Skills == nil {
		out.Skills = []SkillRecord{}
	}
	for i := range out.Skills {
		out.Skills[i].Targets = sortTargets(out.Skills[i].Targets)
	}
	slices.SortFunc(out.Skills, func(a, b SkillRecord) int {
		return cmp.Or(
			cmp.Compare(a.Scope, b.Scope),
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.ID, b.ID),
		)
	})

	return writeJSONAtomic(path, out)
}

// LoadProjectLock reads anskills.lock.json under projectRoot, returning an
// empty v1 lock if the file does not exist.
func LoadProjectLock(projectRoot string) (*ProjectLock, error) {
	if projectRoot == "" {
		return nil, errors.New("project root must not be empty")
	}
	lockPath := filepath.Join(projectRoot, ProjectLockFile)
	data, err := os.ReadFile(lockPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return &ProjectLock{
				Version: ProjectLockVersion,
				Skills:  []SkillRecord{},
			}, nil
		}
		return nil, fmt.Errorf("reading project lock %s: %w", lockPath, err)
	}

	var lock ProjectLock
	err = json.Unmarshal(data, &lock)
	if err != nil {
		return nil, fmt.Errorf("decoding project lock %s: %w", lockPath, err)
	}
	lock.Version = cmp.Or(lock.Version, ProjectLockVersion)
	if lock.Skills == nil {
		lock.Skills = []SkillRecord{}
	}
	return &lock, nil
}

// SaveProjectLock atomically writes lock to anskills.lock.json under projectRoot,
// sorting skills by name for deterministic git diffs.
func SaveProjectLock(projectRoot string, lock *ProjectLock) error {
	if projectRoot == "" {
		return errors.New("project root must not be empty")
	}
	if lock == nil {
		return errors.New("project lock must not be nil")
	}

	out := ProjectLock{
		Version: cmp.Or(lock.Version, ProjectLockVersion),
		Skills:  slices.Clone(lock.Skills),
	}
	if out.Skills == nil {
		out.Skills = []SkillRecord{}
	}
	for i := range out.Skills {
		out.Skills[i].Targets = sortTargets(out.Skills[i].Targets)
	}
	slices.SortFunc(out.Skills, func(a, b SkillRecord) int {
		return cmp.Or(
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.Source.Subpath, b.Source.Subpath),
			cmp.Compare(a.Source.Repo, b.Source.Repo),
		)
	})

	lockPath := filepath.Join(projectRoot, ProjectLockFile)
	return writeJSONAtomic(lockPath, out)
}

func sortTargets(targets []TargetRecord) []TargetRecord {
	if targets == nil {
		return []TargetRecord{}
	}
	cloned := slices.Clone(targets)
	slices.SortFunc(cloned, func(a, b TargetRecord) int {
		return cmp.Or(
			cmp.Compare(a.Path, b.Path),
			cmp.Compare(a.Target, b.Target),
		)
	})
	return cloned
}

func dedupeSortedStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item == "" {
			continue
		}
		cleaned := filepath.Clean(item)
		if !seen[cleaned] {
			seen[cleaned] = true
			out = append(out, cleaned)
		}
	}
	slices.Sort(out)
	return out
}

func writeJSONAtomic(filePath string, v any) error {
	cleanPath := filepath.Clean(filePath)
	dir := filepath.Dir(cleanPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating directory %s: %w", dir, err)
	}

	data, err := json.Marshal(v, jsontext.WithIndent("  "))
	if err != nil {
		return fmt.Errorf("encoding JSON for %s: %w", cleanPath, err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".anskills-*.json.tmp")
	if err != nil {
		return fmt.Errorf("creating temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	_, err = tmp.Write(data)
	if err != nil {
		return fmt.Errorf("writing temp file %s: %w", tmpName, err)
	}
	err = tmp.Sync()
	if err != nil {
		return fmt.Errorf("syncing temp file %s: %w", tmpName, err)
	}
	err = tmp.Close()
	if err != nil {
		return fmt.Errorf("closing temp file %s: %w", tmpName, err)
	}
	err = os.Chmod(tmpName, 0o644)
	if err != nil {
		return fmt.Errorf("setting permissions on %s: %w", tmpName, err)
	}
	err = os.Rename(tmpName, cleanPath)
	if err != nil {
		return fmt.Errorf("renaming %s to %s: %w", tmpName, cleanPath, err)
	}
	committed = true
	return nil
}
