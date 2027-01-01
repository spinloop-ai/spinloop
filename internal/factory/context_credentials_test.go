package factory

import (
	"os"
	"path/filepath"
	"testing"
)

func TestContextCredentialPolicyAcrossHashCopyAndBundle(t *testing.T) {
	for _, test := range []struct {
		name    string
		path    string
		content string
	}{
		{name: "docker config", path: ".docker/config.json", content: `{"auth":"secret"}`},
		{name: "git config", path: ".gitconfig", content: "[user]\n\ttoken = secret\n"},
		{name: "aws credentials", path: ".aws/credentials", content: "[default]\naws_secret_access_key = secret\n"},
		{name: "ssh key", path: ".ssh/id_ed25519", content: "private key"},
		{name: "git credentials", path: ".git-credentials", content: "https://token@github.com"},
		{name: "netrc", path: ".netrc", content: "password secret"},
		{name: "root env", path: ".env", content: "TOKEN=secret\n"},
		{name: "npmrc", path: ".npmrc", content: "//registry.npmjs.org/:_authToken=secret"},
		{name: "pypirc", path: ".pypirc", content: "password = secret"},
		{name: "cargo credentials", path: ".cargo/credentials", content: "token = secret"},
		{name: "gitmodules credentials", path: ".gitmodules", content: "[submodule \"x\"]\n\turl = https://token@github.com/owner/repo.git\n"},
		{name: "gitmodules malformed encoded ssh", path: ".gitmodules", content: "url = ssh://git%zz@github.com/owner/repo.git\n"},
		{name: "gitmodules malformed encoded username", path: ".gitmodules", content: "url = ssh://%67%69%74%zz@github.com/owner/repo.git\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo, _ := makeContextTestRepo(t)
			item := contextTestStagedItem(t, repo, "repo", ContextRepoKind)
			path := filepath.Join(item.Asset, filepath.FromSlash(test.path))
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(test.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := hashContextDirectory(item.Asset); err == nil {
				t.Fatal("hashing accepted a credential file")
			}
			if err := copyContextTree(item.Asset, filepath.Join(t.TempDir(), "copy")); err == nil {
				t.Fatal("copying accepted a credential file")
			}
			if _, err := createContextBundle(NewContextManifest([]ContextItem{item})); err == nil {
				t.Fatal("bundling accepted a credential file")
			}
		})
	}
}

func TestStagedContextSelectedCredentialRootIsRefused(t *testing.T) {
	repo, _ := makeContextTestRepo(t)
	item := contextTestStagedItem(t, repo, "repo", ContextRepoKind)
	item.Source = "owner/repo/.aws"
	item.Path = ".aws"
	manifest := NewContextManifest([]ContextItem{item})
	if err := materialiseContextFiles(t.TempDir(), manifest); err == nil {
		t.Fatal("staged asset hid a manifest-selected .aws credential root")
	}
}

func TestContextItemSourceRootNameUsesRepositoryForRootSelections(t *testing.T) {
	for _, selectedPath := range []string{"", "."} {
		item := contextTestResolvedItem("repo", ContextRepoKind)
		item.Source = "owner/.aws"
		item.Repository = "https://github.com/owner/.aws.git"
		item.Path = selectedPath
		if got := contextItemSourceRootName(item); got != ".aws" {
			t.Fatalf("contextItemSourceRootName(path %q) = %q, want .aws", selectedPath, got)
		}
	}
	item := contextTestResolvedItem("repo", ContextRepoKind)
	if got := contextItemSourceRootName(item); got != "repo" {
		t.Fatalf("ordinary repository root basename = %q, want repo", got)
	}
}

func TestContextRepositoryRootCredentialBasenameIsRefused(t *testing.T) {
	for _, selectedPath := range []string{"", "."} {
		repo, _ := makeContextTestRepo(t)
		item := contextTestStagedItem(t, repo, "repo", ContextRepoKind)
		item.Source = "owner/.aws"
		item.Repository = "https://github.com/owner/.aws.git"
		item.Path = selectedPath
		if err := os.WriteFile(filepath.Join(item.Asset, "config"), []byte("aws config\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		checkout := item.Asset
		if selectedPath == "" {
			// Exercise both the hosted asset layout and a fresh-checkout layout.
			if err := validateContextContent(checkout, item, true); err == nil {
				t.Fatal("staged repository-root .aws selection was accepted")
			}
			item.Asset = ""
			checkout = repo
		} else if err := validateContextContent(checkout, item, true); err == nil {
			t.Fatal("staged dot repository-root .aws selection was accepted")
		}
		if err := validateContextContent(checkout, item, false); err == nil {
			t.Fatalf("repository-root .aws selection at path %q was accepted", selectedPath)
		}
	}

	repo, _ := makeContextTestRepo(t)
	item := contextTestStagedItem(t, repo, "repo", ContextRepoKind)
	item.Source = "owner/.aws"
	item.Repository = "https://github.com/owner/.aws.git"
	if err := os.WriteFile(filepath.Join(item.Asset, "config"), []byte("aws config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := createContextBundle(NewContextManifest([]ContextItem{item})); err == nil {
		t.Fatal("bundle accepted a repository-root .aws selection")
	}
}

func TestContextCredentialRootNameControlsRootLevelFiles(t *testing.T) {
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "config"), []byte("ordinary config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := hashContextDirectoryWithRootName(source, "repo"); err != nil {
		t.Fatalf("ordinary root-level config was refused: %v", err)
	}
	if err := copyContextTreeWithRootName(source, filepath.Join(t.TempDir(), "copy"), "repo"); err != nil {
		t.Fatalf("ordinary root-level config was not copied: %v", err)
	}
	if _, err := hashContextDirectoryWithRootName(source, ".aws"); err == nil {
		t.Fatal("selected .aws root-level config was hashed")
	}
	if err := copyContextTreeWithRootName(source, filepath.Join(t.TempDir(), "copy"), ".aws"); err == nil {
		t.Fatal("selected .aws root-level config was copied")
	}
}

func TestContextCredentialExamplesRemainPackageable(t *testing.T) {
	repo, _ := makeContextTestRepo(t)
	item := contextTestStagedItem(t, repo, "repo", ContextRepoKind)
	for path, content := range map[string]string{
		".env.example":       "TOKEN=example\n",
		".docker/other.txt":  "ordinary docker file\n",
		".cargo/config.toml": "ordinary cargo config\n",
		".gitmodules":        "url = ssh://%67%69%74@github.com/owner/repo.git\n",
	} {
		full := filepath.Join(item.Asset, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	hash, err := hashContextDirectory(item.Asset)
	if err != nil {
		t.Fatal(err)
	}
	item.ContentHash = hash
	manifest := NewContextManifest([]ContextItem{item})
	if _, err := createContextBundle(manifest); err != nil {
		t.Fatalf("safe credential examples were refused: %v", err)
	}
}
