package factory

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/spinloop-ai/spinloop/internal/catalog"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/workspace"
)

// DispatchFargate is the hosted container backend: an ECS Fargate supervisor
// task, sharing the container launch contract with Docker without using a
// local Docker daemon.
const DispatchFargate = "fargate"

// DispatchAgentcore is the custom Runtime V2 backend. Hosted admission uses
// durable attempts and the AgentCore Pipe dispatcher rather than Fargate tasks.
const DispatchAgentcore = "agentcore"

// FactoryConfig is what an operator's factory.yaml carries: environment
// variables added to every container launch, shell
// scripts bracketing the harness, the dispatch the run chooses, and the
// agentcore deploy's configuration — see the agent-dispatch spec's
// "Configuring the factory with factory.yaml" and "The startup and
// shutdown scripts" requirements, and the runtime-deploy spec for the
// deploy fields. One file drives both `spinloop factory deploy` and
// `spinloop factory`: an explicit flag wins over the file's field,
// field by field.
type FactoryConfig struct {
	// Path is the file this config was read from — empty where no file
	// was read at all. The run's `.env` sits beside it: the work list
	// API's token falls back to it the way the fleet file's tokens do.
	// Set by LoadFactoryConfig; never authored.
	Path string            `yaml:"-"`
	Env  map[string]string `yaml:"env"`
	// Dispatch names the backend the run uses — "bare", "docker",
	// "fargate" or "agentcore" — the way --dispatch does. An explicit
	// --dispatch wins over it; where the flag is not given, this is the
	// run's choice.
	Dispatch string `yaml:"dispatch"`
	// Harness names the harness the run uses — the way --harness/-H does.
	// An explicit --harness wins over it; where the flag is not given,
	// this is tried before the HARNESS environment variable and the
	// stored preference (see harness.Resolve).
	Harness string `yaml:"harness"`
	// Workflow configures the run's workflow defaults. Default is a local
	// workflows.yaml name or a qualified repository/path ID, applied only
	// to dispatch copies of items that name no workflow themselves.
	Workflow *WorkflowConfig `yaml:"workflow"`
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
	// agentcore backend invokes — and the project `spinloop factory
	// deploy` deploys into — the way dispatch-image configures the docker
	// backend. An explicit --dispatch-agentcore-project flag wins over it.
	DispatchAgentcoreProject string `yaml:"dispatch-agentcore-project"`
	// DispatchAgentcoreRuntime is the custom AgentCore Runtime V2 name the
	// agentcore backend invokes. An explicit --dispatch-agentcore-runtime flag
	// wins over it.
	DispatchAgentcoreRuntime string `yaml:"dispatch-agentcore-runtime"`
	// DispatchAgentcoreFactoryAPIURL optionally overrides the per-attempt
	// factory completion API address. Credentials are still attempt-scoped.
	DispatchAgentcoreFactoryAPIURL string `yaml:"dispatch-agentcore-factory-api-url"`
	// Workspace names the durable workspace store every attempt mirrors
	// from and syncs back to — an axis chosen independently of the
	// dispatch. Absent, the store is the local one: the item's
	// `workspace-store` directory on the factory host.
	Workspace *WorkspaceConfig `yaml:"workspace"`

	// LoadFactoryConfig records whether the raw YAML named these prefixes
	// before Validate supplies defaults. Deployment validation must compare
	// only authored destinations; an omitted prefix inherits the deployment's
	// recorded prefix instead of becoming an explicit default-valued change.
	// Programmatic configs leave DestinationExplicitnessKnown false, in which
	// case a nonempty prefix is treated as explicit for compatibility.
	WorkspacePrefixExplicit      bool `yaml:"-"`
	LogsPrefixExplicit           bool `yaml:"-"`
	DestinationExplicitnessKnown bool `yaml:"-"`

	// State names where the work itself lives: the items, the
	// records, the abort asks, the kept logs and the lease that keeps a
	// second factory off them. Absent, every part stands beside the items
	// file exactly as it always did — the file state.
	State *StateConfig `yaml:"state"`

	// The agentcore deploy's configuration: what `spinloop factory
	// deploy` puts on the deployed harness. The factory never reads
	// these — the deployed harness carries its own configuration — but
	// they live in the same file, so one factory.yaml drives the deploy
	// and the dispatch. An explicit flag of the same name wins over each.
	Model          string `yaml:"model"`
	Prompt         string `yaml:"prompt"`
	MaxIterations  int    `yaml:"max-iterations"`
	MaxTokens      int    `yaml:"max-tokens"`
	TimeoutSeconds int    `yaml:"timeout-seconds"`

	// Concurrency is the pace the run works its backlog at: the limits the
	// items are admitted under. Nil means the file declares no limits, and
	// the run admits without a declared bound.
	Concurrency *Concurrency `yaml:"concurrency"`
	// GatewayPatience is factory.yaml's bound on how long a degraded run
	// waits for the gateway — a time.ParseDuration string such as "10m",
	// the way --gateway-patience names it. Empty waits indefinitely. An
	// explicit flag wins over it.
	GatewayPatience string `yaml:"gateway-patience"`
}

