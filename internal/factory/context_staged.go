package factory

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/factorycontext"
)

const (
	// ContextManifestFile is the deploy-time, non-secret resolved manifest
	// staged beside context.yaml for hosted API and supervisor processes.
	ContextManifestFile = "context-manifest.json"
	// ContextAssetsDirectory contains one immutable Git checkout per context
	// item. The directory is below the staged configuration, never the
	// operator's machine-local workflow cache.
	ContextAssetsDirectory = "context-assets"
)

var stageContextCloneRepository = cloneContextRepository

// StageContextAssets resolves every declared item once, retains an immutable
// checkout of each repository beneath configDir, and writes the canonical
// manifest used by hosted processes. The caller owns a fresh staging directory;
// a failure removes the partial asset tree rather than leaving a seemingly
// deployable package behind.
func StageContextAssets(registry factorycontext.Registry, configDir string) (*ContextManifest, error) {
	if err := registry.Validate(); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(registry.Skills)+len(registry.Repos))
	for _, item := range registry.Items() {
		ids = append(ids, item.ID)
	}
	manifest, err := NewRegistryContextResolver(registry).ResolveContext(ids)
	if err != nil {
		return nil, err
	}
	if err := validateContextManifest(manifest); err != nil {
		return nil, err
	}
	assetRoot := filepath.Join(configDir, ContextAssetsDirectory)
	if err := os.MkdirAll(assetRoot, 0o700); err != nil {
		return nil, err
	}
	succeeded := false
	defer func() {
		if !succeeded {
			_ = os.RemoveAll(assetRoot)
		}
	}()
	for _, item := range manifest.Items {
		if err := func() error {
			checkout, err := stageContextCloneRepository(ContextItem{
				Source: item.Source, Repository: item.Repository, Commit: item.Commit,
			})
			if err != nil {
				return err
			}
			if strings.HasPrefix(filepath.Base(filepath.Dir(checkout)), "spinloop-context-") {
				defer os.RemoveAll(filepath.Dir(checkout))
			}
			asset := filepath.Join(assetRoot, item.ID)
			if err := os.MkdirAll(asset, 0o700); err != nil {
				return err
			}
			var copyErr error
			switch item.Kind {
			case ContextRepoKind:
				// The asset root contains exactly the selected repository path,
				// without Git metadata or unrelated repository files.
				source := contextItemSourcePath(checkout, item)
				if err := assertContextSourcePath(checkout, source); err != nil {
					return err
				}
				copyErr = copyContextTreeWithRootName(source, asset, contextItemSourceRootName(item))
			case ContextSkillKind:
				created := []string{}
				for _, skill := range item.Skills {
					// Each selected skill is stored under its agentskills.io name;
					// the staged resolver can therefore validate and copy it
					// without a repository-relative path or Git metadata.
					destination := filepath.Join(asset, skill.Name)
					if err := assertContextDestinationPath(asset, destination); err != nil {
						return err
					}
					if err := copyContextPath(checkout, skill.Path, destination, &created); err != nil {
						return err
					}
				}
			default:
				return fmt.Errorf("unknown context kind %q", item.Kind)
			}
			if copyErr != nil {
				return copyErr
			}
			return validateContextContent(asset, item, true)
		}(); err != nil {
			return nil, fmt.Errorf("staging context item %q from %s: %w", item.ID, item.Repository, err)
		}
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encoding staged context manifest: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(filepath.Join(configDir, ContextManifestFile), data, 0o644); err != nil {
		return nil, fmt.Errorf("writing staged context manifest: %w", err)
	}
	succeeded = true
	return manifest, nil
}

// StagedContextResolver resolves IDs from the deploy-time manifest and
// reattaches the corresponding immutable checkout. It performs no Git fetch.
type StagedContextResolver struct {
	registry  factorycontext.Registry
	manifest  *ContextManifest
	assetRoot string
}

// NewStagedContextResolver loads and validates a staged manifest. The registry
// is the staged context.yaml, so a manifest cannot silently describe a
// different set of operator-declared sources.
func NewStagedContextResolver(registry factorycontext.Registry, configDir string) (ContextResolver, error) {
	if err := registry.Validate(); err != nil {
		return nil, err
	}
	path := filepath.Join(configDir, ContextManifestFile)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading staged context manifest %s: %w", path, err)
	}
	var manifest ContextManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("parsing staged context manifest %s: %w", path, err)
	}
	if err := validateStagedContextManifest(registry, &manifest); err != nil {
		return nil, fmt.Errorf("validating staged context manifest %s: %w", path, err)
	}
	return &StagedContextResolver{
		registry: registry, manifest: &manifest,
		assetRoot: filepath.Join(configDir, ContextAssetsDirectory),
	}, nil
}

