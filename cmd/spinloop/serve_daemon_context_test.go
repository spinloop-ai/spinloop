//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArgvFromDeployConfigContextOriginParity(t *testing.T) {
	tests := []struct {
		name        string
		spinloop    string
		preset      string
		wantContext string
		notContext  string
	}{
		{
			name:        "explicit Spinloop context scales",
			spinloop:    "PROVIDER llamacpp\nMODEL org/model\nCONTEXT 128k\nPARALLEL 2\n",
			wantContext: "--ctx-size 256000",
			notContext:  "--ctx-size 128000",
		},
		{
			name:        "preset context stays unscaled",
			spinloop:    "PROVIDER llamacpp\nALIAS qwen\nPARALLEL 2\nPRESET preset.ini\n",
			preset:      "[qwen]\nhf = org/model\nctx-size = 32768\n",
			wantContext: "--ctx-size 32768",
			notContext:  "--ctx-size 65536",
		},
		{
			name:        "PARAM context stays unscaled",
			spinloop:    "PROVIDER llamacpp\nMODEL org/model\nPARALLEL 2\nPARAM ctx-size = 4096\n",
			wantContext: "--ctx-size 4096",
			notContext:  "--ctx-size 8192",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			spinloopPath := filepath.Join(dir, "Spinloop")
			if err := os.WriteFile(spinloopPath, []byte(test.spinloop), 0o600); err != nil {
				t.Fatal(err)
			}
			if test.preset != "" {
				if err := os.WriteFile(filepath.Join(dir, "preset.ini"), []byte(test.preset), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			selection, path, err := readSpinloop("test", spinloopPath)
			if err != nil {
				t.Fatal(err)
			}
			deploy, err := deployConfigForNode(selection, path)
			if err != nil {
				t.Fatalf("deployConfigForNode: %v", err)
			}
			engine, err := engineFor("llamacpp")
			if err != nil {
				t.Fatal(err)
			}
			argv, err := argvFromDeployConfig(engine, deploy)
			if err != nil {
				t.Fatalf("argvFromDeployConfig: %v", err)
			}
			got := strings.Join(argv, " ")
			if !strings.Contains(got, test.wantContext) || !strings.Contains(got, "--parallel 2") {
				t.Errorf("argv = %q, want %q and --parallel 2", got, test.wantContext)
			}
			if strings.Contains(got, test.notContext) {
				t.Errorf("argv = %q contains incorrectly scaled %q", got, test.notContext)
			}
		})
	}
}