// WorkflowConfig is factory.yaml's singular `workflow` section. Default is
// empty where the run has no default workflow; an empty section and an absent
// section therefore have the same behaviour.
type WorkflowConfig struct {
	Default string `yaml:"default"`
}

// DefaultWorkflow returns the configured workflow name or qualified ID.
func (hc FactoryConfig) DefaultWorkflow() string {
	if hc.Workflow == nil {
		return ""
	}
	return hc.Workflow.Default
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
	// up: `spinloop factory deploy` creates a missing bucket where the
	// file says true. It is the deploy's alone — the factory never
	// creates anything, verifying at startup that it can read and
	// write the items' snapshots instead — and the default is false:
	// no backlog silently takes it.
	CreateIfNotExists bool `yaml:"create-if-not-exists"`
	// Region is resolved from the custom runtime deployment, not authored as a
	// credential or harness setting.
	Region string `yaml:"region"`
}

// Validate refuses what the section can decide on its own: an unknown
// store kind, and an s3 store with no bucket to stand in. Each refusal
// names the field that fixes it.
func (w *WorkspaceConfig) Validate() error {
	return w.validate(false)
}

func (w *WorkspaceConfig) validate(allowMissingBucket bool) error {
	switch w.Store {
	case "", "local":
	case "s3":
		if w.Bucket == "" && !allowMissingBucket {
			return fmt.Errorf("the workspace store is s3 but names no bucket: set workspace.bucket")
		}
	default:
		return fmt.Errorf("the workspace store %q is unknown: workspace.store is local or s3", w.Store)
	}
	if w.StoreName() == "s3" || w.Prefix != "" {
		prefix, err := normalizeFactoryS3Prefix(w.Prefix, "workspaces")
		if err != nil {
			return fmt.Errorf("workspace.prefix is unsafe: %v", err)
		}
		w.Prefix = prefix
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
		Region:   hc.Workspace.Region,
	}
}

// WorkspacePrefixExplicitValue reports whether the operator authored a
// workspace prefix. LoadFactoryConfig records omitted prefixes separately from
// the defaults it validates; programmatic configs retain the historical rule
// that a nonempty prefix is explicit.
func (hc FactoryConfig) WorkspacePrefixExplicitValue() bool {
	return hc.workspacePrefixExplicit()
}

func (hc FactoryConfig) workspacePrefixExplicit() bool {
	if hc.Workspace == nil {
		return false
	}
	if hc.DestinationExplicitnessKnown {
		return hc.WorkspacePrefixExplicit
	}
	return hc.Workspace.Prefix != ""
}

// LogsPrefixExplicitValue is the logs-prefix counterpart of
// WorkspacePrefixExplicitValue for the command's deployment-fallback path.
func (hc FactoryConfig) LogsPrefixExplicitValue() bool {
	return hc.logsPrefixExplicit()
}

func (hc FactoryConfig) logsPrefixExplicit() bool {
	if hc.State == nil {
		return false
	}
	if hc.DestinationExplicitnessKnown {
		return hc.LogsPrefixExplicit
	}
	return hc.State.LogsPrefix != ""
}

// The state kinds the state section speaks: the file state the
// factory has always worked, and the shared DynamoDB state whose items,
// records, abort asks and lease stand in one table's namespace.
const (
	StateFile     = "file"
	StateDynamoDB = "dynamodb"
)

// DefaultLogPrefix is where in the logs bucket the mirrored logs stand
// when the section names no prefix.
const DefaultLogPrefix = "logs"

// StateConfig is factory.yaml's `state` section: where the work
// lives. The two axes are independent: the table carries the items, the
// records, the abort asks and the lease; the bucket mirrors the kept
// logs. The absent section — or a section naming neither — is the file
// state: every part stands beside the items file exactly as it always
// did, and no AWS is touched. The section is machine-portable by intent:
// the namespace names the work across hosts, so the same backlog opens
// from any machine that can reach the table.
type StateConfig struct {
	// Store is the state kind: "file" (the default) or "dynamodb".
	Store string `yaml:"store"`
	// Table is the DynamoDB table holding the items, the records, the
	// abort asks and the lease; required where the store is dynamodb and
	// meaningless where it is file.
	Table string `yaml:"table"`
	// Namespace is the partition every row of this state stands under;
	// required where the store is dynamodb, because the items file's path
	// is machine-local and the shared backlog is not.
	Namespace string `yaml:"namespace"`
	// LogsBucket mirrors the kept logs to this S3 bucket, where it is
	// set. Where the logs stand only on the factory host, cross-host
	// reads see the last flush; with it, they see the last flush from
	// anywhere.
	LogsBucket string `yaml:"logs-bucket"`
	// LogsPrefix is where in the logs bucket the mirrors stand,
	// defaulting to `logs`.
	LogsPrefix string `yaml:"logs-prefix"`
	// Scratch is where the host keeps the log files the launchers open
	// while they run, mirroring them to the logs bucket on state changes.
	// It defaults to a directory under the machine's temp directory named
	// for the namespace.
	Scratch string `yaml:"scratch"`
	// Region pins DynamoDB and log-mirror clients to the deployment region.
	Region string `yaml:"region"`
}

