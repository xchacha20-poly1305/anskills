package source

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// RepoSession represents a temporary shallow/partial Git clone (or a direct
// read-only handle to a local non-Git directory) used to inspect trees, read
// selected files, and sparsely check out skill folders.
type RepoSession struct {
	dir             string
	headCommit      string
	resolvedRef     string
	resolvedRefKind RefKind
	verbose         io.Writer
	isLocalDir      bool
}

// ResolveLocalDir reports whether cloneURL refers to an existing local
// filesystem directory that is not a Git repository (neither a working tree
// containing .git nor a bare repository with HEAD and objects/).
func ResolveLocalDir(cloneURL string) (string, bool) {
	dir, ok := localPathFromCloneURL(cloneURL)
	if !ok {
		return "", false
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", false
	}
	if isGitRepoDir(dir) {
		return "", false
	}
	return dir, true
}

func localPathFromCloneURL(cloneURL string) (string, bool) {
	if cloneURL == "" {
		return "", false
	}
	if strings.HasPrefix(cloneURL, "file://") {
		u, err := url.Parse(cloneURL)
		if err != nil || (u.Host != "" && u.Host != "localhost") || u.Path == "" {
			return "", false
		}
		return filepath.Clean(filepath.FromSlash(u.Path)), true
	}
	if strings.Contains(cloneURL, "://") || isSCPStyle(cloneURL) {
		return "", false
	}
	return filepath.Clean(cloneURL), true
}

func isGitRepoDir(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return true
	}
	headInfo, headErr := os.Stat(filepath.Join(dir, "HEAD"))
	if headErr != nil || headInfo.IsDir() {
		return false
	}
	objInfo, objErr := os.Stat(filepath.Join(dir, "objects"))
	return objErr == nil && objInfo.IsDir()
}

