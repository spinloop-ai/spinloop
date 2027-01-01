package workflowrepo

import (
	"fmt"
	"sync"

	"github.com/spinloop-ai/spinloop/internal/workflow"
)

// Resolver loads repository workflows and memoises them for one factory run.
type Resolver struct {
	cache       *Cache
	mu          sync.Mutex
	definitions map[string]workflow.Definition
}

// NewResolver creates a per-run resolver over cache.
func NewResolver(cache *Cache) *Resolver {
	return &Resolver{cache: cache, definitions: map[string]workflow.Definition{}}
}

// Resolve returns the validated definition for ref, fetching it into the cache
// when it is not already present. A successful resolution is reused for the
// lifetime of the resolver.
func (r *Resolver) Resolve(ref Reference) (workflow.Definition, error) {
	if r == nil || r.cache == nil {
		return workflow.Definition{}, fmt.Errorf("workflow resolver has no cache")
	}
	key := ref.Repo.Canonical + "\x00" + ref.Path
	r.mu.Lock()
	defer r.mu.Unlock()
	if def, ok := r.definitions[key]; ok {
		return def, nil
	}
	if err := r.cache.ensure(ref); err != nil {
		label := SafeReferenceForError(ref.ID())
		return workflow.Definition{}, fmt.Errorf("resolving workflow %q: %w; run spinloop workflow pull %q", label, err, label)
	}
	dir, err := r.cache.workflowDir(ref)
	if err != nil {
		return workflow.Definition{}, err
	}
	def, err := ReadDefinition(ref, dir)
	if err != nil {
		label := SafeReferenceForError(ref.ID())
		return workflow.Definition{}, fmt.Errorf("resolving workflow %q: %w; run spinloop workflow pull %q", label, err, label)
	}
	r.definitions[key] = def
	return def, nil
}
