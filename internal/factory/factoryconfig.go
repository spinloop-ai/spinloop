package factory

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/spinloop-ai/spinloop/internal/catalog"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/workspace"
)

// FactoryConfig is what an operator's factory.yaml carries: environment
// variables added to every launch under either dispatch backend, shell
// scripts bracketing the harness, the dispatch the run chooses, and the
// agentcore deploy's configuration — see the agent-dispatch spec's
// "Configuring the factory with factory.yaml" and "The startup and
// shutdown scripts" requirements, and the runtime-deploy spec for the
// deploy fields. One file drives both `spinloop runtime deploy` and
// `spinloop factory`: an explicit flag wins over the file's field,
// field by field.
type FactoryConfig struct {
	// Path is the file this config was read from — empty where no file
	// was read at all. The run's `.env` sits beside it: the work list
	// API's token falls back to it the way the fleet file's tokens do.
	// Set by LoadFactoryConfig; never authored.
	Path string            `yaml:"-"`
	Env  map[string]string `yaml:"env"`
	// Workflows are the factory's named workflows: a map of workflow name
	// to an ordered list of steps, each a name, its instructions, and
	// optional tags. An item naming one of them runs the steps in its
	// place, one step at a time, each as its own agent invocation in the
	// item's workspace. The definitions are read at startup and held for
	// the run; an edit takes effect on a restart. Nil where factory.yaml
	// carries no workflows section, and items that name no workflow are
	// worked exactly as they were.
	Workflows map[string][]WorkflowStep `yaml:"workflows"`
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
	// file's `dir`) resolves against, in place of the factory's own
	// working directory when the command starts. An item's dir that is
	// already absolute is unaffected. Where BaseDir itself is relative,
	// it resolves against factory.yaml's own directory — LoadFactoryConfig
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
	// Workspace names the durable workspace store every attempt mirrors
	// from and syncs back to — an axis chosen independently of the
	// dispatch. Absent, the store is the local one: the item's
	// `workspace-store` directory on the factory host.
	Workspace *WorkspaceConfig `yaml:"workspace"`

	// The agentcore deploy's configuration: what `spinloop runtime
	// deploy` puts on the deployed harness. The factory never reads
	// these — the deployed harness carries its own configuration — but
	// they live in the same file, so one factory.yaml drives the deploy
	// and the dispatch. An explicit flag of the same name wins over each.
	Model          string `yaml:"model"`
	Memory         string `yaml:"memory"`
	Instructions   string `yaml:"instructions"`
	Skills         string `yaml:"skills"`
	MaxIterations  int    `yaml:"max-iterations"`
	MaxTokens      int    `yaml:"max-tokens"`
	TimeoutSeconds int    `yaml:"timeout-seconds"`

	// Concurrency is the pace the run works its backlog at: the limits the
	// items are admitted under. Nil means the file declares no limits, and
	// the run admits without a declared bound.
	Concurrency *Concurrency `yaml:"concurrency"`
}

// Concurrency is the pace the run works its backlog at: the most items it
// may have in flight at once, fleet-wide and per tag. The limits bound work
// items, not nodes — which is why they live in the run's own config rather
// than in the fleet file — and the gateway's routing is no concern of
// theirs.
type Concurrency struct {
	// Total is the most items the run may have in flight at once; absent
	// where no limit is declared, which bounds nothing.
	Total *int `yaml:"total"`
	// Tags bounds the items carrying each tag, keyed the way tags are named
	// — a key and a value joined by =. A bound on a tag no item carries is
	// accepted: it simply bounds nothing.
	Tags map[string]int `yaml:"tags"`
}

// Validate checks what the limits can decide on their own: a total that is
// declared is a positive whole number, and a per-tag limit is a positive
// whole number keyed the way tags are named. A section that names nothing is
// accepted and bounds nothing. Each refusal names the entry it refuses.
func (c *Concurrency) Validate() error {
	if c.Total != nil {
		if *c.Total <= 0 {
			return fmt.Errorf(
				"the concurrency total is %d: a limit is how many items may be in flight at once, and must be a positive number",
				*c.Total)
		}
	}
	for tag, limit := range c.Tags {
		if limit <= 0 {
			return fmt.Errorf(
				"the concurrency limit on %q is %d: a limit is how many items may be in flight at once, and must be a positive number",
				tag, limit)
		}
		if _, _, ok := fleet.SplitTag(tag); !ok {
			return fmt.Errorf(
				"the concurrency limit is keyed by %q: a limit is keyed by a tag, a key and a value joined by =",
				tag)
		}
	}
	return nil
}

// hasLifecycle reports whether hc names a startup or shutdown script — the
// only condition under which a launch runs the lifecycle wrapper instead
// of the harness directly.
func (hc FactoryConfig) hasLifecycle() bool {
	return hc.Startup != "" || hc.Shutdown != ""
}

