package resolver

import (
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/contextsize"
	"github.com/spinloop-ai/spinloop/internal/envref"
	"github.com/spinloop-ai/spinloop/internal/inference"
	"github.com/spinloop-ai/spinloop/internal/preset"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
	"github.com/spinloop-ai/spinloop/internal/spinloopsrc"
)

// engineSpec is the runner-neutral part of the existing serve/daemon engine
// table needed for derivation. The executor still owns binaries and subcommands;
// this table only describes how a deploy config and its passthrough args are
// interpreted by those engines.
type engineSpec struct {
	dialect     preset.Dialect
	modelFlags  []string
	modelKey    string
	contextKey  string
	parallelKey string
	needsModel  bool
}

// derivedDeployment keeps a daemon-local credential beside, rather than inside,
// the serialisable deployment config. The config is what every executor shares;
// the credential is consumed only by the alias-start snapshot.
type derivedDeployment struct {
	config         inference.DeployConfig
	engineAPIKey   string
	resolvedParams []preset.Param
	preset         *preset.Preset
	presetPath     string
}

var daemonEngines = map[string]engineSpec{
	"llamacpp": {
		dialect:     preset.LlamaCpp,
		modelFlags:  []string{"hf-repo", "model", "hf-file"},
		modelKey:    "hf",
		contextKey:  "ctx-size",
		parallelKey: "parallel",
		needsModel:  true,
	},
	"vllm": {
		dialect:     preset.VLLM,
		modelKey:    "hf-repo",
		contextKey:  "max-model-len",
		parallelKey: "max-num-seqs",
		needsModel:  true,
	},
	"mtplx": {
		dialect:     preset.MTPLX,
		modelFlags:  []string{"model"},
		modelKey:    "model",
		contextKey:  "context-window",
		parallelKey: "max-active-requests",
		needsModel:  true,
	},
	"omlx": {
		dialect:     preset.OMLX,
		parallelKey: "max-concurrent-requests",
	},
	"unsloth": {
		dialect:     preset.Unsloth,
		modelFlags:  []string{"model"},
		modelKey:    "model",
		contextKey:  "context-length",
		parallelKey: "parallel",
		needsModel:  true,
	},
}

// daemonOwnedFlags are computed by the daemon from DeployConfig when it builds
// argv. Host, port, and companion paths remain operator settings on a local
// node, so they are intentionally absent. Credential flags are always removed:
// alias starts handle credentials separately from passthrough serve args.
var daemonOwnedFlags = map[string]bool{
	"model":                   true,
	"model-url":               true,
	"hf-repo":                 true,
	"hf-file":                 true,
	"hf-token":                true,
	"api-key":                 true,
	"api-key-file":            true,
	"ctx-size":                true,
	"max-model-len":           true,
	"context-window":          true,
	"context-length":          true,
	"alias":                   true,
	"served-model-name":       true,
	"model-id":                true,
	"metrics":                 true,
	"parallel":                true,
	"max-num-seqs":            true,
	"max-concurrent-requests": true,
	"max-active-requests":     true,
	// MTPLX adds --download itself when it reconstructs the selection from a
	// deploy config. Do not also carry a preset's copy as a trailing argument.
	"download": true,
}

// DeploymentOptions describes the destination-specific policy around the
// shared Spinloop-to-deploy derivation. Runner and Owns are supplied by the
// CLI's existing deploy targets; the zero value is the daemon/node policy,
// including carrying BASEURL into ServeArgs. DropBaseURL is for destinations
// such as the cloud that assign their own bind. Owns receives a key already
// canonicalised in the selected runner's dialect.
type DeploymentOptions struct {
	Runner         func(provider string) (string, error)
	RequireContext bool
	SeedsWeights   bool
	Owns           func(canonicalKey string) bool
	DropBaseURL    bool
	Fetch          func(string) ([]byte, error)
}

// DeriveDeployment turns an already scalar-resolved Spinloop selection and its
// source into one deployment. The preset, when present, is fetched and parsed
// here from the caller's snapshot; no second source read is hidden in this
// function. Cloud, fleet-node, and daemon callers supply only their destination
// policy, while parsing, layering, runner dialects, and deployment fields stay
// shared.
func DeriveDeployment(selection spinloop.Selection, source string, options DeploymentOptions) (inference.DeployConfig, error) {
	result, err := deriveDeploymentResult(selection, source, options)
	if err != nil && (spinloopsrc.IsURL(source) || spinloopsrc.IsURL(selection.Preset)) {
		return inference.DeployConfig{}, &remoteSourceError{cause: err}
	}
	return result.config, err
}

