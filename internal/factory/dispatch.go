package factory

import (
	crand "crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/spinloop-ai/spinloop/internal/catalog"
	"github.com/spinloop-ai/spinloop/internal/config"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/harness"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
	"github.com/spinloop-ai/spinloop/internal/strands"
)

// plumbingProvider is the catalogue provider whose plumbing a dispatch
// writes under: the generic OpenAI-compatible endpoint, whose base URL the
// selection gives and whose key variable the token is resolved under.
const plumbingProvider = "openai-compatible"

// HasOneShotForm reports whether the harness has a single-task form the
// factory can run: the command's startup check, so a harness the
// factory cannot run fails before an item is worked, not as every item
// it works.
func HasOneShotForm(harnessName string) bool {
	_, ok := oneShot[harnessName]
	return ok
}

// oneShotForm is a harness's non-interactive single-task form, and whether
// the form runs under a session.
type oneShotForm struct {
	// session says the form runs under a session ID the factory mints
	// for the launch, which the dispatch carries and the launch returns:
	// opencode's --session creates the session if it does not exist, and
	// strands' --session-id names the session the harness persists, so the
	// run names the session and the item's log carries it. The mechanism is
	// harness-agnostic in the table — a harness that runs under a session
	// opts in here, and one that cannot take a session takes none.
	session bool
	// args builds the form's arguments, given the provider key, the model,
	// the prompt, and — where the form runs under a session — the
	// session ID the run minted for the launch.
	args func(providerKey, model, prompt, sessionID string) ([]string, error)
}

// oneShot is the harness's non-interactive single-task form, given the
// provider key, the model, and the prompt. A harness not in the table
// has no single-task form the factory knows, and a launch for it fails
// naming it.
var oneShot = map[string]oneShotForm{
	"opencode": {
		session: true,
		args: func(key, model, prompt, sessionID string) ([]string, error) {
			// --auto: with no terminal to answer one, a permission prompt
			// opencode raises otherwise blocks forever, or — off a terminal —
			// is auto-rejected, which silently stops the agent from doing the
			// item's own work rather than failing loudly. There is no
			// dispatch-time way to know which tools an item's prompt
			// will need, so every one-shot launch trusts them all.
			//
			// --session: the session ID the run minted, which opencode
			// creates if it does not exist — the item's agent runs as that
			// session, and the item's log carries its ID.
			return []string{"run", "-m", key + "/" + model, "--session", sessionID, "--auto", prompt}, nil
		},
	},
	"pi": {
		// Pi's form takes no session: it has no way to take one, so a
		// launch for it carries none and notes none.
		args: func(key, model, prompt, sessionID string) ([]string, error) {
			return []string{"--print", "--model", key + "/" + model, prompt}, nil
		},
	},
	// strands launches the generated wrapper in print mode; the wrapper's
	// path is the provider's own, resolved at launch time. --session-id
	// names the session the run minted: a fresh ID starts a fresh session,
	// persisted under it the way every strands run is.
	"strands": {
		session: true,
		args: func(key, model, prompt, sessionID string) ([]string, error) {
			path, err := strands.WrapperPath(key)
			if err != nil {
				return nil, fmt.Errorf("resolving the strands wrapper path: %v", err)
			}
			return strands.AgentArgs(path, sessionID, prompt), nil
		},
	},
	// lucinate's one-shot form (send) takes the agent its saved state names,
	// which the factory does not hold, so it has no entry here.
}

// newSessionID mints the session ID a launch under a session runs as: ses_
// plus random hex. opencode mints its own session IDs the same way — ses_
// plus a descending, time-sortable suffix — and its session schema validates
// the prefix and the character set; a created session carries the ID it was
// given, so the run's own mint names the session the agent runs as. strands
// takes any ID it is given and persists the session under it.
func newSessionID() (string, error) {
	var raw [13]byte
	if _, err := crand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("minting the session ID: %v", err)
	}
	return "ses_" + hex.EncodeToString(raw[:]), nil
}

