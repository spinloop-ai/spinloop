package factorycontext

import (
	"strings"
	"testing"
)

func TestParseSourceStandardGitForms(t *testing.T) {
	for _, test := range []struct {
		name      string
		value     string
		canonical string
		path      string
	}{
		{name: "GitHub shorthand", value: "owner/repo", canonical: "github.com/owner/repo"},
		{name: "GitHub shorthand path", value: "owner/repo/team/skill", canonical: "github.com/owner/repo", path: "team/skill"},
		{name: "GitHub host", value: "github.com/owner/repo", canonical: "github.com/owner/repo"},
		{name: "GitHub host path", value: "github.com/owner/repo/team/skill", canonical: "github.com/owner/repo", path: "team/skill"},
		{name: "other host", value: "gitlab.com/owner/repo", canonical: "https://gitlab.com/owner/repo"},
		{name: "other host path", value: "gitlab.com/owner/repo/team/skill", canonical: "https://gitlab.com/owner/repo", path: "team/skill"},
		{name: "localhost host", value: "localhost/owner/repo", canonical: "https://localhost/owner/repo"},
		{name: "SSH GitHub", value: "git@github.com:owner/repo", canonical: "github.com/owner/repo"},
		{name: "SSH path", value: "git@github.com:owner/repo/some-path/more-path", canonical: "github.com/owner/repo", path: "some-path/more-path"},
		{name: "SSH other host", value: "git@gitlab.com:owner/repo", canonical: "git@gitlab.com:owner/repo"},
		{name: "HTTPS GitHub", value: "https://github.com/owner/repo", canonical: "github.com/owner/repo"},
		{name: "HTTPS GitHub git suffix and path", value: "https://github.com/owner/repo.git/team/skill", canonical: "github.com/owner/repo", path: "team/skill"},
		{name: "HTTPS other host", value: "https://gitlab.com/owner/repo/team/skill", canonical: "https://gitlab.com/owner/repo", path: "team/skill"},
		{name: "SSH URL", value: "ssh://git@github.com/owner/repo/team/skill", canonical: "github.com/owner/repo", path: "team/skill"},
	} {
		t.Run(test.name, func(t *testing.T) {
			source, err := ParseSource(test.value)
			if err != nil {
				t.Fatal(err)
			}
			if source.Repo.Canonical != test.canonical || source.Path != test.path || source.BundleRoot {
				t.Fatalf("ParseSource(%q) = %+v, want canonical %q path %q", test.value, source, test.canonical, test.path)
			}
			if source.Repo.Source == "" {
				t.Fatalf("ParseSource(%q) returned no clone source", test.value)
			}
		})
	}
}

func TestParseSkillSourceImplicitAndExplicitPaths(t *testing.T) {
	implicit, err := ParseSkillSource("git@github.com:owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	if implicit.Path != DefaultSkillBundlePath || !implicit.BundleRoot {
		t.Fatalf("implicit source = %+v", implicit)
	}

	explicit, err := ParseSkillSource("git@github.com:owner/repo/some-path/more-path")
	if err != nil {
		t.Fatal(err)
	}
	if explicit.Path != "some-path/more-path" || explicit.BundleRoot {
		t.Fatalf("explicit source = %+v", explicit)
	}

	repository, err := ParseRepositorySource("owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	if repository.Path != "" || repository.BundleRoot {
		t.Fatalf("repository source = %+v", repository)
	}
}

func TestParseSourceRejectsUnsafeSources(t *testing.T) {
	for _, value := range []string{
		"",
		"/owner/repo",
		"../owner/repo",
		"./owner/repo",
		"~/owner/repo",
		`C:/owner/repo`,
		`owner/repo\path`,
		"owner/repo/",
		"owner/repo//path",
		"owner/repo/./path",
		"owner/repo/../escape",
		"owner/repo/path?token=secret",
		"owner/repo/path#fragment",
		"owner/repo/safe/C:/escape",
		"owner/repo/%2e%2e/escape",
		"owner/%2e%2e/repo",
		"gitlab.com/owner/%2e%2e",
		"git@github.com:owner/%2e%2e/repo",
		"file:///tmp/repo",
		"git://github.com/owner/repo",
		"http://github.com/owner/repo",
		"https://github.com/owner/repo?token=secret",
		"https://github.com/owner/repo#fragment",
		"https://github.com/owner/repo/%2e%2e/escape",
		"https://github.com/owner/repo/%2Fescape",
		"git@github.com:owner/repo/../escape",
		"git@github.com%40evil.com:owner/repo",
		"owner/repo/.git",
		"owner/repo/.git/config",
		"owner/.git/repo",
		"owner/repo/.GIT",
		"git@github.com:owner/repo/.git",
		"https://github.com/owner/repo/.git",
		"https://github.com/owner/.git/repo",
	} {
		t.Run(value, func(t *testing.T) {
			if _, err := ParseSource(value); err == nil {
				t.Fatalf("ParseSource(%q) unexpectedly succeeded", value)
			}
		})
	}
}

func TestParseSourceDiagnosticsRedactCredentialLikeCoordinates(t *testing.T) {
	for _, value := range []string{"owner/repo:secret", "owner/repo@secret", "https://github.com/owner/repo:secret", "owner/repo secret"} {
		if got := contextSourceForError(value); strings.Contains(got, "secret") {
			t.Errorf("contextSourceForError(%q) = %q", value, got)
		}
	}
}

func TestParseSourceRejectsCredentials(t *testing.T) {
	for _, value := range []string{
		"https://user:secret@github.com/owner/repo",
		"https://token@github.com/owner/repo",
		"https://user:secret@github.com/owner/repo/%zz",
		"https://user:secret@github.com/owner/repo with space",
		"ssh://user:secret@github.com/owner/repo",
		"ssh://user@github.com/owner/repo",
		"user@github.com:owner/repo",
		"git:secret@github.com:owner/repo",
	} {
		t.Run(value, func(t *testing.T) {
			_, err := ParseSource(value)
			if err == nil || !strings.Contains(err.Error(), "credentials") {
				t.Fatalf("ParseSource(%q) error = %v, want credential refusal", value, err)
			}
			if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "token") {
				t.Fatalf("ParseSource(%q) error leaked credential material: %v", value, err)
			}
		})
	}
}