// remoteSourceError keeps remote derivation diagnostics independent of raw
// remote content while retaining the cause for errors.Is and errors.As.
type remoteSourceError struct {
	cause error
}

func (e *remoteSourceError) Error() string {
	return "remote Spinloop or preset resolution failed; check the source configuration"
}

func (e *remoteSourceError) Unwrap() error { return e.cause }

func deriveDeploymentResult(selection spinloop.Selection, source string, options DeploymentOptions) (derivedDeployment, error) {
	return deriveDeploymentResultWithLookup(selection, source, options, nil)
}

func deriveDeploymentResultWithLookup(selection spinloop.Selection, source string, options DeploymentOptions, lookup environmentLookup) (derivedDeployment, error) {
	var deploy inference.DeployConfig
	engineAPIKey := ""
	var resolvedParams []preset.Param
	var resolvedPreset *preset.Preset
	var resolvedPresetPath string
	result := func() derivedDeployment {
		return derivedDeployment{
			config: deploy, engineAPIKey: engineAPIKey,
			resolvedParams: resolvedParams, preset: resolvedPreset, presetPath: resolvedPresetPath,
		}
	}

	runner := selection.Provider
	if options.Runner != nil {
		var err error
		runner, err = options.Runner(selection.Provider)
		if err != nil {
			return result(), err
		}
	}
	spec, ok := daemonEngines[runner]
	if !ok {
		return result(), fmt.Errorf("PROVIDER %q cannot be served by the daemon", selection.Provider)
	}
	deploy.Runner = runner

	fetch := options.Fetch
	if fetch == nil {
		fetch = spinloopsrc.Fetch
	}
	var global, presetParams []preset.Param
	if selection.Preset != "" {
		if err := spinloopsrc.ValidateReference(selection.Preset); err != nil {
			return result(), err
		}
		presetPath, err := spinloopsrc.Resolve(source, selection.Preset)
		if err != nil {
			return result(), err
		}
		// Resolve can join a relative reference to a URL base. Validate the
		// final reference as well as the input before calling any fetch seam.
		if err := spinloopsrc.ValidateReference(presetPath); err != nil {
			return result(), err
		}
		presetLabel := presetPath
		if spinloopsrc.IsURL(presetPath) {
			// Do not let a wrapping error re-introduce a remote path that may
			// contain a credential even though Fetch's own diagnostic is safe.
			presetLabel = "remote"
		}
		data, err := fetch(presetPath)
		if err != nil {
			return result(), fmt.Errorf("reading preset %s: %w", presetLabel, err)
		}
		parsed, err := preset.ParseWithLookup(data, lookup)
		if err != nil {
			return result(), fmt.Errorf("%s: %w", presetLabel, err)
		}
		section, err := parsed.Select(selection.Alias)
		if err != nil {
			return result(), fmt.Errorf("%s: %w", presetLabel, err)
		}
		global, presetParams = parsed.Global, section.Params
		resolvedPreset = &parsed
		resolvedPresetPath = presetPath
	}

	paramLayer, err := selectionParamsWithLookup(selection, lookup)
	resolvedParams = paramLayer
	if err != nil {
		return result(), err
	}
	// Keep the resolved api-key value for an alias start before owned flags are
	// removed from ServeArgs. Only a literal api-key gates the engine: an
	// api-key-file reference is deliberately not read, which would turn a
	// stored key into a fallback for a later start.
	engineAPIKey = localEngineAPIKey(spec.dialect, global, presetParams, paramLayer)

	// The model falls back in the Spinloop's own order: MODEL, then a PARAM
	// naming the model for a runner that takes it as a flag, then the preset's
	// model key. Each lookup uses the selected runner's dialect, so a key that
	// means something to llama.cpp is not silently borrowed by vLLM or MTPLX.
	model := selection.Model
	if model == "" {
		model, _ = paramModel(spec, paramLayer)
	}
	if model == "" {
		model = presetModel(spec, global, presetParams)
	}
	if model == "" && spec.needsModel {
		fix := fmt.Sprintf("set MODEL in %s, or %s in its preset", source, spec.modelKey)
		if len(spec.modelFlags) > 0 {
			fix += ", or a PARAM naming the model"
		}
		return result(), fmt.Errorf("nothing to deploy: %s", fix)
	}
	if options.SeedsWeights && isLocalModelPath(model) {
		return result(), fmt.Errorf(
			"cannot deploy the local model file %q: the cloud downloads weights from Hugging Face, so name a repo (org/model:QUANT)",
			model)
	}
	deploy.ModelID, deploy.Quant = splitModelQuant(model)

	context := selection.Context
	contextFromPreset := false
	if context == "" && spec.contextKey != "" {
		context = presetValue(spec.dialect, spec.contextKey, global, presetParams, paramLayer)
		contextFromPreset = context != ""
	}
	if context == "" && options.RequireContext {
		return result(), fmt.Errorf("no context size: set CONTEXT in %s, or %s in its preset, or a PARAM naming it", source, spec.contextKey)
	}
	if context != "" {
		n, err := contextsize.Parse(context)
		if err != nil {
			return result(), err
		}
		deploy.ContextSize = n
	}

	parallel := selection.Parallel
	if parallel == "" && spec.parallelKey != "" {
		parallel = presetValue(spec.dialect, spec.parallelKey, global, presetParams, paramLayer)
	}
	if parallel != "" {
		n, err := parseParallel(parallel)
		if err != nil {
			return result(), err
		}
		deploy.Parallel = n
	}
	// Only llama.cpp multiplies context by PARALLEL. Keep the marker out of
	// other runners' configs, where it has no behavioural effect.
	if contextFromPreset && runner == "llamacpp" && deploy.Parallel > 0 {
		deploy.ContextFromPreset = true
	}

	deploy.ServedModelName = selection.Alias
	if deploy.ServedModelName == "" {
		deploy.ServedModelName = deploy.ModelID
	}

	if options.SeedsWeights {
		deploy.Companions = companionsFrom(global, presetParams, paramLayer)
	}

	owns := options.Owns
	if owns == nil {
		owns = func(canonicalKey string) bool { return daemonOwnedFlags[canonicalKey] }
	}
	layers := [][]preset.Param{
		dropOwned(spec.dialect, owns, global),
		dropOwned(spec.dialect, owns, presetParams),
		dropOwned(spec.dialect, owns, paramLayer),
	}
	if !options.DropBaseURL && selection.BaseURL != "" {
		bind, err := bindAddressParams(selection.BaseURL)
		if err != nil {
			return result(), err
		}
		layers = append(layers, bind)
	}
	deploy.ServeArgs = spec.dialect.Flags(layers...)
	if deploy.ServeArgs == nil {
		deploy.ServeArgs = []string{}
	}
	return result(), nil
}

