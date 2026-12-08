// Package store manages canonical skill storage, content hashing, state/lockfile
// persistence, and skill installation, update, sync, and removal workflows.
package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// ExcludedNames lists file and directory basenames ignored during skill hashing
// and directory copying.
var ExcludedNames = map[string]bool{
	".git":           true,
	"__pycache__":    true,
	"__pypackages__": true,
	".claude-plugin": true,
	".codex-plugin":  true,
	".cursor-plugin": true,
	".grok-plugin":   true,
	".DS_Store":      true,
}

// IsExcluded reports whether name is excluded from skill contents.
func IsExcluded(name string) bool {
	return ExcludedNames[name]
}

type hashEntry struct {
	relPath  string
	realPath string
}

// HashDir computes a deterministic SHA-256 content hash of root formatted as
// "sha256:<hex>". Excluded files/directories and unsafe symlinks (broken,
// looping, or pointing outside root) are skipped. Non-binary files normalize
// CRLF line endings to LF before hashing.
func HashDir(root string) (string, error) {
	info, err := os.Stat(root)
	if err != nil {
		return "", fmt.Errorf("stat skill directory %s: %w", root, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("skill path %s is not a directory", root)
	}

	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolving skill directory %s: %w", root, err)
	}
	realRoot, err = filepath.Abs(realRoot)
	if err != nil {
		return "", fmt.Errorf("resolving absolute path for %s: %w", root, err)
	}

	ancestors := map[string]bool{realRoot: true}
	var entries []hashEntry
	if err := collectHashEntries(realRoot, realRoot, "", ancestors, &entries); err != nil {
		return "", err
	}

	slices.SortFunc(entries, func(a, b hashEntry) int {
		return strings.Compare(a.relPath, b.relPath)
	})

	hasher := sha256.New()
	for _, entry := range entries {
		data, err := os.ReadFile(entry.realPath)
		if err != nil {
			return "", fmt.Errorf("reading %s for hashing: %w", entry.relPath, err)
		}
		writeHashEntry(hasher, entry.relPath, data)
	}

	return "sha256:" + hex.EncodeToString(hasher.Sum(nil)), nil
}

// HashFS computes the same deterministic SHA-256 content hash as HashDir for
// an in-memory or embedded fs.FS. Excluded files/directories and non-regular
// entries are skipped, and non-binary files normalize CRLF line endings to LF.
func HashFS(srcFS fs.FS) (string, error) {
	if srcFS == nil {
		return "", errors.New("source filesystem must not be nil")
	}

	var relPaths []string
	err := fs.WalkDir(srcFS, ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == "." {
			return nil
		}
		if IsExcluded(d.Name()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("inspecting %s for hashing: %w", p, err)
		}
		if info.Mode().IsRegular() {
			relPaths = append(relPaths, p)
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("walking skill filesystem for hashing: %w", err)
	}

	slices.Sort(relPaths)

	hasher := sha256.New()
	for _, relPath := range relPaths {
		data, err := fs.ReadFile(srcFS, relPath)
		if err != nil {
			return "", fmt.Errorf("reading %s for hashing: %w", relPath, err)
		}
		writeHashEntry(hasher, relPath, data)
	}

	return "sha256:" + hex.EncodeToString(hasher.Sum(nil)), nil
}

func writeHashEntry(hasher hash.Hash, relPath string, data []byte) {
	if bytes.IndexByte(data, 0) < 0 {
		data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	}

	_, _ = hasher.Write([]byte(relPath))
	_, _ = hasher.Write([]byte{0})
	_, _ = hasher.Write([]byte(strconv.Itoa(len(data))))
	_, _ = hasher.Write([]byte{0})
	_, _ = hasher.Write(data)
}

func collectHashEntries(realRoot, currentDir, relPrefix string, ancestors map[string]bool, entries *[]hashEntry) error {
	dirEntries, err := os.ReadDir(currentDir)
	if err != nil {
		return fmt.Errorf("reading directory %s: %w", currentDir, err)
	}

	for _, entry := range dirEntries {
		name := entry.Name()
		if IsExcluded(name) {
			continue
		}

		relPath := name
		if relPrefix != "" {
			relPath = relPrefix + "/" + name
		}
		fullPath := filepath.Join(currentDir, name)

		if entry.Type()&os.ModeSymlink != 0 {
			resolved, loaded := resolveSymlinkWithinRoot(realRoot, fullPath)
			if !loaded {
				continue
			}
			targetInfo, err := os.Stat(resolved)
			if err != nil {
				continue
			}
			if targetInfo.IsDir() {
				if ancestors[resolved] {
					continue
				}
				ancestors[resolved] = true
				err := collectHashEntries(realRoot, resolved, relPath, ancestors, entries)
				delete(ancestors, resolved)
				if err != nil {
					return err
				}
				continue
			}
			if targetInfo.Mode().IsRegular() {
				*entries = append(*entries, hashEntry{
					relPath:  relPath,
					realPath: resolved,
				})
			}
			continue
		}

		if entry.IsDir() {
			resolved, err := filepath.EvalSymlinks(fullPath)
			if err != nil {
				return fmt.Errorf("resolving directory %s: %w", fullPath, err)
			}
			resolved, err = filepath.Abs(resolved)
			if err != nil {
				return fmt.Errorf("resolving absolute path %s: %w", fullPath, err)
			}
			if ancestors[resolved] {
				continue
			}
			ancestors[resolved] = true
			err = collectHashEntries(realRoot, resolved, relPath, ancestors, entries)
			delete(ancestors, resolved)
			if err != nil {
				return err
			}
			continue
		}

		if entry.Type().IsRegular() {
			*entries = append(*entries, hashEntry{
				relPath:  relPath,
				realPath: fullPath,
			})
		}
	}

	return nil
}

func resolveSymlinkWithinRoot(realRoot, linkPath string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(linkPath)
	if err != nil {
		return "", false
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(realRoot, resolved)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	if rel != "." {
		for seg := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
			if IsExcluded(seg) {
				return "", false
			}
		}
	}
	return resolved, true
}
