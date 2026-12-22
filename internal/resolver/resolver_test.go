package resolver

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/config"
)

func writeResolverFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func registerResolverAlias(t *testing.T, configDir, name, target string) {
	t.Helper()
	t.Setenv(config.DirEnvVar, configDir)
	file, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	file.SetAlias(name, target)
	if err := file.Save(); err != nil {
		t.Fatal(err)
	}
}

func TestLookupAliasRejectsPathsAndURLsBeforeRegistry(t *testing.T) {
	for _, name := range []string{
		"./Spinloop",
		"/tmp/Spinloop",
		"https://example.com/Spinloop",
		"https:Spinloop",
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			resolver := &Resolver{loadConfig: func() (*config.File, error) {
				calls++
				return &config.File{}, nil
			}}
			_, err := resolver.LookupAlias(name)
			if !errors.Is(err, ErrInvalidAlias) {
				t.Fatalf("LookupAlias(%q) error = %v, want ErrInvalidAlias", name, err)
			}
			if calls != 0 {
				t.Fatalf("registry reads = %d, want zero for a path or URL", calls)
			}
		})
	}
}

func TestValidateAliasAllowsColonNamesButRejectsURLSchemes(t *testing.T) {
	for _, name := range []string{"foo:bar", "mailto:user@example.com"} {
		if err := ValidateAlias(name); err != nil {
			t.Errorf("ValidateAlias(%q) = %v, want a registered-name candidate", name, err)
		}
	}
	for _, name := range []string{"http:Spinloop", "HTTPS:Spinloop", "ftp://example.com/Spinloop"} {
		if err := ValidateAlias(name); !errors.Is(err, ErrInvalidAlias) {
			t.Errorf("ValidateAlias(%q) = %v, want ErrInvalidAlias", name, err)
		}
	}
}

func TestResolveAliasUsesOnlyDaemonRegistry(t *testing.T) {
	configDir := t.TempDir()
	sourceDir := t.TempDir()
	source := filepath.Join(sourceDir, "Spinloop")
	writeResolverFile(t, source, "PROVIDER llamacpp\nMODEL org/daemon\n")
	registerResolverAlias(t, configDir, "daemon", source)

	// A same-named file in the caller's working directory is not a fallback for
	// either a registered or an unknown alias.
	workingDir := t.TempDir()
	writeResolverFile(t, filepath.Join(workingDir, "Spinloop"), "PROVIDER llamacpp\nMODEL org/working-directory\n")
	oldWorkingDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(workingDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWorkingDir) })

	snapshot, err := ResolveAlias("daemon")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Alias != "daemon" || snapshot.Source != source || snapshot.SourceKind != SourceLocal {
		t.Fatalf("snapshot identity = %+v", snapshot)
	}
	if snapshot.DeployConfig.ModelID != "org/daemon" {
		t.Fatalf("model = %q, want the registry target's model", snapshot.DeployConfig.ModelID)
	}
	if _, err := ResolveAlias("missing"); !errors.Is(err, ErrAliasNotFound) {
		t.Fatalf("unknown alias error = %v, want ErrAliasNotFound", err)
	}
}

