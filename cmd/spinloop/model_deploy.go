package main

import (
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/preset"
	"github.com/spinloop-ai/spinloop/internal/resolver"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
)

// modelStartRequest translates explicit CLI options into the daemon's wire
// request. It deliberately uses an in-memory selection: no source file, preset,
// alias registry, fleet file, or stored deployment is consulted.
func modelStartRequest(opts modelServeOptions) (daemon.StartRequest, error) {
	if strings.TrimSpace(opts.runner) == "" {
		return daemon.StartRequest{}, fmt.Errorf("runner is required; supply --runner")
	}
	engine, err := engineFor(opts.runner)
	if err != nil {
		return daemon.StartRequest{}, err
	}
	params, err := modelParams(opts.params, engine.dialect)
	if err != nil {
		return daemon.StartRequest{}, err
	}
	if opts.model == "" && engine.needsModel && !modelParamNamesModel(opts.params, opts.runner, engine.dialect) {
		if len(modelSourceFlags(opts.runner)) == 0 {
			return daemon.StartRequest{}, fmt.Errorf("model is required for %s; supply --model", opts.runner)
		}
		return daemon.StartRequest{}, fmt.Errorf("model is required for %s; supply --model or a --param naming the model", opts.runner)
	}
	if err := validateModelBaseURL(opts.baseURL); err != nil {
		return daemon.StartRequest{}, err
	}

	selection := spinloop.Selection{
		Provider: opts.runner,
		Model:    opts.model,
		Alias:    opts.servedName,
		Context:  opts.context,
		Parallel: opts.parallel,
		BaseURL:  opts.baseURL,
		Params:   params,
	}
	dc, err := resolver.DeriveDeployment(selection, "explicit deployment", resolver.DeploymentOptions{
		Fetch: func(string) ([]byte, error) {
			return nil, fmt.Errorf("preset fetch is not allowed for an explicit model deployment")
		},
	})
	if err != nil {
		return daemon.StartRequest{}, fmt.Errorf("invalid explicit deployment: %w", err)
	}
	// Every context supplied through this command is explicit wire input. The
	// internal preset-origin marker is not serialised and must not change the
	// daemon's explicit-context scaling behaviour.
	dc.ContextFromPreset = false

	key, err := modelEngineKey(opts.engineKeyEnv)
	if err != nil {
		return daemon.StartRequest{}, err
	}
	return daemon.StartRequest{DeployConfig: dc, EngineAPIKey: key}, nil
}

// modelParams parses repeatable CLI parameters without evaluating environment
// references. The resolver's environment expansion is neutralised by doubling
// dollar signs; it renders them back to the original literal values.
func modelParams(raw []string, dialect preset.Dialect) ([]spinloop.Param, error) {
	var params []spinloop.Param
	for _, item := range raw {
		key, value, _ := strings.Cut(item, "=")
		if key == "" || strings.ContainsAny(key, " \t\r\n") {
			return nil, fmt.Errorf("invalid --param %q: expected key=value or a bare key", item)
		}
		switch dialect.CanonicalKey(key) {
		case "api-key", "hf-token", "api-key-file":
			return nil, fmt.Errorf("--param %s is not allowed; use --engine-key-env for an engine key", key)
		}
		params = append(params, spinloop.Param{Key: key, Value: strings.ReplaceAll(value, "$", "$$")})
	}
	return params, nil
}

func modelParamNamesModel(raw []string, runner string, dialect preset.Dialect) bool {
	for _, item := range raw {
		key, value, _ := strings.Cut(item, "=")
		if value == "" {
			continue
		}
		canonical := dialect.CanonicalKey(key)
		for _, flag := range modelSourceFlags(runner) {
			if canonical == flag {
				return true
			}
		}
	}
	return false
}

func validateModelBaseURL(raw string) error {
	if raw == "" {
		return nil
	}
	parseRaw := raw
	if !strings.Contains(parseRaw, "://") {
		parseRaw = "http://" + parseRaw
	}
	u, err := url.Parse(parseRaw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid --base-url %q", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("--base-url must not contain userinfo, query, or fragment")
	}
	return nil
}

func modelEngineKey(name string) (string, error) {
	if name == "" {
		return "", nil
	}
	if !validModelEnvName(name) {
		return "", fmt.Errorf("invalid --engine-key-env name %q", name)
	}
	value, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("engine key environment variable %s is unset or empty", name)
	}
	return value, nil
}

func validModelEnvName(name string) bool {
	if name == "" || !isModelEnvNameStart(name[0]) {
		return false
	}
	for i := 1; i < len(name); i++ {
		if !isModelEnvNameStart(name[i]) && (name[i] < '0' || name[i] > '9') {
			return false
		}
	}
	return true
}

func isModelEnvNameStart(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}
