package discover

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
)

var marketplaceManifestPaths = []string{
	".claude-plugin/marketplace.json",
	".agents/plugins/marketplace.json",
	".grok-plugin/marketplace.json",
}

// pluginManifestSuffixes is ordered from most-specific to least-specific so
// nested filenames such as ".claude-plugin/plugin.json" match before bare "plugin.json".
var pluginManifestSuffixes = []string{
	".claude-plugin/plugin.json",
	".codex-plugin/plugin.json",
	".cursor-plugin/plugin.json",
	".github/plugin/plugin.json",
	"gemini-extension.json",
	"kimi.plugin.json",
	"plugin.json",
}

// ManifestIndex maps normalized skill directory paths to plugin metadata parsed
// from marketplace and plugin manifests.
type ManifestIndex struct {
	explicitSkillSet   map[string]bool
	explicitSkills     map[string][]string
	pluginDirs         map[string][]string
	pluginDescriptions map[string]string
}

// IsManifestPath reports whether p is a recognized marketplace or plugin manifest path.
func IsManifestPath(p string) bool {
	clean := cleanPath(p)
	if isMarketplaceManifest(clean) {
		return true
	}
	_, loaded := pluginManifestRoot(clean)
	return loaded
}

// ParseManifests parses all recognized manifest files in files and builds a ManifestIndex.
func ParseManifests(files map[string][]byte) (*ManifestIndex, error) {
	manifestIndex := &ManifestIndex{
		explicitSkillSet:   make(map[string]bool),
		explicitSkills:     make(map[string][]string),
		pluginDirs:         make(map[string][]string),
		pluginDescriptions: make(map[string]string),
	}

	normalized := make(map[string][]byte, len(files))
	for p, data := range files {
		normalized[cleanPath(p)] = data
	}

	paths := slices.Sorted(maps.Keys(normalized))

	// Process marketplace manifests first so their plugin order takes precedence.
	for _, p := range paths {
		if !isMarketplaceManifest(p) {
			continue
		}
		if err := manifestIndex.parseMarketplace(p, normalized[p]); err != nil {
			return nil, err
		}
	}

	for _, p := range paths {
		pluginRoot, ok := pluginManifestRoot(p)
		if !ok {
			continue
		}
		if err := manifestIndex.parsePlugin(p, pluginRoot, normalized[p]); err != nil {
			return nil, err
		}
	}

	return manifestIndex, nil
}

// PluginsForSkill returns the ordered, deduplicated plugin names associated with skillDir.
// Priority:
//  1. Explicit skill list match in a marketplace or plugin manifest.
//  2. Deepest enclosing non-root plugin directory.
//  3. Root-level plugin directory ("."), if named.
func (idx *ManifestIndex) PluginsForSkill(skillDir string) []string {
	if idx == nil {
		return nil
	}
	dir := cleanPath(skillDir)

	if plugins := idx.explicitSkills[dir]; len(plugins) > 0 {
		return slices.Clone(plugins)
	}

	var bestDir string
	bestDepth := -1
	for pDir, plugins := range idx.pluginDirs {
		if pDir == "." || len(plugins) == 0 {
			continue
		}
		if dir == pDir || strings.HasPrefix(dir, pDir+"/") {
			depth := pathDepth(pDir)
			if depth > bestDepth || (depth == bestDepth && pDir < bestDir) {
				bestDir = pDir
				bestDepth = depth
			}
		}
	}
	if bestDir != "" {
		return slices.Clone(idx.pluginDirs[bestDir])
	}

	if plugins := idx.pluginDirs["."]; len(plugins) > 0 {
		return slices.Clone(plugins)
	}

	return nil
}

// IsExplicitSkill reports whether skillDir was explicitly listed in a manifest's skills field.
func (idx *ManifestIndex) IsExplicitSkill(skillDir string) bool {
	if idx == nil {
		return false
	}
	return idx.explicitSkillSet[cleanPath(skillDir)]
}

