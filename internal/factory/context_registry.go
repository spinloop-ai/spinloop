package factory

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/factorycontext"
	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
)

var registryCloneContextRepository = cloneContextRepository

// RegistryContextResolver adapts an operator's validated context.yaml registry
// to the factory's immutable launch-manifest resolver.
type RegistryContextResolver struct {
	Registry factorycontext.Registry
}

func NewRegistryContextResolver(registry factorycontext.Registry) ContextResolver {
	return RegistryContextResolver{Registry: registry}
}

func (r RegistryContextResolver) ResolveContext(ids []string) (*ContextManifest, error) {
	if err := r.Registry.Validate(); err != nil {
		return nil, err
	}
	items := make([]ContextItem, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			return nil, fmt.Errorf("context item %q is named more than once", id)
		}
		seen[id] = true
		item, ok := r.Registry.ByID(id)
		if !ok {
			return nil, fmt.Errorf("context item %q is not declared in %s", id, r.Registry.Path)
		}
		var source factorycontext.Source
		var err error
		if item.Kind == factorycontext.SkillKind {
			source, err = factorycontext.ParseSkillSource(item.Source)
		} else {
			source, err = factorycontext.ParseRepositorySource(item.Source)
		}
		if err != nil {
			return nil, fmt.Errorf("context item %q: %w", id, err)
		}
		checkout, err := registryCloneContextRepository(ContextItem{Source: item.Source, Repository: source.Repo.Source})
		if err != nil {
			return nil, fmt.Errorf("context item %q: %w", id, err)
		}
		if strings.HasPrefix(filepath.Base(filepath.Dir(checkout)), "spinloop-context-") {
			defer os.RemoveAll(filepath.Dir(checkout))
		}
		commit, err := contextRepositoryCommit(checkout)
		if err != nil {
			return nil, fmt.Errorf("context item %q: %w", id, err)
		}
		resolved := ContextItem{
			ID: item.ID, Kind: string(item.Kind), Source: item.Source,
			Repository: source.Repo.Source, Path: source.Path, Commit: commit,
		}
		if item.Kind == factorycontext.SkillKind {
			skills, err := factorycontext.DiscoverSkills(checkout, source)
			if err != nil {
				return nil, fmt.Errorf("context item %q: %w", id, err)
			}
			for _, skill := range skills {
				relative, err := filepath.Rel(checkout, skill.Dir)
				if err != nil {
					return nil, fmt.Errorf("context item %q skill %q: %w", id, skill.Name, err)
				}
				resolved.Skills = append(resolved.Skills, ContextSkill{Name: skill.Name, Path: filepath.ToSlash(relative)})
			}
		}
		if err := resolveContextContentHashes(checkout, &resolved); err != nil {
			return nil, fmt.Errorf("context item %q content: %w", id, err)
		}
		items = append(items, resolved)
	}
	return NewContextManifest(items), nil
}

// ValidateWorkflowContexts checks local workflow context references against
// the operator's registry before any item is worked.
func ValidateWorkflowContexts(workflows map[string][]WorkflowStep, registry factorycontext.Registry) error {
	for name, steps := range workflows {
		for _, step := range steps {
			for _, id := range step.Context {
				if _, ok := registry.ByID(id); !ok {
					return fmt.Errorf("workflow %q names context item %q, which %s does not define", workflowrepo.SafeReferenceForError(name), id, registry.Path)
				}
			}
		}
	}
	return nil
}

func contextRepositoryCommit(checkout string) (string, error) {
	cmd := exec.Command("git", "-C", checkout, "rev-parse", "HEAD")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("reading repository commit: %v: %s", err, strings.TrimSpace(string(output)))
	}
	commit := strings.TrimSpace(string(output))
	if commit == "" {
		return "", fmt.Errorf("repository has no commit")
	}
	return commit, nil
}
