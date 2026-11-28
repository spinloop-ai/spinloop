// Package harness abstracts the coding agent that spinloop configures. opencode,
// Pi, lucinate and strands are the supported harnesses; each knows how to apply,
// remove and read back a provider selection in its own config format.
//
// The active harness is chosen at runtime — never from a Spinloop file, so an
// Spinloop stays portable across harnesses — with this precedence:
//
//	--harness/-H flag  >  SPINLOOP_HARNESS env  >  stored preference  >  opencode
//
// The stored preference lives in ${XDG_CONFIG_HOME:-~/.config}/spinloop/config.json
// and is managed with `spinloop harness --set <name>`. That file is owned by
// internal/config, which shares it with the Spinloop alias registry; this package
// only reads and writes the one field.
package harness

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/catalog"
	"github.com/spinloop-ai/spinloop/internal/config"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
)

// HarnessEnv is the environment variable that selects the harness.
const HarnessEnv = "SPINLOOP_HARNESS"

// Default is the harness used when nothing else selects one.
const Default = "opencode"

// ProviderState is one configured provider read back from a harness config: its
// model keys (sorted), base URL, and per-model context and output limits. It is
// what `spinloop export` reconstructs a Spinloop from.
type ProviderState struct {
	ModelKeys []string
	BaseURL   string
	Contexts  map[string]int
	Outputs   map[string]int
}

// Summary is the result of an Apply: the config file written, the chosen
// default model (may be empty — Pi has no default-model setting), and any
// harness-specific notes to show the user.
type Summary struct {
	ConfigPath   string
	DefaultModel string
	Notes        []string
}

// Harness configures one coding agent.
type Harness interface {
	// Name is the harness's identifier (e.g. "opencode").
	Name() string
	// Command is the executable that launches the harness (e.g. "opencode").
	Command() string
	// ConfigPath returns the harness config file this harness writes.
	ConfigPath() (string, error)
	// Apply writes a single provider selection into the harness config.
	// contextWindow and outputTokens, when > 0, are the resolved limits to set.
	// When setDefaultModel is set, the harness's default model is made the
	// selection's — what a launch that wears the selection wants. A caller
	// that names its model itself (the orchestrator dispatching a one-shot
	// item) leaves it unset, so the harness's default stays as it was.
	// resolve looks up an API key variable — see opencode.EnvResolver, which
	// builds one from the Spinloop's directory.
	Apply(p *catalog.Provider, sel spinloop.Selection, contextWindow, outputTokens int, setDefaultModel bool, resolve func(string) string) (Summary, error)
	// Remove removes a provider, or specific model keys within it. With no
	// modelKeys the whole provider is removed. Returns the number of removals.
	Remove(providerID string, modelKeys []string) (int, error)
	// State reports each configured provider plus the top-level default model
	// ("" when the harness has no such concept).
	State() (providers map[string]ProviderState, defaultModel string, err error)
}

// ConfigRenderer is a Harness whose provider config can be rendered fresh —
// carrying one provider and nothing merged in from any existing file. It is
// what a scoped, per-launch config (the docker dispatch backend's) is built
// from, so it is a separate interface from Harness rather than a method
// every harness must have: lucinate has no one-shot form (see
// dispatch.oneShot), so the orchestrator never dispatches it under any
// backend, and there is nothing for it to render.
type ConfigRenderer interface {
	// RenderProviderConfig returns a fresh config file's bytes, carrying
	// only this one provider selection — the same content Apply would
	// write were ConfigPath() empty, without writing it there.
	RenderProviderConfig(p *catalog.Provider, sel spinloop.Selection, resolve func(string) string) ([]byte, error)
}

// registry holds the available harnesses by name.
var registry = map[string]Harness{
	"opencode": opencodeHarness{},
	"pi":       piHarness{},
	"lucinate": lucinateHarness{},
	"strands":  strandsHarness{},
}

// Names returns the available harness names in stable order.
func Names() []string {
	names := make([]string, 0, len(registry))
	for n := range registry {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Lookup returns the harness with the given name.
func Lookup(name string) (Harness, bool) {
	h, ok := registry[name]
	return h, ok
}

// Resolve selects the active harness from the flag value, the SPINLOOP_HARNESS
// env var, the stored preference, then the default, in that order. It returns
// the harness and a short label naming where the choice came from.
func Resolve(flag string) (Harness, string, error) {
	name, source := flag, "--harness flag"
	if name == "" {
		if env := os.Getenv(HarnessEnv); env != "" {
			name, source = env, HarnessEnv
		}
	}
	if name == "" {
		if pref, _ := LoadPreference(); pref != "" {
			name, source = pref, "stored preference"
		}
	}
	if name == "" {
		name, source = Default, "default"
	}
	h, ok := registry[name]
	if !ok {
		return nil, "", fmt.Errorf("unknown harness %q (available: %s)", name, strings.Join(Names(), ", "))
	}
	return h, source, nil
}

// PreferencePath returns the path to spinloop's own config file, where the
// default-harness preference is stored.
func PreferencePath() (string, error) { return config.Path() }

// LoadPreference returns the stored default harness, or "" when none is set.
func LoadPreference() (string, error) {
	f, err := config.Load()
	if err != nil {
		return "", err
	}
	return f.Harness, nil
}

// SavePreference stores name as the default harness, validating it first. Only
// the harness field is touched: everything else in spinloop's config (the alias
// registry) survives, because the write is a read-modify-write.
func SavePreference(name string) error {
	if _, ok := registry[name]; !ok {
		return fmt.Errorf("unknown harness %q (available: %s)", name, strings.Join(Names(), ", "))
	}
	return config.Update(func(f *config.File) error {
		f.Harness = name
		return nil
	})
}