// Child is a launched agent: what the loop holds on to, reaps, and stops.
type Child interface {
	// Wait blocks until the agent ends and reports its error, if any.
	Wait() error
	// Stop asks the agent to end, politely.
	Stop()
	// Kill ends the agent hard, after the grace a Stop has had.
	Kill()
}

// stopConfirmingChild is implemented by backends whose stop request is only
// a remote lifecycle operation. WorkList uses it to keep an abort fence until
// the backend confirms that the old process or task has actually ended.
type stopConfirmingChild interface {
	WaitForStop() error
}

// findStopConfirmingChild looks through the log-copy and lifecycle decorators
// without making those decorators implement an optional backend capability
// themselves.
func findStopConfirmingChild(child Child) (stopConfirmingChild, bool) {
	for child != nil {
		if waiter, ok := child.(stopConfirmingChild); ok {
			return waiter, true
		}
		unwrap, ok := child.(interface{ Unwrap() Child })
		if !ok {
			return nil, false
		}
		child = unwrap.Unwrap()
	}
	return nil, false
}

// Launcher starts an admitted item's harness and returns the Child that
// tracks it: what the loop holds on to, reaps, and stops — and the session
// ID the launch ran under, where the harness's form runs under one, empty
// otherwise. Each backend chooses how and where that process actually runs —
// a bare host process, a container — behind the one method; everything above
// it (admission, abort, state) works the same regardless. The item names the
// model its agent runs against, and the gateway routes the agent's requests
// by it — no node is chosen here, because the gateway is the one that
// chooses.
type Launcher interface {
	Launch(item Item, logPath string) (Child, string, error)
}

// dispatchConfig is what every launcher backend needs to resolve a launch
// plan: the harness, the gateway a launch's inference points at and the label
// it is keyed and named under, the token the harness's own bearer needs,
// whether a missing item directory is created rather than failing the item,
// and the base an item's own relative directory resolves against.
type dispatchConfig struct {
	h            harness.Harness
	gateway      string // the gateway's address
	gatewayLabel string // the gateway's label: the fleet file's gateway name, else its address
	token        string // the gateway's token, resolved by the caller

	// createItemDirs makes a missing item directory get created rather than
	// failing the item.
	createItemDirs bool

	// baseDir is factory.yaml's own baseDir: an item's relative dir
	// resolves against it (see ResolveItemDir) rather than the
	// factory's own working directory. Empty means unchanged
	// behavior — an item's dir is used exactly as the items file gives it.
	baseDir string

	// factoryConfig is factory.yaml's own: env added to every launch, and
	// the startup/shutdown scripts wrapping it. Its env has already been
	// checked against the token's own variable (CheckFactoryEnvCollision)
	// before the run ever admits an item, so resolvePlan's caller does not
	// check it again per launch.
	factoryConfig FactoryConfig
}

// launchPlan is what every backend needs before it diverges into how the
// process actually runs: the item's resolved directory (see
// ResolveItemDir), the args a one-shot harness runs with, the catalogue
// provider its config carries, the selection that provider is written
// under, and the session ID a launch under a session runs as (empty where
// the harness takes none).
type launchPlan struct {
	dir       string
	args      []string
	provider  *catalog.Provider
	sel       spinloop.Selection
	sessionID string
}

// resolveItemDir resolves the item's directory (see ResolveItemDir), checks
// it (creating it where cfg allows), and ensures its workspace subdirectory
// exists. The workspace is created for every backend — even where nothing
// runs there — so the item's own directory always holds the same shape.
func resolveItemDir(cfg dispatchConfig, item Item) (string, error) {
	dir := ResolveItemDir(cfg.baseDir, item.Dir)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		if !cfg.createItemDirs {
			return "", fmt.Errorf("item %q's directory %s does not exist", item.ID, dir)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("item %q's directory %s: creating it: %v", item.ID, dir, err)
		}
	}
	// The workspace subdirectory is the factory's own, unlike dir
	// itself: always created if missing, regardless of createItemDirs.
	if err := os.MkdirAll(ItemWorkspaceDir(dir), 0o755); err != nil {
		return "", fmt.Errorf("item %q's workspace directory: %v", item.ID, err)
	}
	return dir, nil
}