// OpenRepo prepares a temporary Git working directory for spec without checking
// out working tree files yet, or opens a local non-Git directory directly.
// Callers must call Close when done.
func OpenRepo(ctx context.Context, spec Spec, verbose io.Writer) (*RepoSession, error) {
	if spec.CloneURL == "" {
		return nil, errors.New("empty clone URL")
	}

	if localDir, ok := ResolveLocalDir(spec.CloneURL); ok {
		if spec.Ref != "" {
			return nil, fmt.Errorf("local directory %s is not a git repository; cannot resolve ref %q", localDir, spec.Ref)
		}
		return &RepoSession{
			dir:        localDir,
			verbose:    verbose,
			isLocalDir: true,
		}, nil
	}

	var (
		resolvedRef     = spec.Ref
		resolvedRefKind = spec.RefKind
	)
	if spec.Ref != "" && spec.RefKind != RefCommit {
		_, kind, rRef, err := ResolveRemoteRef(ctx, spec.CloneURL, spec.Ref)
		if err != nil {
			return nil, err
		}
		resolvedRef = rRef
		resolvedRefKind = kind
	}

	tmpDir, err := os.MkdirTemp("", "anskills-repo-*")
	if err != nil {
		return nil, fmt.Errorf("creating temp repo dir: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	if spec.RefKind == RefCommit {
		if err := initAndFetchCommit(ctx, tmpDir, spec.CloneURL, spec.Ref, verbose); err != nil {
			return nil, err
		}
	} else {
		if err := cloneRepo(ctx, tmpDir, spec.CloneURL, spec.Ref, verbose); err != nil {
			return nil, err
		}
	}

	headOut, err := runGitOutput(ctx, tmpDir, nil, verbose, "rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("resolving HEAD commit: %w", err)
	}
	headCommit := strings.TrimSpace(string(headOut))

	if spec.RefKind == RefCommit {
		resolvedRef = headCommit
		resolvedRefKind = RefCommit
	} else if spec.Ref == "" {
		branchOut, err := runGitOutput(ctx, tmpDir, nil, nil, "symbolic-ref", "--short", "HEAD")
		if err == nil {
			if branch := strings.TrimSpace(string(branchOut)); branch != "" {
				resolvedRef = branch
				resolvedRefKind = RefBranch
			} else {
				resolvedRef = ""
				resolvedRefKind = RefDefault
			}
		} else {
			resolvedRef = ""
			resolvedRefKind = RefDefault
		}
	}

	cleanup = false
	return &RepoSession{
		dir:             tmpDir,
		headCommit:      headCommit,
		resolvedRef:     resolvedRef,
		resolvedRefKind: resolvedRefKind,
		verbose:         verbose,
	}, nil
}

// Close deletes the temporary repository directory. For local non-Git directory
// sessions, Close only clears the handle without deleting any user files.
// It is safe to call more than once.
func (s *RepoSession) Close() error {
	if s == nil || s.dir == "" {
		return nil
	}
	dir := s.dir
	s.dir = ""
	if s.isLocalDir {
		return nil
	}
	return os.RemoveAll(dir)
}

// IsLocalDir reports whether this session reads directly from a local non-Git directory.
func (s *RepoSession) IsLocalDir() bool {
	return s != nil && s.isLocalDir
}

// Dir returns the path to the temporary repository directory.
func (s *RepoSession) Dir() string {
	return s.dir
}

// HeadCommit returns the full commit SHA of HEAD.
func (s *RepoSession) HeadCommit() string {
	return s.headCommit
}

// ResolvedRef returns the resolved reference name (or commit SHA) and its kind.
func (s *RepoSession) ResolvedRef() (string, RefKind) {
	return s.resolvedRef, s.resolvedRefKind
}

// ListTree lists all file paths at HEAD using NUL-delimited Git output, or
// walks the directory directly for local non-Git directory sessions.
func (s *RepoSession) ListTree(ctx context.Context) ([]string, error) {
	if s.isLocalDir {
		if s.dir == "" {
			return nil, errors.New("repository session is closed")
		}
		files, err := listDirTree(ctx, s.dir)
		if err != nil {
			return nil, fmt.Errorf("listing local directory %s: %w", s.dir, err)
		}
		return files, nil
	}

	out, err := runGitOutput(ctx, s.dir, nil, s.verbose, "ls-tree", "-r", "--name-only", "-z", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("listing repository tree: %w", err)
	}

	parts := bytes.Split(out, []byte{0})
	files := make([]string, 0, len(parts))
	for _, part := range parts {
		if len(part) == 0 {
			continue
		}
		files = append(files, string(part))
	}
	return files, nil
}

// ReadFiles reads the contents of the requested repository-relative paths at HEAD.
// On partial (blobless) clones with multiple paths, it batches blob retrieval in a
// single sparse-checkout prefetch before reading via git cat-file --batch.
// Missing paths are omitted from the map.
func (s *RepoSession) ReadFiles(ctx context.Context, paths []string) (map[string][]byte, error) {
	result := make(map[string][]byte)
	if len(paths) == 0 {
		return result, nil
	}

	if s.isLocalDir {
		if s.dir == "" {
			return nil, errors.New("repository session is closed")
		}
		return readDirFiles(ctx, s.dir, paths, true)
	}

	var stdinBuf bytes.Buffer
	cleanPaths := make([]string, 0, len(paths))
	for _, path := range paths {
		if strings.ContainsAny(path, "\n\r\x00") {
			return nil, fmt.Errorf("invalid path %q for git cat-file", path)
		}
		reqPath := strings.TrimPrefix(path, "/")
		cleanPaths = append(cleanPaths, reqPath)
		stdinBuf.WriteString("HEAD:")
		stdinBuf.WriteString(reqPath)
		stdinBuf.WriteByte('\n')
	}

	if len(cleanPaths) > 1 {
		s.prefetchBlobs(ctx, cleanPaths)
	}

	cmd := newGitCmd(ctx, s.dir, "cat-file", "--batch")
	cmd.Stdin = bytes.NewReader(stdinBuf.Bytes())

	var stderrBuf bytes.Buffer
	if s.verbose != nil {
		cmd.Stderr = io.MultiWriter(&stderrBuf, s.verbose)
	} else {
		cmd.Stderr = &stderrBuf
	}

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("creating cat-file stdout pipe: %w", err)
	}
	err = cmd.Start()
	if err != nil {
		return nil, fmt.Errorf("starting git cat-file: %w", err)
	}

	reader := bufio.NewReader(stdoutPipe)
	var parseErr error
	for _, origPath := range paths {
		header, err := reader.ReadString('\n')
		if err != nil {
			parseErr = fmt.Errorf("reading cat-file header for %q: %w", origPath, err)
			break
		}
		header = strings.TrimSuffix(header, "\n")

		if strings.HasSuffix(header, " missing") {
			continue
		}

		fields := strings.Fields(header)
		if len(fields) != 3 {
			parseErr = fmt.Errorf("unexpected cat-file header %q", header)
			break
		}
		objType := fields[1]
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 {
			parseErr = fmt.Errorf("invalid cat-file size in header %q", header)
			break
		}

		data := make([]byte, size)
		_, err = io.ReadFull(reader, data)
		if err != nil {
			parseErr = fmt.Errorf("reading cat-file payload for %q: %w", origPath, err)
			break
		}
		b, err := reader.ReadByte()
		if err != nil || b != '\n' {
			parseErr = fmt.Errorf("expected trailing newline after %q payload", origPath)
			break
		}

		if objType == "blob" {
			result[origPath] = data
		}
	}

	waitErr := cmd.Wait()
	if parseErr != nil {
		if waitErr != nil {
			return nil, fmt.Errorf("%w (git stderr: %s)", parseErr, strings.TrimSpace(stderrBuf.String()))
		}
		return nil, parseErr
	}
	if waitErr != nil {
		return nil, fmt.Errorf("git cat-file failed: %w: %s", waitErr, strings.TrimSpace(stderrBuf.String()))
	}

	return result, nil
}