// Validate refuses what the section can decide on its own: an unknown
// store kind, a shared state without the table or namespace it lives
// under, and a logs bucket named without a shared state to carry the
// logs it mirrors. Each refusal names the field that fixes it.
func (w *StateConfig) Validate() error {
	switch w.Store {
	case "", StateFile:
	case StateDynamoDB:
		if w.Table == "" {
			return fmt.Errorf("the state store is dynamodb but names no table: set state.table")
		}
		if w.Namespace == "" {
			return fmt.Errorf("the state store is dynamodb but names no namespace: set state.namespace (it names the backlog across machines — the items file's path is machine-local)")
		}
	default:
		return fmt.Errorf("the state store %q is unknown: state.store is file or dynamodb", w.Store)
	}
	if w.LogsBucket != "" && w.StoreName() == StateFile {
		return fmt.Errorf("state.logs-bucket mirrors the logs of a shared state: set state.store: dynamodb with state.table and state.namespace, or drop logs-bucket")
	}
	if w.LogsBucket != "" || w.LogsPrefix != "" {
		prefix, err := normalizeFactoryS3Prefix(w.LogsPrefix, DefaultLogPrefix)
		if err != nil {
			return fmt.Errorf("state.logs-prefix is unsafe: %v", err)
		}
		w.LogsPrefix = prefix
	}
	return nil
}

// StoreName is the state kind the run works, default resolved: the
// absent section and an unstated store are both the file one.
func (w *StateConfig) StoreName() string {
	if w == nil || w.Store == "" {
		return StateFile
	}
	return w.Store
}

// LogPrefix is where in the logs bucket the mirrors stand, default
// resolved.
func (w *StateConfig) LogPrefix() string {
	if w == nil || w.LogsPrefix == "" {
		return DefaultLogPrefix
	}
	return w.LogsPrefix
}

// CheckWorkspaceDispatch refuses a store and backend that cannot work
// together before the run works an item: the agentcore backend's agent
// runs on a session microVM, and the local store's durable half — a
// directory on the factory host — never reaches it. The refusal names
// the section and the fix; no combination silently degrades.
func CheckWorkspaceDispatch(hc FactoryConfig, backend string) error {
	if (backend == "agentcore" || backend == DispatchFargate) && hc.Workspace.StoreName() != "s3" {
		return fmt.Errorf("the %s backend needs a durable workspace it can reach: set workspace.store: s3 and workspace.bucket in factory.yaml (the local store lives on the factory host, where a remote task cannot see it)", backend)
	}
	return nil
}

// LoadFactoryConfig reads flagPath where it is given, else factory.yaml
// beside itemsPath — an empty itemsPath meaning factory.yaml in the
// working directory, which is how `spinloop factory deploy` reads it;
// where neither is present, it returns a zero FactoryConfig — every
// launch proceeds exactly as it would with no factory.yaml at all. A
// present file that does not parse is an error.
func LoadFactoryConfig(flagPath, itemsPath string) (FactoryConfig, error) {
	return loadFactoryConfig(flagPath, itemsPath, false)
}

// LoadFactoryConfigForHostedDeploy permits an omitted AgentCore workspace
// bucket only so a recorded deployment can supply the destination fallback.
// The hosting command performs complete validation after that fallback; all
// other callers retain LoadFactoryConfig's strict contract.
func LoadFactoryConfigForHostedDeploy(flagPath, itemsPath string) (FactoryConfig, error) {
	return loadFactoryConfig(flagPath, itemsPath, true)
}

