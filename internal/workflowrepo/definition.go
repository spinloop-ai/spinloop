package workflowrepo

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/spinloop-ai/spinloop/internal/workflow"
	"github.com/spinloop-ai/spinloop/internal/yamlutil"
)

// DefinitionFile is the required definition filename in a repository workflow
// directory.
const DefinitionFile = "workflow.yaml"

// ReadDefinition reads and validates one cached or checked-out workflow
// bundle. The reference is included in errors so callers can identify the
// exact repository and path that failed.
func ReadDefinition(ref Reference, dir string) (workflow.Definition, error) {
	if _, err := CleanPath(ref.Path); err != nil {
		return workflow.Definition{}, err
	}
	label := SafeReferenceForError(ref.ID())
	path := filepath.Join(dir, DefinitionFile)
	info, err := os.Lstat(path)
	if err != nil {
		return workflow.Definition{}, fmt.Errorf("workflow %q: reading %s: %w", label, SafeReferenceForError(path), err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return workflow.Definition{}, fmt.Errorf("workflow %q: %s is not a regular file", label, SafeReferenceForError(path))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return workflow.Definition{}, fmt.Errorf("workflow %q: reading %s: %w", label, SafeReferenceForError(path), err)
	}
	if err := yamlutil.ValidateDocument(data); err != nil {
		return workflow.Definition{}, fmt.Errorf("workflow %q: parsing %s: %w", label, SafeReferenceForError(path), err)
	}
	var def workflow.Definition
	if err := yaml.Unmarshal(data, &def); err != nil {
		return workflow.Definition{}, fmt.Errorf("workflow %q: parsing %s: %w", label, SafeReferenceForError(path), err)
	}
	def = def.ApplyContext()
	if err := workflow.ValidateDefinition(def); err != nil {
		return workflow.Definition{}, fmt.Errorf("workflow %q: %w", label, err)
	}
	return def, nil
}
