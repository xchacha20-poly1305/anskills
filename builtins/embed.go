// Package builtins embeds the built-in skills shipped with anskills.
package builtins

import (
	"cmp"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed all:skills
var embeddedSkills embed.FS

// Skill describes an embedded built-in skill.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Content holds the full SKILL.md markdown document, including frontmatter.
	Content string `json:"-"`
}

// List returns all embedded built-in skills sorted by Name.
func List() ([]Skill, error) {
	entries, err := fs.ReadDir(embeddedSkills, "skills")
	if err != nil {
		return nil, fmt.Errorf("reading embedded skills directory: %w", err)
	}

	skills := make([]Skill, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		skill, err := loadSkillFromDir(entry.Name())
		if err != nil {
			return nil, err
		}
		skills = append(skills, skill)
	}

	slices.SortFunc(skills, func(a, b Skill) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return skills, nil
}

// Get returns the embedded built-in skill with the given name.
func Get(name string) (Skill, error) {
	if err := validateSkillName(name); err != nil {
		return Skill{}, err
	}
	return loadSkillFromDir(name)
}

// FS returns a filesystem rooted at skills/<name>.
func FS(name string) (fs.FS, error) {
	if err := validateSkillName(name); err != nil {
		return nil, err
	}
	root := path.Join("skills", name)
	info, err := fs.Stat(embeddedSkills, root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("builtin skill %q not found: %w", name, err)
		}
		return nil, fmt.Errorf("inspecting builtin skill %q: %w", name, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("builtin skill %q is not a directory", name)
	}
	sub, err := fs.Sub(embeddedSkills, root)
	if err != nil {
		return nil, fmt.Errorf("opening builtin skill %q filesystem: %w", name, err)
	}
	return sub, nil
}

// ExtractTo extracts all files of the embedded built-in skill name into dstDir.
// Existing contents in dstDir are replaced cleanly.
func ExtractTo(name, dstDir string) error {
	if strings.TrimSpace(dstDir) == "" {
		return errors.New("destination directory must not be empty")
	}
	subFS, err := FS(name)
	if err != nil {
		return err
	}

	dstDir = filepath.Clean(dstDir)
	parentDir := filepath.Dir(dstDir)
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return fmt.Errorf("creating parent directory for %s: %w", dstDir, err)
	}

	info, statErr := os.Lstat(dstDir)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("checking destination %s: %w", dstDir, statErr)
	}
	if statErr == nil && !info.IsDir() {
		return fmt.Errorf("destination %s exists and is not a directory", dstDir)
	}

	stageDir, err := os.MkdirTemp(parentDir, ".anskills-builtin-*")
	if err != nil {
		return fmt.Errorf("creating staging directory: %w", err)
	}
	defer func() {
		if stageDir != "" {
			_ = os.RemoveAll(stageDir)
		}
	}()

	if err := os.Chmod(stageDir, 0o755); err != nil {
		return fmt.Errorf("setting staging directory permissions: %w", err)
	}
	if err := writeFSToDir(subFS, stageDir); err != nil {
		return fmt.Errorf("extracting builtin skill %q: %w", name, err)
	}

	if errors.Is(statErr, os.ErrNotExist) {
		if err := os.Rename(stageDir, dstDir); err != nil {
			return fmt.Errorf("moving extracted skill to %s: %w", dstDir, err)
		}
		stageDir = ""
		return nil
	}

	backupDir := stageDir + ".bak"
	if err := os.Rename(dstDir, backupDir); err == nil {
		if err := os.Rename(stageDir, dstDir); err != nil {
			_ = os.Rename(backupDir, dstDir)
			return fmt.Errorf("moving extracted skill to %s: %w", dstDir, err)
		}
		stageDir = ""
		_ = os.RemoveAll(backupDir)
		return nil
	}

	// Fallback when dstDir itself cannot be renamed (for example, "." or a mount point).
	if err := clearDirContents(dstDir); err != nil {
		return fmt.Errorf("cleaning destination %s: %w", dstDir, err)
	}
	if err := writeFSToDir(subFS, dstDir); err != nil {
		return fmt.Errorf("writing builtin skill %q into %s: %w", name, dstDir, err)
	}
	return nil
}

func validateSkillName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || path.Clean(name) != name {
		return fmt.Errorf("invalid builtin skill name %q", name)
	}
	return nil
}

func loadSkillFromDir(dirName string) (Skill, error) {
	skillPath := path.Join("skills", dirName, "SKILL.md")
	raw, err := fs.ReadFile(embeddedSkills, skillPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Skill{}, fmt.Errorf("builtin skill %q not found: %w", dirName, err)
		}
		return Skill{}, fmt.Errorf("reading %s: %w", skillPath, err)
	}
	skill, err := parseSkillMarkdown(raw)
	if err != nil {
		return Skill{}, fmt.Errorf("parsing %s: %w", skillPath, err)
	}
	return skill, nil
}

func parseSkillMarkdown(raw []byte) (Skill, error) {
	normalized := strings.ReplaceAll(string(raw), "\r\n", "\n")
	normalized = strings.TrimPrefix(normalized, "\xef\xbb\xbf")

	const openFence = "---\n"
	if !strings.HasPrefix(normalized, openFence) {
		return Skill{}, errors.New("missing YAML frontmatter opening delimiter")
	}
	rest := normalized[len(openFence):]

	frontmatter, _, found := strings.Cut(rest, "\n---\n")
	if !found {
		if trimmed, ok := strings.CutSuffix(rest, "\n---"); ok {
			frontmatter = trimmed
			found = true
		}
	}
	if !found {
		return Skill{}, errors.New("missing YAML frontmatter closing delimiter")
	}

	var fm struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal([]byte(frontmatter), &fm); err != nil {
		return Skill{}, fmt.Errorf("unmarshaling YAML frontmatter: %w", err)
	}

	fm.Name = strings.TrimSpace(fm.Name)
	fm.Description = strings.TrimSpace(fm.Description)
	if fm.Name == "" {
		return Skill{}, errors.New("frontmatter name is required")
	}

	return Skill{
		Name:        fm.Name,
		Description: fm.Description,
		Content:     string(raw),
	}, nil
}

func writeFSToDir(srcFS fs.FS, dstDir string) error {
	return fs.WalkDir(srcFS, ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if rel == "." {
			return nil
		}

		targetPath := filepath.Join(dstDir, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(targetPath, 0o755)
		}

		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return err
		}
		return copyEmbeddedFile(srcFS, rel, targetPath)
	})
}

func copyEmbeddedFile(srcFS fs.FS, rel, dstPath string) error {
	src, err := srcFS.Open(rel)
	if err != nil {
		return err
	}
	defer src.Close()

	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}

	_, copyErr := io.Copy(dst, src)
	closeErr := dst.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func clearDirContents(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}