func validateStagedContextManifest(registry factorycontext.Registry, manifest *ContextManifest) error {
	if manifest == nil {
		return fmt.Errorf("staged context manifest is null")
	}
	if err := registry.Validate(); err != nil {
		return err
	}
	declared := registry.Items()
	if len(declared) != len(manifest.Items) {
		return fmt.Errorf("manifest has %d items, context.yaml declares %d", len(manifest.Items), len(declared))
	}
	byID := make(map[string]factorycontext.Item, len(declared))
	for _, item := range declared {
		byID[item.ID] = item
	}
	seen := map[string]bool{}
	for _, item := range manifest.Items {
		entry, ok := byID[item.ID]
		if !ok {
			return fmt.Errorf("manifest item %q is not declared in context.yaml", item.ID)
		}
		if seen[item.ID] {
			return fmt.Errorf("manifest item %q is repeated", item.ID)
		}
		seen[item.ID] = true
		if item.Kind != string(entry.Kind) || item.Source != entry.Source {
			return fmt.Errorf("manifest item %q does not match its context.yaml source or kind", item.ID)
		}

		declaredSource, err := parseContextSource(string(entry.Kind), entry.Source)
		if err != nil {
			return fmt.Errorf("manifest item %q has invalid registry coordinates: %w", item.ID, err)
		}
		manifestSource, err := parseContextSource(item.Kind, item.Source)
		if err != nil {
			return fmt.Errorf("manifest item %q has invalid source coordinates: %w", item.ID, err)
		}
		repository, err := factorycontext.ParseRepositorySource(item.Repository)
		if err != nil || repository.Path != "" || repository.Repo.Canonical != declaredSource.Repo.Canonical ||
			manifestSource.Repo.Canonical != declaredSource.Repo.Canonical {
			return fmt.Errorf("manifest item %q canonical repository does not match context.yaml", item.ID)
		}
		if manifestSource.Path != declaredSource.Path || item.Path != declaredSource.Path {
			return fmt.Errorf("manifest item %q selected path does not match context.yaml", item.ID)
		}
		if entry.Kind == factorycontext.SkillKind {
			if declaredSource.BundleRoot {
				for _, skill := range item.Skills {
					if skill.Path != path.Join(declaredSource.Path, skill.Name) {
						return fmt.Errorf("manifest skill %q path does not match the declared bundle", skill.Name)
					}
				}
			} else if len(item.Skills) != 1 || item.Skills[0].Path != declaredSource.Path {
				return fmt.Errorf("manifest skill item %q does not select its declared path", item.ID)
			}
		}
	}
	// Staged JSON is durable input, not a resolver result: an empty or
	// incorrect hash must fail here rather than being repaired. Registry
	// coordinate checks above deliberately run even when this hash was recomputed.
	if err := validateContextManifest(manifest); err != nil {
		return err
	}
	copy := *manifest
	copy.Hash = ""
	expected := NewContextManifest(copy.Items).Hash
	if manifest.Hash == "" || manifest.Hash != expected {
		return fmt.Errorf("manifest hash does not match its canonical items")
	}
	return nil
}

func (r *StagedContextResolver) ResolveContext(ids []string) (*ContextManifest, error) {
	if err := r.registry.Validate(); err != nil {
		return nil, err
	}
	if err := validateStagedContextManifest(r.registry, r.manifest); err != nil {
		return nil, err
	}
	byID := make(map[string]ContextItem, len(r.manifest.Items))
	for _, item := range r.manifest.Items {
		byID[item.ID] = item
	}
	seen := map[string]bool{}
	items := make([]ContextItem, 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			return nil, fmt.Errorf("context item %q is named more than once", id)
		}
		seen[id] = true
		item, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("context item %q is not present in the staged context manifest", id)
		}
		asset := filepath.Join(r.assetRoot, item.ID)
		info, err := os.Lstat(asset)
		if err != nil {
			return nil, fmt.Errorf("context item %q staged asset %s: %w", id, item.Source, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, fmt.Errorf("context item %q staged asset is not a real directory", id)
		}
		if err := validateContextContent(asset, item, true); err != nil {
			return nil, fmt.Errorf("context item %q staged asset %s: %w", id, item.Source, err)
		}
		item.Asset = asset
		items = append(items, item)
	}
	resolved := NewContextManifest(items)
	if err := validateContextManifest(resolved); err != nil {
		return nil, err
	}
	return resolved, nil
}

// loadHostedContext loads the staged registry and its immutable resolver. An
// absent registry remains the legacy no-context case. A present registry in a
// hosted package must have a deploy-time manifest; silently falling back to a
// remote clone would reintroduce the operator-cache and credential dependency
// that hosted staging is intended to remove.
func loadHostedContext(configPath, itemsPath string) (factorycontext.Registry, ContextResolver, error) {
	contextPath := hostedContextPath(configPath)
	explicit := firstHostedEnv(HostedContextPathEnv, "SPINLOOP_FACTORY_CONTEXT_PATH") != ""
	var registry factorycontext.Registry
	var err error
	if explicit {
		registry, err = factorycontext.Load(contextPath, configPath, itemsPath)
	} else {
		registry, err = factorycontext.Load("", configPath, itemsPath)
	}
	if err != nil {
		return factorycontext.Registry{}, nil, err
	}
	if len(registry.Items()) == 0 {
		return registry, NewRegistryContextResolver(registry), nil
	}
	// The deploy contract anchors the manifest and assets beside factory.yaml;
	// a context.yaml path override must not relocate those immutable assets.
	configDir := filepath.Dir(configPath)
	resolver, err := NewStagedContextResolver(registry, configDir)
	if err != nil {
		return factorycontext.Registry{}, nil, err
	}
	return registry, resolver, nil
}