// prefetchBlobs issues a single batched sparse-checkout fetch for the requested
// file paths so partial (blobless) clones fetch all metadata blobs in one pack
// instead of making one promisor network roundtrip per file during cat-file.
// Errors are intentionally ignored because cat-file remains the authoritative reader.
func (s *RepoSession) prefetchBlobs(ctx context.Context, paths []string) {
	var patterns strings.Builder
	seen := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		if path == "" {
			continue
		}
		if _, loaded := seen[path]; loaded {
			continue
		}
		seen[path] = struct{}{}
		patterns.WriteByte('/')
		patterns.WriteString(escapeSparsePattern(path))
		patterns.WriteByte('\n')
	}
	if patterns.Len() == 0 {
		return
	}
	if _, err := runGitOutput(ctx, s.dir, nil, s.verbose, "sparse-checkout", "init", "--no-cone"); err != nil {
		return
	}
	if _, err := runGitOutput(ctx, s.dir, strings.NewReader(patterns.String()), s.verbose, "sparse-checkout", "set", "--no-cone", "--stdin"); err != nil {
		return
	}
	_, _ = runGitOutput(ctx, s.dir, nil, s.verbose, "checkout", "-f", "HEAD")
}

func escapeSparsePattern(p string) string {
	var builder strings.Builder
	builder.Grow(len(p))
	for i := range len(p) {
		switch p[i] {
		case '\\', '*', '?', '[', ']', '#', '!':
			builder.WriteByte('\\')
		}
		builder.WriteByte(p[i])
	}
	return builder.String()
}

