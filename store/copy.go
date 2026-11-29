package store

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// CopySkillDir copies the skill directory src into dst using atomic staging.
// Files and directories in ExcludedNames are skipped, executable bits on
// regular files are preserved, and symlinks resolving outside src are rejected.
func CopySkillDir(src, dst string) error {
	if strings.TrimSpace(src) == "" {
		return errors.New("source directory must not be empty")
	}
	if strings.TrimSpace(dst) == "" {
		return errors.New("destination directory must not be empty")
	}

	info, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("stat source directory %s: %w", src, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("source path %s is not a directory", src)
	}

	realSrc, err := filepath.EvalSymlinks(src)
	if err != nil {
		return fmt.Errorf("resolving source directory %s: %w", src, err)
	}
	realSrc, err = filepath.Abs(realSrc)
	if err != nil {
		return fmt.Errorf("resolving absolute path for %s: %w", src, err)
	}

	stageDir, cleanup, err := prepareStageDir(dst)
	if err != nil {
		return err
	}
	defer cleanup()

	ancestors := map[string]bool{realSrc: true}
	err = copyDirRecursive(realSrc, realSrc, stageDir, ancestors)
	if err != nil {
		return err
	}

	return commitStageDir(&stageDir, dst)
}

// CopyFromFS copies the contents of srcFS into dst using atomic staging.
// Entries in ExcludedNames are skipped and executable bits are preserved.
func CopyFromFS(srcFS fs.FS, dst string) error {
	if srcFS == nil {
		return errors.New("source filesystem must not be nil")
	}
	if strings.TrimSpace(dst) == "" {
		return errors.New("destination directory must not be empty")
	}

	stageDir, cleanup, err := prepareStageDir(dst)
	if err != nil {
		return err
	}
	defer cleanup()

	err = fs.WalkDir(srcFS, ".", func(p string, d fs.DirEntry, walkErr error) error {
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

		targetPath := filepath.Join(stageDir, filepath.FromSlash(p))
		if d.IsDir() {
			return os.MkdirAll(targetPath, 0o755)
		}

		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("inspecting %s: %w", p, err)
		}
		if !info.Mode().IsRegular() {
			return nil
		}

		err = os.MkdirAll(filepath.Dir(targetPath), 0o755)
		if err != nil {
			return fmt.Errorf("creating parent directory for %s: %w", targetPath, err)
		}

		in, err := srcFS.Open(p)
		if err != nil {
			return fmt.Errorf("opening %s: %w", p, err)
		}
		defer in.Close()

		return writeStreamToFile(in, targetPath, filePermFromMode(info.Mode()))
	})
	if err != nil {
		return fmt.Errorf("copying from filesystem to %s: %w", dst, err)
	}

	return commitStageDir(&stageDir, dst)
}

// EnsureSymlink ensures linkPath is a symlink pointing to target. If linkPath
// already exists and points elsewhere, it returns an error unless force is true.
func EnsureSymlink(target, linkPath string, force bool) error {
	if strings.TrimSpace(target) == "" {
		return errors.New("symlink target must not be empty")
	}
	if strings.TrimSpace(linkPath) == "" {
		return errors.New("symlink path must not be empty")
	}

	linkPath = filepath.Clean(linkPath)
	parentDir := filepath.Dir(linkPath)
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return fmt.Errorf("creating parent directory for %s: %w", linkPath, err)
	}

	info, err := os.Lstat(linkPath)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			existingTarget, readErr := os.Readlink(linkPath)
			if readErr == nil && filepath.Clean(existingTarget) == filepath.Clean(target) {
				return nil
			}
		}
		if !force {
			return fmt.Errorf("target path %s already exists (pass --force to overwrite)", linkPath)
		}
		if err := os.RemoveAll(linkPath); err != nil {
			return fmt.Errorf("removing existing path %s: %w", linkPath, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspecting target path %s: %w", linkPath, err)
	}

	if err := os.Symlink(target, linkPath); err != nil {
		return fmt.Errorf("creating symlink %s -> %s: %w", linkPath, target, err)
	}
	return nil
}

func prepareStageDir(dst string) (string, func(), error) {
	cleanDst := filepath.Clean(dst)
	parentDir := filepath.Dir(cleanDst)
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return "", nil, fmt.Errorf("creating parent directory for %s: %w", cleanDst, err)
	}

	stageDir, err := os.MkdirTemp(parentDir, ".anskills-stage-*")
	if err != nil {
		return "", nil, fmt.Errorf("creating staging directory for %s: %w", cleanDst, err)
	}
	if err := os.Chmod(stageDir, 0o755); err != nil {
		_ = os.RemoveAll(stageDir)
		return "", nil, fmt.Errorf("setting permissions on staging directory %s: %w", stageDir, err)
	}

	cleanup := func() {
		if stageDir != "" {
			_ = os.RemoveAll(stageDir)
		}
	}
	return stageDir, cleanup, nil
}