func TestResolveAliasEnvironmentPrecedenceAndRestoration(t *testing.T) {
	configDir := t.TempDir()
	otherConfigDir := t.TempDir()
	sourceDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	t.Setenv("RESOLVER_TEST_MODEL", "process/model")
	t.Setenv("RESOLVER_TEST_TAG", "process")
	t.Setenv("RESOLVER_TEST_TEMP", "0.8")
	t.Setenv("RESOLVER_TEST_DOTENV", "")

	writeResolverFile(t, filepath.Join(sourceDir, ".env"), fmt.Sprintf(
		"RESOLVER_TEST_MODEL=dotenv/model\nRESOLVER_TEST_TAG=dotenv\nRESOLVER_TEST_TEMP=0.5\nRESOLVER_TEST_DOTENV=dotenv-value\n%s=%s\n",
		config.DirEnvVar, otherConfigDir))
	source := filepath.Join(sourceDir, "Spinloop")
	writeResolverFile(t, source, fmt.Sprintf(`PROVIDER llamacpp
MODEL $RESOLVER_TEST_MODEL:$RESOLVER_TEST_TAG
CONTEXT 32k
ENV RESOLVER_TEST_TAG=env
ENV RESOLVER_TEST_TEMP=1.0
ENV %s=%s
PARAM temp = $RESOLVER_TEST_TEMP
PARAM seed = $RESOLVER_TEST_DOTENV
`, config.DirEnvVar, otherConfigDir))
	registerResolverAlias(t, configDir, "environment", source)

	snapshot, err := ResolveAlias("environment")
	if err != nil {
		t.Fatal(err)
	}
	if got := snapshot.DeployConfig.ModelID; got != "process/model" {
		t.Errorf("model = %q, want process environment to beat .env", got)
	}
	if got := snapshot.DeployConfig.Quant; got != "env" {
		t.Errorf("quant = %q, want Spinloop ENV to beat process environment", got)
	}
	args := strings.Join(snapshot.DeployConfig.ServeArgs, " ")
	for _, want := range []string{"--temp 1.0", "--seed dotenv-value"} {
		if !strings.Contains(args, want) {
			t.Errorf("serve args %q missing %q", args, want)
		}
	}
	if got := snapshot.Environment["RESOLVER_TEST_MODEL"]; got != "process/model" {
		t.Errorf("snapshot process value = %q", got)
	}
	if got := snapshot.Environment["RESOLVER_TEST_TAG"]; got != "env" {
		t.Errorf("snapshot ENV value = %q", got)
	}
	if got := snapshot.Environment[config.DirEnvVar]; got != configDir {
		t.Errorf("snapshot config directory = %q, want %q", got, configDir)
	}

	// Layering is scoped: neither file values nor ENV values leak into a later
	// operation, and a file cannot redirect the registry location.
	if got := os.Getenv("RESOLVER_TEST_MODEL"); got != "process/model" {
		t.Errorf("process model after resolution = %q", got)
	}
	if got := os.Getenv("RESOLVER_TEST_TAG"); got != "process" {
		t.Errorf("process tag after resolution = %q", got)
	}
	if got := os.Getenv("RESOLVER_TEST_TEMP"); got != "0.8" {
		t.Errorf("process temp after resolution = %q", got)
	}
	if got := os.Getenv("RESOLVER_TEST_DOTENV"); got != "" {
		t.Errorf("dotenv-only value remained in process environment: %q", got)
	}
	if got := os.Getenv(config.DirEnvVar); got != configDir {
		t.Errorf("config directory after resolution = %q, want %q", got, configDir)
	}
}

func TestResolveAliasRelativeAndAbsoluteLocalPresets(t *testing.T) {
	for _, test := range []struct {
		name       string
		absolute   bool
		presetName string
	}{
		{name: "relative", presetName: "preset.ini"},
		{name: "absolute", absolute: true, presetName: "absolute.ini"},
	} {
		t.Run(test.name, func(t *testing.T) {
			configDir := t.TempDir()
			sourceDir := t.TempDir()
			presetPath := filepath.Join(sourceDir, test.presetName)
			writeResolverFile(t, presetPath, "[model]\nhf = org/from-preset:Q4\nctx-size = 4096\nngl = 99\n")
			presetRef := test.presetName
			if test.absolute {
				presetRef = presetPath
			}
			source := filepath.Join(sourceDir, "Spinloop")
			writeResolverFile(t, source, "PROVIDER llamacpp\nALIAS model\nPRESET "+presetRef+"\n")
			registerResolverAlias(t, configDir, "preset", source)

			snapshot, err := ResolveAlias("preset")
			if err != nil {
				t.Fatal(err)
			}
			if got := snapshot.DeployConfig.ModelID; got != "org/from-preset" {
				t.Errorf("model = %q", got)
			}
			if got := snapshot.DeployConfig.Quant; got != "Q4" {
				t.Errorf("quant = %q", got)
			}
			if got := snapshot.DeployConfig.ContextSize; got != 4096 {
				t.Errorf("context = %d", got)
			}
			args := strings.Join(snapshot.DeployConfig.ServeArgs, " ")
			if !strings.Contains(args, "--n-gpu-layers 99") {
				t.Errorf("preset args %q lost ngl", args)
			}
			for _, unwanted := range []string{"--hf-repo", "--ctx-size"} {
				if strings.Contains(args, unwanted) {
					t.Errorf("serve args %q repeat daemon-owned %s", args, unwanted)
				}
			}
		})
	}
}