func (idx *ManifestIndex) parseMarketplace(manifestPath string, data []byte) error {
	var manifest marketplaceManifest
	err := json.Unmarshal(data, &manifest)
	if err != nil {
		return fmt.Errorf("parsing marketplace manifest %s: %w", manifestPath, err)
	}

	for _, plugin := range manifest.Plugins {
		name := strings.TrimSpace(plugin.Name)
		desc := strings.TrimSpace(plugin.Description)
		if name != "" && desc != "" && idx.pluginDescriptions[name] == "" {
			idx.pluginDescriptions[name] = desc
		}

		srcDir := ""
		if plugin.Source.Path != "" {
			srcDir = cleanPath(plugin.Source.Path)
		}

		if len(plugin.Skills) > 0 {
			baseDir := srcDir
			if baseDir == "" {
				baseDir = "."
			}
			for _, skill := range plugin.Skills {
				if strings.TrimSpace(skill) == "" {
					continue
				}
				resolved := resolveSkillRef(baseDir, skill)
				idx.explicitSkillSet[resolved] = true
				if name != "" {
					appendUnique(idx.explicitSkills, resolved, name)
				}
			}
			continue
		}

		if srcDir != "" && name != "" {
			appendUnique(idx.pluginDirs, srcDir, name)
		}
	}

	return nil
}

func (idx *ManifestIndex) parsePlugin(manifestPath, pluginRoot string, data []byte) error {
	var manifest pluginManifest
	err := json.Unmarshal(data, &manifest)
	if err != nil {
		return fmt.Errorf("parsing plugin manifest %s: %w", manifestPath, err)
	}

	name := strings.TrimSpace(manifest.Name)
	desc := strings.TrimSpace(manifest.Description)
	if name != "" {
		if desc != "" && idx.pluginDescriptions[name] == "" {
			idx.pluginDescriptions[name] = desc
		}
		appendUnique(idx.pluginDirs, pluginRoot, name)
	}

	for _, skill := range manifest.Skills {
		if strings.TrimSpace(skill) == "" {
			continue
		}
		resolved := resolveSkillRef(pluginRoot, skill)
		idx.explicitSkillSet[resolved] = true
		if name != "" {
			appendUnique(idx.explicitSkills, resolved, name)
		}
	}

	return nil
}

type marketplaceManifest struct {
	Name    string              `json:"name"`
	Plugins []marketplacePlugin `json:"plugins"`
}

type marketplacePlugin struct {
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Source      pluginSource `json:"source"`
	Skills      []string     `json:"skills"`
}

type pluginManifest struct {
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Skills      stringOrSlice `json:"skills"`
}

type pluginSource struct {
	Path string
}

func (s *pluginSource) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	switch dec.PeekKind() {
	case 'n':
		return dec.SkipValue()
	case '"':
		return json.UnmarshalDecode(dec, &s.Path)
	default:
		var obj struct {
			Source string `json:"source"`
			Path   string `json:"path"`
		}
		err := json.UnmarshalDecode(dec, &obj)
		if err != nil {
			return err
		}
		if obj.Path != "" && (obj.Source == "" || obj.Source == "local" || obj.Source == "directory") {
			s.Path = obj.Path
		}
		return nil
	}
}

type stringOrSlice []string

func (s *stringOrSlice) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	switch dec.PeekKind() {
	case 'n':
		*s = nil
		return dec.SkipValue()
	case '"':
		var single string
		if err := json.UnmarshalDecode(dec, &single); err != nil {
			return err
		}
		if single != "" {
			*s = []string{single}
		} else {
			*s = nil
		}
		return nil
	default:
		var list []string
		if err := json.UnmarshalDecode(dec, &list); err != nil {
			return err
		}
		*s = list
		return nil
	}
}

func isMarketplaceManifest(clean string) bool {
	return slices.Contains(marketplaceManifestPaths, clean)
}

func pluginManifestRoot(clean string) (string, bool) {
	for _, suffix := range pluginManifestSuffixes {
		if clean == suffix {
			return ".", true
		}
		if before, cut := strings.CutSuffix(clean, "/"+suffix); cut {
			root := before
			return cleanPath(root), true
		}
	}
	return "", false
}

func appendUnique(m map[string][]string, key, val string) {
	if !slices.Contains(m[key], val) {
		m[key] = append(m[key], val)
	}
}

func cleanPath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimLeft(p, "/")
	if p == "" {
		return "."
	}
	c := path.Clean(p)
	c = strings.TrimPrefix(c, "/")
	if c == "" {
		return "."
	}
	return c
}

func joinClean(base, rel string) string {
	b := cleanPath(base)
	r := cleanPath(rel)
	if b == "." {
		return r
	}
	if r == "." {
		return b
	}
	return cleanPath(path.Join(b, r))
}

func resolveSkillRef(baseDir, ref string) string {
	b := cleanPath(baseDir)
	r := cleanPath(ref)
	if b == "." {
		return r
	}
	if r == b || strings.HasPrefix(r, b+"/") {
		return r
	}
	return joinClean(b, r)
}

func pathDepth(p string) int {
	if p == "." {
		return 0
	}
	return strings.Count(p, "/") + 1
}
