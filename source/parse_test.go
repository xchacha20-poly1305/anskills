package source

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

type ParseSuite struct {
	suite.Suite
}

func TestParseSuite(t *testing.T) {
	suite.Run(t, new(ParseSuite))
}

func (s *ParseSuite) TestIsCommitSHA() {
	tests := []struct {
		input string
		want  bool
	}{
		{"1234567", true},
		{"abcdef0", true},
		{"ABCDEF0", true},
		{"0123456789abcdef0123456789abcdef01234567", true},
		{"deadbeef1234", true},
		{"", false},
		{"123456", false},
		{"0123456789abcdef0123456789abcdef012345678", false}, // 41 chars
		{"123456g", false},
		{"1234-567", false},
		{"main", false},
		{"v1.0.0", false},
	}

	for _, tt := range tests {
		s.Equal(tt.want, IsCommitSHA(tt.input), "IsCommitSHA(%q)", tt.input)
	}
}

func (s *ParseSuite) TestDefaultProviders() {
	providers := DefaultProviders()
	for _, name := range []string{"github", "gitlab", "gitea"} {
		p, loaded := providers[name]
		s.Require().True(loaded, "DefaultProviders() missing %q", name)
		s.NotEmpty(p.HTTPSURL, "provider %q HTTPSURL", name)
		s.NotEmpty(p.SSHURL, "provider %q SSHURL", name)
	}

	// Mutating the returned map must not affect future calls.
	providers["github"] = Provider{}
	s.NotEmpty(DefaultProviders()["github"].HTTPSURL, "DefaultProviders() returned shared map")
}

