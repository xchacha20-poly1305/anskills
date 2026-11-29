package discover

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// RepoReader provides read-only access to files in a repository tree.
type RepoReader interface {
	ListTree(ctx context.Context) ([]string, error)
	ReadFiles(ctx context.Context, paths []string) (map[string][]byte, error)
}

// Skill describes a discovered SKILL.md skill and its optional plugin membership.
type Skill struct {
	Name         string   `json:"name"`
	Description  string   `json:"description,omitempty"`
	Subpath      string   `json:"subpath"`
	Plugin       string   `json:"plugin,omitempty"`
	Plugins      []string `json:"plugins,omitempty"`
	FromManifest bool     `json:"from_manifest,omitempty"`
}

// Options configures skill discovery behavior.
type Options struct {
	IncludeAll bool
	Subpath    string
}

// Filter selects a subset of discovered skills by name, plugin group, or subpath.
type Filter struct {
	Skills   []string
	Plugins  []string
	Subpaths []string
}

// DefaultIgnoredDirs lists directory names skipped during discovery unless
// IncludeAll is set, Options.Subpath targets inside them, or a manifest
// explicitly declares the skill.
var DefaultIgnoredDirs = []string{
	"template",
	"templates",
	"test",
	"tests",
	"testdata",
	"fixtures",
	"examples",
	".git",
	"node_modules",
	"vendor",
	".automations",
	".vc",
}

type skillCandidate struct {
	clean    string
	skillDir string
}

// Discover scans repo for manifests and SKILL.md files and returns the discovered
// skills sorted deterministically by (Plugin, Name, Subpath).
func Discover(ctx context.Context, repo RepoReader, opts Options) ([]Skill, error) {
	tree, err := repo.ListTree(ctx)
	if err != nil {
		return nil, err
	}

	hasSubpath := strings.TrimSpace(opts.Subpath) != ""
	subpath := ""
	if hasSubpath {
		subpath = cleanPath(opts.Subpath)
	}

	var manifestPaths []string
	var candidates []skillCandidate
	seenClean := make(map[string]bool)
	var toRead []string

	for _, rawPath := range tree {
		clean := cleanPath(rawPath)
		if seenClean[clean] {
			continue
		}
		if IsManifestPath(clean) {
			seenClean[clean] = true
			manifestPaths = append(manifestPaths, clean)
			toRead = append(toRead, rawPath)
			continue
		}
		if path.Base(clean) == "SKILL.md" {
			skillDir := cleanPath(path.Dir(clean))
			if hasSubpath && !isAtOrBeneath(skillDir, subpath) {
				continue
			}
			seenClean[clean] = true
			candidates = append(candidates, skillCandidate{
				clean:    clean,
				skillDir: skillDir,
			})
			toRead = append(toRead, rawPath)
		}
	}

	if len(toRead) == 0 {
		return nil, nil
	}

	slices.Sort(toRead)
	rawFiles, err := repo.ReadFiles(ctx, toRead)
	if err != nil {
		return nil, err
	}

	files := make(map[string][]byte, len(rawFiles))
	for rawFile, data := range rawFiles {
		files[cleanPath(rawFile)] = data
	}

	manifestFiles := make(map[string][]byte, len(manifestPaths))
	for _, manifestPath := range manifestPaths {
		if data, ok := files[manifestPath]; ok {
			manifestFiles[manifestPath] = data
		}
	}

	index, err := ParseManifests(manifestFiles)
	if err != nil {
		return nil, err
	}

	ignoredSet := make(map[string]bool, len(DefaultIgnoredDirs))
	for _, ignoredDir := range DefaultIgnoredDirs {
		ignoredSet[ignoredDir] = true
	}

	var skills []Skill
	for _, candidate := range candidates {
		explicit := index.IsExplicitSkill(candidate.skillDir)
		if !opts.IncludeAll && !explicit && isIgnoredSkillDir(candidate.skillDir, hasSubpath, subpath, ignoredSet) {
			continue
		}

		frontmatter, err := ParseFrontmatter(files[candidate.clean])
		if err != nil {
			return nil, fmt.Errorf("parsing frontmatter %s: %w", candidate.clean, err)
		}

		name := frontmatter.Name
		if name == "" {
			if candidate.skillDir == "." {
				name = "root"
			} else {
				name = path.Base(candidate.skillDir)
			}
		}

		plugins := index.PluginsForSkill(candidate.skillDir)
		primaryPlugin := ""
		if len(plugins) > 0 {
			primaryPlugin = plugins[0]
		}

		skills = append(skills, Skill{
			Name:         name,
			Description:  frontmatter.Description,
			Subpath:      candidate.skillDir,
			Plugin:       primaryPlugin,
			Plugins:      plugins,
			FromManifest: explicit || len(plugins) > 0,
		})
	}

	slices.SortFunc(skills, func(a, b Skill) int {
		return cmp.Or(
			cmp.Compare(a.Plugin, b.Plugin),
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.Subpath, b.Subpath),
		)
	})

	return skills, nil
}

