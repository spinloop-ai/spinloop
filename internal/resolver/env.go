package resolver

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spinloop-ai/spinloop/internal/config"
	"github.com/spinloop-ai/spinloop/internal/envref"
	"github.com/spinloop-ai/spinloop/internal/opencode"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
	"github.com/spinloop-ai/spinloop/internal/spinloopsrc"
)

// environmentLookup is a scoped environment view. Keys touched by a Spinloop
// are answered from its own map; all other keys retain the process-environment
// fallback used by the existing expansion grammar.
type environmentLookup func(string) (string, bool)

// layerEnvironment applies the established precedence without changing the
// process environment: the process environment beats the adjacent .env, and
// Spinloop ENV instructions beat both. Values are expanded in file order, so a
// later ENV can refer to an earlier one. The config-directory override is
// restored from the captured process value: a file layer must never redirect
// the registry or daemon state during derivation.
func layerEnvironment(selection spinloop.Selection, source string) (map[string]string, environmentLookup, error) {
	keys := map[string]bool{config.DirEnvVar: true}
	var dotenv map[string]string
	if !spinloopsrc.IsURL(source) {
		vars, err := opencode.ParseEnvFile(filepath.Join(filepath.Dir(source), ".env"))
		if err != nil {
			return nil, nil, fmt.Errorf("reading the .env beside the Spinloop: %w", err)
		}
		dotenv = vars
		for key := range vars {
			keys[key] = true
		}
	}
	for _, entry := range selection.Env {
		keys[entry.Key] = true
	}

	// Capture the process values once. In particular, restoring the config
	// directory must use this snapshot rather than a value another goroutine
	// may have changed while resolution was in progress.
	environment := make(map[string]string, len(keys))
	process := make(map[string]string, len(keys))
	processSet := make(map[string]bool, len(keys))
	scoped := make(map[string]bool, len(keys))
	for key := range keys {
		scoped[key] = true
		value, ok := os.LookupEnv(key)
		process[key] = value
		processSet[key] = ok
		if ok {
			environment[key] = value
		}
	}
	for key, value := range dotenv {
		// As in the CLI's existing environment layering, an empty process
		// value is a gap that .env may fill.
		if environment[key] == "" {
			environment[key] = value
		}
	}

	lookup := func(key string) (string, bool) {
		if scoped[key] {
			value, ok := environment[key]
			return value, ok
		}
		return os.LookupEnv(key)
	}
	for _, entry := range selection.Env {
		value, err := envref.ExpandWithLookup(entry.Value, lookup)
		if err != nil {
			return nil, nil, fmt.Errorf("ENV %s: %w", entry.Key, err)
		}
		environment[entry.Key] = value
	}
	if processSet[config.DirEnvVar] {
		environment[config.DirEnvVar] = process[config.DirEnvVar]
	} else {
		delete(environment, config.DirEnvVar)
	}
	return environment, lookup, nil
}

// resolveSelection resolves scalar Spinloop instructions against the process
// environment. Alias resolution uses resolveSelectionWithLookup instead.
func resolveSelection(selection spinloop.Selection) (spinloop.Selection, error) {
	return resolveSelectionWithLookup(selection, nil)
}

// resolveSelectionWithLookup resolves scalar Spinloop instructions against a
// scoped environment. PARAM and ENV values deliberately remain for their own
// consumers so each family is expanded exactly once.
func resolveSelectionWithLookup(selection spinloop.Selection, lookup environmentLookup) (spinloop.Selection, error) {
	out := selection
	fields := []struct {
		keyword string
		value   *string
	}{
		{"PROVIDER", &out.Provider},
		{"MODEL", &out.Model},
		{"ALIAS", &out.Alias},
		{"CONTEXT", &out.Context},
		{"OUTPUT", &out.Output},
		{"PARALLEL", &out.Parallel},
		{"BASEURL", &out.BaseURL},
		{"PRESET", &out.Preset},
	}
	for _, field := range fields {
		value, err := envref.ExpandWithLookup(*field.value, lookup)
		if err != nil {
			return spinloop.Selection{}, fmt.Errorf("%s: %w", field.keyword, err)
		}
		*field.value = value
	}
	return out, nil
}
