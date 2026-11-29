// Package source parses skill repository source specifications and interacts
// with remote or local Git repositories.
package source

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// RefKind classifies the resolved or requested Git reference type.
type RefKind string

const (
	RefDefault RefKind = ""
	RefBranch  RefKind = "branch"
	RefTag     RefKind = "tag"
	RefCommit  RefKind = "commit"
)

// Provider defines HTTPS and SSH clone URL templates for a Git hosting provider.
// Each template accepts a single %s placeholder for the owner/repo path.
type Provider struct {
	HTTPSURL string
	SSHURL   string
}

// ParseOptions configures how source strings are parsed into a Spec.
type ParseOptions struct {
	DefaultProvider  string
	ExplicitProvider string
	Protocol         string
	Ref              string
	Providers        map[string]Provider
}

// Spec describes a parsed skill source ready for Git operations.
type Spec struct {
	Provider string  `json:"provider"`
	Repo     string  `json:"repo"`
	CloneURL string  `json:"clone_url"`
	Subpath  string  `json:"subpath,omitempty"`
	Ref      string  `json:"ref,omitempty"`
	RefKind  RefKind `json:"ref_kind,omitempty"`
	IsLocal  bool    `json:"is_local,omitempty"`
}

// DefaultProviders returns the built-in hosting provider URL templates.
func DefaultProviders() map[string]Provider {
	return map[string]Provider{
		"github": {
			HTTPSURL: "https://github.com/%s.git",
			SSHURL:   "git@github.com:%s.git",
		},
		"gitlab": {
			HTTPSURL: "https://gitlab.com/%s.git",
			SSHURL:   "git@gitlab.com:%s.git",
		},
		"gitea": {
			HTTPSURL: "https://gitea.com/%s.git",
			SSHURL:   "git@gitea.com:%s.git",
		},
	}
}

// IsCommitSHA reports whether s is a 7-to-40 character hexadecimal commit SHA.
func IsCommitSHA(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isLowerHex := c >= 'a' && c <= 'f'
		isUpperHex := c >= 'A' && c <= 'F'
		if !isDigit && !isLowerHex && !isUpperHex {
			return false
		}
	}
	return true
}

// Parse parses a skill source specification into a normalized Spec.
func Parse(raw string, opts ParseOptions) (Spec, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Spec{}, errors.New("empty source specification")
	}

	providers := mergeProviders(opts.Providers)

	var (
		spec Spec
		err  error
	)

	switch {
	case isLocalInput(raw):
		spec, err = parseLocal(raw)
	case strings.Contains(raw, "://"):
		spec, err = parseURL(raw, providers)
	case isSCPStyle(raw):
		spec, err = parseSCP(raw, providers)
	default:
		spec, err = parseShorthand(raw, opts, providers)
	}
	if err != nil {
		return Spec{}, err
	}

	if opts.Ref != "" {
		spec.Ref = opts.Ref
	}

	switch {
	case spec.Ref == "":
		spec.RefKind = RefDefault
	case IsCommitSHA(spec.Ref):
		spec.Ref = strings.ToLower(spec.Ref)
		spec.RefKind = RefCommit
	default:
		spec.RefKind = RefBranch
	}

	return spec, nil
}

func mergeProviders(custom map[string]Provider) map[string]Provider {
	merged := DefaultProviders()
	maps.Copy(merged, custom)
	return merged
}

func isLocalInput(raw string) bool {
	return raw == "." ||
		raw == ".." ||
		raw == "~" ||
		strings.HasPrefix(raw, "./") ||
		strings.HasPrefix(raw, "../") ||
		strings.HasPrefix(raw, "/") ||
		strings.HasPrefix(raw, "~/") ||
		strings.HasPrefix(raw, "file://")
}

func parseLocal(raw string) (Spec, error) {
	if strings.HasPrefix(raw, "file://") {
		return parseLocalFileURL(raw)
	}

	rawPath, ref, err := splitLocalRef(raw)
	if err != nil {
		return Spec{}, err
	}

	expanded, err := expandHome(rawPath)
	if err != nil {
		return Spec{}, err
	}

	cleaned := filepath.Clean(expanded)
	repo := localRepoName(cleaned)
	return Spec{
		Provider: "local",
		Repo:     repo,
		CloneURL: cleaned,
		Ref:      ref,
		IsLocal:  true,
	}, nil
}

