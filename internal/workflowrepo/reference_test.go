package workflowrepo

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestParseIDForms(t *testing.T) {
	for _, test := range []struct {
		name      string
		id        string
		canonical string
		display   string
		path      string
	}{
		{name: "short GitHub", id: "spinloop-ai/spinloop-workflows/some-workflow", canonical: "github.com/spinloop-ai/spinloop-workflows", display: "spinloop-ai/spinloop-workflows", path: "some-workflow"},
		{name: "SSH", id: "git@github.com:another-org/some-workflows/some-workflow", canonical: "github.com/another-org/some-workflows", display: "git@github.com:another-org/some-workflows", path: "some-workflow"},
		{name: "HTTPS", id: "https://github.com/another-org/some-workflows/some-workflow", canonical: "github.com/another-org/some-workflows", display: "another-org/some-workflows", path: "some-workflow"},
		{name: "host shorthand", id: "github.com/spinloop-ai/spinloop-workflows/openspec", canonical: "github.com/spinloop-ai/spinloop-workflows", display: "spinloop-ai/spinloop-workflows", path: "openspec"},
		{name: "nested path", id: "spinloop-ai/spinloop-workflows/team/openspec", canonical: "github.com/spinloop-ai/spinloop-workflows", display: "spinloop-ai/spinloop-workflows", path: "team/openspec"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ref, err := ParseID(test.id)
			if err != nil {
				t.Fatal(err)
			}
			if ref.Repo.Canonical != test.canonical || ref.Repo.Display != test.display || ref.Path != test.path {
				t.Fatalf("got %+v, want canonical %q display %q path %q", ref, test.canonical, test.display, test.path)
			}
		})
	}
}

func TestParseReferenceRepoPrecedence(t *testing.T) {
	ref, err := ParseReference("openspec", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if ref.Repo.Canonical != "github.com/spinloop-ai/spinloop-workflows" || ref.Path != "openspec" {
		t.Fatalf("default repository was not used: %+v", ref)
	}

	ref, err = ParseReference("team/openspec", "another-org/some-workflows", true)
	if err != nil {
		t.Fatal(err)
	}
	if ref.Repo.Canonical != "github.com/another-org/some-workflows" || ref.Path != "team/openspec" {
		t.Fatalf("explicit repository or nested path was not used: %+v", ref)
	}

	ref, err = ParseReference("spinloop-ai/spinloop-workflows/openspec", "another-org/some-workflows", true)
	if err != nil {
		t.Fatal(err)
	}
	if ref.Repo.Canonical != "github.com/another-org/some-workflows" || ref.Path != "spinloop-ai/spinloop-workflows/openspec" {
		t.Fatalf("an explicit repo should make the argument a path: %+v", ref)
	}

	if _, err := ParseReference("git@github.com:another-org/some-workflows/openspec", "another-org/other", true); err == nil || !strings.Contains(err.Error(), "different repository") {
		t.Fatalf("a conflicting full ID and --repo should fail, got %v", err)
	}
}

func TestParseRepositoryLocalPath(t *testing.T) {
	dir := t.TempDir()
	repo, err := ParseRepository(dir)
	if err != nil {
		t.Fatal(err)
	}
	absolute, _ := filepath.Abs(dir)
	if repo.Canonical != absolute || repo.Source != absolute {
		t.Fatalf("local repository was not preserved: %+v", repo)
	}
}

func TestIsQualified(t *testing.T) {
	for _, value := range []string{"design-build", "team/workflow"} {
		if IsQualified(value) {
			t.Errorf("%q should remain a local workflow name", value)
		}
	}
	for _, value := range []string{"spinloop-ai/spinloop-workflows/openspec", "git@github.com:another-org/some-workflows/openspec", "owner/repo/"} {
		if !IsQualified(value) {
			t.Errorf("%q should be recognised as qualified", value)
		}
	}
}

func TestParseRepositoryFormsAndCredentialRejection(t *testing.T) {
	for _, test := range []struct {
		value     string
		canonical string
	}{
		{value: "https://github.com/another-org/some-workflows", canonical: "github.com/another-org/some-workflows"},
		{value: "git@github.com:another-org/some-workflows", canonical: "github.com/another-org/some-workflows"},
		{value: "github.com/another-org/some-workflows", canonical: "github.com/another-org/some-workflows"},
	} {
		repo, err := ParseRepository(test.value)
		if err != nil {
			t.Errorf("ParseRepository(%q): %v", test.value, err)
			continue
		}
		if repo.Canonical != test.canonical {
			t.Errorf("ParseRepository(%q) canonical = %q, want %q", test.value, repo.Canonical, test.canonical)
		}
	}

	dir := t.TempDir()
	repo, err := ParseRepository("file://" + dir)
	if err != nil || repo.Source != "file://"+dir {
		t.Errorf("file repository = %+v, %v", repo, err)
	}

	for _, value := range []string{
		"https://user:secret@github.com/owner/repo",
		"https://token@github.com/owner/repo",
		"ssh://user:secret@github.com/owner/repo",
	} {
		if _, err := ParseRepository(value); err == nil || !strings.Contains(err.Error(), "credentials") {
			t.Errorf("ParseRepository(%q) should reject credentials, got %v", value, err)
		}
	}
}

func TestParseReferenceAcceptsMatchingFullGitURL(t *testing.T) {
	ref, err := ParseReference("git@github.com:another-org/some-workflows/openspec", "git@github.com:another-org/some-workflows", true)
	if err != nil {
		t.Fatal(err)
	}
	if ref.Path != "openspec" || ref.Repo.Canonical != "github.com/another-org/some-workflows" {
		t.Fatalf("matching full Git URL was not preserved: %+v", ref)
	}
}

func TestParseRepositoryRelativeAndHomePaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo, err := ParseRepository("~/workflows")
	if err != nil || repo.Source != filepath.Join(home, "workflows") {
		t.Fatalf("home repository = %+v, %v", repo, err)
	}
	repo, err = ParseRepository("./workflows")
	if err != nil || !filepath.IsAbs(repo.Source) {
		t.Fatalf("relative repository = %+v, %v", repo, err)
	}
}