func (s *ParseSuite) TestParse() {
	homeDir, err := os.UserHomeDir()
	s.Require().NoError(err)

	existingAtDir := filepath.Join(s.T().TempDir(), "skills@org")
	s.Require().NoError(os.MkdirAll(existingAtDir, 0o755))

	customOpts := ParseOptions{
		Providers: map[string]Provider{
			"corp": {
				HTTPSURL: "https://git.corp.example/%s.git",
				SSHURL:   "git@git.corp.example:%s.git",
			},
		},
	}

	tests := []struct {
		name string
		raw  string
		opts ParseOptions
		want Spec
	}{
		{
			name: "bare shorthand default github https",
			raw:  "anthropics/skills",
			want: Spec{
				Provider: "github",
				Repo:     "anthropics/skills",
				CloneURL: "https://github.com/anthropics/skills.git",
				RefKind:  RefDefault,
			},
		},
		{
			name: "bare shorthand with subpath and branch",
			raw:  "anthropics/skills/skills/pdf@main",
			want: Spec{
				Provider: "github",
				Repo:     "anthropics/skills",
				CloneURL: "https://github.com/anthropics/skills.git",
				Subpath:  "skills/pdf",
				Ref:      "main",
				RefKind:  RefBranch,
			},
		},
		{
			name: "bare shorthand with slash branch",
			raw:  "anthropics/skills@feat/new-skill",
			want: Spec{
				Provider: "github",
				Repo:     "anthropics/skills",
				CloneURL: "https://github.com/anthropics/skills.git",
				Ref:      "feat/new-skill",
				RefKind:  RefBranch,
			},
		},
		{
			name: "bare shorthand with commit SHA normalized",
			raw:  "anthropics/skills@DEADBEF",
			want: Spec{
				Provider: "github",
				Repo:     "anthropics/skills",
				CloneURL: "https://github.com/anthropics/skills.git",
				Ref:      "deadbef",
				RefKind:  RefCommit,
			},
		},
		{
			name: "bare shorthand ssh protocol and default provider",
			raw:  "team/skills",
			opts: ParseOptions{
				DefaultProvider: "gitlab",
				Protocol:        "ssh",
			},
			want: Spec{
				Provider: "gitlab",
				Repo:     "team/skills",
				CloneURL: "git@gitlab.com:team/skills.git",
				RefKind:  RefDefault,
			},
		},
		{
			name: "provider prefix shorthand",
			raw:  "gitea:alice/my-skills/sub/dir@v1.2.0",
			want: Spec{
				Provider: "gitea",
				Repo:     "alice/my-skills",
				CloneURL: "https://gitea.com/alice/my-skills.git",
				Subpath:  "sub/dir",
				Ref:      "v1.2.0",
				RefKind:  RefBranch,
			},
		},
		{
			name: "explicit provider overrides prefix",
			raw:  "gitlab:alice/skills",
			opts: ParseOptions{
				ExplicitProvider: "gitea",
				Protocol:         "ssh",
			},
			want: Spec{
				Provider: "gitea",
				Repo:     "alice/skills",
				CloneURL: "git@gitea.com:alice/skills.git",
				RefKind:  RefDefault,
			},
		},
		{
			name: "custom provider shorthand",
			raw:  "corp:eng/skills/go@v2",
			opts: customOpts,
			want: Spec{
				Provider: "corp",
				Repo:     "eng/skills",
				CloneURL: "https://git.corp.example/eng/skills.git",
				Subpath:  "go",
				Ref:      "v2",
				RefKind:  RefBranch,
			},
		},
		{
			name: "scp ssh URL with .git and ref",
			raw:  "git@github.com:anthropics/skills.git@v1.0",
			want: Spec{
				Provider: "github",
				Repo:     "anthropics/skills",
				CloneURL: "git@github.com:anthropics/skills.git",
				Ref:      "v1.0",
				RefKind:  RefBranch,
			},
		},
		{
			name: "scp ssh URL without .git on custom host",
			raw:  "git@git.example.com:group/sub/repo",
			want: Spec{
				Provider: "git.example.com",
				Repo:     "group/sub/repo",
				CloneURL: "git@git.example.com:group/sub/repo",
				RefKind:  RefDefault,
			},
		},
		{
			name: "https standard clone URL",
			raw:  "https://github.com/anthropics/skills",
			want: Spec{
				Provider: "github",
				Repo:     "anthropics/skills",
				CloneURL: "https://github.com/anthropics/skills",
				RefKind:  RefDefault,
			},
		},
		{
			name: "https standard clone URL with .git and @ref",
			raw:  "https://gitea.com/team/skills.git@release-1",
			want: Spec{
				Provider: "gitea",
				Repo:     "team/skills",
				CloneURL: "https://gitea.com/team/skills.git",
				Ref:      "release-1",
				RefKind:  RefBranch,
			},
		},
		{
			name: "ssh scheme URL",
			raw:  "ssh://git@gitlab.com/group/skills.git",
			want: Spec{
				Provider: "gitlab",
				Repo:     "group/skills",
				CloneURL: "ssh://git@gitlab.com/group/skills.git",
				RefKind:  RefDefault,
			},
		},
		{
			name: "github tree URL",
			raw:  "https://github.com/anthropics/skills/tree/main/skills/pdf",
			want: Spec{
				Provider: "github",
				Repo:     "anthropics/skills",
				CloneURL: "https://github.com/anthropics/skills.git",
				Subpath:  "skills/pdf",
				Ref:      "main",
				RefKind:  RefBranch,
			},
		},
		{
			name: "github tree URL without subpath",
			raw:  "https://github.com/anthropics/skills/tree/0123456789abcdef",
			want: Spec{
				Provider: "github",
				Repo:     "anthropics/skills",
				CloneURL: "https://github.com/anthropics/skills.git",
				Ref:      "0123456789abcdef",
				RefKind:  RefCommit,
			},
		},
		{
			name: "github blob SKILL.md resolves parent dir",
			raw:  "https://github.com/anthropics/skills/blob/main/skills/pdf/SKILL.md",
			want: Spec{
				Provider: "github",
				Repo:     "anthropics/skills",
				CloneURL: "https://github.com/anthropics/skills.git",
				Subpath:  "skills/pdf",
				Ref:      "main",
				RefKind:  RefBranch,
			},
		},
		{
			name: "github root blob SKILL.md resolves empty subpath",
			raw:  "https://github.com/anthropics/skills/blob/main/SKILL.md",
			want: Spec{
				Provider: "github",
				Repo:     "anthropics/skills",
				CloneURL: "https://github.com/anthropics/skills.git",
				Subpath:  "",
				Ref:      "main",
				RefKind:  RefBranch,
			},
		},
		{
			name: "gitlab web tree URL with nested subgroups",
			raw:  "https://gitlab.com/group/sub/repo/-/tree/main/skills/foo/",
			want: Spec{
				Provider: "gitlab",
				Repo:     "group/sub/repo",
				CloneURL: "https://gitlab.com/group/sub/repo.git",
				Subpath:  "skills/foo",
				Ref:      "main",
				RefKind:  RefBranch,
			},
		},
		{
			name: "gitlab web blob SKILL.md URL",
			raw:  "https://gitlab.com/group/repo/-/blob/v1.0/skills/bar/SKILL.md",
			want: Spec{
				Provider: "gitlab",
				Repo:     "group/repo",
				CloneURL: "https://gitlab.com/group/repo.git",
				Subpath:  "skills/bar",
				Ref:      "v1.0",
				RefKind:  RefBranch,
			},
		},
		{
			name: "custom provider host recognized in URL",
			raw:  "https://git.corp.example/eng/skills",
			opts: customOpts,
			want: Spec{
				Provider: "corp",
				Repo:     "eng/skills",
				CloneURL: "https://git.corp.example/eng/skills",
				RefKind:  RefDefault,
			},
		},
		{
			name: "opts.Ref overrides parsed ref",
			raw:  "https://github.com/anthropics/skills/tree/main/skills/pdf",
			opts: ParseOptions{Ref: "v2.0.0"},
			want: Spec{
				Provider: "github",
				Repo:     "anthropics/skills",
				CloneURL: "https://github.com/anthropics/skills.git",
				Subpath:  "skills/pdf",
				Ref:      "v2.0.0",
				RefKind:  RefBranch,
			},
		},
		{
			name: "local relative path with ref",
			raw:  "./local/skills@v1",
			want: Spec{
				Provider: "local",
				Repo:     "skills",
				CloneURL: "local/skills",
				Ref:      "v1",
				RefKind:  RefBranch,
				IsLocal:  true,
			},
		},
		{
			name: "local parent path",
			raw:  "../other-repo.git",
			want: Spec{
				Provider: "local",
				Repo:     "other-repo",
				CloneURL: "../other-repo.git",
				RefKind:  RefDefault,
				IsLocal:  true,
			},
		},
		{
			name: "local home path",
			raw:  "~/dev/skills",
			want: Spec{
				Provider: "local",
				Repo:     "skills",
				CloneURL: filepath.Join(homeDir, "dev", "skills"),
				RefKind:  RefDefault,
				IsLocal:  true,
			},
		},
		{
			name: "local existing dir containing @ is not split as ref",
			raw:  existingAtDir,
			want: Spec{
				Provider: "local",
				Repo:     "skills@org",
				CloneURL: existingAtDir,
				RefKind:  RefDefault,
				IsLocal:  true,
			},
		},
		{
			name: "local file URL with ref and user@org parent",
			raw:  "file:///tmp/user@org/skills.git@main",
			want: Spec{
				Provider: "local",
				Repo:     "skills",
				CloneURL: "file:///tmp/user@org/skills.git",
				Ref:      "main",
				RefKind:  RefBranch,
				IsLocal:  true,
			},
		},
	}

	for _, tc := range tests {
		s.Run(tc.name, func() {
			got, err := Parse(tc.raw, tc.opts)
			s.Require().NoError(err)
			s.Equal(tc.want, got)
		})
	}
}

