package main

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/config"
	"github.com/spinloop-ai/spinloop/internal/inference"
	sharedresolver "github.com/spinloop-ai/spinloop/internal/resolver"
	"github.com/spinloop-ai/spinloop/internal/serveargv"
)

// TestSharedDerivationKeepsCloudCompanionPathsOutOfServeArgs guards the
// destination-owned companion rule while runner dialects are shared.
func TestSharedDerivationKeepsCloudCompanionPathsOutOfServeArgs(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "Spinloop")
	if err := os.WriteFile(source, []byte("PROVIDER vllm\nMODEL org/model\nALIAS friendly\nCONTEXT 32k\nPRESET preset.ini\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "preset.ini"), []byte("[friendly]\nmd = ./draft.gguf\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	selection, path, err := readSpinloop("test", source)
	if err != nil {
		t.Fatal(err)
	}
	deployment, err := deployConfigFor(selection, path)
	if err != nil {
		t.Fatal(err)
	}
	if got := deployment.Companions["draft"]; got != "draft.gguf" {
		t.Fatalf("companions[draft] = %q, want draft.gguf", got)
	}
	if args := strings.Join(deployment.ServeArgs, " "); strings.Contains(args, "draft.gguf") {
		t.Fatalf("cloud serve args leaked the companion path: %q", args)
	}
}

// TestSharedDerivationCLIAndDaemonRunnerParity pins the contract behind task
// 1.2: the CLI's node deployment and the daemon alias snapshot must not drift
// in either the normalised fields or the arguments used to start the engine.
func TestSharedDerivationCLIAndDaemonRunnerParity(t *testing.T) {
	tests := []struct {
		provider string
		spinloop string
		preset   string
		want     inference.DeployConfig
		wantArgv []string
	}{
		{
			provider: "vllm",
			spinloop: "PROVIDER vllm\nALIAS friendly\nBASEURL http://0.0.0.0:8000/v1\nPRESET preset.ini\n",
			preset: "[friendly]\n" +
				"hf-repo = org/vllm:Q4_K_M\n" +
				"max-model-len = 16384\n" +
				"max-num-seqs = 3\n" +
				"gpu-memory-utilization = 0.92\n",
			want: inference.DeployConfig{
				Runner:          "vllm",
				ModelID:         "org/vllm",
				Quant:           "Q4_K_M",
				ContextSize:     16384,
				Parallel:        3,
				ServedModelName: "friendly",
				ServeArgs:       []string{"--gpu-memory-utilization", "0.92", "--host", "0.0.0.0", "--port", "8000"},
			},
			wantArgv: []string{
				"serve", "org/vllm:Q4_K_M",
				"--served-model-name", "friendly",
				"--max-model-len", "16384",
				"--max-num-seqs", "3",
				"--gpu-memory-utilization", "0.92",
				"--host", "0.0.0.0",
				"--port", "8000",
			},
		},
		{
			provider: "mtplx",
			spinloop: "PROVIDER mtplx\nALIAS friendly\nPRESET preset.ini\n",
			preset: "[friendly]\n" +
				"model = org/mtplx\n" +
				"context-window = 32768\n" +
				"max-active-requests = 4\n" +
				"scheduler-mode = ar_batch\n" +
				"download = 1\n" +
				"m = org/not-a-model\n",
			want: inference.DeployConfig{
				Runner:          "mtplx",
				ModelID:         "org/mtplx",
				ContextSize:     32768,
				Parallel:        4,
				ServedModelName: "friendly",
				ServeArgs:       []string{"--scheduler-mode", "ar_batch", "-m", "org/not-a-model"},
			},
			wantArgv: []string{
				"serve",
				"--model", "org/mtplx",
				"--download",
				"--model-id", "friendly",
				"--context-window", "32768",
				"--max-active-requests", "4",
				"--scheduler-mode", "ar_batch",
				"-m", "org/not-a-model",
			},
		},
	}

	for _, test := range tests {
		t.Run(test.provider, func(t *testing.T) {
			configDir := t.TempDir()
			t.Setenv(config.DirEnvVar, configDir)
			sourceDir := t.TempDir()
			source := filepath.Join(sourceDir, "Spinloop")
			if err := os.WriteFile(source, []byte(test.spinloop), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(sourceDir, "preset.ini"), []byte(test.preset), 0o600); err != nil {
				t.Fatal(err)
			}
			file, err := config.Load()
			if err != nil {
				t.Fatal(err)
			}
			file.SetAlias(test.provider, source)
			if err := file.Save(); err != nil {
				t.Fatal(err)
			}

			selection, path, err := readSpinloop("test", source)
			if err != nil {
				t.Fatal(err)
			}
			cliDeployment, err := deployConfigForNode(selection, path)
			if err != nil {
				t.Fatalf("CLI derivation: %v", err)
			}
			snapshot, err := sharedresolver.ResolveAlias(test.provider)
			if err != nil {
				t.Fatalf("daemon alias derivation: %v", err)
			}
			if !reflect.DeepEqual(cliDeployment, snapshot.DeployConfig) {
				t.Fatalf("CLI and daemon deployments differ:\nCLI:   %+v\ndaemon: %+v", cliDeployment, snapshot.DeployConfig)
			}
			if !reflect.DeepEqual(cliDeployment, test.want) {
				t.Fatalf("deployment = %+v, want %+v", cliDeployment, test.want)
			}

			engine, err := engineFor(test.provider)
			if err != nil {
				t.Fatal(err)
			}
			argv, err := argvFromDeployConfig(engine, snapshot.DeployConfig)
			if err != nil {
				t.Fatal(err)
			}
			if len(argv) == 0 || argv[0] != engine.binary() || !reflect.DeepEqual(argv[1:], test.wantArgv) {
				t.Fatalf("engine argv = %q, want binary %q and arguments %q", argv, engine.binary(), test.wantArgv)
			}
		})
	}
}

func TestAliasSnapshotUsesForegroundArgvForRepoAndFile(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	sourceDir := t.TempDir()
	source := filepath.Join(sourceDir, "Spinloop")
	body := "PROVIDER llamacpp\n" +
		"ALIAS muse-glimmer-1.5-30b\n" +
		"PARAM hf = unsloth/Muse-Glimmer-1.5-30B-GGUF\n" +
		"PARAM hff = Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf\n"
	if err := os.WriteFile(source, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	file.SetAlias("muse-glimmer-1.5-30b", source)
	if err := file.Save(); err != nil {
		t.Fatal(err)
	}

	snapshot, err := sharedresolver.ResolveAlias("muse-glimmer-1.5-30b")
	if err != nil {
		t.Fatal(err)
	}
	engine, err := engineFor("llamacpp")
	if err != nil {
		t.Fatal(err)
	}
	foreground, err := buildServeArgv(io.Discard, engine, snapshot.Selection, snapshot.Source)
	if err != nil {
		t.Fatal(err)
	}
	aliasArgv, err := buildServeArgvWithOptions(io.Discard, engine, snapshot.Selection, snapshot.Source, serveargv.Options{
		Params:     snapshot.ResolvedParams,
		Preset:     snapshot.Preset,
		PresetPath: snapshot.PresetPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(aliasArgv, foreground) {
		t.Fatalf("alias argv differs from foreground:\nalias:      %q\nforeground: %q", aliasArgv, foreground)
	}
	joined := strings.Join(aliasArgv, " ")
	for _, want := range []string{
		"--hf-repo unsloth/Muse-Glimmer-1.5-30B-GGUF",
		"--hf-file Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv %q does not contain %q", joined, want)
		}
	}
	for i, arg := range aliasArgv {
		if arg == "--model" {
			t.Errorf("argv unexpectedly collapsed the model source to --model at %d: %q", i, aliasArgv)
		}
	}
}