// CheckoutSubdirs sparsely checks out only the specified repository-relative
// subdirectories into the session working tree. Passing "" or "." checks out
// the full repository.
func (s *RepoSession) CheckoutSubdirs(ctx context.Context, dirs []string) error {
	if len(dirs) == 0 {
		return nil
	}
	if s.isLocalDir {
		for _, dir := range dirs {
			if _, err := cleanSubpath(dir); err != nil {
				return err
			}
		}
		return nil
	}

	checkoutAll := false
	seen := make(map[string]struct{}, len(dirs))
	patterns := make([]string, 0, len(dirs))

	for _, dir := range dirs {
		cleaned, err := cleanSubpath(dir)
		if err != nil {
			return err
		}
		if cleaned == "" {
			checkoutAll = true
			break
		}
		if _, loaded := seen[cleaned]; !loaded {
			seen[cleaned] = struct{}{}
			patterns = append(patterns, "/"+cleaned+"/")
		}
	}

	if checkoutAll {
		// Disable sparse-checkout if it was enabled on an earlier call.
		cfgOut, err := runGitOutput(ctx, s.dir, nil, nil, "config", "--get", "core.sparseCheckout")
		if err == nil && strings.TrimSpace(string(cfgOut)) == "true" {
			_, err := runGitOutput(ctx, s.dir, nil, s.verbose, "sparse-checkout", "disable")
			if err != nil {
				return fmt.Errorf("disabling sparse-checkout: %w", err)
			}
		}
		_, err = runGitOutput(ctx, s.dir, nil, s.verbose, "checkout", "-f", "HEAD", "--", ".")
		if err != nil {
			return fmt.Errorf("checking out full repository: %w", err)
		}
		return nil
	}

	_, err := runGitOutput(ctx, s.dir, nil, s.verbose, "sparse-checkout", "init", "--no-cone")
	if err != nil {
		return fmt.Errorf("initializing sparse-checkout: %w", err)
	}

	stdin := strings.Join(patterns, "\n") + "\n"
	_, err = runGitOutput(ctx, s.dir, strings.NewReader(stdin), s.verbose, "sparse-checkout", "set", "--no-cone", "--stdin")
	if err != nil {
		return fmt.Errorf("setting sparse-checkout paths: %w", err)
	}

	_, err = runGitOutput(ctx, s.dir, nil, s.verbose, "checkout", "-f", "HEAD")
	if err != nil {
		return fmt.Errorf("checking out sparse subdirs: %w", err)
	}
	return nil
}

// ResolveRemoteRef queries the remote repository without cloning to resolve
// ref (or HEAD when ref is empty) to a commit SHA, RefKind, and reference name.
func ResolveRemoteRef(ctx context.Context, cloneURL, ref string) (commit string, kind RefKind, resolvedRef string, err error) {
	if cloneURL == "" {
		return "", "", "", errors.New("empty clone URL")
	}

	args := []string{"ls-remote", "--symref", cloneURL, "HEAD"}
	if ref != "" {
		args = append(args, "refs/heads/"+ref, "refs/tags/"+ref, "refs/tags/"+ref+"^{}")
	}

	out, err := runGitOutput(ctx, "", nil, nil, args...)
	if err != nil {
		return "", "", "", fmt.Errorf("resolving remote ref %q: %w", ref, err)
	}

	var (
		headSymref      string
		headCommit      string
		branchCommit    string
		tagCommit       string
		peeledTagCommit string
	)

	for line := range strings.SplitSeq(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		left, right, cut := strings.Cut(line, "\t")
		if !cut {
			continue
		}

		if symTarget, isSym := strings.CutPrefix(left, "ref: "); isSym && right == "HEAD" {
			if branch, cut := strings.CutPrefix(symTarget, "refs/heads/"); cut {
				headSymref = branch
			}
			continue
		}

		switch right {
		case "HEAD":
			headCommit = left
		case "refs/heads/" + ref:
			branchCommit = left
		case "refs/tags/" + ref:
			tagCommit = left
		case "refs/tags/" + ref + "^{}":
			peeledTagCommit = left
		}
	}

	if ref == "" {
		if headCommit == "" {
			return "", "", "", fmt.Errorf("remote repository %s has no HEAD", cloneURL)
		}
		if headSymref != "" {
			return headCommit, RefBranch, headSymref, nil
		}
		return headCommit, RefDefault, "", nil
	}

	if branchCommit != "" {
		return branchCommit, RefBranch, ref, nil
	}
	if peeledTagCommit != "" {
		return peeledTagCommit, RefTag, ref, nil
	}
	if tagCommit != "" {
		return tagCommit, RefTag, ref, nil
	}

	if IsCommitSHA(ref) {
		lower := strings.ToLower(ref)
		if headCommit != "" && strings.HasPrefix(headCommit, lower) {
			return headCommit, RefCommit, headCommit, nil
		}
		return lower, RefCommit, lower, nil
	}

	return "", "", "", fmt.Errorf("ref %q not found in %s", ref, cloneURL)
}

