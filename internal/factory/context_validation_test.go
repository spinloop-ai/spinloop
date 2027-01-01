package factory

import (
	"strings"
	"testing"
)

func TestValidateContextManifestRequiresResolvedReproducibility(t *testing.T) {
	for _, test := range []struct {
		name   string
		kind   string
		mutate func(*ContextItem)
		want   string
	}{
		{name: "missing commit", kind: ContextRepoKind, mutate: func(item *ContextItem) { item.Commit = "" }, want: "commit"},
		{name: "branch is not a pin", kind: ContextRepoKind, mutate: func(item *ContextItem) { item.Commit = "main" }, want: "commit"},
		{name: "missing content hash", kind: ContextRepoKind, mutate: func(item *ContextItem) { item.ContentHash = "" }, want: "content hash"},
		{name: "invalid content hash", kind: ContextRepoKind, mutate: func(item *ContextItem) { item.ContentHash = "hash" }, want: "content hash"},
		{name: "missing repository", kind: ContextRepoKind, mutate: func(item *ContextItem) { item.Repository = "" }, want: "repository"},
		{name: "mismatched repository", kind: ContextRepoKind, mutate: func(item *ContextItem) { item.Repository = "https://github.com/owner/other.git" }, want: "repository"},
		{name: "local source", kind: ContextRepoKind, mutate: func(item *ContextItem) { item.Source = "/tmp/repo" }, want: "source"},
		{name: "credential source", kind: ContextRepoKind, mutate: func(item *ContextItem) { item.Source = "https://token@github.com/owner/repo.git" }, want: "credentials"},
		{name: "git metadata ID", kind: ContextRepoKind, mutate: func(item *ContextItem) { item.ID = ".git" }, want: "ID"},
		{name: "git metadata path", kind: ContextRepoKind, mutate: func(item *ContextItem) { item.Source = "owner/repo/.git"; item.Path = ".git" }, want: "source"},
		{name: "dot path is not canonical", kind: ContextRepoKind, mutate: func(item *ContextItem) { item.Path = "." }, want: "selected path"},
		{name: "missing destination", kind: ContextRepoKind, mutate: func(item *ContextItem) { item.Destination = "" }, want: "destination"},
		{name: "empty skill selection", kind: ContextSkillKind, mutate: func(item *ContextItem) { item.Skills = nil }, want: "skills"},
		{name: "missing skill hash", kind: ContextSkillKind, mutate: func(item *ContextItem) { item.Skills[0].ContentHash = "" }, want: "content hash"},
		{name: "unsafe skill destination", kind: ContextSkillKind, mutate: func(item *ContextItem) { item.Skills[0].Destination = ".agents/skills/other" }, want: "destination"},
		{name: "git metadata skill path", kind: ContextSkillKind, mutate: func(item *ContextItem) { item.Skills[0].Path = "skills/.git" }, want: "path"},
	} {
		t.Run(test.name, func(t *testing.T) {
			id := "repo"
			if test.kind == ContextSkillKind {
				id = "skills"
			}
			item := contextTestResolvedItem(id, test.kind)
			test.mutate(&item)
			manifest := NewContextManifest([]ContextItem{item})
			if err := validateContextManifest(manifest); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("validateContextManifest() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestContextManifestHashBoundaries(t *testing.T) {
	if err := validateContextManifest(nil); err != nil {
		t.Fatalf("nil context manifest was rejected: %v", err)
	}
	durable := NewContextManifest([]ContextItem{contextTestResolvedItem("repo", ContextRepoKind)})
	durable.Hash = ""
	if err := validateContextManifest(durable); err == nil {
		t.Fatal("durable manifest with an empty hash was accepted")
	}
	durable.Hash = strings.Repeat("0", 64)
	if err := validateContextManifest(durable); err == nil {
		t.Fatal("durable manifest with an incorrect hash was accepted")
	}

	resolverManifest := NewContextManifest([]ContextItem{contextTestResolvedItem("repo", ContextRepoKind)})
	resolverManifest.Hash = ""
	resolver := fakeContextResolver{manifest: resolverManifest}
	resolved, err := resolveContextManifest(resolver, []string{"repo"})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Hash == "" || resolved.Hash != canonicalContextHash(resolved.Items) {
		t.Fatalf("resolver result was not normalised: %#v", resolved)
	}
	if resolverManifest.Hash != "" {
		t.Fatal("resolver input was mutated while normalising its result")
	}

	resolverManifest.Hash = strings.Repeat("0", 64)
	if _, err := resolveContextManifest(resolver, []string{"repo"}); err == nil {
		t.Fatal("resolver result with an incorrect nonempty hash was accepted")
	}
	if got, err := resolveContextManifest(nil, nil); err != nil || got != nil {
		t.Fatalf("no-context resolution = %#v, %v", got, err)
	}
}
