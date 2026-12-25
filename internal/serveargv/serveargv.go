// Package serveargv builds an inference engine command from a Spinloop
// selection. The foreground serve command and daemon alias starts share this
// package so they render the same preset, PARAM, and model-source flags.
package serveargv

import (
	"fmt"
	"io"

	"github.com/spinloop-ai/spinloop/internal/envref"
	"github.com/spinloop-ai/spinloop/internal/preset"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
	"github.com/spinloop-ai/spinloop/internal/spinloopsrc"
)

// Engine contains the engine-specific inputs needed to render a command.
// Binary resolution and metrics policy remain with the CLI caller.
type Engine struct {
	Binary     func() string
	Subcommand []string
	Dialect    preset.Dialect
	Params     func(spinloop.Selection) ([]preset.Param, error)
	NeedsModel bool
	ModelFlags []string
	Positional func(spinloop.Selection) []string
	Defaults   []preset.Param
}

// Options supplies the source snapshot used by a caller. Foreground serve uses
// Fetch and Lookup to read and resolve a preset. Alias resolution can instead
// supply the already parsed Preset and resolved Params from its single snapshot.
type Options struct {
	Fetch      func(string) ([]byte, error)
	Lookup     func(string) (string, bool)
	Params     []preset.Param
	Preset     *preset.Preset
	PresetPath string
	// DropCredentials removes literal credential flags from a daemon-launched
	// command. The daemon supplies those credentials separately through its
	// key-file mechanism.
	DropCredentials bool
}

// Build turns a selection into the same argv used by the foreground launcher.
func Build(w io.Writer, engine Engine, sel spinloop.Selection, spinloopPath string, options Options) ([]string, error) {
	if w == nil {
		w = io.Discard
	}
	params, err := engine.Params(sel)
	if err != nil {
		return nil, err
	}
	selParams := options.Params
	if selParams == nil {
		selParams, err = SelectionParams(sel, options.Lookup)
		if err != nil {
			return nil, err
		}
	}
	if options.DropCredentials {
		params = dropCredentialParams(engine.Dialect, params)
		selParams = dropCredentialParams(engine.Dialect, selParams)
	}

	if sel.Preset != "" {
		pre := preset.Preset{}
		presetPath := options.PresetPath
		if options.Preset != nil {
			pre = *options.Preset
		} else {
			presetPath, err = ResolvePresetPath(sel.Preset, spinloopPath)
			if err != nil {
				return nil, err
			}
			fetch := options.Fetch
			if fetch == nil {
				fetch = spinloopsrc.Fetch
			}
			data, err := fetch(presetPath)
			if err != nil {
				return nil, fmt.Errorf("reading preset %s: %w", presetPath, err)
			}
			pre, err = preset.ParseWithLookup(data, options.Lookup)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", presetPath, err)
			}
		}
		sec, err := pre.Select(sel.Alias)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", presetPath, err)
		}
		if options.DropCredentials {
			pre.Global = dropCredentialParams(engine.Dialect, pre.Global)
			sec.Params = dropCredentialParams(engine.Dialect, sec.Params)
		}
		// The engine's defaults sit under the preset's own globals, so a
		// preset can switch one off. Copy before adding them: a resolved
		// alias snapshot may be reused by more than one start.
		pre.Global = append(append([]preset.Param{}, engine.Defaults...), pre.Global...)
		argv := pre.CommandIn(engine.Dialect, engine.Binary(), Subcommand(engine, sel), sec, selParams, params)
		fmt.Fprintf(w, "Using preset %s (model %s)\n\n", presetPath, sec.Name)
		return argv, nil
	}

	model := sel.Model
	if model == "" {
		model, _ = ParamModel(engine.Dialect, engine.ModelFlags, selParams)
	}
	if engine.NeedsModel && model == "" {
		if len(engine.ModelFlags) == 0 {
			return nil, fmt.Errorf("serve needs a PRESET or a MODEL: %s takes its model positionally, where a PARAM cannot stand in", sel.Provider)
		}
		return nil, fmt.Errorf("serve needs a PRESET, a MODEL (an HF repo like org/model:quant, or a path to a .gguf), or a PARAM naming the model")
	}
	argv := Assemble(engine, Subcommand(engine, sel), engine.Dialect.Merge(selParams, params), nil)
	if model != "" {
		fmt.Fprintf(w, "Serving %s from %s\n\n", model, spinloopPath)
	} else {
		fmt.Fprintf(w, "Starting %s from %s\n\n", sel.Provider, spinloopPath)
	}
	return argv, nil
}

func dropCredentialParams(dialect preset.Dialect, params []preset.Param) []preset.Param {
	var kept []preset.Param
	for _, param := range params {
		switch dialect.CanonicalKey(param.Key) {
		case "api-key", "api-key-file", "hf-token":
			continue
		}
		kept = append(kept, param)
	}
	return kept
}

// SelectionParams resolves PARAM values without changing the process
// environment. A nil lookup retains the foreground process-environment rule.
func SelectionParams(sel spinloop.Selection, lookup func(string) (string, bool)) ([]preset.Param, error) {
	var params []preset.Param
	for _, param := range sel.Params {
		value, err := envref.ExpandWithLookup(param.Value, lookup)
		if err != nil {
			return nil, fmt.Errorf("PARAM %s: %w", param.Key, err)
		}
		params = append(params, preset.Param{Key: param.Key, Value: value})
	}
	return params, nil
}

// ParamModel returns the last model-valued PARAM in the selected dialect.
func ParamModel(dialect preset.Dialect, modelFlags []string, params []preset.Param) (string, bool) {
	var model string
	found := false
	for _, param := range params {
		key := dialect.CanonicalKey(param.Key)
		for _, flag := range modelFlags {
			if key == flag && param.Value != "" {
				model, found = param.Value, true
			}
		}
	}
	return model, found
}

// Subcommand returns the engine subcommand and any positional model.
func Subcommand(engine Engine, sel spinloop.Selection) []string {
	sub := append([]string{}, engine.Subcommand...)
	if engine.Positional != nil {
		sub = append(sub, engine.Positional(sel)...)
	}
	return sub
}

// Assemble renders the binary, subcommand, merged flags, and trailing args.
func Assemble(engine Engine, subcommand []string, params []preset.Param, trailing []string) []string {
	argv := append([]string{engine.Binary()}, subcommand...)
	argv = append(argv, engine.Dialect.Flags(engine.Defaults, params)...)
	argv = append(argv, trailing...)
	return argv
}

// ResolvePresetPath resolves a preset beside its Spinloop source.
func ResolvePresetPath(presetValue, spinloopPath string) (string, error) {
	return spinloopsrc.Resolve(spinloopPath, presetValue)
}