func TestParseIDRejectsMissingRepositoryOrPath(t *testing.T) {
	for _, value := range []string{"owner/repo", "https://github.com/owner/repo", "git@github.com:owner/repo"} {
		if _, err := ParseID(value); err == nil {
			t.Errorf("ParseID(%q) should fail", value)
		}
	}
}

func TestParseIDRejectsQueryAndFragmentCoordinates(t *testing.T) {
	for _, value := range []string{
		"https://github.com/owner/repo/path?token=secret",
		"https://github.com/owner/repo/path#secret",
		"owner/repo/path?token=secret",
	} {
		if _, err := ParseID(value); err == nil {
			t.Errorf("ParseID(%q) accepted a query or fragment", value)
		}
	}
	for _, value := range []string{
		"https://github.com/owner/repo?token=secret",
		"https://github.com/owner/repo#secret",
	} {
		if _, err := ParseRepository(value); err == nil {
			t.Errorf("ParseRepository(%q) accepted a query or fragment", value)
		}
	}
}

func TestCredentialCoordinatesAreRejectedWithoutEchoingSecrets(t *testing.T) {
	for _, value := range []string{
		"token@github.com:owner/repo/path",
		"user@github.com:owner/repo/path",
		"user:secret@github.com:owner/repo/path",
		"owner/repo/path?token=secret",
		"https://user:secret@github.com/owner",
	} {
		_, err := ParseID(value)
		if err == nil {
			t.Errorf("ParseID(%q) accepted a credential-bearing coordinate", value)
			continue
		}
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "token@") {
			t.Errorf("ParseID(%q) leaked the coordinate in error %q", value, err)
		}
	}
	for _, value := range []string{
		"owner/repo?token=secret",
		"file:///tmp/repo?token=secret",
		"https://user:secret@github.com/owner",
	} {
		_, err := ParseRepository(value)
		if err == nil {
			t.Errorf("ParseRepository(%q) accepted a credential-bearing coordinate", value)
			continue
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("ParseRepository(%q) leaked the coordinate in error %q", value, err)
		}
	}
}

func TestCleanPath(t *testing.T) {
	for _, value := range []string{"workflow", "team/workflow"} {
		if got, err := CleanPath(value); err != nil || got != value {
			t.Errorf("CleanPath(%q) = %q, %v", value, got, err)
		}
	}
	for _, value := range []string{"", "/tmp/workflow", "../workflow", "a/../workflow", "a//workflow", "a/./workflow", `a\workflow`, "C:/workflow"} {
		if _, err := CleanPath(value); err == nil {
			t.Errorf("CleanPath(%q) should fail", value)
		}
	}
}