func cloneRepo(ctx context.Context, tmpDir, cloneURL, ref string, verbose io.Writer) error {
	type cloneAttempt struct {
		filter bool
		depth  bool
	}
	attempts := []cloneAttempt{
		{filter: true, depth: true},
		{filter: false, depth: true},
		{filter: true, depth: false},
		{filter: false, depth: false},
	}

	var lastErr error
	for i, attempt := range attempts {
		if i > 0 {
			if err := clearDir(tmpDir); err != nil {
				return err
			}
		}

		args := []string{"clone", "--no-checkout"}
		if attempt.filter {
			args = append(args, "--filter=blob:none")
		}
		if attempt.depth {
			args = append(args, "--depth=1")
		}
		if ref != "" {
			args = append(args, "--branch", ref)
		}
		args = append(args, cloneURL, tmpDir)

		_, err := runGitOutput(ctx, "", nil, verbose, args...)
		if err == nil {
			return nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}

	return fmt.Errorf("cloning %s: %w", cloneURL, lastErr)
}

func initAndFetchCommit(ctx context.Context, tmpDir, cloneURL, commitSHA string, verbose io.Writer) error {
	_, err := runGitOutput(ctx, "", nil, verbose, "init", tmpDir)
	if err != nil {
		return fmt.Errorf("initializing temp repo: %w", err)
	}
	_, err = runGitOutput(ctx, tmpDir, nil, verbose, "remote", "add", "origin", cloneURL)
	if err != nil {
		return fmt.Errorf("adding origin remote: %w", err)
	}

	directAttempts := [][]string{
		{"fetch", "--filter=blob:none", "--depth=1", "origin", commitSHA},
		{"fetch", "--depth=1", "origin", commitSHA},
		{"fetch", "origin", commitSHA},
	}

	targetRef := ""
	var lastErr error
	for _, args := range directAttempts {
		if _, err := runGitOutput(ctx, tmpDir, nil, verbose, args...); err == nil {
			targetRef = "FETCH_HEAD"
			break
		} else {
			lastErr = err
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
	}

	// Some remotes disallow fetching unadvertised commits or short SHAs directly;
	// fall back to fetching advertised refs and resolving the commit locally.
	if targetRef == "" {
		fullAttempts := [][]string{
			{"fetch", "--filter=blob:none", "origin"},
			{"fetch", "origin"},
		}
		fetched := false
		for _, args := range fullAttempts {
			if _, err := runGitOutput(ctx, tmpDir, nil, verbose, args...); err == nil {
				fetched = true
				break
			} else {
				lastErr = err
				if ctx.Err() != nil {
					return ctx.Err()
				}
			}
		}
		if fetched {
			revOut, err := runGitOutput(ctx, tmpDir, nil, verbose, "rev-parse", "--verify", commitSHA+"^{commit}")
			if err != nil {
				return fmt.Errorf("resolving commit %s: %w", commitSHA, err)
			}
			targetRef = strings.TrimSpace(string(revOut))
		}
	}

	if targetRef == "" {
		return fmt.Errorf("fetching commit %s from %s: %w", commitSHA, cloneURL, lastErr)
	}

	if _, err := runGitOutput(ctx, tmpDir, nil, verbose, "update-ref", "--no-deref", "HEAD", targetRef); err != nil {
		return fmt.Errorf("updating HEAD to %s: %w", commitSHA, err)
	}
	return nil
}

func clearDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("reading directory %s: %w", dir, err)
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			return fmt.Errorf("cleaning directory %s: %w", dir, err)
		}
	}
	return nil
}

func newGitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	fullArgs := make([]string, 0, len(args)+4)
	if dir != "" {
		fullArgs = append(fullArgs, "-C", dir)
	}
	fullArgs = append(fullArgs, "-c", "advice.detachedHead=false")
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	// Preserve user environment (including SSH_AUTH_SOCK, GIT_ASKPASS, HOME)
	// while forcing consistent C locale messages.
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	return cmd
}

func runGitOutput(ctx context.Context, dir string, stdin io.Reader, verbose io.Writer, args ...string) ([]byte, error) {
	cmd := newGitCmd(ctx, dir, args...)
	cmd.Stdin = stdin

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	if verbose != nil {
		cmd.Stderr = io.MultiWriter(&stderrBuf, verbose)
	} else {
		cmd.Stderr = &stderrBuf
	}

	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(stderrBuf.String())
		if errMsg != "" {
			return nil, fmt.Errorf("git %s: %w: %s", args[0], err, errMsg)
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdoutBuf.Bytes(), nil
}
