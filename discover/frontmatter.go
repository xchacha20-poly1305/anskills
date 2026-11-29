// Package discover finds and parses SKILL.md skills and plugin/marketplace
// manifests inside a repository tree.
package discover

import (
	"bytes"
	"strings"

	"gopkg.in/yaml.v3"
)

// Frontmatter holds the YAML metadata extracted from the top of a SKILL.md file.
type Frontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

// ParseFrontmatter extracts and parses YAML frontmatter delimited by a leading
// "---" line and a closing "---" or "..." line.
//
// Files without frontmatter return a zero Frontmatter and a nil error.
func ParseFrontmatter(content []byte) (Frontmatter, error) {
	// Strip UTF-8 BOM if present, then normalize CRLF/CR to LF.
	content = bytes.TrimPrefix(content, []byte("\xef\xbb\xbf"))
	text := strings.ReplaceAll(string(content), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")

	firstLine, rest, hasRest := strings.Cut(text, "\n")
	if !hasRest || strings.TrimRight(firstLine, " \t") != "---" {
		return Frontmatter{}, nil
	}

	var yamlLines []string
	closed := false
	for line := range strings.SplitSeq(rest, "\n") {
		trimmed := strings.TrimRight(line, " \t")
		if trimmed == "---" || trimmed == "..." {
			closed = true
			break
		}
		yamlLines = append(yamlLines, line)
	}
	if !closed {
		return Frontmatter{}, nil
	}

	var frontmatter Frontmatter
	body := strings.Join(yamlLines, "\n")
	err := yaml.Unmarshal([]byte(body), &frontmatter)
	if err != nil {
		return Frontmatter{}, err
	}

	frontmatter.Name = strings.TrimSpace(frontmatter.Name)
	frontmatter.Description = strings.TrimSpace(frontmatter.Description)
	return frontmatter, nil
}
