package discover_test

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/suite"
	"github.com/xchacha20-poly1305/anskills/discover"
)

type DiscoverSuite struct {
	suite.Suite
}

func TestDiscoverSuite(t *testing.T) {
	suite.Run(t, new(DiscoverSuite))
}

type fakeRepo struct {
	files     map[string][]byte
	listCalls int
	readCalls int
}

func newFakeRepo(entries map[string]string) *fakeRepo {
	files := make(map[string][]byte, len(entries))
	for key, value := range entries {
		files[key] = []byte(value)
	}
	return &fakeRepo{files: files}
}

func (r *fakeRepo) ListTree(_ context.Context) ([]string, error) {
	r.listCalls++
	return slices.Sorted(maps.Keys(r.files)), nil
}

func (r *fakeRepo) ReadFiles(_ context.Context, paths []string) (map[string][]byte, error) {
	r.readCalls++
	out := make(map[string][]byte, len(paths))
	for _, path := range paths {
		if data, loaded := r.files[path]; loaded {
			out[path] = data
		}
	}
	return out, nil
}

func (s *DiscoverSuite) TestParseFrontmatter() {
	tests := []struct {
		name    string
		input   string
		want    discover.Frontmatter
		wantErr bool
	}{
		{
			name:  "utf8 bom and crlf",
			input: "\xef\xbb\xbf---\r\nname:   pdf-tool  \r\ndescription: \"  Extract PDF text  \"\r\n---\r\n# Body\r\n",
			want: discover.Frontmatter{
				Name:        "pdf-tool",
				Description: "Extract PDF text",
			},
		},
		{
			name:  "dot closing delimiter",
			input: "---\nname: go\ndescription: Idiomatic Go\n...\n# Content\n",
			want: discover.Frontmatter{
				Name:        "go",
				Description: "Idiomatic Go",
			},
		},
		{
			name:  "missing frontmatter",
			input: "# Just Markdown\n\nNo frontmatter here.\n",
			want:  discover.Frontmatter{},
		},
		{
			name:  "unclosed delimiter treated as missing",
			input: "---\nJust a horizontal rule\n",
			want:  discover.Frontmatter{},
		},
		{
			name:    "invalid yaml",
			input:   "---\nname: [unclosed\n---\n",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			got, err := discover.ParseFrontmatter([]byte(tt.input))
			if tt.wantErr {
				s.Require().Error(err)
				return
			}
			s.Require().NoError(err)
			s.Equal(tt.want, got)
		})
	}
}

func (s *DiscoverSuite) TestIsManifestPath() {
	yes := []string{
		".claude-plugin/marketplace.json",
		".agents/plugins/marketplace.json",
		".grok-plugin/marketplace.json",
		"plugin.json",
		"plugins/adobe/plugin.json",
		".claude-plugin/plugin.json",
		"go/.claude-plugin/plugin.json",
		".codex-plugin/plugin.json",
		"plugins/adobe/.codex-plugin/plugin.json",
		".cursor-plugin/plugin.json",
		".github/plugin/plugin.json",
		"sub/.github/plugin/plugin.json",
		"gemini-extension.json",
		"sub/gemini-extension.json",
		"kimi.plugin.json",
		"sub/kimi.plugin.json",
		"./.claude-plugin/marketplace.json",
	}
	for _, path := range yes {
		s.True(discover.IsManifestPath(path), "IsManifestPath(%q)", path)
	}

	no := []string{
		"SKILL.md",
		"skills/pdf/SKILL.md",
		"foo/my-plugin.json",
		"sub/.claude-plugin/marketplace.json",
		"README.md",
	}
	for _, path := range no {
		s.False(discover.IsManifestPath(path), "IsManifestPath(%q)", path)
	}
}

