// Package resolver turns a daemon-local Spinloop alias into one immutable
// resolution snapshot. It composes the existing registry, Spinloop parser,
// source/preset readers, environment reference expansion, and inference deploy
// config; it does not define another Spinloop grammar.
//
// A Snapshot is the input to both metadata and start operations. In particular,
// the source, adjacent .env, and preset are each read once while deriving the
// deployment, so a caller never derives from a mixture of two file versions.
package resolver

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/config"
	"github.com/spinloop-ai/spinloop/internal/inference"
	"github.com/spinloop-ai/spinloop/internal/preset"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
	"github.com/spinloop-ai/spinloop/internal/spinloopsrc"
)

// SourceKind identifies where a resolved Spinloop came from.
type SourceKind string

const (
	// SourceLocal is a filesystem Spinloop.
	SourceLocal SourceKind = "local"
	// SourceRemote is an HTTP(S) Spinloop.
	SourceRemote SourceKind = "remote"
)

var (
	// ErrInvalidAlias reports an API value that is not a plain registry alias.
	ErrInvalidAlias = errors.New("invalid alias")
	// ErrAliasNotFound reports a well-formed alias absent from the daemon's
	// registry. Callers can map this to an actionable not-found response.
	ErrAliasNotFound = errors.New("alias not found")
)

// Snapshot is everything derived from one alias resolution operation.
//
// Environment contains only variables touched by the adjacent .env or the
// Spinloop's ENV instructions, plus the config-directory key needed to preserve
// the registry location. It can contain credentials: it is resolution state,
// not an API response field, and must not be serialised wholesale.
type Snapshot struct {
	Alias        string
	Source       string
	SourceKind   SourceKind
	Selection    spinloop.Selection
	Environment  map[string]string
	DeployConfig inference.DeployConfig
	// ResolvedParams and Preset are the already resolved command inputs from
	// this snapshot. They let the foreground argv builder run again without a
	// second source read or a different environment expansion.
	ResolvedParams []preset.Param
	Preset         *preset.Preset
	PresetPath     string
	// EngineAPIKey is the credential resolved for this alias start only. It is
	// resolution state, never an API response field, and must not be persisted
	// as daemon-wide configuration or reused by a later start.
	EngineAPIKey string
}

// Resolver resolves aliases using spinloop's own machine-local configuration.
// The function fields are private seams for unit tests; New returns the
// production resolver.
type Resolver struct {
	loadConfig func() (*config.File, error)
	fetch      func(string) ([]byte, error)
}

// New returns a resolver backed by the process's spinloop config and the
// existing source reader.
func New() *Resolver {
	return &Resolver{loadConfig: config.Load, fetch: spinloopsrc.Fetch}
}

// LookupAlias resolves name only in the daemon's own alias registry. It never
// treats a path or URL as an alias and never falls back to a working-directory
// Spinloop or a fleet file.
func LookupAlias(name string) (string, error) {
	return New().LookupAlias(name)
}

// LookupAlias resolves name only in the daemon's own alias registry.
func (r *Resolver) LookupAlias(name string) (string, error) {
	if err := ValidateAlias(name); err != nil {
		return "", err
	}
	load := r.loadConfig
	if load == nil {
		load = config.Load
	}
	file, err := load()
	if err != nil {
		return "", fmt.Errorf("reading the daemon alias registry: %w", err)
	}
	target, ok := file.Alias(name)
	if !ok {
		return "", fmt.Errorf("%w %q; register it with `spinloop alias`", ErrAliasNotFound, name)
	}
	return target, nil
}

// ListAliases returns the daemon registry's alias names in stable order.
func ListAliases() ([]string, error) {
	return New().ListAliases()
}

// ListAliases returns the daemon registry's alias names in stable order.
func (r *Resolver) ListAliases() ([]string, error) {
	load := r.loadConfig
	if load == nil {
		load = config.Load
	}
	file, err := load()
	if err != nil {
		return nil, fmt.Errorf("reading the daemon alias registry: %w", err)
	}
	return file.AliasNames(), nil
}

// ResolveAlias resolves and derives an alias in one snapshot.
func ResolveAlias(name string) (Snapshot, error) {
	return New().ResolveAlias(name)
}

// ResolveAlias resolves and derives an alias in one snapshot. The returned
// deployment is complete; executors remain the caller's responsibility.
func (r *Resolver) ResolveAlias(name string) (snapshot Snapshot, err error) {
	// Resolution errors can contain source paths, remote references, or raw
	// parser input. Keep their causes available to errors.Is, but do not expose
	// that text through Error: remote Spinloop and preset content is untrusted.
	defer func() {
		if err != nil {
			snapshot = Snapshot{}
			err = sanitiseAliasError(err)
		}
	}()

	target, err := r.LookupAlias(name)
	if err != nil {
		return Snapshot{}, err
	}
	source, selection, err := r.readSource(name, target)
	if err != nil {
		return Snapshot{}, err
	}
	// Check the raw PRESET before environment expansion can erase an unsafe
	// URL or turn a credential reference into a different outbound URL. Plain
	// local path variables remain valid and are checked again after expansion.
	if err := spinloopsrc.ValidateReference(selection.Preset); err != nil {
		return Snapshot{}, err
	}

	environment, lookup, err := layerEnvironment(selection, source)
	if err != nil {
		return Snapshot{}, err
	}

	resolved, err := resolveSelectionWithLookup(selection, lookup)
	if err != nil {
		return Snapshot{}, err
	}
	fetch := r.fetch
	if fetch == nil {
		fetch = spinloopsrc.Fetch
	}
	derived, err := deriveAliasDeploymentSnapshotWithLookup(resolved, source, fetch, lookup)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{
		Alias:          name,
		Source:         source,
		SourceKind:     sourceKind(source),
		Selection:      resolved,
		Environment:    environment,
		DeployConfig:   derived.config,
		ResolvedParams: derived.resolvedParams,
		Preset:         derived.preset,
		PresetPath:     derived.presetPath,
		EngineAPIKey:   derived.engineAPIKey,
	}, nil
}

