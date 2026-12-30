// spinloop factory: works a backlog of work items against a fleet at a
// pace its own config declares. It holds the items, admits items while its
// declared limits allow, and runs each admitted item as a one-shot agent of
// the active harness whose inference goes through the fleet's gateway — the
// gateway routes each request by the model the item names, so the run knows
// the fleet only as the gateway it dispatches to. The loop, the state beside
// the items file, and the dispatch live in internal/factory; this
// command resolves the gateway, its token, and the harness, and holds the
// process's lifecycle.

package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/harness"
	"github.com/spinloop-ai/spinloop/internal/runtime"
	"github.com/spinloop-ai/spinloop/internal/workspace"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func factoryCmd() *cobra.Command {
	var gatewayAddr, fleetPath, itemsPath, tokenEnv, harnessName, logLevel string
	var createItemDirs bool
	var listen, apiToken, apiTokenFile string
	var loopback bool
	var dispatchBackend, dispatchImage, factoryConfigPath, workflowsPath string
	var dispatchAgentcoreProject, dispatchAgentcoreHarness string
	var concurrencyFlag int
	var gatewayPatienceFlag time.Duration
	c := &cobra.Command{
		Use:   "factory",
		Short: "work a backlog of items against the fleet, at the run's own pace",
		Long: `works a backlog of work items against the fleet at a pace the run's
own config declares: it admits an item while the limits its factory.yaml
declares (or --concurrency, for the total) allow, and runs each admitted
item as a one-shot agent of the active harness in the item's own directory,
the agent's inference going through the fleet's gateway. It runs in the
foreground, the way spinloop gateway does: the signal is the only exit, and
a clean interrupt puts its in-flight items back in the backlog, none lost,
none run twice.

The run knows the fleet only as the gateway it dispatches to: it reads no
topology, holds no node token and no engine key, and contacts no node. The
gateway routes each agent's requests by the model the item names, waking a
node where the fleet allows. The gateway is checked only for whether it
answers — at startup and on each pass. Where it does not answer, the run
degrades with a warning rather than ending: admission pauses, the agents
already running are left alone, and admission resumes by itself when the
gateway answers. --gateway-patience (or factory.yaml's gateway-patience)
bounds that wait; by default the run waits indefinitely.

It reads the fleet file, where there is one, only to find the gateway: its
address, and the section's token variable where no flag names one. The items
file is a list of items, each with an id, the instructions its agent is
given, the directory the agent works in, and the model the agent runs
against:

    - id: fix-the-parser
      instructions: fix the failing tests
      dir: ./parser
      model: org/model

An item names the tags that pace it — the labels the run's per-tag
concurrency limits count — and a priority, higher first. An item may carry
a workflow instead of instructions — workflow: design-build — naming a
workflow workflows.yaml defines: an ordered list of steps the factory
runs in the item's place, one at a time, each as its own
agent invocation in the item's own directory, each step paced on its own
tags. An item may carry both, with its instructions leading the first step.
factory.yaml's workflow.default supplies a workflow at dispatch when the
item names none; without a default, an item carrying neither field is
refused. What it keeps — one record per item, and each agent's output —
lives beside the items file:
<file>.state.json and <file>.logs/. An item that has ended is not run again
on a restart.

The pace comes from factory.yaml's concurrency section — a total, and
per-tag limits — with --concurrency overriding the total, the way --harness
and --dispatch override their fields. Where no limit is declared, the run
admits without a declared bound.

While it works, the factory serves the work list — the items, their
state, and each agent's kept output — over HTTP, the gateway's server
pattern: an address and a token, loopback the bind that needs neither
beyond the machine.

Once the work list API is ready, the command prints the startup banner and
then the work list itself, the way spinloop work list prints it — a table
on a terminal, plain lines otherwise — so a restart's recovered state shows
without a separate call to spinloop work list.`,
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			listenAddr, err := factoryListenAddr(listen, c.Flags().Changed("listen"), loopback)
			if err != nil {
				return err
			}
			gateway, gatewayLabel, token, err := factoryGateway(c, gatewayAddr, resolvedFleetFile(), tokenEnv)
			if err != nil {
				return err
			}
			return runFactoryCommand(gateway, gatewayLabel, itemsPath, token, harnessName, c.Flags().Changed("harness"), logLevel, createItemDirs, listenAddr, apiToken, apiTokenFile, dispatchBackend, c.Flags().Changed("dispatch"), dispatchImage, factoryConfigPath, workflowsPath, dispatchAgentcoreProject, c.Flags().Changed("dispatch-agentcore-project"), dispatchAgentcoreHarness, c.Flags().Changed("dispatch-agentcore-harness"), concurrencyFlag, c.Flags().Changed("concurrency"), gatewayPatienceFlag, c.Flags().Changed("gateway-patience"))
		},
	}

	fs := c.Flags()
	fs.StringVar(&gatewayAddr, "gateway", "", "the address of a fleet's gateway (default: the fleet file's gateway section, where no flag is given)")
	fs.StringVarP(&fleetPath, "fleet", "f", "", fleetFileUsage)
	compRegister(c, "fleet", compFiles)
	fs.StringVar(&itemsPath, "items", "./work.yaml", "the work items file to work")
	fs.StringVar(&tokenEnv, "token-env", fleet.DefaultGatewayTokenEnv, "the environment variable holding the gateway's bearer token (default: the fleet file's section, where the gateway comes from it and no flag is given)")
	fs.StringVarP(&harnessName, "harness", "H", "", "which harness to run the agents with")
	fs.StringVar(&logLevel, "log-level", "", logLevelUsage)
	fs.BoolVar(&createItemDirs, "create-item-dirs", false, "create an item's working directory if it does not exist")
	fs.StringVar(&listen, "listen", factory.DefaultListen, "the address to serve the work list API on")
	fs.BoolVarP(&loopback, "loopback", "l", false, "serve the work list API on loopback on the default port ("+factory.LoopbackListen+"); needs no token")
	fs.StringVar(&apiTokenFile, "api-token-file", "", "read the work list API's bearer token from this file")
	fs.StringVar(&apiToken, "api-token", "", "the work list API's bearer token")
	fs.StringVar(&dispatchBackend, "dispatch", "bare", "how an admitted item's agent runs: bare (a host process), docker (a container), fargate (an ECS task) or agentcore (a deployed AgentCore harness)")
	fs.StringVar(&dispatchImage, "dispatch-image", "", "the agent image the docker backend runs (default: ghcr.io/spinloop-ai/agent:<spinloop's version>); only meaningful with --dispatch docker")
	fs.StringVar(&dispatchAgentcoreProject, "dispatch-agentcore-project", "", "the AgentCore project the agentcore backend invokes — the project spinloop runtime deploy deploys into; only meaningful with --dispatch agentcore")
	fs.StringVar(&dispatchAgentcoreHarness, "dispatch-agentcore-harness", "", "the harness the agentcore backend invokes (the name it was deployed under); only meaningful with --dispatch agentcore")
	fs.StringVar(&factoryConfigPath, "factory-config", "", "the factory.yaml to read (default: factory.yaml beside the items file, where one exists)")
	fs.StringVar(&workflowsPath, "workflows", "", "the workflows.yaml to read (default: workflows.yaml beside factory.yaml, where one exists)")
	fs.IntVar(&concurrencyFlag, "concurrency", 0, "the most items the run may have in flight at once, overriding factory.yaml's concurrency total (per-tag limits are factory.yaml's alone)")
	fs.DurationVar(&gatewayPatienceFlag, "gateway-patience", 0, "how long a degraded run waits for the gateway before ending, at startup included (default: wait indefinitely); factory.yaml's gateway-patience under it")
	compRegister(c, "items", compFiles)
	compRegister(c, "harness", compHarnessNames)
	compRegister(c, "log-level", compLogLevel)
	compRegister(c, "dispatch", compDispatchBackends)
	compRegister(c, "factory-config", compFiles)
	compRegister(c, "workflows", compFiles)
	compRegister(c, "dispatch-agentcore-project", compFiles)
	c.AddCommand(factoryDeployCmd(), factoryStatusCmd(), factoryDestroyCmd())
	return c
}