func (s *DiscoverSuite) TestDiscover_AnthropicsSkillsLayout() {
	repo := newFakeRepo(map[string]string{
		".claude-plugin/marketplace.json": `{
			"name": "anthropic-agent-skills",
			"plugins": [
				{
					"name": "document-skills",
					"description": "Document creation and editing",
					"source": "./",
					"skills": ["./skills/xlsx", "./skills/pdf"]
				},
				{
					"name": "example-skills",
					"description": "Example skills",
					"source": "./",
					"skills": ["./skills/algorithmic-art"]
				}
			]
		}`,
		"skills/pdf/SKILL.md":             "---\nname: pdf\ndescription: PDF manipulation\n---\n",
		"skills/xlsx/SKILL.md":            "---\nname: xlsx\ndescription: Spreadsheet editing\n---\n",
		"skills/algorithmic-art/SKILL.md": "---\nname: algorithmic-art\ndescription: Generative art\n---\n",
		"template/SKILL.md":               "---\nname: template\ndescription: Skill template\n---\n",
		"README.md":                       "# Skills\n",
	})

	got, err := discover.Discover(s.T().Context(), repo, discover.Options{})
	s.Require().NoError(err)
	s.Require().Equal(1, repo.readCalls)

	want := []discover.Skill{
		{
			Name:         "pdf",
			Description:  "PDF manipulation",
			Subpath:      "skills/pdf",
			Plugin:       "document-skills",
			Plugins:      []string{"document-skills"},
			FromManifest: true,
		},
		{
			Name:         "xlsx",
			Description:  "Spreadsheet editing",
			Subpath:      "skills/xlsx",
			Plugin:       "document-skills",
			Plugins:      []string{"document-skills"},
			FromManifest: true,
		},
		{
			Name:         "algorithmic-art",
			Description:  "Generative art",
			Subpath:      "skills/algorithmic-art",
			Plugin:       "example-skills",
			Plugins:      []string{"example-skills"},
			FromManifest: true,
		},
	}
	s.Equal(want, got)

	// IncludeAll includes template/SKILL.md without falsely assigning it a plugin.
	all, err := discover.Discover(s.T().Context(), repo, discover.Options{IncludeAll: true})
	s.Require().NoError(err)
	s.Require().Len(all, 4)
	s.Equal("template", all[0].Subpath)
	s.Empty(all[0].Plugin)
	s.False(all[0].FromManifest)
}

func (s *DiscoverSuite) TestDiscover_OpenAIPluginsLayout() {
	repo := newFakeRepo(map[string]string{
		".agents/plugins/marketplace.json": `{
			"name": "openai-curated",
			"plugins": [
				{
					"name": "adobe",
					"source": {
						"source": "local",
						"path": "./plugins/adobe"
					}
				},
				{
					"name": "atlassian-rovo",
					"source": {
						"source": "local",
						"path": "./plugins/atlassian-rovo"
					}
				}
			]
		}`,
		"plugins/adobe/.codex-plugin/plugin.json": `{
			"name": "adobe",
			"description": "Adobe creative tools",
			"skills": "./skills/"
		}`,
		"plugins/adobe/skills/adobe-retouch-portraits/SKILL.md": "---\nname: adobe-retouch-portraits\ndescription: Retouch portraits\n---\n",
		"plugins/adobe/skills/adobe-remove-background/SKILL.md": "---\nname: adobe-remove-background\ndescription: Remove background\n---\n",
		"plugins/atlassian-rovo/.codex-plugin/plugin.json": `{
			"name": "atlassian-rovo",
			"description": "Rovo integration"
		}`,
		".agents/skills/plugin-creator/SKILL.md": "---\nname: plugin-creator\ndescription: Create plugins\n---\n",
	})

	got, err := discover.Discover(s.T().Context(), repo, discover.Options{})
	s.Require().NoError(err)

	want := []discover.Skill{
		{
			Name:         "plugin-creator",
			Description:  "Create plugins",
			Subpath:      ".agents/skills/plugin-creator",
			Plugin:       "",
			Plugins:      nil,
			FromManifest: false,
		},
		{
			Name:         "adobe-remove-background",
			Description:  "Remove background",
			Subpath:      "plugins/adobe/skills/adobe-remove-background",
			Plugin:       "adobe",
			Plugins:      []string{"adobe"},
			FromManifest: true,
		},
		{
			Name:         "adobe-retouch-portraits",
			Description:  "Retouch portraits",
			Subpath:      "plugins/adobe/skills/adobe-retouch-portraits",
			Plugin:       "adobe",
			Plugins:      []string{"adobe"},
			FromManifest: true,
		},
	}
	s.Equal(want, got)
}

