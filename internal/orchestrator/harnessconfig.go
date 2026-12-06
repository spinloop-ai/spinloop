package orchestrator

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/spinloop-ai/spinloop/internal/catalog"
)

// HarnessConfig is what an operator's harness.yaml carries: environment
// variables added to every launch under either dispatch backend, shell
// scripts bracketing the harness, the dispatch the run chooses, and the
// agentcore deploy's configuration — see the agent-dispatch spec's
// "Configuring the harness with harness.yaml" and "The startup and
// shutdown scripts" requirements, and the runtime-deploy spec for the
// deploy fields. One file drives both `spinloop runtime deploy` and
// `spinloop orchestrator`: an explicit flag wins over the file's field,
// field by field.
type HarnessConfig struct {
	Env map[string]string `yaml:"env"`
	// Dispatch names the backend the run uses — "bare" or "docker" — the
	// way --dispatch does. An explicit --dispatch wins over it; where the
	// flag is not given, this is the run's choice.
	Dispatch string `yaml:"dispatch"`
	// Harness names the harness the run uses — the way --harness/-H does.
	// An explicit --harness wins over it; where the flag is not given,
	// this is tried before the HARNESS environment variable and the
	// stored preference (see harness.Resolve).
	Harness string `yaml:"harness"`
	// BaseDir is the directory an item's own relative dir (the items
	// file's `dir`) resolves against, in place of the orchestrator's own
	// working directory when the command starts. An item's dir that is
	// already absolute is unaffected. Where BaseDir itself is relative,
	// it resolves against harness.yaml's own directory — LoadHarnessConfig
	// resolves it once, at load time, so every other use of it is already
	// absolute.
	BaseDir  string `yaml:"baseDir"`
	Startup  string `yaml:"startup"`
	Shutdown string `yaml:"shutdown"`
	// DispatchAgentcoreProject is the AgentCore project directory the
	// agentcore backend invokes — and the project `spinloop runtime
	// deploy` deploys into — the way dispatch-image configures the docker
	// backend. An explicit --dispatch-agentcore-project flag wins over it.
	DispatchAgentcoreProject string `yaml:"dispatch-agentcore-project"`
	// DispatchAgentcoreHarness is the harness the agentcore backend
	// invokes — the name `spinloop runtime deploy` deploys under — the
	// way dispatch-image configures the docker backend. An explicit
	// --dispatch-agentcore-harness flag wins over it.
	DispatchAgentcoreHarness string `yaml:"dispatch-agentcore-harness"`

	// The agentcore deploy's configuration: what `spinloop runtime
	// deploy` puts on the deployed harness. The orchestrator never reads
	// these — the deployed harness carries its own configuration — but
	// they live in the same file, so one harness.yaml drives the deploy
	// and the dispatch. An explicit flag of the same name wins over each.
	Model          string `yaml:"model"`
	Memory         string `yaml:"memory"`
	Instructions   string `yaml:"instructions"`
	Skills         string `yaml:"skills"`
	MaxIterations  int    `yaml:"max-iterations"`
	MaxTokens      int    `yaml:"max-tokens"`
	TimeoutSeconds int    `yaml:"timeout-seconds"`
}

// hasLifecycle reports whether hc names a startup or shutdown script — the
// only condition under which a launch runs the lifecycle wrapper instead
// of the harness directly.
func (hc HarnessConfig) hasLifecycle() bool {
	return hc.Startup != "" || hc.Shutdown != ""
}

// LoadHarnessConfig reads flagPath where it is given, else harness.yaml
// beside itemsPath — an empty itemsPath meaning harness.yaml in the
// working directory, which is how `spinloop runtime deploy` reads it;
// where neither is present, it returns a zero HarnessConfig — every
// launch proceeds exactly as it would with no harness.yaml at all. A
// present file that does not parse is an error.
func LoadHarnessConfig(flagPath, itemsPath string) (HarnessConfig, error) {
	path := flagPath
	if path == "" {
		path = filepath.Join(filepath.Dir(itemsPath), "harness.yaml")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return HarnessConfig{}, nil
		}
		return HarnessConfig{}, fmt.Errorf("reading %s: %v", path, err)
	}
	var cfg HarnessConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return HarnessConfig{}, fmt.Errorf("parsing %s: %v", path, err)
	}
	if cfg.BaseDir != "" && !filepath.IsAbs(cfg.BaseDir) {
		cfg.BaseDir = filepath.Join(filepath.Dir(path), cfg.BaseDir)
	}
	return cfg, nil
}

// CheckHarnessEnvCollision refuses a harness.yaml env entry that names the
// same variable the work list's provider token is presented under. Every
// launch under every backend resolves the same catalogue provider (see
// plumbingProvider), so this is checked once, before the command works an
// item, rather than per launch.
func CheckHarnessEnvCollision(env map[string]string) error {
	cat, err := catalog.LoadFrom(catalog.ResolveCatalogPath(""))
	if err != nil {
		return err
	}
	p := cat.Providers[plumbingProvider]
	if p == nil {
		return fmt.Errorf("the catalogue names no %q provider for the dispatch", plumbingProvider)
	}
	if p.APIKeyEnv == "" {
		return nil
	}
	if _, collide := env[p.APIKeyEnv]; collide {
		return fmt.Errorf("harness.yaml's env names %q, the variable the resolved token is presented under", p.APIKeyEnv)
	}
	return nil
}