// Select filters skills according to f, deduplicating results while preserving order.
// If any requested skill name, plugin, or subpath matches no skills, Select returns an error.
func Select(skills []Skill, filter Filter) ([]Skill, error) {
	if len(filter.Skills) == 0 && len(filter.Plugins) == 0 && len(filter.Subpaths) == 0 {
		return slices.Clone(skills), nil
	}

	seen := make(map[string]bool)
	var selected []Skill
	add := func(skill Skill) {
		key := cleanPath(skill.Subpath)
		if !seen[key] {
			seen[key] = true
			selected = append(selected, skill)
		}
	}

	var missingSkills, missingPlugins, missingSubpaths []string

	for _, skill := range filter.Skills {
		matched := matchSkillsByName(skills, skill)
		if len(matched) == 0 {
			missingSkills = append(missingSkills, skill)
			continue
		}
		for _, matchedSkill := range matched {
			add(matchedSkill)
		}
	}

	for _, plugin := range filter.Plugins {
		count := 0
		for _, skill := range skills {
			if skill.Plugin == plugin || slices.Contains(skill.Plugins, plugin) {
				add(skill)
				count++
			}
		}
		if count == 0 {
			missingPlugins = append(missingPlugins, plugin)
		}
	}

	for _, subpath := range filter.Subpaths {
		target := cleanPath(subpath)
		count := 0
		for _, skill := range skills {
			if cleanPath(skill.Subpath) == target {
				add(skill)
				count++
			}
		}
		if count == 0 {
			missingSubpaths = append(missingSubpaths, subpath)
		}
	}

	var errParts []string
	if len(missingSkills) > 0 {
		errParts = append(errParts, "skill(s) not found: "+strings.Join(missingSkills, ", "))
	}
	if len(missingPlugins) > 0 {
		errParts = append(errParts, "plugin(s) not found: "+strings.Join(missingPlugins, ", "))
	}
	if len(missingSubpaths) > 0 {
		errParts = append(errParts, "subpath(s) not found: "+strings.Join(missingSubpaths, ", "))
	}
	if len(errParts) > 0 {
		return nil, errors.New(strings.Join(errParts, "; "))
	}

	return selected, nil
}

func matchSkillsByName(skills []Skill, name string) []Skill {
	var exact []Skill
	for _, skill := range skills {
		if skill.Name == name {
			exact = append(exact, skill)
		}
	}
	if len(exact) > 0 {
		return exact
	}

	var fold []Skill
	for _, skill := range skills {
		if strings.EqualFold(skill.Name, name) {
			fold = append(fold, skill)
		}
	}
	return fold
}

func isAtOrBeneath(dir, base string) bool {
	if base == "." {
		return true
	}
	return dir == base || strings.HasPrefix(dir, base+"/")
}

func isIgnoredSkillDir(skillDir string, hasSubpath bool, subpath string, ignoredSet map[string]bool) bool {
	if skillDir == "." {
		return false
	}

	checkPath := skillDir
	if hasSubpath && subpath != "." {
		if skillDir == subpath {
			return false
		}
		checkPath = strings.TrimPrefix(skillDir, subpath+"/")
	}

	for segment := range strings.SplitSeq(checkPath, "/") {
		if ignoredSet[segment] {
			return true
		}
	}
	return false
}