func (s *DiscoverSuite) TestDiscover_GoogleChromeModernWebGuidanceLayout() {
	manifestJSON := `{"name": "modern-web-guidance", "description": "Web platform guidance", "skills": "./skills/"}`
	repo := newFakeRepo(map[string]string{
		".claude-plugin/plugin.json":                  manifestJSON,
		".codex-plugin/plugin.json":                   manifestJSON,
		"gemini-extension.json":                       manifestJSON,
		"kimi.plugin.json":                            manifestJSON,
		"plugin.json":                                 manifestJSON,
		"skills/modern-web-guidance/SKILL.md":         "---\nname: modern-web-guidance\ndescription: Modern web APIs\n---\n",
		"skills/chrome-extensions/SKILL.md":           "---\nname: chrome-extensions\ndescription: Chrome MV3\n---\n",
		"plugins/nested/.codex-plugin/plugin.json":    `{"name": "nested"}`,
		"plugins/nested/skills/nested-skill/SKILL.md": "---\nname: nested-skill\n---\n",
	})

	got, err := discover.Discover(s.T().Context(), repo, discover.Options{})
	s.Require().NoError(err)

	want := []discover.Skill{
		{
			Name:         "chrome-extensions",
			Description:  "Chrome MV3",
			Subpath:      "skills/chrome-extensions",
			Plugin:       "modern-web-guidance",
			Plugins:      []string{"modern-web-guidance"},
			FromManifest: true,
		},
		{
			Name:         "modern-web-guidance",
			Description:  "Modern web APIs",
			Subpath:      "skills/modern-web-guidance",
			Plugin:       "modern-web-guidance",
			Plugins:      []string{"modern-web-guidance"},
			FromManifest: true,
		},
		{
			Name:         "nested-skill",
			Subpath:      "plugins/nested/skills/nested-skill",
			Plugin:       "nested",
			Plugins:      []string{"nested"},
			FromManifest: true,
		},
	}
	s.Equal(want, got)
}

func (s *DiscoverSuite) TestDiscover_Spf13GoSkillsLayout() {
	repo := newFakeRepo(map[string]string{
		".claude-plugin/marketplace.json": `{
			"name": "go-skills",
			"plugins": [
				{
					"name": "go",
					"description": "Idiomatic Go",
					"source": "./go"
				}
			]
		}`,
		"go/.claude-plugin/plugin.json": `{"name": "go", "description": "Idiomatic Go"}`,
		"go/SKILL.md":                   "---\nname: go\ndescription: Expert Go\n---\n",
		"cobra-viper/SKILL.md":          "---\nname: cobra-viper\ndescription: CLI apps\n---\n",
		"templates/skill/SKILL.md":      "---\nname: skill-template\n---\n",
	})

	got, err := discover.Discover(s.T().Context(), repo, discover.Options{})
	s.Require().NoError(err)

	want := []discover.Skill{
		{
			Name:         "cobra-viper",
			Description:  "CLI apps",
			Subpath:      "cobra-viper",
			Plugin:       "",
			Plugins:      nil,
			FromManifest: false,
		},
		{
			Name:         "go",
			Description:  "Expert Go",
			Subpath:      "go",
			Plugin:       "go",
			Plugins:      []string{"go"},
			FromManifest: true,
		},
	}
	s.Equal(want, got)

	// Subpath pointing directly inside ignored dir should include it.
	tmpl, err := discover.Discover(s.T().Context(), repo, discover.Options{Subpath: "./templates/"})
	s.Require().NoError(err)
	s.Require().Len(tmpl, 1)
	s.Equal("templates/skill", tmpl[0].Subpath)
	s.Equal("skill-template", tmpl[0].Name)
}

