package factory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/factorycontext"
)

const (
	ContextSkillKind = "skill"
	ContextRepoKind  = "repo"
)

// ContextResolver resolves workflow context IDs into an immutable launch
// manifest. The factory command supplies the operator's context.yaml registry.
type ContextResolver interface {
	ResolveContext(ids []string) (*ContextManifest, error)
}

// ContextSkill identifies one materialised agentskills.io skill.
type ContextSkill struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	Destination string `json:"destination,omitempty"`
	ContentHash string `json:"contentHash,omitempty"`
}

// ContextItem is one resolved context source in a launch manifest.
type ContextItem struct {
	ID          string         `json:"id"`
	Kind        string         `json:"kind"`
	Source      string         `json:"source"`
	Repository  string         `json:"repository,omitempty"`
	Path        string         `json:"path,omitempty"`
	Commit      string         `json:"commit,omitempty"`
	Destination string         `json:"destination,omitempty"`
	ContentHash string         `json:"contentHash,omitempty"`
	Skills      []ContextSkill `json:"skills,omitempty"`
	// Asset is a hosted, immutable working-tree asset used instead of cloning Source.
	// It is process-local delivery state and is never serialised into durable
	// intents or public item rows; hosted resolvers reattach it on each launch.
	Asset string `json:"-"`
}

// ContextManifest is the immutable context selection carried by an effective
// launch. It is internal launch state, not an authored item field.
type ContextManifest struct {
	Items []ContextItem `json:"items,omitempty"`
	Hash  string        `json:"hash,omitempty"`
}

// NewContextManifest computes the canonical identity of a context selection.
func NewContextManifest(items []ContextItem) *ContextManifest {
	manifest := &ContextManifest{Items: append([]ContextItem(nil), items...)}
	return manifest.withHash()
}

