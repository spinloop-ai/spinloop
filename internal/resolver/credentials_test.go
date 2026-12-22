package resolver

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveAliasCarriesLocalEngineCredential(t *testing.T) {
	tests := []struct {
		name     string
		spinloop string
		preset   string
		dotenv   string
		want     string
	}{
		{
			name:     "dotenv value through PARAM",
			spinloop: "PROVIDER llamacpp\nMODEL org/model\nPARAM api-key = $ALIAS_CREDENTIAL_TEST_KEY\n",
			dotenv:   "ALIAS_CREDENTIAL_TEST_KEY=dotenv-secret\n",
			want:     "dotenv-secret",
		},
		{
			name:     "ENV value through preset",
			spinloop: "PROVIDER llamacpp\nMODEL org/model\nALIAS model\nENV ALIAS_CREDENTIAL_TEST_KEY=env-secret\nPRESET preset.ini\n",
			preset:   "[model]\napi-key = $ALIAS_CREDENTIAL_TEST_KEY\n",
			want:     "env-secret",
		},
		{
			name:     "PARAM overrides preset credential",
			spinloop: "PROVIDER llamacpp\nMODEL org/model\nALIAS model\nPRESET preset.ini\nPARAM api-key = param-secret\n",
			preset:   "[model]\napi-key = preset-secret\n",
			want:     "param-secret",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			configDir := t.TempDir()
			sourceDir := t.TempDir()
			t.Setenv("ALIAS_CREDENTIAL_TEST_KEY", "")
			if test.dotenv != "" {
				writeResolverFile(t, filepath.Join(sourceDir, ".env"), test.dotenv)
			}
			if test.preset != "" {
				writeResolverFile(t, filepath.Join(sourceDir, "preset.ini"), test.preset)
			}
			source := filepath.Join(sourceDir, "Spinloop")
			writeResolverFile(t, source, test.spinloop)
			registerResolverAlias(t, configDir, "credential", source)

			snapshot, err := ResolveAlias("credential")
			if err != nil {
				t.Fatal(err)
			}
			if snapshot.EngineAPIKey != test.want {
				t.Fatalf("EngineAPIKey = %q, want %q", snapshot.EngineAPIKey, test.want)
			}
			args := strings.Join(snapshot.DeployConfig.ServeArgs, " ")
			if strings.Contains(args, "api-key") || strings.Contains(args, test.want) {
				t.Errorf("credential remained in ServeArgs %q", args)
			}
		})
	}
}

func TestResolveAliasDoesNotReadAPIKeyFileAsFallback(t *testing.T) {
	configDir := t.TempDir()
	sourceDir := t.TempDir()
	keyPath := filepath.Join(sourceDir, "stored-engine-key")
	writeResolverFile(t, keyPath, "stored-secret")
	source := filepath.Join(sourceDir, "Spinloop")
	writeResolverFile(t, source, "PROVIDER llamacpp\nMODEL org/model\nPARAM api-key-file = "+keyPath+"\n")
	registerResolverAlias(t, configDir, "credential-file", source)

	snapshot, err := ResolveAlias("credential-file")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.EngineAPIKey != "" {
		t.Fatalf("api-key-file became a stored-key fallback: %q", snapshot.EngineAPIKey)
	}
	if args := strings.Join(snapshot.DeployConfig.ServeArgs, " "); strings.Contains(args, "api-key-file") || strings.Contains(args, "stored-secret") {
		t.Errorf("credential file reference remained in ServeArgs %q", args)
	}
}