// resolvePlan resolves the item's directory (see resolveItemDir), resolves the
// harness's one-shot form and the item's model, and builds the catalogue
// provider and selection a launch's config is written under. A failure names
// the item and the cause — a missing directory, a harness without a
// single-task form — and the caller records it failed rather than retrying it.
func (cfg dispatchConfig) resolvePlan(item Item) (launchPlan, error) {
	dir, err := resolveItemDir(cfg, item)
	if err != nil {
		return launchPlan{}, err
	}
	form, ok := oneShot[cfg.h.Name()]
	if !ok {
		return launchPlan{}, fmt.Errorf("the %q harness has no single-task form the factory can run", cfg.h.Name())
	}
	// A launch under a session runs as the session the run minted for it. A
	// launch that cannot mint one fails the item, naming it and the cause:
	// the dispatch never runs without its session.
	var sessionID string
	if form.session {
		id, serr := newSessionID()
		if serr != nil {
			return launchPlan{}, fmt.Errorf("item %q: %v", item.ID, serr)
		}
		sessionID = id
	}
	model := item.Model
	if model == "" {
		return launchPlan{}, fmt.Errorf("item %q names no model to run against", item.ID)
	}

	cat, err := catalog.LoadFrom(catalog.ResolveCatalogPath(""))
	if err != nil {
		return launchPlan{}, err
	}
	p := cat.Providers[plumbingProvider]
	if p == nil {
		return launchPlan{}, fmt.Errorf("the catalogue names no %q provider for the dispatch", plumbingProvider)
	}
	// The block is keyed and named by the gateway: the block's base URL is
	// the gateway's, so a per-node key would name the block after something
	// it does not point at, and leave one orphan block per node behind. The
	// item decides what the agent asks for — its model — and the gateway
	// routes the request.
	key := fleet.GatewayProviderKey(cfg.gatewayLabel)
	sel := spinloop.Selection{
		Provider: key,
		Model:    model,
		// The agent's address for the gateway is the OpenAI-compatible
		// prefix the way a gateway-routed launch gives it: a gateway at
		// http://gw:4000 is handed to the agent as http://gw:4000/v1.
		BaseURL:     fleet.EndpointBaseURL(cfg.gateway),
		DisplayName: catalog.CloudProviderLabel("Gateway", cfg.gatewayLabel),
	}
	args, err := form.args(key, model, item.Prompt, sessionID)
	if err != nil {
		return launchPlan{}, err
	}
	return launchPlan{
		dir:       dir,
		args:      args,
		provider:  p,
		sel:       sel,
		sessionID: sessionID,
	}, nil
}

// sortedEnvPairs returns m as NAME=VALUE pairs in a stable, sorted order —
// deterministic for a test to assert on, unlike a bare map range.
func sortedEnvPairs(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	return out
}

// providerEnv is the token's own entry (where the provider takes one) and
// factory.yaml's env, as NAME=VALUE pairs — what a launch that starts from
// nothing (the docker backend's container) needs in full; the bare
// backend adds these to its inherited host environment instead.
func (cfg dispatchConfig) providerEnv(plan launchPlan) []string {
	var out []string
	if plan.provider.APIKeyEnv != "" {
		out = append(out, plan.provider.APIKeyEnv+"="+cfg.token)
	}
	return append(out, sortedEnvPairs(cfg.factoryConfig.Env)...)
}