// cmdFactory runs the command through the tree — the seam the suite calls.
func cmdFactory(args []string) error { return execCmd(factoryCmd(), args) }

// factoryGateway resolves the gateway the run works against, its label,
// and its bearer token: an explicit --gateway wins outright, its token read
// from the variable the token flag names and its label the address's own, the
// way a fleet file's section labels an unnamed gateway; where it is not given,
// the fleet file — the one --fleet or SPINLOOP_FLEET names, or ./fleet.yaml —
// must name a gateway in its section, and the token's variable is the flag's
// where the flag was given, the section's otherwise, the value read the way
// the file reads one: the environment first, then the .env beside the file.
// The label — the section's name where it gives one, the address otherwise —
// keys and names the provider block every dispatch writes, the same way a
// gateway-routed launch does.
func factoryGateway(c *cobra.Command, gatewayAddr, fleetPath, tokenEnv string) (string, string, string, error) {
	if gatewayAddr != "" {
		token := os.Getenv(tokenEnv)
		if token == "" {
			return "", "", "", fmt.Errorf("the gateway %s needs its bearer token in %s, which is not set", gatewayAddr, tokenEnv)
		}
		return gatewayAddr, fleet.GatewayConfig{URL: gatewayAddr}.Label(), token, nil
	}
	path := fleetPath
	if path == "" {
		path = fleet.DefaultFile
	}
	cfg, err := fleet.Resolve(fleetPath)
	if err != nil {
		return "", "", "", fmt.Errorf("no gateway named: set --gateway, or keep a fleet file with a gateway section — %v", err)
	}
	gw, ok := cfg.GatewaySection()
	if !ok {
		return "", "", "", fmt.Errorf("no gateway named: the fleet file %s has no gateway section — set --gateway, or give it one", path)
	}
	tokenVar := gw.TokenEnv
	if c.Flags().Changed("token-env") {
		tokenVar = tokenEnv
	}
	token, err := cfg.GatewayToken(tokenVar)
	if err != nil {
		return "", "", "", err
	}
	return gw.URL, gw.Label(), token, nil
}