func loadFactoryConfig(flagPath, itemsPath string, allowAgentcoreDestinationFallback bool) (FactoryConfig, error) {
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
	if err := ValidateYAMLDocument(data); err != nil {
		return FactoryConfig{}, fmt.Errorf("parsing %s: %v", path, err)
	}
	// Inspect the effective mapping before decoding into FactoryConfig. Unknown
	// fields are otherwise tolerated, which would make the old name vanish
	// without an actionable migration error. Include YAML merge keys and aliases
	// so they cannot bypass the same refusal as a direct key.
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return FactoryConfig{}, fmt.Errorf("parsing %s: %v", path, err)
	}
	keys := map[string]bool{}
	if len(doc.Content) > 0 {
		var err error
		keys, err = yamlEffectiveMappingKeys(doc.Content[0], map[*yaml.Node]bool{})
		if err != nil {
			return FactoryConfig{}, fmt.Errorf("parsing %s: %v", path, err)
		}
	}
	if keys["instructions"] {
		return FactoryConfig{}, fmt.Errorf("%s carries the old instructions field: back up the configuration, rename instructions to prompt, rewrite the file, and restart", path)
	}
	var cfg FactoryConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return FactoryConfig{}, fmt.Errorf("parsing %s: %v", path, err)
	}
	// The workflows definitions moved to workflows.yaml. A file that
	// still carries the section is refused rather than silently read
	// without it — the prompt vanishing without a word is the worst
	// fault this file can have. Other unknown keys keep being tolerated.
	if keys["workflows"] {
		return FactoryConfig{}, fmt.Errorf("%s carries a workflows section: move it to workflows.yaml, beside this file or named by --workflows", path)
	}
	for _, key := range []string{"dispatch-agentcore-harness", "memory", "skills"} {
		if keys[key] {
			return FactoryConfig{}, fmt.Errorf("%s carries removed managed AgentCore configuration %q: use dispatch-agentcore-runtime and the custom runtime settings", path, key)
		}
	}
	// Keep the authored destination shape alongside the validated config.
	// Validate below resolves omitted prefixes to their normal defaults, but
	// deployment fallback must still be able to distinguish that default from
	// an operator explicitly choosing the default value.
	var rawDestinations struct {
		Workspace *struct {
			Prefix *string `yaml:"prefix"`
		} `yaml:"workspace"`
		State *struct {
			LogsPrefix *string `yaml:"logs-prefix"`
		} `yaml:"state"`
	}
	if err := yaml.Unmarshal(data, &rawDestinations); err != nil {
		return FactoryConfig{}, fmt.Errorf("parsing %s: %v", path, err)
	}
	cfg.DestinationExplicitnessKnown = true
	cfg.WorkspacePrefixExplicit = rawDestinations.Workspace != nil &&
		rawDestinations.Workspace.Prefix != nil && *rawDestinations.Workspace.Prefix != ""
	cfg.LogsPrefixExplicit = rawDestinations.State != nil &&
		rawDestinations.State.LogsPrefix != nil && *rawDestinations.State.LogsPrefix != ""
	if cfg.Concurrency != nil {
		if err := cfg.Concurrency.Validate(); err != nil {
			return FactoryConfig{}, fmt.Errorf("%s: %v", path, err)
		}
	}
	if err := validateAgentcoreFactoryAPIURL(cfg.DispatchAgentcoreFactoryAPIURL); err != nil {
		return FactoryConfig{}, fmt.Errorf("%s: %v", path, err)
	}
	if cfg.Workspace != nil {
		allowMissingBucket := allowAgentcoreDestinationFallback && cfg.Dispatch == DispatchAgentcore
		if err := cfg.Workspace.validate(allowMissingBucket); err != nil {
			return FactoryConfig{}, fmt.Errorf("%s: workspace: %v", path, err)
		}
	}
	if cfg.State != nil {
		if err := cfg.State.Validate(); err != nil {
			return FactoryConfig{}, fmt.Errorf("%s: state: %v", path, err)
		}
	}
	if cfg.GatewayPatience != "" {
		if d, err := time.ParseDuration(cfg.GatewayPatience); err != nil {
			return FactoryConfig{}, fmt.Errorf("%s: gateway-patience %q is not a duration: %v", path, cfg.GatewayPatience, err)
		} else if d < 0 {
			return FactoryConfig{}, fmt.Errorf("%s: gateway-patience %q must not be negative", path, cfg.GatewayPatience)
		}
	}
	if cfg.BaseDir != "" && !filepath.IsAbs(cfg.BaseDir) {
		cfg.BaseDir = filepath.Join(filepath.Dir(path), cfg.BaseDir)
	}
	cfg.Path = path
	return cfg, nil
}

// GatewayPatienceDuration resolves the file's patience for the run: zero
// where the file declares none, which waits indefinitely. LoadFactoryConfig
// has already refused an unparseable or negative value, so the parse here
// cannot fail.
func (hc FactoryConfig) GatewayPatienceDuration() time.Duration {
	if hc.GatewayPatience == "" {
		return 0
	}
	d, _ := time.ParseDuration(hc.GatewayPatience)
	return d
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