// Dispatcher is the bare-process Launcher: it applies the gateway's provider
// into the harness's own host config, and runs the active harness in its
// single-task form in the item's workspace directory (see
// ItemWorkspaceDir), the agent's output kept per item beside the items
// file.
type Dispatcher struct {
	dispatchConfig

	mu sync.Mutex // serialises the applies into the shared harness config

	// start begins a child process; a test seam standing in for exec.
	start func(bin string, args []string, dir, logPath string, env []string) (Child, error)
}

// NewDispatcher builds a dispatcher for the active harness, pointed at the
// gateway and keyed under its label, holding the token its caller presents.
// Where createItemDirs is set, a missing item directory is created rather than
// failing the item.
func NewDispatcher(h harness.Harness, gateway, gatewayLabel, token string, createItemDirs bool) *Dispatcher {
	d := &Dispatcher{dispatchConfig: dispatchConfig{h: h, gateway: gateway, gatewayLabel: gatewayLabel, token: token, createItemDirs: createItemDirs}}
	d.start = startChild
	return d
}

// WithFactoryConfig sets factory.yaml's own config — its env, and the
// startup/shutdown scripts a launch runs under. Unset (the zero value)
// means no factory.yaml at all: every launch proceeds exactly as it did
// before this existed.
func (d *Dispatcher) WithFactoryConfig(hc FactoryConfig) *Dispatcher {
	d.factoryConfig = hc
	return d
}

// WithBaseDir sets factory.yaml's own baseDir — see dispatchConfig's
// baseDir field. Unset (empty) means unchanged behavior.
func (d *Dispatcher) WithBaseDir(dir string) *Dispatcher {
	d.baseDir = dir
	return d
}

// Launch runs the item as a bare process, its agent asking the gateway for
// the model the item names. A failure names the item and the cause — a
// missing directory, a harness without a single-task form, an apply the
// harness refused — and the caller records it failed rather than retrying
// it. The second answer is the session ID the launch ran under, empty where
// the harness's form takes no session.
func (d *Dispatcher) Launch(item Item, logPath string) (Child, string, error) {
	if item.Run != "" {
		return d.launchShell(item, logPath)
	}
	plan, err := d.resolvePlan(item)
	if err != nil {
		return nil, "", err
	}
	if err := materialiseContextFiles(ItemWorkspaceDir(plan.dir), item.Context); err != nil {
		return nil, "", fmt.Errorf("item %q: materialising context: %v", item.ID, err)
	}
	plan.args, err = addContextSkillInstructions(plan.args, ItemWorkspaceDir(plan.dir), item.Context)
	if err != nil {
		return nil, "", fmt.Errorf("item %q: loading context skills: %v", item.ID, err)
	}
	// The block references the gateway's token as a managed token file, not
	// as an environment reference: opencode resolves a reference in the
	// environment of whichever process loads its config — its background
	// service, typically, started without the token — and reads the file
	// itself instead. The file is written before the apply that references
	// it, keyed as the block itself is, so it survives the process and the
	// run: the block outlives both.
	tokenKey := fleet.GatewayProviderKey(d.gatewayLabel)
	tokenPath, terr := config.GatewayTokenPath(tokenKey)
	if terr != nil {
		return nil, "", terr
	}
	if terr := config.WriteGatewayToken(tokenKey, d.token); terr != nil {
		return nil, "", fmt.Errorf("writing the gateway token file for item %q: %v", item.ID, terr)
	}
	plan.sel.APIKeyFile = tokenPath
	resolve := func(name string) string {
		// The config carries a reference — the token file's path, via the
		// field above — never the token's value: the value reaches the agent
		// through the file the reference names (and through its environment,
		// for the harnesses that resolve a variable there).
		if name == plan.provider.APIKeyEnv {
			return d.token
		}
		return os.Getenv(name)
	}
	// Under the lock, with the exec inside it: the next dispatch's apply
	// must not rewrite this gateway's block before this agent has read it.
	d.mu.Lock()
	_, err = d.h.Apply(plan.provider, plan.sel, 0, 0, false, resolve)
	d.mu.Unlock()
	if err != nil {
		return nil, "", fmt.Errorf("applying the gateway's provider for item %q: %v", item.ID, err)
	}

	var env []string
	if plan.provider.APIKeyEnv != "" && os.Getenv(plan.provider.APIKeyEnv) == "" {
		env = append(os.Environ(), plan.provider.APIKeyEnv+"="+d.token)
	} else {
		env = os.Environ()
	}
	env = append(env, sortedEnvPairs(d.factoryConfig.Env)...)
	env = append(env, contextSkillEnvironment(d.h.Name(), item.Context)...)

	bin, args, extraEnv := wrapCommand(d.h.Command(), plan.args, d.factoryConfig)
	child, err := d.start(bin, args, ItemWorkspaceDir(plan.dir), logPath, append(env, extraEnv...))
	if err != nil {
		return nil, "", err
	}
	return withItemLogCopy(wrapChild(child, d.factoryConfig), logPath, ItemLogFile(plan.dir)), plan.sessionID, nil
}