func canonicalContextHash(items []ContextItem) string {
	data, err := json.Marshal(items)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (m *ContextManifest) withHash() *ContextManifest {
	if m == nil {
		return nil
	}
	// A non-empty hash is untrusted input when a manifest came from durable
	// JSON. Preserve it so validation can reject a mismatch instead of
	// silently repairing it; NewContextManifest supplies the canonical value.
	if m.Hash == "" {
		m.Hash = canonicalContextHash(m.Items)
	}
	return m
}

func parseContextSource(kind, value string) (factorycontext.Source, error) {
	switch kind {
	case ContextRepoKind:
		return factorycontext.ParseRepositorySource(value)
	case ContextSkillKind:
		return factorycontext.ParseSkillSource(value)
	default:
		return factorycontext.Source{}, fmt.Errorf("unknown context kind %q", kind)
	}
}

func validContextCommit(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for i := range value {
		if (value[i] < '0' || value[i] > '9') && (value[i] < 'a' || value[i] > 'f') {
			return false
		}
	}
	return true
}

func validContextContentHash(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := range value {
		if (value[i] < '0' || value[i] > '9') && (value[i] < 'a' || value[i] > 'f') {
			return false
		}
	}
	return true
}

func validateContextManifest(manifest *ContextManifest) error {
	if manifest == nil {
		return nil
	}
	canonical := canonicalContextHash(manifest.Items)
	if canonical == "" {
		return fmt.Errorf("context manifest cannot be canonicalised")
	}
	// This function is the durable/staged JSON boundary. Only
	// resolveContextManifest normalises an empty resolver-produced hash.
	if manifest.Hash == "" || manifest.Hash != canonical {
		return fmt.Errorf("context manifest hash does not match its items")
	}
	if len(manifest.Items) == 0 {
		return nil
	}
	seenIDs := make(map[string]bool, len(manifest.Items))
	seenSkills := make(map[string]bool)
	for _, item := range manifest.Items {
		if !safeContextComponent(item.ID) {
			return fmt.Errorf("context item %q has an unsafe ID", item.ID)
		}
		if seenIDs[item.ID] {
			return fmt.Errorf("context item %q is repeated", item.ID)
		}
		seenIDs[item.ID] = true
		if err := validateContextDestination(item); err != nil {
			return err
		}
		source, err := parseContextSource(item.Kind, item.Source)
		if err != nil {
			return fmt.Errorf("context item %q has an unsafe source: %w", item.ID, err)
		}
		if item.Repository == "" {
			return fmt.Errorf("context item %q has no canonical repository", item.ID)
		}
		repository, err := factorycontext.ParseRepositorySource(item.Repository)
		if err != nil || repository.Path != "" || repository.Repo.Canonical != source.Repo.Canonical {
			return fmt.Errorf("context item %q repository does not match its source", item.ID)
		}
		if item.Path != source.Path {
			return fmt.Errorf("context item %q selected path does not match its source", item.ID)
		}
		if !validContextCommit(item.Commit) {
			return fmt.Errorf("context item %q has no resolved full commit", item.ID)
		}
		if !validContextContentHash(item.ContentHash) {
			return fmt.Errorf("context item %q has no valid content hash", item.ID)
		}

		switch item.Kind {
		case ContextRepoKind:
			if len(item.Skills) != 0 {
				return fmt.Errorf("context repository item %q unexpectedly selects skills", item.ID)
			}
		case ContextSkillKind:
			if len(item.Skills) == 0 {
				return fmt.Errorf("context skill item %q has no selected skills", item.ID)
			}
			if !source.BundleRoot && len(item.Skills) != 1 {
				return fmt.Errorf("context skill item %q must select exactly one skill", item.ID)
			}
			for _, skill := range item.Skills {
				if !agentSkillNamePattern.MatchString(skill.Name) {
					return fmt.Errorf("context item %q has an invalid skill name %q", item.ID, skill.Name)
				}
				if !safeContextRelative(skill.Path) || path.Base(skill.Path) != skill.Name {
					return fmt.Errorf("context item %q skill %q has an unsafe path %q", item.ID, skill.Name, skill.Path)
				}
				if !validContextContentHash(skill.ContentHash) {
					return fmt.Errorf("context item %q skill %q has no valid content hash", item.ID, skill.Name)
				}
				if source.BundleRoot {
					if skill.Path != path.Join(source.Path, skill.Name) {
						return fmt.Errorf("context item %q skill %q is outside its selected bundle", item.ID, skill.Name)
					}
				} else if skill.Path != source.Path {
					return fmt.Errorf("context item %q skill path does not match its source", item.ID)
				}
				if seenSkills[skill.Name] {
					return fmt.Errorf("context items provide skill %q more than once", skill.Name)
				}
				seenSkills[skill.Name] = true
			}
		}
	}
	return nil
}

// ContextPaths returns the factory-owned workspace paths for a manifest.
func (m *ContextManifest) ContextPaths() []string {
	if m == nil {
		return nil
	}
	var paths []string
	for _, item := range m.Items {
		switch item.Kind {
		case ContextRepoKind:
			paths = append(paths, filepath.Join(".spinloop", "context", item.ID))
		case ContextSkillKind:
			for _, skill := range item.Skills {
				paths = append(paths, filepath.Join(".agents", "skills", skill.Name))
			}
		}
	}
	return paths
}

// sameContextManifest compares the immutable identity carried by two launches.
func sameContextManifest(a, b *ContextManifest) bool {
	if a == nil || b == nil {
		return a == b
	}
	left := canonicalContextHash(a.Items)
	right := canonicalContextHash(b.Items)
	if left == "" || right == "" || left != right {
		return false
	}
	// Hashes are assertions, not a substitute for comparing the canonical
	// items. A hand-edited hash or item set must never compare equal.
	if a.Hash != left || b.Hash != right {
		return false
	}
	return true
}

func contextIDs(manifest *ContextManifest) []string {
	if manifest == nil {
		return nil
	}
	ids := make([]string, 0, len(manifest.Items))
	for _, item := range manifest.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

func sameContextIDs(manifest *ContextManifest, ids []string) bool {
	got := contextIDs(manifest)
	if len(got) != len(ids) {
		return false
	}
	for i := range ids {
		if got[i] != ids[i] {
			return false
		}
	}
	return true
}

func contextHash(manifest *ContextManifest) string {
	if manifest == nil {
		return ""
	}
	return canonicalContextHash(manifest.Items)
}

func contextManifestHasAssets(manifest *ContextManifest) bool {
	if manifest == nil {
		return false
	}
	for _, item := range manifest.Items {
		if item.Asset != "" {
			return true
		}
	}
	return false
}

func resolveContextManifest(resolver ContextResolver, ids []string) (*ContextManifest, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if resolver == nil {
		return nil, fmt.Errorf("context items %s require context.yaml", strings.Join(ids, ", "))
	}
	manifest, err := resolver.ResolveContext(ids)
	if err != nil {
		return nil, err
	}
	if manifest == nil || !sameContextIDs(manifest, ids) {
		return nil, fmt.Errorf("context resolver returned a different selection for %s", strings.Join(ids, ", "))
	}
	// Resolvers construct manifests in memory and may leave Hash unset. Fill
	// only that resolver-produced empty value, on a copy, before strict
	// validation. Durable and staged JSON call validateContextManifest directly
	// and therefore cannot use this compatibility path to omit a hash.
	resolved := *manifest
	if resolved.Hash == "" {
		resolved.withHash()
	}
	if err := validateContextManifest(&resolved); err != nil {
		return nil, err
	}
	return &resolved, nil
}

// stripContextFromWorkspace removes only factory-owned context paths before a
// workspace snapshot is committed. The scratch is disposable; retries mirror
// the clean store and materialise the manifest again.
func stripContextFromWorkspace(workspaceDir string, manifest *ContextManifest) error {
	if err := validateContextManifest(manifest); err != nil {
		return err
	}
	for _, relative := range manifest.ContextPaths() {
		if relative == "" || filepath.IsAbs(relative) {
			return fmt.Errorf("unsafe context path %q", relative)
		}
		clean := filepath.Clean(relative)
		if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return fmt.Errorf("unsafe context path %q", relative)
		}
		destination := filepath.Join(workspaceDir, clean)
		if err := assertContextDestinationPath(workspaceDir, destination); err != nil {
			return fmt.Errorf("unsafe context destination %s: %w", clean, err)
		}
		if err := os.RemoveAll(destination); err != nil {
			return fmt.Errorf("removing context path %s: %w", clean, err)
		}
	}
	return nil
}
