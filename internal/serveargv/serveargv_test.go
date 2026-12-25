package serveargv

import (
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/preset"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
)

func TestBuildPreservesHuggingFaceRepoAndFile(t *testing.T) {
	engine := Engine{
		Binary:     func() string { return "llama-server" },
		Dialect:    preset.LlamaCpp,
		Params:     func(spinloop.Selection) ([]preset.Param, error) { return nil, nil },
		NeedsModel: true,
		ModelFlags: []string{"hf-repo", "model", "hf-file"},
	}
	sel := spinloop.Selection{
		Provider: "llamacpp",
		Alias:    "muse-glimmer-1.5-30b",
		Params: []spinloop.Param{
			{Key: "hf", Value: "unsloth/Muse-Glimmer-1.5-30B-GGUF"},
			{Key: "hff", Value: "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf"},
		},
	}
	argv, err := Build(io.Discard, engine, sel, "Spinloop", Options{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []string{
		"llama-server",
		"--hf-repo", "unsloth/Muse-Glimmer-1.5-30B-GGUF",
		"--hf-file", "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf",
	}
	if !reflect.DeepEqual(argv, want) {
		t.Errorf("argv = %q, want %q", argv, want)
	}
}

func TestBuildDropCredentials(t *testing.T) {
	engine := Engine{
		Binary:     func() string { return "llama-server" },
		Dialect:    preset.LlamaCpp,
		Params:     func(spinloop.Selection) ([]preset.Param, error) { return nil, nil },
		NeedsModel: true,
		ModelFlags: []string{"hf-repo", "model", "hf-file"},
	}
	sel := spinloop.Selection{
		Provider: "llamacpp",
		Params: []spinloop.Param{
			{Key: "hf", Value: "org/model"},
			{Key: "api-key", Value: "secret-canary"},
			{Key: "hft", Value: "token-canary"},
		},
	}
	argv, err := Build(io.Discard, engine, sel, "Spinloop", Options{DropCredentials: true})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	joined := strings.Join(argv, " ")
	for _, unwanted := range []string{"--api-key", "--hf-token", "secret-canary", "token-canary"} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("argv %q contains credential %q", joined, unwanted)
		}
	}

	presetSnapshot := &preset.Preset{
		Global: []preset.Param{{Key: "api-key", Value: "preset-secret-canary"}},
		Sections: []preset.Section{{
			Name: "muse",
			Params: []preset.Param{
				{Key: "hf", Value: "org/model"},
				{Key: "hff", Value: "model.gguf"},
				{Key: "hft", Value: "preset-token-canary"},
			},
		}},
	}
	sel.Preset = "preset.ini"
	sel.Alias = "muse"
	sel.Params = nil
	argv, err = Build(io.Discard, engine, sel, "Spinloop", Options{
		Preset: presetSnapshot, PresetPath: "preset.ini", DropCredentials: true,
	})
	if err != nil {
		t.Fatalf("Build with preset: %v", err)
	}
	joined = strings.Join(argv, " ")
	for _, unwanted := range []string{"--api-key", "--hf-token", "preset-secret-canary", "preset-token-canary"} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("preset argv %q contains credential %q", joined, unwanted)
		}
	}
}
