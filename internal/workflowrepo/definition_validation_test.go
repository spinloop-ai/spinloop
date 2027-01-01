package workflowrepo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolverErrorsRedactCredentialLikePaths(t *testing.T) {
	resolver := NewResolver(newCacheAt(t.TempDir()))
	ref := Reference{Repo: Repository{Canonical: "github.com/owner/repo", Display: "owner/repo"}, Path: "path:user:secret"}
	if _, err := resolver.Resolve(ref); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("resolver error leaked credential-like path: %v", err)
	}
	if _, err := ReadDefinition(ref, t.TempDir()); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("definition error leaked credential-like path: %v", err)
	}
}

func TestReadDefinitionRejectsMultipleYAMLDocuments(t *testing.T) {
	dir := t.TempDir()
	body := "name: one\nsteps: []\n---\nname: two\nsteps: []\n"
	if err := os.WriteFile(filepath.Join(dir, DefinitionFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ref := Reference{Repo: Repository{Canonical: "local/test", Display: "local/test"}, Path: "path"}
	if _, err := ReadDefinition(ref, dir); err == nil || !strings.Contains(err.Error(), "multiple YAML documents") {
		t.Fatalf("repository definition multi-document error = %v", err)
	}
}