// deriveDeployment keeps the original private seam for callers that only need
// the deployment config.
func deriveDeployment(selection spinloop.Selection, source string, fetch func(string) ([]byte, error)) (inference.DeployConfig, error) {
	result, err := deriveDeploymentResult(selection, source, DeploymentOptions{Fetch: fetch})
	return result.config, err
}

// deriveAliasDeployment additionally returns the credential for this alias
// start, separately from the serialisable deployment config.
func deriveAliasDeployment(selection spinloop.Selection, source string, fetch func(string) ([]byte, error)) (inference.DeployConfig, string, error) {
	return deriveAliasDeploymentWithLookup(selection, source, fetch, nil)
}

func deriveAliasDeploymentSnapshotWithLookup(selection spinloop.Selection, source string, fetch func(string) ([]byte, error), lookup environmentLookup) (derivedDeployment, error) {
	return deriveDeploymentResultWithLookup(selection, source, DeploymentOptions{Fetch: fetch}, lookup)
}

func deriveAliasDeploymentWithLookup(selection spinloop.Selection, source string, fetch func(string) ([]byte, error), lookup environmentLookup) (inference.DeployConfig, string, error) {
	result, err := deriveAliasDeploymentSnapshotWithLookup(selection, source, fetch, lookup)
	return result.config, result.engineAPIKey, err
}

// localEngineAPIKey resolves the last api-key value across the same ordered
// layers used to render engine arguments. api-key-file and hf-token are not
// engine-gate credentials and are intentionally not consulted here.
func localEngineAPIKey(dialect preset.Dialect, layers ...[]preset.Param) string {
	key := ""
	for _, layer := range layers {
		for _, param := range layer {
			if dialect.CanonicalKey(param.Key) == "api-key" {
				key = strings.TrimSpace(param.Value)
			}
		}
	}
	return key
}

// selectionParams resolves PARAM values against the same scoped environment
// used for scalar instructions and preset parsing.
func selectionParams(selection spinloop.Selection) ([]preset.Param, error) {
	return selectionParamsWithLookup(selection, nil)
}

func selectionParamsWithLookup(selection spinloop.Selection, lookup environmentLookup) ([]preset.Param, error) {
	var params []preset.Param
	for _, param := range selection.Params {
		value, err := envref.ExpandWithLookup(param.Value, lookup)
		if err != nil {
			return nil, fmt.Errorf("PARAM %s: %w", param.Key, err)
		}
		params = append(params, preset.Param{Key: param.Key, Value: value})
	}
	return params, nil
}

