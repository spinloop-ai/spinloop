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
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/factorycontext"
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
	var dispatchAgentcoreProject, dispatchAgentcoreRuntime string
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
file is a list of items, each with an id, the prompt its agent is
given, the directory the agent works in, and the model the agent runs
against:

    - id: fix-the-parser
      prompt: fix the failing tests
      dir: ./parser
      model: org/model

An item names the tags that pace it — the labels the run's per-tag
concurrency limits count — and a priority, higher first. An item may carry
a workflow as well as a prompt — workflow: design-build — naming a
workflow workflows.yaml defines: an ordered list of agent or shell steps
the factory runs in the item's place, one at a time, in the item's own
directory, each step paced on its own tags. A workflow step carries exactly
one of prompt or a multiline run command. An item may carry both, with its
prompt leading the first agent step. factory.yaml's workflow.default supplies
a workflow at dispatch when the item names none; without a default, an item
carrying neither field is refused. What it keeps — one record per item, and
each step's output — lives beside the items file:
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
without a separate call to spinloop work list.

The init, bootstrap, deploy, status and destroy subcommands manage the factory-
owned custom AgentCore Runtime V2 and hosted infrastructure lifecycle.`,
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
			return runFactoryCommand(gateway, gatewayLabel, itemsPath, token, harnessName, c.Flags().Changed("harness"), logLevel, createItemDirs, listenAddr, apiToken, apiTokenFile, dispatchBackend, c.Flags().Changed("dispatch"), dispatchImage, factoryConfigPath, workflowsPath, dispatchAgentcoreProject, c.Flags().Changed("dispatch-agentcore-project"), dispatchAgentcoreRuntime, c.Flags().Changed("dispatch-agentcore-runtime"), concurrencyFlag, c.Flags().Changed("concurrency"), gatewayPatienceFlag, c.Flags().Changed("gateway-patience"))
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
	fs.StringVar(&dispatchBackend, "dispatch", "bare", "how an admitted item's agent runs: bare (a host process), docker (a container), fargate (an ECS task) or agentcore (a custom AgentCore Runtime V2 agent)")
	fs.StringVar(&dispatchImage, "dispatch-image", "", "the agent image the docker backend runs (default: ghcr.io/spinloop-ai/agent:<spinloop's version>); only meaningful with --dispatch docker")
	fs.StringVar(&dispatchAgentcoreProject, "dispatch-agentcore-project", "", "the AgentCore project the agentcore backend invokes — the project spinloop factory deploy deploys into; only meaningful with --dispatch agentcore")
	fs.StringVar(&dispatchAgentcoreRuntime, "dispatch-agentcore-runtime", "", "the custom AgentCore Runtime V2 agent name; only meaningful with --dispatch agentcore")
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
	c.AddCommand(factoryInitCmd(), factoryBootstrapCmd(), factoryDeployCmd(), factoryStatusCmd(), factoryDestroyCmd())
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

// factoryAPIURLForListener returns the per-attempt completion API address. An
// explicit factory.yaml override wins; wildcard listeners use loopback for the
// local case, while remote deployments should set a publicly reachable URL.
func factoryAPIURLForListener(listener net.Listener, configured string) string {
	if configured != "" {
		return configured
	}
	host, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		return "http://" + listener.Addr().String()
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// agentcoreFactoryAPIURL resolves the remote completion endpoint. A custom
// Runtime V2 invocation cannot use the factory host's loopback listener, so an
// omitted URL is an error rather than a silently unusable default. Deploy-time
// metadata is the fallback when factory.yaml does not repeat the setting.
func agentcoreFactoryAPIURL(configured, deployed string) (string, error) {
	candidate := configured
	if candidate == "" {
		candidate = deployed
	}
	if candidate == "" {
		return "", fmt.Errorf("the agentcore backend needs a reachable factory API URL: set dispatch-agentcore-factory-api-url or deploy with --factory-api-url")
	}
	parsed, err := url.Parse(candidate)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("the factory API URL is invalid: use an absolute http(s) URL without userinfo, query or fragment")
	}
	hostname := parsed.Hostname()
	ip := net.ParseIP(hostname)
	if strings.EqualFold(hostname, "localhost") || ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) {
		return "", fmt.Errorf("the factory API URL is not reachable from the remote AgentCore runtime: use a publicly reachable address and bind the factory listener accordingly")
	}
	return strings.TrimRight(candidate, "/"), nil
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

// verifyAgentcoreDeploymentAccount is the startup identity-check seam. The
// factory package bounds the STS call; keeping the seam here lets command
// tests prove a mismatch stops before workspace, state, secret or runtime work.
var verifyAgentcoreDeploymentAccount = factory.VerifyFactoryDeploymentAccount

// agentcoreLauncherFactoryConfig is a test seam for proving that launcher
// construction receives the post-fallback configuration. Production returns
// the configuration unchanged.
var agentcoreLauncherFactoryConfig = func(hc factory.FactoryConfig) factory.FactoryConfig {
	return hc
}

func runFactoryCommand(gatewayAddr, gatewayLabel, itemsPath, token, harnessName string, harnessChanged bool, logLevel string, createItemDirs bool, listenAddr, apiToken, apiTokenFile, dispatchBackend string, dispatchChanged bool, dispatchImage, factoryConfigPath, workflowsPath, dispatchAgentcoreProject string, dispatchAgentcoreProjectChanged bool, dispatchAgentcoreRuntime string, dispatchAgentcoreRuntimeChanged bool, concurrencyFlag int, concurrencyChanged bool, gatewayPatienceFlag time.Duration, gatewayPatienceChanged bool) error {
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
	contextRegistry, err := factorycontext.Load("", hc.Path, itemsPath)
	if err != nil {
		return err
	}
	contextResolver := factory.NewRegistryContextResolver(contextRegistry)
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

	// The backend is resolved before harness selection because the custom
	// Runtime V2 agent does not use a local managed harness. Other backends
	// retain the existing harness resolution and one-shot validation.
	requestedBackend := dispatchBackend
	if !dispatchChanged && hc.Dispatch != "" {
		requestedBackend = hc.Dispatch
	}
	var h harness.Harness
	if requestedBackend != "agentcore" {
		resolveName := harnessName
		if !harnessChanged && hc.Harness != "" {
			resolveName = hc.Harness
		}
		resolved, _, resolveErr := harness.Resolve(resolveName)
		if resolveErr != nil {
			return resolveErr
		}
		if !factory.HasOneShotForm(resolved.Name()) {
			return fmt.Errorf("the %s harness has no single-task form the factory can run", resolved.Name())
		}
		h = resolved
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
	if err := factory.ValidateWorkflowContexts(workflows, contextRegistry); err != nil {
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

	// --dispatch-agentcore-project and --dispatch-agentcore-runtime win
	// outright; factory.yaml's own fields are the run's choice where the
	// flag is not given. The managed harness setting is never an alias.
	agentcoreProject := dispatchAgentcoreProject
	if !dispatchAgentcoreProjectChanged && hc.DispatchAgentcoreProject != "" {
		agentcoreProject = hc.DispatchAgentcoreProject
	}
	agentcoreRuntime := dispatchAgentcoreRuntime
	if !dispatchAgentcoreRuntimeChanged && hc.DispatchAgentcoreRuntime != "" {
		agentcoreRuntime = hc.DispatchAgentcoreRuntime
	}

	// The workspace store: the durable half of every item's workspace,
	// chosen independently of the backend. The absent section is the
	// local store; the agentcore case refuses a combination the session
	// cannot reach, naming the fix, before an item is worked.
	var agentcoreDeployment *runtime.Deployment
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
		if err := runtime.ValidateRuntimeProject(agentcoreProject); err != nil {
			return fmt.Errorf("the agentcore backend's project: %v", err)
		}
		if agentcoreRuntime == "" {
			return fmt.Errorf("the agentcore backend needs a custom runtime to invoke: set --dispatch-agentcore-runtime, or carry dispatch-agentcore-runtime in factory.yaml")
		}
		if err := factory.CheckAgentcoreDeployment(agentcoreProject, agentcoreRuntime); err != nil {
			return err
		}
		deployment, err := runtime.ReadDeployment(agentcoreProject)
		if err != nil {
			return err
		}
		deployment = runtime.NormalizeDeploymentIdentity(deployment)
		if deployment.Workspace.Bucket != "" || deployment.Workspace.Prefix != "" ||
			deployment.Workspace.LogsBucket != "" || deployment.Workspace.LogsPrefix != "" {
			normalizedWorkspace, err := runtime.NormalizeWorkspaceConfig(deployment.Workspace)
			if err != nil {
				return fmt.Errorf("the custom runtime deployment workspace is invalid: %v", err)
			}
			// Legacy metadata may contain deployment-syntax prefixes such as
			// /team/workspaces/. Canonicalize the record before validation and
			// fallback so the factory store and runtime payload name identical
			// S3 keys.
			deployment.Workspace = normalizedWorkspace
		}
		if err := runtime.ValidateScaffoldContractVersion(deployment.ScaffoldContractVersion); err != nil {
			return err
		}
		if err := factory.ValidateAgentcoreDeploymentConfig(hc, deployment); err != nil {
			return err
		}
		// Validate the complete dispatch identity before opening the workspace,
		// state, Secrets Manager, or another AWS resource. In particular, an
		// incomplete legacy record must not turn into a late, misleading error
		// after startup has already performed side effects.
		if deployment.Region == "" || deployment.Account == "" {
			return fmt.Errorf("the custom runtime deployment %s records no region or account: run `spinloop factory deploy` again", agentcoreProject)
		}
		if err := runtime.ValidateRuntimeARNIdentity(deployment.RuntimeArn, deployment.Region, deployment.Account, deployment.Runtime); err != nil {
			return fmt.Errorf("the custom runtime deployment has an invalid runtime identity: %v", err)
		}
		if deployment.FactoryAPISecretArn == "" {
			return fmt.Errorf("the custom runtime deployment has no factory API secret reference; run `spinloop factory deploy` again")
		}
		if err := runtime.ValidateSecretARN(deployment.FactoryAPISecretArn, deployment.Region, deployment.Account, deployment.Runtime, "factory-api"); err != nil {
			return fmt.Errorf("the custom runtime deployment has an invalid factory API secret identity: %v", err)
		}
		resolvedFactoryAPIURL, err := agentcoreFactoryAPIURL(hc.DispatchAgentcoreFactoryAPIURL, deployment.FactoryAPIURL)
		if err != nil {
			return err
		}
		hc.DispatchAgentcoreFactoryAPIURL = resolvedFactoryAPIURL
		agentcoreDeployment = &deployment
		// This check must precede the workspace/state probes and attempt
		// admission: those paths can read Secrets Manager or DynamoDB before
		// the launcher gets a chance to resolve the runtime itself. The
		// launcher is constructed after deployment fallback below, with the
		// final factory configuration.
		if err := verifyAgentcoreDeploymentAccount(context.Background(), deployment.Region, deployment.Account); err != nil {
			return fmt.Errorf("checking the custom AgentCore factory deployment: %v", err)
		}
	default:
		return fmt.Errorf("unknown %s %q: expected bare, docker, fargate or agentcore", backendSource, backend)
	}
	if agentcoreDeployment != nil {
		if hc.Workspace != nil {
			hc.Workspace.Region = agentcoreDeployment.Region
		}
		if hc.State != nil {
			hc.State.Region = agentcoreDeployment.Region
		}
		// Deployment metadata supplies omitted destinations; authored values
		// were validated against it above. Apply the fallback before
		// constructing the workspace and opening the state mirror so the
		// runtime and every subsequent log read use the same bucket.
		if agentcoreDeployment.Workspace.LogsBucket != "" &&
			(hc.State == nil || hc.State.StoreName() != factory.StateDynamoDB || hc.State.Table == "" || hc.State.Namespace == "") {
			return fmt.Errorf("the custom runtime deployment names a separate logs bucket, but factory.yaml has no complete DynamoDB state section; set state.store: dynamodb, state.table and state.namespace so the factory can read it")
		}
		if err := factory.ApplyAgentcoreDeploymentFallback(&hc, agentcoreDeployment); err != nil {
			return err
		}
		if err := factory.CheckWorkspaceDispatch(hc, backend); err != nil {
			return err
		}
		// The custom runtime's model is configured explicitly in factory.yaml;
		// without it the run cannot say what its items will run on.
		if hc.Model == "" {
			return fmt.Errorf("the agentcore backend needs the custom runtime's model: set model in factory.yaml to that model (it is also the run's default for items that name none)")
		}
		// Rebuild after deployment fallback so the S3 client uses the recorded
		// region even when the initial config omitted the workspace section.
		wsStore, err = workspace.New(hc.WorkspaceParams())
		if err != nil {
			return err
		}
		if _, ok := wsStore.(*workspace.S3Store); !ok {
			return fmt.Errorf("the agentcore backend needs workspace.store: s3")
		}
	}
	if backend == "agentcore" {
		// Construct the launcher only after deployment fallback. WithFactoryConfig
		// copies the config, so constructing it earlier would leave the runtime
		// payload with the uninherited prefixes and buckets.
		dispatch = factory.NewAgentcoreLauncher(h, gatewayAddr, token, agentcoreProject, agentcoreRuntime, createItemDirs).
			WithFactoryConfig(agentcoreLauncherFactoryConfig(hc)).WithWorkflows(workflows).WithContextResolver(contextResolver).WithBaseDir(hc.BaseDir)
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
	// standing the bucket up is 'spinloop factory deploy', under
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
	factoryAPIURL := factoryAPIURLForListener(ln, hc.DispatchAgentcoreFactoryAPIURL)
	if backend == "agentcore" {
		deployment := agentcoreDeployment
		factoryAPIURL, err = agentcoreFactoryAPIURL(hc.DispatchAgentcoreFactoryAPIURL, deployment.FactoryAPIURL)
		if err != nil {
			state.Store.Close()
			return err
		}
		if deployment.FactoryAPISecretArn == "" {
			state.Store.Close()
			return fmt.Errorf("the custom runtime deployment has no factory API secret reference; run `spinloop factory deploy` again")
		}
		credentials, err := factory.NewSecretsManagerAttemptCredentialProviderForDeployment(context.Background(), deployment.Region, deployment.Account, deployment.FactoryAPISecretArn)
		if err != nil {
			state.Store.Close()
			return err
		}
		attempts := factory.AttemptStoreFor(state.Store)
		if attempts == nil {
			state.Store.Close()
			return fmt.Errorf("the agentcore backend needs durable shared state: set state.store: dynamodb with state.table and state.namespace")
		}
		dynamoAttempts, ok := attempts.(*factory.DynamoAttemptStore)
		if !ok {
			state.Store.Close()
			return fmt.Errorf("the agentcore backend needs the DynamoDB attempt store for secret-referenced credentials")
		}
		dynamoAttempts.WithAttemptCredentialProvider(credentials)
		if hc.Workspace != nil {
			dynamoAttempts.WithWorkspaceConfig(hc.Workspace.Bucket, hc.Workspace.Prefix)
		} else if agentcoreDeployment.Workspace.Bucket != "" {
			dynamoAttempts.WithWorkspaceConfig(agentcoreDeployment.Workspace.Bucket, agentcoreDeployment.Workspace.Prefix)
		}
		if err := factory.ConfigureAttemptLogObjects(state.Store, hc); err != nil {
			state.Store.Close()
			return err
		}
		dispatch = factory.ConfigureAttemptDispatch(dispatch, attempts, factoryAPIURL)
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
	wl, err := factory.NewWorkList(state.Backlog, state.Store, dispatch, gatewayAddr, workflows, logger, contextResolver)
	if err != nil {
		state.Store.Close()
		return err
	}
	wl = wl.WithContextResolver(contextResolver)
	wl = wl.WithBaseDir(hc.BaseDir)
	if wl, err = wl.WithDefaultWorkflow(hc.DefaultWorkflow()); err != nil {
		state.Store.Close()
		return err
	}
	if backend == "agentcore" {
		wl = wl.WithAttemptStore(factory.AttemptStoreFor(state.Store)).WithFactoryAPIURL(factoryAPIURL)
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