func TestResolveAliasRemotePresetAndSingleSnapshot(t *testing.T) {
	var sourceRequests, presetRequests atomic.Int32
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/team/Spinloop":
			sourceRequests.Add(1)
			_, _ = w.Write([]byte("PROVIDER llamacpp\nALIAS model\nPRESET ./preset.ini\n"))
		case "/team/preset.ini":
			presetRequests.Add(1)
			_, _ = w.Write([]byte("[model]\nhf = org/from-preset\nctx-size = 4096\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	configDir := t.TempDir()
	registerResolverAlias(t, configDir, "remote", server.URL+"/team/Spinloop")
	snapshot, err := ResolveAlias("remote")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.SourceKind != SourceRemote {
		t.Errorf("source kind = %q, want remote", snapshot.SourceKind)
	}
	if got := snapshot.DeployConfig.ModelID; got != "org/from-preset" {
		t.Errorf("model = %q", got)
	}
	if got := snapshot.DeployConfig.ContextSize; got != 4096 {
		t.Errorf("context = %d", got)
	}
	if sourceRequests.Load() != 1 || presetRequests.Load() != 1 {
		t.Fatalf("source/preset requests = %d/%d, want one snapshot read of each", sourceRequests.Load(), presetRequests.Load())
	}
}

func TestResolveAliasAbsoluteRemotePreset(t *testing.T) {
	var presetRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/absolute.ini" {
			http.NotFound(w, r)
			return
		}
		presetRequests.Add(1)
		_, _ = w.Write([]byte("[model]\nhf = org/absolute-remote\nctx-size = 8192\n"))
	}))
	defer server.Close()

	configDir := t.TempDir()
	sourceDir := t.TempDir()
	source := filepath.Join(sourceDir, "Spinloop")
	writeResolverFile(t, source, "PROVIDER llamacpp\nALIAS model\nPRESET "+server.URL+"/absolute.ini\n")
	registerResolverAlias(t, configDir, "absolute-remote", source)

	snapshot, err := ResolveAlias("absolute-remote")
	if err != nil {
		t.Fatal(err)
	}
	if got := snapshot.DeployConfig.ModelID; got != "org/absolute-remote" {
		t.Errorf("model = %q", got)
	}
	if got := snapshot.DeployConfig.ContextSize; got != 8192 {
		t.Errorf("context = %d", got)
	}
	if presetRequests.Load() != 1 {
		t.Errorf("preset requests = %d, want one", presetRequests.Load())
	}
}

func TestResolveAliasDerivationUsesRunnerDialect(t *testing.T) {
	for _, test := range []struct {
		provider string
		preset   string
		model    string
		context  int
		parallel int
	}{
		{
			provider: "vllm",
			preset:   "[model]\nhf-repo = org/vllm\nmax-model-len = 16384\nmax-num-seqs = 3\n",
			model:    "org/vllm",
			context:  16384,
			parallel: 3,
		},
		{
			provider: "mtplx",
			preset:   "[model]\nmodel = org/mtplx\ncontext-window = 32768\nmax-active-requests = 4\nm = org/not-a-model\n",
			model:    "org/mtplx",
			context:  32768,
			parallel: 4,
		},
	} {
		t.Run(test.provider, func(t *testing.T) {
			configDir := t.TempDir()
			sourceDir := t.TempDir()
			writeResolverFile(t, filepath.Join(sourceDir, "preset.ini"), test.preset)
			source := filepath.Join(sourceDir, "Spinloop")
			writeResolverFile(t, source, "PROVIDER "+test.provider+"\nALIAS model\nPRESET preset.ini\n")
			registerResolverAlias(t, configDir, "dialect", source)

			snapshot, err := ResolveAlias("dialect")
			if err != nil {
				t.Fatal(err)
			}
			deploy := snapshot.DeployConfig
			if deploy.Runner != test.provider || deploy.ModelID != test.model || deploy.ContextSize != test.context || deploy.Parallel != test.parallel {
				t.Errorf("deployment = %+v", deploy)
			}
		})
	}
}
