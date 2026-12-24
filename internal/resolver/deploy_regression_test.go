package resolver

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/spinloop"
)

func TestDeriveDeploymentPresetModelFlags(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		preset   string
		model    string
		quant    string
	}{
		{name: "llamacpp model path", provider: "llamacpp", preset: "model = /models/q3.gguf\n", model: "/models/q3.gguf"},
		{name: "llamacpp hf file", provider: "llamacpp", preset: "hf-file = /models/q3.gguf\n", model: "/models/q3.gguf"},
		{name: "llamacpp hf repo", provider: "llamacpp", preset: "hf-repo = org/q3:Q4_K_M\n", model: "org/q3", quant: "Q4_K_M"},
		{name: "llamacpp short model alias", provider: "llamacpp", preset: "m = /models/q3.gguf\n", model: "/models/q3.gguf"},
		{name: "unsloth hf repo alias", provider: "unsloth", preset: "hf-repo = org/unsloth:Q4\n", model: "org/unsloth", quant: "Q4"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			writeResolverFile(t, filepath.Join(dir, "preset.ini"), "[model]\n"+test.preset)
			selection := spinloop.Selection{Provider: test.provider, Alias: "model", Preset: "preset.ini"}
			deploy, err := DeriveDeployment(selection, filepath.Join(dir, "Spinloop"), DeploymentOptions{})
			if err != nil {
				t.Fatalf("DeriveDeployment: %v", err)
			}
			if deploy.ModelID != test.model || deploy.Quant != test.quant {
				t.Errorf("model = %q:%q, want %q:%q", deploy.ModelID, deploy.Quant, test.model, test.quant)
			}
			args := strings.Join(deploy.ServeArgs, " ")
			for _, owned := range []string{"--model", "--hf-repo", "--hf-file"} {
				if strings.Contains(args, owned) {
					t.Errorf("ServeArgs %q leaked owned model flag %q", args, owned)
				}
			}
		})
	}
}

func TestDeriveDeploymentModelFallbackKeepsDialectAndParamPrecedence(t *testing.T) {
	t.Run("vllm does not borrow a flag model", func(t *testing.T) {
		dir := t.TempDir()
		writeResolverFile(t, filepath.Join(dir, "preset.ini"), "[model]\nmodel = org/not-positional\n")
		selection := spinloop.Selection{Provider: "vllm", Alias: "model", Preset: "preset.ini"}
		if _, err := DeriveDeployment(selection, filepath.Join(dir, "Spinloop"), DeploymentOptions{}); err == nil {
			t.Fatal("vllm accepted a preset model flag instead of requiring positional MODEL")
		}
	})

	t.Run("PARAM still wins over preset model", func(t *testing.T) {
		dir := t.TempDir()
		writeResolverFile(t, filepath.Join(dir, "preset.ini"), "[model]\nmodel = /models/preset.gguf\n")
		selection := spinloop.Selection{
			Provider: "llamacpp",
			Alias:    "model",
			Preset:   "preset.ini",
			Params:   []spinloop.Param{{Key: "model", Value: "org/from-param"}},
		}
		deploy, err := DeriveDeployment(selection, filepath.Join(dir, "Spinloop"), DeploymentOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if deploy.ModelID != "org/from-param" {
			t.Errorf("model = %q, want the PARAM value", deploy.ModelID)
		}
		if args := strings.Join(deploy.ServeArgs, " "); strings.Contains(args, "--model") || strings.Contains(args, "preset.gguf") {
			t.Errorf("ServeArgs %q leaked a model flag or preset path", args)
		}
	})
}