func parseLocalFileURL(raw string) (Spec, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Spec{}, fmt.Errorf("invalid file URL %q: %w", raw, err)
	}
	if u.Host != "" && u.Host != "localhost" {
		return Spec{}, fmt.Errorf("unsupported host %q in file URL", u.Host)
	}

	urlPath := u.Path
	cleanedURLPath, ref, err := splitLocalPathRef(urlPath, false)
	if err != nil {
		return Spec{}, err
	}

	cleanedPath := path.Clean(cleanedURLPath)
	if cleanedPath == "." || cleanedPath == "" {
		return Spec{}, fmt.Errorf("empty path in file URL %q", raw)
	}

	return Spec{
		Provider: "local",
		Repo:     localRepoName(cleanedPath),
		CloneURL: "file://" + cleanedPath,
		Ref:      ref,
		IsLocal:  true,
	}, nil
}

func splitLocalRef(raw string) (string, string, error) {
	return splitLocalPathRef(raw, true)
}

func splitLocalPathRef(p string, allowHome bool) (string, string, error) {
	checkExists := func(candidate string) bool {
		if allowHome {
			expanded, err := expandHome(candidate)
			if err != nil {
				return false
			}
			candidate = expanded
		}
		_, err := os.Stat(candidate)
		return err == nil
	}

	if checkExists(p) {
		return p, "", nil
	}

	// Scan '@' from right to left so refs containing '/' (e.g., feat/branch)
	// are recognized when the prefix path exists on disk.
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] != '@' {
			continue
		}
		prefix := p[:i]
		ref := p[i+1:]
		if prefix != "" && checkExists(prefix) {
			if ref == "" {
				return "", "", fmt.Errorf("empty ref after '@' in %q", p)
			}
			return prefix, ref, nil
		}
	}

	return splitLastSegmentRef(p)
}

func splitLastSegmentRef(p string) (string, string, error) {
	slashIndex := strings.LastIndex(p, "/")
	atIndex := strings.LastIndex(p, "@")
	if atIndex > slashIndex {
		ref := p[atIndex+1:]
		if ref == "" {
			return "", "", fmt.Errorf("empty ref after '@' in %q", p)
		}
		return p[:atIndex], ref, nil
	}
	return p, "", nil
}

func expandHome(p string) (string, error) {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home directory: %w", err)
	}
	if p == "~" {
		return home, nil
	}
	return filepath.Join(home, p[2:]), nil
}

func localRepoName(cleaned string) string {
	base := filepath.Base(cleaned)
	if base == "." || base == "/" || base == "" {
		return cleaned
	}
	trimmed := strings.TrimSuffix(base, ".git")
	if trimmed == "" {
		return base
	}
	return trimmed
}

func isSCPStyle(raw string) bool {
	if strings.Contains(raw, "://") {
		return false
	}
	userAtHost, _, hasColon := strings.Cut(raw, ":")
	if !hasColon {
		return false
	}
	if strings.Contains(userAtHost, "/") {
		return false
	}
	user, host, hasAt := strings.Cut(userAtHost, "@")
	return hasAt && user != "" && host != ""
}

func parseSCP(raw string, providers map[string]Provider) (Spec, error) {
	userAtHost, repoPart, _ := strings.Cut(raw, ":")
	_, host, _ := strings.Cut(userAtHost, "@")
	if repoPart == "" {
		return Spec{}, fmt.Errorf("missing repository path in %q", raw)
	}

	repoPath, ref, err := splitRef(repoPart)
	if err != nil {
		return Spec{}, err
	}

	repoPath = strings.Trim(repoPath, "/")
	repo, err := validateRepoPath(repoPath)
	if err != nil {
		return Spec{}, fmt.Errorf("invalid SCP repository %q: %w", raw, err)
	}

	return Spec{
		Provider: providerFromHost(host, providers),
		Repo:     repo,
		CloneURL: userAtHost + ":" + repoPath,
		Ref:      ref,
	}, nil
}