func commitStageDir(stageDirPtr *string, dst string) error {
	stageDir := *stageDirPtr
	cleanDst := filepath.Clean(dst)

	_, statErr := os.Lstat(cleanDst)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("checking destination %s: %w", cleanDst, statErr)
	}

	if errors.Is(statErr, os.ErrNotExist) {
		if err := os.Rename(stageDir, cleanDst); err != nil {
			return fmt.Errorf("moving staged directory to %s: %w", cleanDst, err)
		}
		*stageDirPtr = ""
		return nil
	}

	backupDir := stageDir + ".bak"
	if err := os.Rename(cleanDst, backupDir); err != nil {
		return fmt.Errorf("backing up existing destination %s: %w", cleanDst, err)
	}
	if err := os.Rename(stageDir, cleanDst); err != nil {
		if rbErr := os.Rename(backupDir, cleanDst); rbErr != nil {
			return fmt.Errorf("moving staged directory to %s: %w (rollback also failed: %v)", cleanDst, err, rbErr)
		}
		return fmt.Errorf("moving staged directory to %s: %w", cleanDst, err)
	}
	*stageDirPtr = ""
	_ = os.RemoveAll(backupDir)
	return nil
}

func copyDirRecursive(realRoot, srcDir, dstDir string, ancestors map[string]bool) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return fmt.Errorf("reading directory %s: %w", srcDir, err)
	}

	for _, entry := range entries {
		name := entry.Name()
		if IsExcluded(name) {
			continue
		}

		srcPath := filepath.Join(srcDir, name)
		dstPath := filepath.Join(dstDir, name)

		if entry.Type()&os.ModeSymlink != 0 {
			resolved, err := resolveAndVerifyCopySymlink(realRoot, srcPath)
			if err != nil {
				return err
			}
			targetInfo, err := os.Stat(resolved)
			if err != nil {
				return fmt.Errorf("stat symlink target %s: %w", srcPath, err)
			}
			if targetInfo.IsDir() {
				if ancestors[resolved] {
					return fmt.Errorf("symlink loop detected at %s", srcPath)
				}
				if err := os.MkdirAll(dstPath, 0o755); err != nil {
					return fmt.Errorf("creating directory %s: %w", dstPath, err)
				}
				ancestors[resolved] = true
				err := copyDirRecursive(realRoot, resolved, dstPath, ancestors)
				delete(ancestors, resolved)
				if err != nil {
					return err
				}
				continue
			}
			if targetInfo.Mode().IsRegular() {
				if err := copyFile(resolved, dstPath, filePermFromMode(targetInfo.Mode())); err != nil {
					return err
				}
			}
			continue
		}

		if entry.IsDir() {
			resolved, err := filepath.EvalSymlinks(srcPath)
			if err != nil {
				return fmt.Errorf("resolving directory %s: %w", srcPath, err)
			}
			resolved, err = filepath.Abs(resolved)
			if err != nil {
				return fmt.Errorf("resolving absolute path %s: %w", srcPath, err)
			}
			if ancestors[resolved] {
				return fmt.Errorf("directory cycle detected at %s", srcPath)
			}
			if err := os.MkdirAll(dstPath, 0o755); err != nil {
				return fmt.Errorf("creating directory %s: %w", dstPath, err)
			}
			ancestors[resolved] = true
			err = copyDirRecursive(realRoot, resolved, dstPath, ancestors)
			delete(ancestors, resolved)
			if err != nil {
				return err
			}
			continue
		}

		if entry.Type().IsRegular() {
			info, err := entry.Info()
			if err != nil {
				return fmt.Errorf("inspecting file %s: %w", srcPath, err)
			}
			if err := copyFile(srcPath, dstPath, filePermFromMode(info.Mode())); err != nil {
				return err
			}
		}
	}

	return nil
}

func resolveAndVerifyCopySymlink(realRoot, linkPath string) (string, error) {
	resolved, err := filepath.EvalSymlinks(linkPath)
	if err != nil {
		return "", fmt.Errorf("resolving symlink %s: %w", linkPath, err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", fmt.Errorf("resolving absolute symlink target %s: %w", linkPath, err)
	}
	rel, err := filepath.Rel(realRoot, resolved)
	if err != nil {
		return "", fmt.Errorf("checking symlink target %s: %w", linkPath, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("symlink %s resolves outside source directory", linkPath)
	}
	return resolved, nil
}

func filePermFromMode(mode fs.FileMode) fs.FileMode {
	if mode&0o111 != 0 {
		return 0o755
	}
	return 0o644
}

func copyFile(srcPath, dstPath string, perm fs.FileMode) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("opening source file %s: %w", srcPath, err)
	}
	defer in.Close()

	return writeStreamToFile(in, dstPath, perm)
}

func writeStreamToFile(r io.Reader, dstPath string, perm fs.FileMode) error {
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return fmt.Errorf("creating destination file %s: %w", dstPath, err)
	}
	if _, err := io.Copy(out, r); err != nil {
		_ = out.Close()
		return fmt.Errorf("writing destination file %s: %w", dstPath, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("closing destination file %s: %w", dstPath, err)
	}
	return nil
}