func (s *DiscoverSuite) TestDiscover_RootSingleSkillRepo() {
	repoWithFM := newFakeRepo(map[string]string{
		"SKILL.md": "---\nname: my-root-skill\ndescription: Root skill\n---\n",
	})
	got, err := discover.Discover(s.T().Context(), repoWithFM, discover.Options{})
	s.Require().NoError(err)
	want := []discover.Skill{
		{
			Name:        "my-root-skill",
			Description: "Root skill",
			Subpath:     ".",
		},
	}
	s.Equal(want, got)

	repoNoFM := newFakeRepo(map[string]string{
		"SKILL.md": "# No frontmatter\n",
	})
	gotNoFM, err := discover.Discover(s.T().Context(), repoNoFM, discover.Options{})
	s.Require().NoError(err)
	wantNoFM := []discover.Skill{
		{
			Name:    "root",
			Subpath: ".",
		},
	}
	s.Equal(wantNoFM, gotNoFM)
}

func (s *DiscoverSuite) TestDiscover_ExplicitSkillBypassesIgnoredDir() {
	repo := newFakeRepo(map[string]string{
		".grok-plugin/marketplace.json": `{
			"plugins": [
				{
					"name": "curated",
					"source": "./",
					"skills": ["./examples/featured"]
				}
			]
		}`,
		"examples/featured/SKILL.md": "---\nname: featured\n---\n",
		"examples/hidden/SKILL.md":   "---\nname: hidden\n---\n",
	})

	got, err := discover.Discover(s.T().Context(), repo, discover.Options{})
	s.Require().NoError(err)
	s.Require().Len(got, 1)
	s.Equal("examples/featured", got[0].Subpath)
	s.Equal("curated", got[0].Plugin)
	s.True(got[0].FromManifest)
}

func (s *DiscoverSuite) TestSelect() {
	skills := []discover.Skill{
		{Name: "pdf", Subpath: "skills/pdf", Plugin: "document-skills", Plugins: []string{"document-skills"}},
		{Name: "xlsx", Subpath: "skills/xlsx", Plugin: "document-skills", Plugins: []string{"document-skills"}},
		{Name: "Go", Subpath: "go-upper", Plugin: "lang", Plugins: []string{"lang", "featured"}},
		{Name: "go", Subpath: "go", Plugin: "go", Plugins: []string{"go"}},
		{Name: "root", Subpath: "."},
	}

	s.Run("empty filter returns all", func() {
		got, err := discover.Select(skills, discover.Filter{})
		s.Require().NoError(err)
		s.Len(got, len(skills))
	})

	s.Run("skill name exact first and fold fallback", func() {
		exact, err := discover.Select(skills, discover.Filter{Skills: []string{"Go"}})
		s.Require().NoError(err)
		s.Require().Len(exact, 1)
		s.Equal("go-upper", exact[0].Subpath)

		fold, err := discover.Select(skills, discover.Filter{Skills: []string{"PDF"}})
		s.Require().NoError(err)
		s.Require().Len(fold, 1)
		s.Equal("skills/pdf", fold[0].Subpath)
	})

	s.Run("plugin filter matches primary and secondary plugins", func() {
		got, err := discover.Select(skills, discover.Filter{Plugins: []string{"featured"}})
		s.Require().NoError(err)
		s.Require().Len(got, 1)
		s.Equal("go-upper", got[0].Subpath)
	})

	s.Run("subpath filter normalizes input", func() {
		got, err := discover.Select(skills, discover.Filter{Subpaths: []string{"./skills/xlsx/", "."}})
		s.Require().NoError(err)
		s.Require().Len(got, 2)
		s.Equal("skills/xlsx", got[0].Subpath)
		s.Equal(".", got[1].Subpath)
	})

	s.Run("combined filters deduplicate preserving order", func() {
		got, err := discover.Select(skills, discover.Filter{
			Skills:   []string{"xlsx"},
			Plugins:  []string{"document-skills"},
			Subpaths: []string{"./skills/pdf"},
		})
		s.Require().NoError(err)
		s.Require().Len(got, 2)
		s.Equal("xlsx", got[0].Name)
		s.Equal("pdf", got[1].Name)
	})

	s.Run("unknown filter values return descriptive error", func() {
		_, err := discover.Select(skills, discover.Filter{
			Skills:   []string{"pdf", "missing-skill"},
			Plugins:  []string{"missing-plugin"},
			Subpaths: []string{"missing/subpath"},
		})
		s.Require().Error(err)
		msg := err.Error()
		for _, wantSub := range []string{"missing-skill", "missing-plugin", "missing/subpath"} {
			s.Contains(msg, wantSub)
		}
	})
}