func parseURL(raw string, providers map[string]Provider) (Spec, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Spec{}, fmt.Errorf("invalid URL %q: %w", raw, err)
	}
	switch u.Scheme {
	case "https", "http", "ssh":
	default:
		return Spec{}, fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return Spec{}, fmt.Errorf("missing host in URL %q", raw)
	}

	provider := providerFromHost(u.Hostname(), providers)
	trimmedPath := strings.Trim(u.Path, "/")
	if trimmedPath == "" {
		return Spec{}, fmt.Errorf("missing repository path in URL %q", raw)
	}

	// GitLab web tree/blob URLs: /<group/.../repo>/-/(tree|blob)/<ref>[/<subpath>]
	if repoPart, webPart, hasDash := strings.Cut(trimmedPath, "/-/"); hasDash {
		return parseGitLabWebURL(u, provider, repoPart, webPart)
	}

	// GitHub/Gitea/Codeberg web tree/blob URLs: /<owner>/<repo>/(tree|blob)/<ref>[/<subpath>]
	parts := strings.Split(trimmedPath, "/")
	if len(parts) >= 4 && (parts[2] == "tree" || parts[2] == "blob") {
		return parseWebTreeURL(u, provider, parts)
	}

	// Standard clone URL with optional @ref suffix.
	repoPath, ref, err := splitRef(trimmedPath)
	if err != nil {
		return Spec{}, err
	}
	repoPath = strings.Trim(repoPath, "/")
	repo, err := validateRepoPath(repoPath)
	if err != nil {
		return Spec{}, fmt.Errorf("invalid repository URL %q: %w", raw, err)
	}

	cloneURL := cloneURLWithPath(u, "/"+repoPath)
	return Spec{
		Provider: provider,
		Repo:     repo,
		CloneURL: cloneURL,
		Ref:      ref,
	}, nil
}

func parseGitLabWebURL(u *url.URL, provider, repoPart, webPart string) (Spec, error) {
	repo, err := validateRepoPath(strings.Trim(repoPart, "/"))
	if err != nil {
		return Spec{}, fmt.Errorf("invalid GitLab repository path %q: %w", repoPart, err)
	}

	action, rest, ok := strings.Cut(webPart, "/")
	if !ok || (action != "tree" && action != "blob") || rest == "" {
		return Spec{}, fmt.Errorf("unsupported GitLab web path %q", webPart)
	}

	ref, sub, _ := strings.Cut(rest, "/")
	if ref == "" {
		return Spec{}, fmt.Errorf("missing ref in GitLab web URL %q", u.String())
	}

	sub, err = normalizeWebSubpath(action, sub)
	if err != nil {
		return Spec{}, err
	}

	return Spec{
		Provider: provider,
		Repo:     repo,
		CloneURL: cloneURLWithPath(u, "/"+repo+".git"),
		Subpath:  sub,
		Ref:      ref,
	}, nil
}

func parseWebTreeURL(u *url.URL, provider string, parts []string) (Spec, error) {
	repo, err := validateRepoPath(parts[0] + "/" + parts[1])
	if err != nil {
		return Spec{}, fmt.Errorf("invalid repository path in %q: %w", u.String(), err)
	}

	action := parts[2]
	ref := parts[3]
	if ref == "" {
		return Spec{}, fmt.Errorf("missing ref in URL %q", u.String())
	}

	var sub string
	if len(parts) > 4 {
		sub = strings.Join(parts[4:], "/")
	}
	sub, err = normalizeWebSubpath(action, sub)
	if err != nil {
		return Spec{}, err
	}

	return Spec{
		Provider: provider,
		Repo:     repo,
		CloneURL: cloneURLWithPath(u, "/"+repo+".git"),
		Subpath:  sub,
		Ref:      ref,
	}, nil
}

func normalizeWebSubpath(action, sub string) (string, error) {
	cleaned, err := cleanSubpath(sub)
	if err != nil {
		return "", err
	}
	if action == "blob" && cleaned != "" && path.Base(cleaned) == "SKILL.md" {
		dir := path.Dir(cleaned)
		if dir == "." {
			return "", nil
		}
		return dir, nil
	}
	return cleaned, nil
}

func cloneURLWithPath(u *url.URL, newPath string) string {
	copyU := *u
	copyU.Path = newPath
	copyU.RawPath = ""
	copyU.RawQuery = ""
	copyU.Fragment = ""
	return copyU.String()
}