// factoryListenAddr resolves the address the work list API listens on:
// --loopback takes the default, and an explicit address and --loopback are
// two answers to one question.
func factoryListenAddr(listen string, listenExplicit, loopback bool) (string, error) {
	if loopback && listenExplicit {
		return "", fmt.Errorf("--loopback and --listen both given: pass one")
	}
	if loopback {
		return factory.LoopbackListen, nil
	}
	return listen, nil
}

// runFactoryCommand is the body of `spinloop factory`: the checks a
// startup owes — the gateway named, its token resolvable, the harness able to
// run an item, the items file a list of items, the API's address bindable —
// and then the work list API standing before the run's first pass, the way
// the gateway has its handler in before a signal can arrive, held until the
// signal ends the run and the server goes down with it.
// verifyWorkspaceStore asks the store once, at startup, whether it is
// ready to be worked: a store that reaches a remote service answers for
// its access there, and the local store has nothing to ask. The seam
// tests replace.
var verifyWorkspaceStore = func(store workspace.Store) error {
	v, ok := store.(interface{ VerifyAccess(context.Context) error })
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return v.VerifyAccess(ctx)
}

func runFactoryCommand(gatewayAddr, gatewayLabel, itemsPath, token, harnessName string, harnessChanged bool, logLevel string, createItemDirs bool, listenAddr, apiToken, apiTokenFile, dispatchBackend string, dispatchChanged bool, dispatchImage, factoryConfigPath, workflowsPath, dispatchAgentcoreProject string, dispatchAgentcoreProjectChanged bool, dispatchAgentcoreHarness string, dispatchAgentcoreHarnessChanged bool, concurrencyFlag int, concurrencyChanged bool, gatewayPatienceFlag time.Duration, gatewayPatienceChanged bool) error {
	hc, err := factory.LoadFactoryConfig(factoryConfigPath, itemsPath)
	if err != nil {
		return err
	}
	// The run's own directory: the factory.yaml's, where one was read,
	// else the items file's — the substitution the API token's .env and
	// the workflows.yaml default both make.
	configDir := filepath.Dir(itemsPath)
	if hc.Path != "" {
		configDir = filepath.Dir(hc.Path)
	}
	// The workflow definitions stand in workflows.yaml beside it, unless
	// --workflows names one elsewhere; no file is no definitions, and
	// items that name no workflow are worked as they always were.
	workflows, err := factory.LoadWorkflows(workflowsPath, configDir)
	if err != nil {
		return err
	}
	if err := factory.CheckFactoryEnvCollision(hc.Env); err != nil {
		return err
	}

	// --concurrency, given explicitly, wins over factory.yaml's concurrency
	// total, the way --harness and --dispatch win over their fields; the
	// section's per-tag limits, where it declares any, still bound the items
	// carrying their tags.
	limits, err := resolveConcurrency(hc, concurrencyFlag, concurrencyChanged)
	if err != nil {
		return err
	}

	// --gateway-patience, given explicitly, wins over factory.yaml's
	// gateway-patience; where neither declares one, the run waits for the
	// gateway indefinitely.
	gatewayPatience, err := resolveGatewayPatience(hc, gatewayPatienceFlag, gatewayPatienceChanged)
	if err != nil {
		return err
	}

	// --harness, given explicitly, wins outright; otherwise factory.yaml's
	// own harness: is tried before harness.Resolve's own env-var/stored-
	// preference/default chain.
	resolveName := harnessName
	if !harnessChanged && hc.Harness != "" {
		resolveName = hc.Harness
	}
	h, _, err := harness.Resolve(resolveName)
	if err != nil {
		return err
	}
	if !factory.HasOneShotForm(h.Name()) {
		return fmt.Errorf("the %s harness has no single-task form the factory can run", h.Name())
	}
	// The workflow definitions are checked before the run works an item —
	// a fault fails the command naming the workflow and the fault, the
	// way an unparseable backlog fails it. The items themselves enter
	// through the state's backlog, loaded where the work stands: the
	// shared backlog is a table's rows, not a file, and a file the shared
	// state could not carry is not read at all.
	if err := factory.ValidateWorkflows(workflows); err != nil {
		return err
	}
	logger, err := commandLogger(logLevel)
	if err != nil {
		return err
	}
	// The work list API's token, its own variable over the shared chain —
	// and the .env beside the run's config fills a gap the way the fleet
	// file's tokens do: factory.yaml's own directory where a factory.yaml
	// was read, else the items file's, so a project's .env feeds the run
	// from wherever its files sit.
	apiTok, err := apiTokenFrom(apiToken, apiTokenFile, factory.TokenEnvVar, configDir)
	if err != nil {
		return err
	}
	ln, err := factory.Listen(listenAddr, apiTok)
	if err != nil {
		return err
	}
	defer ln.Close()

	// --dispatch, given explicitly, wins outright; otherwise factory.yaml's
	// own dispatch: is the run's choice, and the flag's default ("bare")
	// only where neither says anything.
	backend, backendSource := dispatchBackend, "--dispatch"
	if !dispatchChanged && hc.Dispatch != "" {
		backend, backendSource = hc.Dispatch, "factory.yaml's dispatch"
	}

	// --dispatch-agentcore-project, and --dispatch-agentcore-harness, win
	// outright; factory.yaml's own fields are the run's choice where the
	// flag is not given.
	agentcoreProject := dispatchAgentcoreProject
	if !dispatchAgentcoreProjectChanged && hc.DispatchAgentcoreProject != "" {
		agentcoreProject = hc.DispatchAgentcoreProject
	}
	agentcoreHarness := dispatchAgentcoreHarness
	if !dispatchAgentcoreHarnessChanged && hc.DispatchAgentcoreHarness != "" {
		agentcoreHarness = hc.DispatchAgentcoreHarness
	}

	// The workspace store: the durable half of every item's workspace,
	// chosen independently of the backend. The absent section is the
	// local store; the agentcore case refuses a combination the session
	// cannot reach, naming the fix, before an item is worked.
	wsStore, err := workspace.New(hc.WorkspaceParams())
	if err != nil {
		return err
	}

	var dispatch factory.Launcher
	switch backend {
	case "", "bare":
		dispatch = factory.NewDispatcher(h, gatewayAddr, gatewayLabel, token, createItemDirs).WithFactoryConfig(hc).WithBaseDir(hc.BaseDir)
	case "docker":
		if err := factory.CheckDockerReachable(); err != nil {
			return err
		}
		image := dispatchImage
		if image == "" {
			image = factory.DefaultDockerImage(version)
		}
		dispatch = factory.NewDockerLauncher(h, gatewayAddr, gatewayLabel, token, image, createItemDirs).WithFactoryConfig(hc).WithBaseDir(hc.BaseDir)
	case factory.DispatchFargate:
		if err := factory.CheckWorkspaceDispatch(hc, backend); err != nil {
			return err
		}
		fargateConfig, err := factoryFargateConfig(hc)
		if err != nil {
			return err
		}
		dispatch = factory.NewFargateLauncher(h, gatewayAddr, gatewayLabel, token, fargateConfig, createItemDirs).WithFactoryConfig(hc).WithBaseDir(hc.BaseDir)
	case "agentcore":
		if agentcoreProject == "" {
			return fmt.Errorf("the agentcore backend needs a project: set --dispatch-agentcore-project, or carry dispatch-agentcore-project in factory.yaml")
		}
		if err := runtime.ValidateProject(agentcoreProject); err != nil {
			return fmt.Errorf("the agentcore backend's project: %v", err)
		}
		if agentcoreHarness == "" {
			return fmt.Errorf("the agentcore backend needs a harness to invoke: set --dispatch-agentcore-harness, or carry dispatch-agentcore-harness in factory.yaml")
		}
		if err := factory.CheckAgentcoreDeployment(agentcoreProject); err != nil {
			return err
		}
		if err := factory.CheckWorkspaceDispatch(hc, backend); err != nil {
			return err
		}
		// The harness asks for the one model it was deployed with, and
		// factory.yaml's model is the run's only word on which that is:
		// without it the run cannot say what its items will run on, so
		// it says nothing at startup rather than guessing per item.
		if hc.Model == "" {
			return fmt.Errorf("the agentcore backend asks for the model the harness was deployed with: set model in factory.yaml to that model (it is also the run's default for items that name none)")
		}
		s3ws, ok := wsStore.(*workspace.S3Store)
		if !ok {
			// CheckWorkspaceDispatch refuses this combination above; the
			// refusal here only keeps the two in step if they ever drift
			// apart.
			return fmt.Errorf("the agentcore backend needs workspace.store: s3")
		}
		dispatch = factory.NewAgentcoreLauncher(h, gatewayAddr, token, agentcoreProject, agentcoreHarness, createItemDirs).WithBaseDir(hc.BaseDir).WithWorkspace(s3ws)
	default:
		return fmt.Errorf("unknown %s %q: expected bare, docker, fargate or agentcore", backendSource, backend)
	}
	// Every launch runs inside the workspace contract: the attempt works
	// a scratch mirrored from the store, and only a clean end syncs it
	// back. The agentcore backend carries its own marker and syncs at
	// the session instead.
	dispatch = factory.WithWorkspace(dispatch, wsStore, hc.BaseDir, createItemDirs)

	// An S3 store the identity cannot work — no bucket, no read, no
	// write — would otherwise surface item by item mid-run. Ask the
	// store once, here, whether it is ready: it answers in the terms a
	// work item lives by, and the factory creates nothing itself —
	// standing the bucket up is 'spinloop runtime deploy', under
	// workspace.create-if-not-exists. Every local validation above has
	// spoken by now, so this network probe is the run's last startup
	// question, not the first thing that can fail it. The probe carries
	// its own bound: a startup check, not part of the run's lifetime.
	if err := verifyWorkspaceStore(wsStore); err != nil {
		return err
	}

	// The state opens last, the same rule the workspace store's probe
	// answers to: the shared backlog's table and lease are the run's last
	// startup questions, and the open verifies them — a backlog another
	// factory holds, or a table that does not answer, fails the command
	// naming the fix, and nothing is created.
	openCtx, openCancel := context.WithTimeout(context.Background(), 30*time.Second)
	state, err := factory.OpenState(openCtx, itemsPath, hc)
	openCancel()
	if err != nil {
		return err
	}
	items, err := state.Backlog.Load()
	if err != nil {
		state.Store.Close()
		return err
	}
	if err := factory.CheckItemsWorkflows(items, workflows); err != nil {
		state.Store.Close()
		return err
	}
	wl, err := factory.NewWorkList(state.Backlog, state.Store, dispatch, gatewayAddr, workflows, logger)
	if err != nil {
		state.Store.Close()
		return err
	}
	wl = wl.WithBaseDir(hc.BaseDir)
	if wl, err = wl.WithDefaultWorkflow(hc.DefaultWorkflow()); err != nil {
		state.Store.Close()
		return err
	}
	// The run's model rules: factory.yaml's `model:` is the default an
	// item may leave to it, and the agentcore harness speaks only the
	// model it was deployed with — an item naming another is warned
	// over, not silently re-pointed. Resolution refuses a model neither
	// source names, before an item is admitted to fail for want of one.
	if wl, err = wl.WithModelRules(factory.ModelRules{
		Default:           hc.Model,
		IgnoresItemModels: backend == "agentcore",
	}); err != nil {
		return err
	}
	// The store's lock goes with the process, after the server has gone
	// down and with it any request that could still touch the store.
	defer wl.Close()

	handler := factory.NewHandler(wl, apiTok, logger)
	srv := &http.Server{Handler: handler}

	unit := "items"
	if len(items) == 1 {
		unit = "item"
	}
	fmt.Printf("Working %s against %s: %d %s in the backlog\n", state.Addr, gatewayAddr, len(items), unit)
	if state.LogsMirror != "" {
		fmt.Printf("Logs mirror to %s\n", state.LogsMirror)
	}
	fmt.Printf("Work list on %s\n\n", ln.Addr().String())
	printFactoryStartupWorkList(wl.List())

	// The signal ends the run the way the loop's contract says it does: the
	// agents it has launched are stopped, their items back in the backlog.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go srv.Serve(ln)
	runErr := factory.Run(ctx, factory.Config{
		Gateway:         gatewayAddr,
		ItemsPath:       itemsPath,
		Health:          factory.NewGatewayHealth(gatewayAddr, token),
		GatewayPatience: gatewayPatience,
		Concurrency:     limits,
		DefaultWorkflow: hc.DefaultWorkflow(),
		Dispatcher:      dispatch,
		Log:             logger,
		WorkList:        wl,
	})
	// The run is over — a clean interrupt, or a gateway that stopped
	// answering: take the server down before the store's lock goes.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	srv.Shutdown(shutdownCtx)
	cancel()
	return runErr
}