// aliasResolutionError hides untrusted resolver input while retaining the
// original cause for errors.Is and errors.As callers.
type aliasResolutionError struct {
	cause error
}

func (e *aliasResolutionError) Error() string {
	return "alias resolution failed; check the daemon-local Spinloop, .env, ENV, and preset configuration"
}

func (e *aliasResolutionError) Unwrap() error { return e.cause }

// sanitiseAliasError is the display boundary for alias resolution. Typed
// registry and preflight errors remain distinguishable, but no source path,
// URL, parser line, environment value, or credential is included in Error.
func sanitiseAliasError(err error) error {
	switch {
	case errors.Is(err, ErrInvalidAlias):
		return fmt.Errorf("%w: use a registered alias name, not a path or URL", ErrInvalidAlias)
	case errors.Is(err, ErrAliasNotFound):
		return fmt.Errorf("%w; register it with `spinloop alias`", ErrAliasNotFound)
	case errors.Is(err, spinloopsrc.ErrUnsafeReference):
		return fmt.Errorf("%w: check the source or preset reference", spinloopsrc.ErrUnsafeReference)
	case errors.Is(err, spinloopsrc.ErrNotFound), os.IsNotExist(err):
		return fmt.Errorf("alias Spinloop or preset source not found; check the source or re-point the alias")
	default:
		return &aliasResolutionError{cause: err}
	}
}

// ValidateAlias checks an alias API value before any registry or source access.
// It is deliberately stricter than registry registration: an API path is never
// a request to look up a file, and HTTP(S)-shaped or :// values are never aliases.
func ValidateAlias(name string) error {
	return validAPIAlias(name)
}

// validAPIAlias is deliberately stricter than registry registration: an API
// path is never a request to look up a file, and HTTP(S)-shaped or :// values
// are never aliases. Other colon-containing registry names remain valid.
func validAPIAlias(name string) error {
	if err := config.ValidAliasName(name); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidAlias, err)
	}
	lower := strings.ToLower(name)
	if spinloopsrc.IsURL(name) || strings.HasPrefix(lower, "http:") ||
		strings.HasPrefix(lower, "https:") || strings.Contains(name, "://") {
		// Registry names may contain colons (for example `foo:bar` or
		// `mailto:user@example.com`), but HTTP(S)-shaped values and any `://`
		// form are never aliases. Do not echo the supplied value: it may carry
		// a credential in a URL userinfo or query.
		return fmt.Errorf("%w: use a registered alias name, not a URL", ErrInvalidAlias)
	}
	return nil
}

func (r *Resolver) readSource(alias, target string) (string, spinloop.Selection, error) {
	// Validate before IsURL, Stat, or the fetch seam: an invalid URL-shaped
	// reference must not become a local path or reach an injected fetcher.
	if err := spinloopsrc.ValidateReference(target); err != nil {
		return "", spinloop.Selection{}, err
	}
	if spinloopsrc.IsURL(target) {
		if strings.HasSuffix(target, "/") {
			target += spinloop.DefaultFile
		}
	} else {
		info, err := os.Stat(target)
		if err != nil {
			if os.IsNotExist(err) {
				return "", spinloop.Selection{}, fmt.Errorf(
					"alias %q points at a missing Spinloop; re-point it with `spinloop alias -n %s <path>` or drop it with `spinloop unalias %s`",
					alias, alias, alias)
			}
			return "", spinloop.Selection{}, fmt.Errorf("reading alias %q source: %w", alias, err)
		}
		if info.IsDir() {
			target = filepath.Join(target, spinloop.DefaultFile)
		}
	}
	fetch := r.fetch
	if fetch == nil {
		fetch = spinloopsrc.Fetch
	}
	data, err := fetch(target)
	if err != nil {
		return "", spinloop.Selection{}, fmt.Errorf("reading Spinloop for alias %q: %w", alias, err)
	}
	selection, err := spinloop.Parse(data)
	if err != nil {
		return "", spinloop.Selection{}, fmt.Errorf("parsing Spinloop for alias %q: %w", alias, err)
	}
	return target, selection, nil
}

func sourceKind(source string) SourceKind {
	if spinloopsrc.IsURL(source) {
		return SourceRemote
	}
	return SourceLocal
}
