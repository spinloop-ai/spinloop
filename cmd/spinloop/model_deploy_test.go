package main

import (
	"os"
	"strings"
	"testing"
)

func TestModelStartRequestExplicitDeployment(t *testing.T) {
	t.Setenv("MODEL_SECRET", "expanded")
	req, err := modelStartRequest(modelServeOptions{
		runner:     "llamacpp",
		model:      "org/model:Q4",
		context:    "128k",
		parallel:   "2",
		servedName: "friendly",
		baseURL:    "http://127.0.0.1:9931",
		params:     []string{"ngl=99", "fa", "stop=$MODEL_SECRET"},
	})
	if err != nil {
		t.Fatalf("modelStartRequest: %v", err)
	}
	dc := req.DeployConfig
	if dc.Runner != "llamacpp" || dc.ModelID != "org/model" || dc.Quant != "Q4" {
		t.Errorf("unexpected model deployment: %+v", dc)
	}
	if dc.ContextSize != 128000 || dc.Parallel != 2 || dc.ServedModelName != "friendly" {
		t.Errorf("unexpected context/parallelism/served name: %+v", dc)
	}
	if dc.ContextFromPreset {
		t.Error("explicit deployment retained preset-origin context metadata")
	}
	args := strings.Join(dc.ServeArgs, " ")
	for _, want := range []string{"--n-gpu-layers", "99", "--flash-attn", "--host", "127.0.0.1", "--port", "9931", "$MODEL_SECRET"} {
		if !strings.Contains(args, want) {
			t.Errorf("serve args %q do not contain %q", args, want)
		}
	}
	if strings.Contains(args, "expanded") {
		t.Errorf("parameter environment reference was expanded: %q", args)
	}
	if strings.Contains(args, "api-key") {
		t.Errorf("credential flag leaked into serve args: %q", args)
	}
}

func TestModelStartRequestRunnerFamilies(t *testing.T) {
	tests := []struct {
		name  string
		opts  modelServeOptions
		model string
	}{
		{name: "vllm", opts: modelServeOptions{runner: "vllm", model: "org/vllm", context: "64k", parallel: "2"}, model: "org/vllm"},
		{name: "mtplx parameter model", opts: modelServeOptions{runner: "mtplx", params: []string{"model=org/mtplx"}, context: "32k"}, model: "org/mtplx"},
		{name: "omlx without model", opts: modelServeOptions{runner: "omlx"}, model: ""},
		{name: "unsloth", opts: modelServeOptions{runner: "unsloth", model: "org/unsloth"}, model: "org/unsloth"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := modelStartRequest(tt.opts)
			if err != nil {
				t.Fatalf("modelStartRequest: %v", err)
			}
			if req.DeployConfig.Runner != tt.opts.runner || req.DeployConfig.ModelID != tt.model {
				t.Errorf("deployment = %+v, want runner %q and model %q", req.DeployConfig, tt.opts.runner, tt.model)
			}
		})
	}
}

func TestModelStartRequestRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name string
		opts modelServeOptions
	}{
		{name: "missing runner", opts: modelServeOptions{model: "org/model"}},
		{name: "missing model", opts: modelServeOptions{runner: "llamacpp"}},
		{name: "vllm parameter cannot name model", opts: modelServeOptions{runner: "vllm", params: []string{"model=org/model"}}},
		{name: "invalid parallel", opts: modelServeOptions{runner: "llamacpp", model: "org/model", parallel: "0"}},
		{name: "invalid context", opts: modelServeOptions{runner: "llamacpp", model: "org/model", context: "nope"}},
		{name: "credential parameter", opts: modelServeOptions{runner: "llamacpp", model: "org/model", params: []string{"api-key=secret"}}},
		{name: "credential file parameter", opts: modelServeOptions{runner: "llamacpp", model: "org/model", params: []string{"api-key-file=/tmp/key"}}},
		{name: "invalid parameter", opts: modelServeOptions{runner: "llamacpp", model: "org/model", params: []string{"=value"}}},
		{name: "credential base URL", opts: modelServeOptions{runner: "llamacpp", model: "org/model", baseURL: "http://user:password@example.com"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := modelStartRequest(tt.opts); err == nil {
				t.Fatal("modelStartRequest accepted invalid input")
			}
		})
	}
}

func TestModelStartRequestEngineKeyEnvironment(t *testing.T) {
	t.Setenv("MODEL_ENGINE_KEY", "secret")
	opts := modelServeOptions{runner: "llamacpp", model: "org/model", engineKeyEnv: "MODEL_ENGINE_KEY"}
	req, err := modelStartRequest(opts)
	if err != nil {
		t.Fatalf("modelStartRequest: %v", err)
	}
	if req.EngineAPIKey != "secret" {
		t.Errorf("EngineAPIKey = %q, want secret", req.EngineAPIKey)
	}
	if strings.Contains(strings.Join(req.DeployConfig.ServeArgs, " "), "secret") {
		t.Error("engine key leaked into serve args")
	}

	t.Setenv("MODEL_ENGINE_KEY", "")
	if _, err := modelStartRequest(opts); err == nil {
		t.Fatal("empty engine key environment variable was accepted")
	}
}

func TestValidModelEnvName(t *testing.T) {
	for _, name := range []string{"VALID", "_PRIVATE", "A1"} {
		if !validModelEnvName(name) {
			t.Errorf("valid environment name %q was rejected", name)
		}
	}
	for _, name := range []string{"", "1BAD", "BAD-NAME", "BAD NAME"} {
		if validModelEnvName(name) {
			t.Errorf("invalid environment name %q was accepted", name)
		}
	}
}

func TestModelStartRequestDoesNotReadSourceFiles(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for name, body := range map[string]string{
		"Spinloop":   "this is not a valid Spinloop",
		"preset.ini": "not a preset",
		"fleet.yaml": "not a fleet",
		".env":       "MODEL_SECRET=from-file",
	} {
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	t.Setenv("SPINLOOP_ALIAS", "missing-alias")
	t.Setenv("MODEL_SECRET", "from-process")
	req, err := modelStartRequest(modelServeOptions{
		runner: "llamacpp",
		model:  "org/model",
		params: []string{"stop=$MODEL_SECRET"},
	})
	if err != nil {
		t.Fatalf("modelStartRequest read source state: %v", err)
	}
	args := strings.Join(req.DeployConfig.ServeArgs, " ")
	if !strings.Contains(args, "$MODEL_SECRET") || strings.Contains(args, "from-process") || strings.Contains(args, "from-file") {
		t.Errorf("source or environment value reached serve args: %q", args)
	}
}