// resolveConcurrency resolves the pace the run works its backlog at:
// factory.yaml's concurrency section, with --concurrency's total winning
// over the section's where the flag is given — the way --harness and
// --dispatch win over their fields. The section's per-tag limits, where it
// declares any, stand whatever the flag says: a scalar flag cannot express
// them. The resolved limits are validated here, so a flag or a file that
// names a limit the run cannot honour is refused before an item is worked.
func resolveConcurrency(hc factory.FactoryConfig, flag int, changed bool) (*factory.Concurrency, error) {
	limits := hc.Concurrency
	if changed {
		resolved := factory.Concurrency{}
		if limits != nil {
			resolved.Tags = limits.Tags
		}
		resolved.Total = &flag
		limits = &resolved
	}
	if limits != nil {
		if err := limits.Validate(); err != nil {
			return nil, fmt.Errorf("--concurrency: %v", err)
		}
	}
	return limits, nil
}

// resolveGatewayPatience resolves how long a degraded run waits for the
// gateway: --gateway-patience where given, factory.yaml's gateway-patience
// otherwise, and zero — wait indefinitely — where neither declares one. A
// negative flag is refused naming it, the way the file's value is.
func resolveGatewayPatience(hc factory.FactoryConfig, flag time.Duration, changed bool) (time.Duration, error) {
	if changed {
		if flag < 0 {
			return 0, fmt.Errorf("--gateway-patience: %s must not be negative", flag)
		}
		return flag, nil
	}
	return hc.GatewayPatienceDuration(), nil
}

// printFactoryStartupWorkList prints the run's view of the items the
// way spinloop work list prints the work list API's: a table where stdout
// is a terminal, one tab-separated line per item otherwise.
func printFactoryStartupWorkList(items []factory.ItemView) {
	if term.IsTerminal(int(os.Stdout.Fd())) {
		fmt.Print(workListTable(items))
		return
	}
	for _, v := range items {
		fmt.Println(workListLine(v, false))
	}
}
