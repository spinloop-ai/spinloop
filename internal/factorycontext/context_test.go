package factorycontext

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeContextFile(t *testing.T, dir, body string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadResolvesFactoryItemsAndExplicitPaths(t *testing.T) {
	factoryDir := t.TempDir()
	itemsDir := t.TempDir()
	factoryPath := filepath.Join(factoryDir, "factory.yaml")
	itemsPath := filepath.Join(itemsDir, "work.yaml")
	factoryContext := writeContextFile(t, factoryDir, `
skills:
  - id: docs
    source: git@github.com:owner/skills
repos:
  - id: shared
    source: https://github.com/owner/repo.git/team
`)

	registry, err := Load("", factoryPath, itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	if registry.Path != factoryContext || len(registry.Skills) != 1 || len(registry.Repos) != 1 {
		t.Fatalf("registry = %+v, want factory context and both item types", registry)
	}
	if registry.Skills[0].Kind != SkillKind || registry.Repos[0].Kind != RepoKind {
		t.Fatalf("item kinds were not populated: %+v", registry.Items())
	}
	if item, ok := registry.ByID("shared"); !ok || item.Kind != RepoKind || item.Source != "https://github.com/owner/repo.git/team" {
		t.Fatalf("ByID(shared) = %+v, %v", item, ok)
	}
	if _, ok := registry.ByID("unknown"); ok {
		t.Fatal("unknown ID unexpectedly resolved")
	}

	itemsContext := writeContextFile(t, itemsDir, `
repos:
  - id: items-only
    source: owner/repo
`)
	registry, err = Load("", "", itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	if registry.Path != itemsContext || len(registry.Repos) != 1 || registry.Repos[0].ID != "items-only" {
		t.Fatalf("items-relative registry = %+v", registry)
	}

	explicitDir := t.TempDir()
	explicit := writeContextFile(t, explicitDir, `
skills:
  - id: explicit
    source: owner/skills
`)
	registry, err = Load(explicit, factoryPath, itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	if registry.Path != explicit || len(registry.Skills) != 1 || registry.Skills[0].ID != "explicit" {
		t.Fatalf("explicit registry = %+v", registry)
	}
}

func TestLoadAbsentFileIsEmpty(t *testing.T) {
	registry, err := Load("", "", filepath.Join(t.TempDir(), "work.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(registry.Items()) != 0 || len(registry.Skills) != 0 || len(registry.Repos) != 0 {
		t.Fatalf("absent file returned items: %+v", registry)
	}
}

func TestLoadEmptyFileIsEmpty(t *testing.T) {
	path := writeContextFile(t, t.TempDir(), "")
	registry, err := Load(path, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if registry.Path != path || len(registry.Items()) != 0 {
		t.Fatalf("empty registry = %+v", registry)
	}
}

func TestLoadRejectsDuplicateYAMLKeys(t *testing.T) {
	path := writeContextFile(t, t.TempDir(), "repos: []\nrepos: []\n")
	if _, err := Load(path, "", ""); err == nil || !strings.Contains(err.Error(), "duplicate YAML mapping key") {
		t.Fatalf("duplicate context key error = %v", err)
	}
}

func TestLoadRequiresIDAndSource(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
		want string
	}{
		{name: "missing id", body: "skills:\n  - source: owner/repo\n", want: "id"},
		{name: "blank id", body: "skills:\n  - id: ' '\n    source: owner/repo\n", want: "id"},
		{name: "missing source", body: "repos:\n  - id: shared\n", want: "source"},
		{name: "blank source", body: "repos:\n  - id: shared\n    source: ' '\n", want: "source"},
		{name: "numeric id", body: "skills:\n  - id: 123\n    source: owner/repo\n", want: "id"},
		{name: "numeric source", body: "repos:\n  - id: shared\n    source: 123\n", want: "source"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := writeContextFile(t, t.TempDir(), test.body)
			_, err := Load(path, "", "")
			if err == nil || !strings.Contains(err.Error(), filepath.Base(path)) || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want context file and %s", err, test.want)
			}
		})
	}
}

func TestLoadRejectsDuplicateIDsAcrossTypes(t *testing.T) {
	path := writeContextFile(t, t.TempDir(), `
skills:
  - id: shared
    source: owner/skills
repos:
  - id: shared
    source: owner/repo
`)
	_, err := Load(path, "", "")
	if err == nil || !strings.Contains(err.Error(), "shared") || !strings.Contains(err.Error(), "more than once") || !strings.Contains(err.Error(), FileName) {
		t.Fatalf("duplicate error = %v", err)
	}
}

func TestLoadRejectsUnsafeIDs(t *testing.T) {
	for _, id := range []string{"a/b", `a\b`, ".", "..", ".git", ".GIT", "../escape", "/absolute", `C:\escape`, "white space", "a:b"} {
		t.Run(fmt.Sprintf("id_%q", id), func(t *testing.T) {
			path := writeContextFile(t, t.TempDir(), fmt.Sprintf("skills:\n  - id: %q\n    source: owner/repo\n", id))
			_, err := Load(path, "", "")
			if err == nil || !strings.Contains(err.Error(), "path component") {
				t.Fatalf("Load id %q error = %v", id, err)
			}
		})
	}
}

func TestLoadRejectsInvalidSourcesAndUnknownCredentialFields(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
		want string
	}{
		{name: "credential URL", body: "repos:\n  - id: shared\n    source: https://user:secret@github.com/owner/repo\n", want: "credentials"},
		{name: "unsafe path", body: "repos:\n  - id: shared\n    source: owner/repo/../escape\n", want: "unsafe"},
		{name: "credential field", body: "repos:\n  - id: shared\n    source: owner/repo\n    token: secret\n", want: "token"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := writeContextFile(t, t.TempDir(), test.body)
			_, err := Load(path, "", "")
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestLoadRejectsMultipleYAMLDocuments(t *testing.T) {
	path := writeContextFile(t, t.TempDir(), "repos: []\n---\nrepos: []\n")
	if _, err := Load(path, "", ""); err == nil || !strings.Contains(err.Error(), "multiple YAML documents") {
		t.Fatalf("error = %v", err)
	}
}