func (s *ParseSuite) TestParseErrors() {
	tests := []struct {
		name string
		raw  string
		opts ParseOptions
	}{
		{name: "empty", raw: "   "},
		{name: "unknown provider prefix", raw: "unknown:owner/repo"},
		{name: "empty provider prefix", raw: ":owner/repo"},
		{name: "unknown explicit provider", raw: "owner/repo", opts: ParseOptions{ExplicitProvider: "nope"}},
		{name: "missing repo in shorthand", raw: "onlyowner"},
		{name: "empty ref after @", raw: "owner/repo@"},
		{name: "empty ref after @ in scp", raw: "git@github.com:owner/repo@"},
		{name: "empty ref after @ in url", raw: "https://github.com/owner/repo@"},
		{name: "unsupported scheme", raw: "ftp://github.com/owner/repo"},
		{name: "missing repo in URL", raw: "https://github.com/owner"},
		{name: "path traversal in shorthand", raw: "owner/repo/skills/../../etc"},
		{name: "path traversal in github tree URL", raw: "https://github.com/owner/repo/tree/main/skills/../../etc"},
		{name: "path traversal in gitlab tree URL", raw: "https://gitlab.com/group/repo/-/tree/main/../secret"},
		{name: "invalid scp missing repo", raw: "git@github.com:"},
		{name: "invalid file URL host", raw: "file://remote-host/tmp/repo"},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			_, err := Parse(tt.raw, tt.opts)
			s.Error(err, "Parse(%q)", tt.raw)
		})
	}
}