// launchShell runs a workflow step's command directly, without resolving a
// harness provider or minting an agent session. The command is one argument so
// its newlines and shell syntax reach /bin/sh unchanged.
func (d *Dispatcher) launchShell(item Item, logPath string) (Child, string, error) {
	dir, err := resolveItemDir(d.dispatchConfig, item)
	if err != nil {
		return nil, "", err
	}
	workspace, err := filepath.Abs(ItemWorkspaceDir(dir))
	if err != nil {
		return nil, "", fmt.Errorf("resolving item %q's workspace directory: %v", item.ID, err)
	}
	bin, args, wrapEnv := wrapCommand("/bin/sh", []string{"-c", item.Run}, d.factoryConfig)
	env := append(shellEnvironment(item, workspace, "bare"), wrapEnv...)
	child, err := d.start(bin, args, workspace, logPath, env)
	if err != nil {
		return nil, "", err
	}
	return withItemLogCopy(wrapChild(child, d.factoryConfig), logPath, ItemLogFile(dir)), "", nil
}

// startChild begins the agent as this process's child: its own process
// group, its working directory the item's, and its output — whatever the
// outcome — written to the item's log. The log is opened append-only: the
// run notes state changes in the same file while the agent writes to it,
// and an appending writer is the one that cannot land its next byte over a
// note another writer appended behind it.
func startChild(bin string, args []string, dir, logPath string, env []string) (Child, error) {
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_TRUNC|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening the item's log: %v", err)
	}
	// opencode run, given no directory of its own, works in the directory its
	// PWD variable names rather than its own working directory, so the
	// variable the child inherits must carry the item's directory, not the
	// place the factory was started from.
	abs, err := filepath.Abs(dir)
	if err != nil {
		log.Close()
		return nil, fmt.Errorf("resolving the item's directory %s: %v", dir, err)
	}
	for i, e := range env {
		if name, _, ok := strings.Cut(e, "="); ok && name == "PWD" {
			env[i] = "PWD=" + abs
		}
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = abs
	cmd.Env = env
	cmd.Stdout = log
	cmd.Stderr = log
	setProcAttr(cmd)
	if err := cmd.Start(); err != nil {
		log.Close()
		return nil, fmt.Errorf("starting the agent: %v", err)
	}
	log.Close() // the child holds its own copy of the handle
	return &procChild{cmd: cmd}, nil
}

// procChild is the process a dispatch starts.
type procChild struct{ cmd *exec.Cmd }

// Wait blocks until the agent ends, reporting its exit as the error.
func (c *procChild) Wait() error { return c.cmd.Wait() }

// Stop asks the agent's process group to end.
func (c *procChild) Stop() {
	if c.cmd.Process != nil {
		terminateGroup(c.cmd.Process)
	}
}

// Kill ends the agent's process group hard.
func (c *procChild) Kill() {
	if c.cmd.Process != nil {
		killGroup(c.cmd.Process)
	}
}