// WorkspaceConfig is factory.yaml's `workspace` section: the durable
// workspace store the run mirrors every attempt from and syncs successful
// attempts back to. The store is chosen independently of the dispatch —
// see the workspace-store capability; the combination is checked where
// the run starts.
type WorkspaceConfig struct {
	// Store is the store kind: "local" (the default) or "s3".
	Store string `yaml:"store"`
	// Bucket is the S3 bucket holding one snapshot per item; required
	// where the store is s3 and meaningless where it is local.
	Bucket string `yaml:"bucket"`
	// Prefix is where in the bucket the snapshots stand, defaulting to
	// `workspaces`.
	Prefix string `yaml:"prefix"`
	// Excludes are name patterns the snapshot omits; the S3 store's
	// defaults stand where the file names none.
	Excludes []string `yaml:"excludes"`
	// CreateIfNotExists is the deploy's permission to stand the bucket
	// up: `spinloop runtime deploy` creates a missing bucket where the
	// file says true. It is the deploy's alone — the factory never
	// creates anything, verifying at startup that it can read and
	// write the items' snapshots instead — and the default is false:
	// no backlog silently takes it.
	CreateIfNotExists bool `yaml:"create-if-not-exists"`
}

// Validate refuses what the section can decide on its own: an unknown
// store kind, and an s3 store with no bucket to stand in. Each refusal
// names the field that fixes it.
func (w *WorkspaceConfig) Validate() error {
	switch w.Store {
	case "", "local":
	case "s3":
		if w.Bucket == "" {
			return fmt.Errorf("the workspace store is s3 but names no bucket: set workspace.bucket")
		}
	default:
		return fmt.Errorf("the workspace store %q is unknown: workspace.store is local or s3", w.Store)
	}
	return nil
}

// StoreName is the store kind the run works with, default resolved: the
// absent section and an unstated store are both the local one.
func (w *WorkspaceConfig) StoreName() string {
	if w == nil || w.Store == "" {
		return "local"
	}
	return w.Store
}

// WorkspaceParams resolves the section for the store's own constructor;
// the absent section resolves to the local defaults.
func (hc FactoryConfig) WorkspaceParams() workspace.Config {
	if hc.Workspace == nil {
		return workspace.Config{}
	}
	return workspace.Config{
		Store:    hc.Workspace.Store,
		Bucket:   hc.Workspace.Bucket,
		Prefix:   hc.Workspace.Prefix,
		Excludes: hc.Workspace.Excludes,
	}
}

// CheckWorkspaceDispatch refuses a store and backend that cannot work
// together before the run works an item: the agentcore backend's agent
// runs on a session microVM, and the local store's durable half — a
// directory on the factory host — never reaches it. The refusal names
// the section and the fix; no combination silently degrades.
func CheckWorkspaceDispatch(hc FactoryConfig, backend string) error {
	if backend == "agentcore" && hc.Workspace.StoreName() != "s3" {
		return fmt.Errorf("the agentcore backend needs a durable workspace it can reach: set workspace.store: s3 and workspace.bucket in factory.yaml (the local store lives on the factory host, where a session cannot see it)")
	}
	return nil
}

// LoadFactoryConfig reads flagPath where it is given, else factory.yaml
// beside itemsPath — an empty itemsPath meaning factory.yaml in the
// working directory, which is how `spinloop runtime deploy` reads it;
// where neither is present, it returns a zero FactoryConfig — every
// launch proceeds exactly as it would with no factory.yaml at all. A
// present file that does not parse is an error.
func LoadFactoryConfig(flagPath, itemsPath string) (FactoryConfig, error) {
	path := flagPath
	if path == "" {
		path = filepath.Join(filepath.Dir(itemsPath), "factory.yaml")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return FactoryConfig{}, nil
		}
		return FactoryConfig{}, fmt.Errorf("reading %s: %v", path, err)
	}
	var cfg FactoryConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return FactoryConfig{}, fmt.Errorf("parsing %s: %v", path, err)
	}
	if cfg.Concurrency != nil {
		if err := cfg.Concurrency.Validate(); err != nil {
			return FactoryConfig{}, fmt.Errorf("%s: %v", path, err)
		}
	}
	if cfg.Workspace != nil {
		if err := cfg.Workspace.Validate(); err != nil {
			return FactoryConfig{}, fmt.Errorf("%s: workspace: %v", path, err)
		}
	}
	if cfg.BaseDir != "" && !filepath.IsAbs(cfg.BaseDir) {
		cfg.BaseDir = filepath.Join(filepath.Dir(path), cfg.BaseDir)
	}
	cfg.Path = path
	return cfg, nil
}

// CheckFactoryEnvCollision refuses a factory.yaml env entry that names the
// same variable the work list's provider token is presented under. Every
// launch under every backend resolves the same catalogue provider (see
// plumbingProvider), so this is checked once, before the command works an
// item, rather than per launch.
func CheckFactoryEnvCollision(env map[string]string) error {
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
		return fmt.Errorf("factory.yaml's env names %q, the variable the resolved token is presented under", p.APIKeyEnv)
	}
	return nil
}