func paramModel(spec engineSpec, params []preset.Param) (string, bool) {
	var model string
	found := false
	for _, param := range params {
		key := spec.dialect.CanonicalKey(param.Key)
		for _, flag := range spec.modelFlags {
			if key == flag && param.Value != "" {
				model, found = param.Value, true
			}
		}
	}
	return model, found
}

// presetModel finds the model reference in a preset using only the selected
// runner's vocabulary. Keep the established modelKey lookup first, then accept
// the other model flags (llama.cpp's model and hf-file, for example). PARAMs
// are deliberately not included here: callers check them before this fallback.
func presetModel(spec engineSpec, layers ...[]preset.Param) string {
	if spec.modelKey != "" {
		if model := presetValue(spec.dialect, spec.modelKey, layers...); model != "" {
			return model
		}
	}
	for _, flag := range spec.modelFlags {
		if model := presetValue(spec.dialect, flag, layers...); model != "" {
			return model
		}
	}
	return ""
}

// presetValue returns the last value for key across layers, using the selected
// engine's dialect rather than assuming llama.cpp's aliases.
func presetValue(dialect preset.Dialect, key string, layers ...[]preset.Param) string {
	if key == "" {
		return ""
	}
	want := dialect.CanonicalKey(key)
	value := ""
	for _, layer := range layers {
		for _, param := range layer {
			if dialect.CanonicalKey(param.Key) == want {
				value = param.Value
			}
		}
	}
	return value
}

func dropOwned(dialect preset.Dialect, owned func(string) bool, params []preset.Param) []preset.Param {
	var kept []preset.Param
	for _, param := range params {
		canonical := dialect.CanonicalKey(param.Key)
		drop := owned(canonical)
		// Companion locations are destination-owned regardless of the engine
		// dialect. In particular, a cloud must not leak an llama.cpp-style `md`
		// or `mm` path merely because vLLM or MTPLX does not define that alias.
		if !drop && isCompanionFlag(param) {
			drop = owned(preset.CanonicalKey(param.Key))
		}
		if !drop {
			kept = append(kept, param)
		}
	}
	return kept
}

func isCompanionFlag(param preset.Param) bool {
	switch preset.CanonicalKey(param.Key) {
	case "spec-draft-model", "mmproj":
		return true
	default:
		return false
	}
}

func splitModelQuant(model string) (repo, quant string) {
	if i := strings.Index(model, ":"); i >= 0 {
		return model[:i], model[i+1:]
	}
	return model, ""
}

func parseParallel(value string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid PARALLEL %q: must be a positive integer", value)
	}
	return n, nil
}

// companionsFrom collects the companion weights a preset names, as role ->
// filename. Cloud deployments ship only the basename; local nodes retain their
// own paths in ServeArgs.
func companionsFrom(layers ...[]preset.Param) map[string]string {
	roles := map[string]string{
		"spec-draft-model": "draft",
		"mmproj":           "mmproj",
	}
	companions := map[string]string{}
	for _, layer := range layers {
		for _, param := range layer {
			role, ok := roles[preset.CanonicalKey(param.Key)]
			if !ok || strings.TrimSpace(param.Value) == "" {
				continue
			}
			companions[role] = filepath.Base(strings.TrimSpace(param.Value))
		}
	}
	if len(companions) == 0 {
		return nil
	}
	return companions
}

// isLocalModelPath mirrors serve's distinction between a repository reference
// and a file the cloud cannot ship. Nodes may still carry either form.
func isLocalModelPath(model string) bool {
	if strings.HasSuffix(strings.ToLower(model), ".gguf") {
		return true
	}
	return strings.HasPrefix(model, "/") ||
		strings.HasPrefix(model, "./") ||
		strings.HasPrefix(model, "../") ||
		strings.HasPrefix(model, "~")
}

// bindAddressParams carries BASEURL's bind into ServeArgs. DeployConfig has no
// base-URL field, and the daemon's argv builder does not otherwise see it.
func bindAddressParams(raw string) ([]preset.Param, error) {
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid BASEURL %q: %w", raw, err)
	}
	var params []preset.Param
	if host := parsed.Hostname(); host != "" {
		params = append(params, preset.Param{Key: "host", Value: host})
	}
	if port := parsed.Port(); port != "" {
		params = append(params, preset.Param{Key: "port", Value: port})
	}
	return params, nil
}