func parseShorthand(raw string, opts ParseOptions, providers map[string]Provider) (Spec, error) {
	var (
		providerName string
		rest         string
	)

	if prefix, after, hasColon := strings.Cut(raw, ":"); hasColon {
		if prefix == "" {
			return Spec{}, fmt.Errorf("empty provider prefix in %q", raw)
		}
		if _, loaded := providers[prefix]; !loaded {
			return Spec{}, fmt.Errorf("unknown provider %q", prefix)
		}
		providerName = prefix
		rest = after
	} else {
		providerName = cmp.Or(opts.DefaultProvider, "github")
		rest = raw
	}

	if opts.ExplicitProvider != "" {
		providerName = opts.ExplicitProvider
	}

	prov, ok := providers[providerName]
	if !ok {
		return Spec{}, fmt.Errorf("unknown provider %q", providerName)
	}

	pathPart, ref, err := splitRef(rest)
	if err != nil {
		return Spec{}, err
	}

	pathPart = strings.TrimSuffix(pathPart, "/")
	if strings.HasPrefix(pathPart, "/") {
		return Spec{}, fmt.Errorf("invalid leading slash in shorthand %q", raw)
	}

	parts := strings.Split(pathPart, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return Spec{}, fmt.Errorf("expected owner/repo in %q", raw)
	}
	if slices.Contains(parts, "..") {
		return Spec{}, fmt.Errorf("invalid path traversal in %q", raw)
	}

	owner := parts[0]
	repoName := strings.TrimSuffix(parts[1], ".git")
	if owner == "." || owner == ".." || repoName == "" || repoName == "." || repoName == ".." {
		return Spec{}, fmt.Errorf("invalid owner/repo in %q", raw)
	}
	repo := owner + "/" + repoName

	var subpath string
	if len(parts) > 2 {
		subpath, err = cleanSubpath(strings.Join(parts[2:], "/"))
		if err != nil {
			return Spec{}, err
		}
	}

	cloneTmpl := prov.HTTPSURL
	if strings.EqualFold(opts.Protocol, "ssh") {
		cloneTmpl = prov.SSHURL
	}
	if cloneTmpl == "" {
		return Spec{}, fmt.Errorf("provider %q has no URL template for protocol %q", providerName, opts.Protocol)
	}

	return Spec{
		Provider: providerName,
		Repo:     repo,
		CloneURL: fmt.Sprintf(cloneTmpl, repo),
		Subpath:  subpath,
		Ref:      ref,
	}, nil
}

func splitRef(s string) (string, string, error) {
	base, ref, hasAt := strings.Cut(s, "@")
	if !hasAt {
		return s, "", nil
	}
	if ref == "" {
		return "", "", fmt.Errorf("empty ref after '@' in %q", s)
	}
	return base, ref, nil
}

func validateRepoPath(repoPath string) (string, error) {
	if repoPath == "" {
		return "", errors.New("empty repository path")
	}
	parts := strings.Split(repoPath, "/")
	if len(parts) < 2 {
		return "", errors.New("expected owner/repo")
	}
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid path segment %q", seg)
		}
	}
	trimmed := strings.TrimSuffix(repoPath, ".git")
	if strings.HasSuffix(trimmed, "/") || trimmed == "" {
		return "", errors.New("invalid repository name")
	}
	return trimmed, nil
}

func cleanSubpath(sub string) (string, error) {
	trimmed := strings.Trim(sub, "/")
	if trimmed == "" {
		return "", nil
	}
	if slices.Contains(strings.Split(trimmed, "/"), "..") {
		return "", fmt.Errorf("path traversal '..' is not allowed in subpath %q", sub)
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." {
		return "", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("path traversal '..' is not allowed in subpath %q", sub)
	}
	return strings.Trim(cleaned, "/"), nil
}

func providerFromHost(host string, providers map[string]Provider) string {
	lowerHost := strings.ToLower(host)
	// Check built-in providers deterministically before custom providers so
	// standard hosts map cleanly if multiple names share a host.
	for _, name := range []string{"github", "gitlab", "gitea"} {
		if prov, loaded := providers[name]; loaded && providerMatchesHost(prov, lowerHost) {
			return name
		}
	}
	for name, prov := range providers {
		if providerMatchesHost(prov, lowerHost) {
			return name
		}
	}
	return lowerHost
}

func providerMatchesHost(prov Provider, lowerHost string) bool {
	if prov.HTTPSURL != "" {
		sample := fmt.Sprintf(prov.HTTPSURL, "owner/repo")
		if u, err := url.Parse(sample); err == nil && strings.ToLower(u.Hostname()) == lowerHost {
			return true
		}
	}
	if prov.SSHURL != "" {
		sample := fmt.Sprintf(prov.SSHURL, "owner/repo")
		if strings.Contains(sample, "://") {
			u, err := url.Parse(sample)
			if err == nil && strings.ToLower(u.Hostname()) == lowerHost {
				return true
			}
		} else if userAtHost, _, loaded := strings.Cut(sample, ":"); loaded {
			if _, sshHost, hasAt := strings.Cut(userAtHost, "@"); hasAt && strings.ToLower(sshHost) == lowerHost {
				return true
			}
		}
	}
	return false
}
