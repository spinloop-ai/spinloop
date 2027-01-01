package factory

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/spinloop-ai/spinloop/internal/harness"
	"github.com/spinloop-ai/spinloop/internal/strands"
)

// FargateConfig is the deployed ECS runtime a fargate launch uses. The CDK
// owns the cluster, task definition and networking; this launcher only starts
// and tracks one-shot tasks. ContainerName names the supervisor container in
// the task definition. Subnets is required for Fargate's awsvpc network mode.
//
// The task definition's supervisor command is left unchanged unless
// SupervisorCommand is set. In either case the launch is also supplied as
// SPINLOOP_FARGATE_LAUNCH: a JSON document carrying the item, attempt,
// workspace, log and durable-state configuration the supervisor needs. When the
// final ECS override is too large, the same document is staged in the S3
// workspace and SPINLOOP_FARGATE_LAUNCH_REF carries its small, hashed reference
// instead. The command in that document is the harness command, so a supervisor
// can run it without the factory host's paths or credentials being baked into
// the task definition.
type FargateConfig struct {
	Cluster         string
	TaskDefinition  string
	ContainerName   string
	Region          string
	Subnets         []string
	SecurityGroups  []string
	AssignPublicIP  bool
	PlatformVersion string

	// SupervisorCommand optionally replaces the task definition's supervisor
	// command. An empty value uses the command registered in the task
	// definition. The harness command itself is always in the launch document.
	SupervisorCommand []string

	// Gateway optionally names an address the supervisor can reach. It is
	// useful when the factory's own gateway is loopback-bound, which a remote
	// task cannot use. Without an override, a loopback gateway is refused
	// rather than silently handing the task an address only the host can use.
	Gateway string

	// LogGroup, LogBucket and LogPrefix describe the durable output destination
	// the supervisor ships to. LogBucket and LogPrefix default from factory.yaml's
	// state.logs-bucket and state.logs-prefix when they are not set here.
	LogGroup  string
	LogBucket string
	LogPrefix string
}

// FargateECSClient is the ECS control-plane surface the launcher needs. The
// AWS SDK's *ecs.Client satisfies it; tests use a fake. Keeping the interface
// at the SDK boundary makes RunTask, DescribeTasks and StopTask independently
// fakeable without any AWS credentials or network access.
type FargateECSClient interface {
	RunTask(context.Context, *ecs.RunTaskInput, ...func(*ecs.Options)) (*ecs.RunTaskOutput, error)
	DescribeTasks(context.Context, *ecs.DescribeTasksInput, ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error)
	StopTask(context.Context, *ecs.StopTaskInput, ...func(*ecs.Options)) (*ecs.StopTaskOutput, error)
}

// fargateLauncher is the ECS counterpart of the docker launcher. It resolves
// the same one-shot plan and scoped provider config, then starts a Fargate
// supervisor task. The returned Child follows that task rather than a local
// process, so the work list's admission, abort and recovery code is unchanged.
type fargateLauncher struct {
	dispatchConfig
	config FargateConfig

	clientMu  sync.Mutex
	client    FargateECSClient
	newClient func(context.Context, string) (FargateECSClient, error)
}

// NewFargateLauncher builds a Fargate launcher for the active harness. The
// gateway and token have the same meanings as for NewDockerLauncher. Where
// createItemDirs is set, a missing item directory is created rather than
// failing the item, just as for the other container backend.
func NewFargateLauncher(h harness.Harness, gateway, gatewayLabel, token string, cfg FargateConfig, createItemDirs bool) *fargateLauncher {
	l := &fargateLauncher{
		dispatchConfig: dispatchConfig{h: h, gateway: gateway, gatewayLabel: gatewayLabel, token: token, createItemDirs: createItemDirs},
		config:         cfg,
	}
	l.newClient = newFargateECSClient
	return l
}

// WithFactoryConfig sets factory.yaml's environment, lifecycle scripts and
// durable workspace/state configuration, as for the other launchers.
func (l *fargateLauncher) WithFactoryConfig(hc FactoryConfig) *fargateLauncher {
	l.factoryConfig = hc
	return l
}

// WithBaseDir sets factory.yaml's own baseDir — see dispatchConfig's baseDir.
func (l *fargateLauncher) WithBaseDir(dir string) *fargateLauncher {
	l.baseDir = dir
	return l
}

// sessionSyncedWorkspace marks the remote supervisor as the owner of the
// workspace mirror and sync-back. The host workspace bracket still provisions
// the item and records its clean-start notes, but must not repeat either
// transfer on the factory host.
func (*fargateLauncher) sessionSyncedWorkspace() bool { return true }

// WithECSClient replaces the AWS client with an injected one. It is the test
// seam and also lets an embedding runtime provide its own configured ECS
// client without changing the launcher.
func (l *fargateLauncher) WithECSClient(client FargateECSClient) *fargateLauncher {
	l.clientMu.Lock()
	l.client = client
	l.clientMu.Unlock()
	return l
}

// newFargateECSClient resolves the standard AWS configuration and builds the
// real ECS client. A region can be pinned by FargateConfig; otherwise the
// standard chain resolves it.
func newFargateECSClient(ctx context.Context, region string) (FargateECSClient, error) {
	cfg, err := loadFactoryAWSConfig(withAWSRegion(ctx, region))
	if err != nil {
		return nil, fmt.Errorf("resolving the AWS configuration for ECS: %v", err)
	}
	if cfg.Region == "" {
		return nil, errors.New("the fargate backend needs an AWS region: set FargateConfig.Region or the standard AWS region configuration")
	}
	return ecs.NewFromConfig(cfg), nil
}

// ecsClient returns the injected client or lazily resolves the real one. A
// failed resolution is not cached, so a later launch can retry it.
func (l *fargateLauncher) ecsClient(ctx context.Context) (FargateECSClient, error) {
	l.clientMu.Lock()
	defer l.clientMu.Unlock()
	if l.client != nil {
		return l.client, nil
	}
	if l.newClient == nil {
		return nil, errors.New("the fargate backend has no ECS client")
	}
	client, err := l.newClient(ctx, l.config.Region)
	if err != nil {
		return nil, err
	}
	l.client = client
	return client, nil
}

func (c FargateConfig) validate() error {
	switch {
	case c.Cluster == "":
		return errors.New("the fargate backend needs an ECS cluster: set FargateConfig.Cluster")
	case c.TaskDefinition == "":
		return errors.New("the fargate backend needs an ECS task definition: set FargateConfig.TaskDefinition")
	case c.ContainerName == "":
		return errors.New("the fargate backend needs the supervisor container name: set FargateConfig.ContainerName")
	case len(c.Subnets) == 0:
		return errors.New("the fargate backend needs at least one subnet: set FargateConfig.Subnets")
	}
	return nil
}

// fargateLaunchSpec is the supervisor's launch contract. It deliberately
// carries configuration, not credentials: provider and factory environment
// values travel as ECS environment overrides, while this document contains
// only item, attempt, workspace, log and state metadata plus the harness
// command and its rendered, credential-free provider config.
const (
	fargateLaunchKindAgent = "agent"
	fargateLaunchKindShell = "shell"
)

type fargateLaunchSpec struct {
	Version   int              `json:"version"`
	Kind      string           `json:"kind,omitempty"`
	ItemID    string           `json:"itemId"`
	AttemptID string           `json:"attemptId"`
	SessionID string           `json:"sessionId,omitempty"`
	Harness   string           `json:"harness"`
	Model     string           `json:"model"`
	Prompt    string           `json:"prompt"`
	Run       string           `json:"run,omitempty"`
	Context   *ContextManifest `json:"context,omitempty"`
	Gateway   string           `json:"gateway"`
	BaseURL   string           `json:"baseUrl"`

	// ItemDir is the resolved host item directory, retained for the local
	// log-copy/recovery contract. WorkspaceDir and ConfigFile are container
	// paths; the supervisor must not try to use the host paths as remote ones.
	ItemDir      string `json:"itemDir"`
	WorkspaceDir string `json:"workspaceDir"`
	ConfigDir    string `json:"configDir"`
	ConfigFile   string `json:"configFile"`
	Config       string `json:"config"`

	LogPath string `json:"logPath"`
	// ContainerLogPath is the task-local file the supervisor writes. LogPath
	// remains the factory host's canonical log path for the ECS child and its
	// final durable-log refresh.
	ContainerLogPath string `json:"containerLogPath,omitempty"`
	// StartNote is shared by the host and task so both sides of the log handoff
	// carry the same launch identity.
	StartNote    string `json:"startNote,omitempty"`
	LogKey       string `json:"logKey"`
	LatestLogKey string `json:"latestLogKey,omitempty"`
	LogBucket    string `json:"logBucket,omitempty"`
	LogPrefix    string `json:"logPrefix,omitempty"`
	LogGroup     string `json:"logGroup,omitempty"`

	WorkspaceStore    string   `json:"workspaceStore,omitempty"`
	WorkspaceBucket   string   `json:"workspaceBucket,omitempty"`
	WorkspacePrefix   string   `json:"workspacePrefix,omitempty"`
	WorkspaceExcludes []string `json:"workspaceExcludes,omitempty"`

	StateStore     string `json:"stateStore,omitempty"`
	StateTable     string `json:"stateTable,omitempty"`
	StateNamespace string `json:"stateNamespace,omitempty"`

	// AttemptRecord is set only by the custom asynchronous runtime path. It is
	// local launcher metadata, never part of the Fargate launch document.
	AttemptRecord *AttemptRecord `json:"-"`
	// CreateIntent lets that path write its running outbox row in the same
	// transaction as the claim and attempt record. Ordinary hosted Fargate
	// intents already have a pending row and leave this false.
	CreateIntent bool `json:"-"`

	// Hosted AgentCore admission can add the authored item row and replace a
	// removal tombstone in the same transaction as the attempt. These fields are
	// local transaction metadata, never part of a supervisor launch document.
	additionalWrites []durableWrite
	removalWrite     *durableWrite
	retryState       *ItemState
	retryFromFailed  bool

	Command []string `json:"command"`
	// Environment carries provider and lifecycle values that are not already
	// present in the task's own environment. It contains no launch document or
	// credential file; values arrive through the ECS environment contract.
	Environment []string `json:"environment,omitempty"`
}

// Launch starts one Fargate supervisor task for an admitted item. A fresh
// attempt ID identifies this launch, and the harness session ID is returned
// exactly as the other launchers return it so WorkList persists it for
// interrupted-item recovery.
func (l *fargateLauncher) Launch(item Item, logPath string) (Child, string, error) {
	return l.launch(item, logPath, "")
}

// LaunchAttempt is Launch with an explicit attempt identity. It is useful to
// an embedding dispatcher that already has an item/attempt pair from durable
// state; the ordinary Launcher path generates a fresh ID instead. The attempt
// ID is carried verbatim in the launch document, while RunTask's client token
// is made token-safe when necessary.
func (l *fargateLauncher) LaunchAttempt(item Item, logPath, attemptID string) (Child, string, error) {
	if attemptID == "" {
		return nil, "", fmt.Errorf("item %q: the fargate launch needs an attempt id", item.ID)
	}
	return l.launch(item, logPath, attemptID)
}

func (l *fargateLauncher) launch(item Item, logPath, attemptID string) (Child, string, error) {
	if err := l.config.validate(); err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	if err := validateFactoryConfigDestinations(l.factoryConfig); err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	if err := CheckFactoryEnvCollision(l.factoryConfig.Env); err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	if item.Run != "" {
		return l.launchShell(item, logPath, attemptID)
	}
	gateway, err := fargateGateway(l.config.Gateway, l.gateway)
	if err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	cfg := l.dispatchConfig
	cfg.gateway = gateway
	plan, err := cfg.resolvePlan(item)
	if err != nil {
		return nil, "", err
	}

	renderer, ok := l.h.(harness.ConfigRenderer)
	if !ok {
		return nil, "", fmt.Errorf("the %q harness cannot render a config for the fargate backend", l.h.Name())
	}
	redirect, ok := dockerHarnessRedirects[l.h.Name()]
	if !ok {
		return nil, "", fmt.Errorf("the %q harness has no container config mount known to the fargate backend", l.h.Name())
	}
	resolve := func(name string) string {
		if name == plan.provider.APIKeyEnv {
			return l.token
		}
		return os.Getenv(name)
	}
	rendered, err := renderer.RenderProviderConfig(plan.provider, plan.sel, resolve)
	if err != nil {
		return nil, "", fmt.Errorf("rendering the fargate config for item %q: %v", item.ID, err)
	}
	configDir := ItemConfigDir(plan.dir)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return nil, "", fmt.Errorf("item %q's fargate config directory %s: %v", item.ID, configDir, err)
	}
	configFile := filepath.Join(configDir, filepath.Base(redirect.file))
	if err := os.WriteFile(configFile, rendered, 0o600); err != nil {
		return nil, "", fmt.Errorf("item %q's fargate config %s: %v", item.ID, configFile, err)
	}

	itemDir, err := filepath.Abs(plan.dir)
	if err != nil {
		return nil, "", fmt.Errorf("resolving item %q's directory: %v", item.ID, err)
	}
	bin, runArgs, wrapEnv := wrapCommand(l.h.Command(), plan.args, l.factoryConfig)
	if l.h.Name() == "strands" {
		// The supervisor materialises the wrapper at the same fixed container
		// path Docker uses; rewrite the host wrapper path in the harness argv.
		runArgs = strands.WithAgentPath(runArgs, dockerConfigRoot+"/agent.ts")
	}
	if attemptID == "" {
		attemptID, err = newFargateAttemptID()
		if err != nil {
			return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
		}
	}

	logBucket, logPrefix, err := l.logDestinationChecked()
	if err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	startNote := noteLine(item.ID, fmt.Sprintf("fargate supervisor started (attempt %s", attemptID)+fargateSessionNote(plan.sessionID)+")")
	spec := fargateLaunchSpec{
		Version:          1,
		Kind:             fargateLaunchKindAgent,
		ItemID:           item.ID,
		AttemptID:        attemptID,
		SessionID:        plan.sessionID,
		Harness:          l.h.Name(),
		Model:            item.Model,
		Prompt:           item.Prompt,
		Run:              item.Run,
		Context:          item.Context,
		Gateway:          gateway,
		BaseURL:          plan.sel.BaseURL,
		ItemDir:          itemDir,
		WorkspaceDir:     dockerWorkspaceRoot,
		ConfigDir:        dockerConfigRoot,
		ConfigFile:       dockerConfigRoot + "/" + redirect.file,
		Config:           string(rendered),
		LogPath:          logPath,
		ContainerLogPath: "/tmp/spinloop-fargate-" + sanitizeNamespace(attemptID) + ".log",
		StartNote:        startNote,
		LogKey:           fargateLogKey(item.ID, logPath),
		LogBucket:        logBucket,
		LogPrefix:        logPrefix,
		LogGroup:         l.config.LogGroup,
		WorkspaceStore:   l.factoryConfig.Workspace.StoreName(),
		StateStore:       StateFile,
		Command:          append([]string{bin}, runArgs...),
	}
	if l.factoryConfig.Workspace != nil {
		spec.WorkspaceBucket = l.factoryConfig.Workspace.Bucket
		spec.WorkspacePrefix = l.factoryConfig.Workspace.Prefix
		spec.WorkspaceExcludes = append([]string(nil), l.factoryConfig.Workspace.Excludes...)
	}
	if l.factoryConfig.State != nil {
		spec.StateStore = l.factoryConfig.State.StoreName()
		spec.StateTable = l.factoryConfig.State.Table
		spec.StateNamespace = l.factoryConfig.State.Namespace
	}
	if err := validateFargateLaunchSpec(&spec); err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}

	launchJSON, err := json.Marshal(spec)
	if err != nil {
		return nil, "", fmt.Errorf("item %q: encoding the fargate launch: %v", item.ID, err)
	}
	env := fargateEnvironment(spec, launchJSON, l.providerEnv(plan), wrapEnv, fargateRedirectEnv(l.h.Name(), dockerConfigRoot), contextSkillEnvironment(l.h.Name(), item.Context))
	input, err := l.runTaskInput(spec, env)
	if err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	// ECS limits the complete container-override document to 8192 characters.
	// Check the actual override, not just launchJSON: provider and factory
	// environment values count towards the same limit. Small launches retain
	// the original inline path and never open an S3 launch store.
	data, merr := json.Marshal(input.Overrides)
	if merr != nil {
		return nil, "", fmt.Errorf("item %q: encoding the fargate container override: %v", item.ID, merr)
	}
	if len(data) > fargateOverrideLimit {
		// Stage the exact launchJSON already marshalled above. The reference is
		// small, but it still has to be put into a fresh override and checked:
		// environment values and the supervisor command are part of the limit.
		_, referenceJSON, err := l.uploadFargateLaunch(spec, launchJSON)
		if err != nil {
			return nil, "", fmt.Errorf("item %q: staging the oversized fargate launch: %v", item.ID, err)
		}
		env[fargateLaunchEnv] = ""
		env[fargateLaunchRefEnv] = string(referenceJSON)
		input, err = l.runTaskInput(spec, env)
		if err != nil {
			return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
		}
		data, merr = json.Marshal(input.Overrides)
		if merr != nil {
			return nil, "", fmt.Errorf("item %q: encoding the staged fargate container override: %v", item.ID, merr)
		}
		if len(data) > fargateOverrideLimit {
			return nil, "", fmt.Errorf("item %q: the staged fargate launch configuration still exceeds ECS's %d-character container-override limit", item.ID, fargateOverrideLimit)
		}
	}

	var logObjects logObjectStore
	if logBucket != "" {
		logCtx, logCancel := context.WithTimeout(context.Background(), fargateAPITimeout)
		logObjects, err = newFargateLogObjects(logCtx, logBucket, logPrefix)
		logCancel()
		if err != nil {
			return nil, "", fmt.Errorf("item %q: opening the durable fargate log store: %v", item.ID, err)
		}
	}
	clientCtx, clientCancel := context.WithTimeout(context.Background(), fargateAPITimeout)
	client, err := l.ecsClient(clientCtx)
	clientCancel()
	if err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), fargateRunTimeout)
	defer cancel()
	out, err := client.RunTask(ctx, input)
	if err != nil {
		return nil, "", fmt.Errorf("item %q: starting the fargate supervisor task: %v", item.ID, err)
	}
	if out == nil {
		return nil, "", fmt.Errorf("item %q: starting the fargate supervisor task: ECS returned no response", item.ID)
	}
	if len(out.Failures) > 0 {
		return nil, "", fmt.Errorf("item %q: starting the fargate supervisor task: %s", item.ID, fargateFailures(out.Failures))
	}
	if len(out.Tasks) == 0 || aws.ToString(out.Tasks[0].TaskArn) == "" {
		return nil, "", fmt.Errorf("item %q: starting the fargate supervisor task: ECS returned no task ARN", item.ID)
	}
	taskARN := aws.ToString(out.Tasks[0].TaskArn)
	child := newFargateChild(client, l.config.Cluster, taskARN, item.ID, attemptID, plan.sessionID, logPath, l.config.ContainerName, fargatePollInterval)
	child.workspaceSessionSynced = spec.WorkspaceStore != "" && spec.WorkspaceStore != "local"
	child.logObjects = logObjects
	child.logKey = spec.LogKey
	child.remoteLog = logObjects != nil
	if err := writeFargateStartLog(logPath, startNote); err != nil {
		child.Kill()
		child.mu.Lock()
		stopErr := child.stopErr
		child.mu.Unlock()
		if stopErr != nil {
			err = errors.Join(err, stopErr)
		}
		return nil, "", fmt.Errorf("item %q: keeping the fargate launch log: %w", item.ID, err)
	}
	return withItemLogCopy(wrapChild(child, l.factoryConfig), logPath, ItemLogFile(plan.dir)), plan.sessionID, nil
}

const (
	fargateLaunchEnv     = "SPINLOOP_FARGATE_LAUNCH"
	fargateOverrideLimit = 8192
	fargateRunTimeout    = 60 * time.Second
	fargateAPITimeout    = 30 * time.Second
)

// fargatePollInterval is the delay between DescribeTasks calls. It is a
// variable so lifecycle tests can use a fake without sleeping.
var fargatePollInterval = 2 * time.Second

// fargateStopWaitTimeout bounds a wait for confirmed ECS termination.
// It is variable so lifecycle tests can exercise a deadline without waiting.
var fargateStopWaitTimeout = 2 * time.Minute

// newFargateLogObjects is the host-side durable-log seam. Tests can provide
// an in-memory store; production uses the same S3 object store as the state
// mirror.
var newFargateLogObjects = newLogObjects

// fargateGateway refuses a host-only loopback gateway unless the runtime
// explicitly supplies a reachable override.
func fargateGateway(override, fallback string) (string, error) {
	gateway := fallback
	if override != "" {
		gateway = override
	}
	if u, err := url.Parse(gateway); err == nil {
		switch u.Hostname() {
		case "localhost", "127.0.0.1", "::1":
			return "", fmt.Errorf("the fargate backend cannot reach a loopback gateway %q: set FargateConfig.Gateway to an address the supervisor can reach", gateway)
		}
	}
	return gateway, nil
}

// newFargateAttemptID makes an ID that is also a valid ECS client token and
// StartedBy value: att_ plus 32 hexadecimal characters.
func newFargateAttemptID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("minting the fargate attempt ID: %v", err)
	}
	return "att_" + hex.EncodeToString(raw[:]), nil
}

// fargateRunToken keeps an explicitly supplied attempt ID verbatim where ECS
// accepts it, and otherwise derives a stable token-safe form. The original
// attempt ID remains in the launch document; ECS identity fields use this form.
func fargateRunToken(attemptID string) string {
	if len(attemptID) >= 33 && len(attemptID) <= 126 {
		valid := true
		for _, r := range attemptID {
			if r < 33 || r > 126 {
				valid = false
				break
			}
		}
		if valid {
			return attemptID
		}
	}
	sum := sha256.Sum256([]byte(attemptID))
	return "att_" + hex.EncodeToString(sum[:16])
}

// fargateLogKey follows the shared state's object-key convention: a plain
// item's <id>.log, and a workflow step's <id>/<step>.log.
// fargateRedirectEnv points a harness at the config directory materialised
// by the supervisor. Docker uses the same redirect for its file mount; a
// Fargate task has no mount, so the environment and the full relative file
// path must agree.
func fargateRedirectEnv(harnessName, configRoot string) []string {
	redirect, ok := dockerHarnessRedirects[harnessName]
	if !ok || redirect.envVar == "" {
		return nil
	}
	return []string{redirect.envVar + "=" + configRoot}
}

func fargateLogKey(itemID, logPath string) string {
	base := filepath.Base(logPath)
	if base == itemID+".log" || base == "" || base == "." {
		return itemID + ".log"
	}
	return itemID + "/" + base
}

// hostedFargateStepLogKey gives each hosted workflow attempt its own durable
// object. The attempt id is path-escaped so even a hand-edited intent cannot
// escape the item/step prefix. Plain items retain their canonical <id>.log.
func hostedFargateStepLogKey(itemID, step, attemptID string) string {
	return itemID + "/" + step + "/" + url.PathEscape(attemptID) + ".log"
}

func (l *fargateLauncher) logDestinationChecked() (bucket, prefix string, err error) {
	bucket, prefix = l.config.LogBucket, l.config.LogPrefix
	if l.factoryConfig.State != nil {
		if bucket == "" {
			bucket = l.factoryConfig.State.LogsBucket
		}
		if prefix == "" {
			prefix = l.factoryConfig.State.LogPrefix()
		}
	}
	if bucket != "" {
		if err = validateFactoryS3Bucket(bucket); err != nil {
			return "", "", err
		}
	}
	if bucket != "" || prefix != "" {
		prefix, err = normalizeFactoryS3Prefix(prefix, DefaultLogPrefix)
		if err != nil {
			return "", "", fmt.Errorf("the fargate log prefix is unsafe: %v", err)
		}
	}
	return bucket, prefix, nil
}

func (l *fargateLauncher) logDestination() (bucket, prefix string) {
	bucket, prefix, _ = l.logDestinationChecked()
	return bucket, prefix
}

// fargateEnvironment combines the ordinary container environment with the
// launch metadata. Metadata is written last so a factory env entry cannot
// accidentally replace the identity or workspace contract.
func fargateEnvironment(spec fargateLaunchSpec, launchJSON []byte, envLists ...[]string) map[string]string {
	env := map[string]string{}
	for _, list := range envLists {
		for _, pair := range list {
			if name, value, ok := strings.Cut(pair, "="); ok {
				env[name] = value
			}
		}
	}
	// Clear both factory-environment and task-definition pointers. ECS merges
	// overrides with the task definition, so deleting this key from the override
	// map would not clear a value already present on the task definition. The
	// fallback writes the real reference after this function returns.
	env[fargateLaunchRefEnv] = ""
	// The deployment owns the region used by the supervisor's launch-object
	// client. Do not let factory.yaml's arbitrary env redirect that client to a
	// different region; removing the override reveals the task definition value.
	delete(env, "SPINLOOP_FACTORY_REGION")
	env["PWD"] = dockerWorkspaceRoot
	// Foreground launches must always take the launch-document path. A
	// factory env entry must not be able to switch the supervisor into the
	// hosted intent/attempt path and execute a different durable identity.
	env[FargateIntentEnvVar] = ""
	env[FargateAttemptEnvVar] = ""
	// The image entrypoint is selected by this marker. Write it after every
	// override so a factory environment or a custom task definition cannot
	// silently disable the one-shot supervisor entrypoint.
	env[FargateSupervisorEnvVar] = "1"
	env[fargateLaunchEnv] = string(launchJSON)
	env["SPINLOOP_ITEM_ID"] = spec.ItemID
	env["SPINLOOP_ATTEMPT_ID"] = spec.AttemptID
	env["SPINLOOP_SESSION_ID"] = spec.SessionID
	env["SPINLOOP_HARNESS"] = spec.Harness
	env["SPINLOOP_MODEL"] = spec.Model
	env["SPINLOOP_GATEWAY"] = spec.Gateway
	env["SPINLOOP_BASE_URL"] = spec.BaseURL
	env["SPINLOOP_ITEM_DIR"] = spec.ItemDir
	env["SPINLOOP_WORKSPACE_DIR"] = spec.WorkspaceDir
	env["SPINLOOP_CONFIG_DIR"] = spec.ConfigDir
	env["SPINLOOP_CONFIG_FILE"] = spec.ConfigFile
	env["SPINLOOP_LOG_PATH"] = spec.LogPath
	env["SPINLOOP_LOG_KEY"] = spec.LogKey
	env["SPINLOOP_LOG_BUCKET"] = spec.LogBucket
	env["SPINLOOP_LOG_PREFIX"] = spec.LogPrefix
	env["SPINLOOP_LOG_GROUP"] = spec.LogGroup
	env["SPINLOOP_WORKSPACE_STORE"] = spec.WorkspaceStore
	env["SPINLOOP_WORKSPACE_BUCKET"] = spec.WorkspaceBucket
	env["SPINLOOP_WORKSPACE_PREFIX"] = spec.WorkspacePrefix
	env["SPINLOOP_STATE_STORE"] = spec.StateStore
	env["SPINLOOP_STATE_TABLE"] = spec.StateTable
	env["SPINLOOP_STATE_NAMESPACE"] = spec.StateNamespace
	return env
}

func (l *fargateLauncher) runTaskInput(spec fargateLaunchSpec, env map[string]string) (*ecs.RunTaskInput, error) {
	assignPublicIP := ecstypes.AssignPublicIpDisabled
	if l.config.AssignPublicIP {
		assignPublicIP = ecstypes.AssignPublicIpEnabled
	}
	container := ecstypes.ContainerOverride{
		Name:        aws.String(l.config.ContainerName),
		Environment: fargateKeyValuePairs(env),
	}
	if len(l.config.SupervisorCommand) > 0 {
		container.Command = append([]string(nil), l.config.SupervisorCommand...)
	}
	tags := []ecstypes.Tag{{
		Key:   aws.String("spinloop:attempt"),
		Value: aws.String(fargateRunToken(spec.AttemptID)),
	}}
	if len(spec.ItemID) <= 256 {
		tags = append(tags, ecstypes.Tag{Key: aws.String("spinloop:item"), Value: aws.String(spec.ItemID)})
	}
	startedBy := fargateRunToken(spec.AttemptID)
	input := &ecs.RunTaskInput{
		Cluster:        aws.String(l.config.Cluster),
		TaskDefinition: aws.String(l.config.TaskDefinition),
		Count:          aws.Int32(1),
		LaunchType:     ecstypes.LaunchTypeFargate,
		ClientToken:    aws.String(startedBy),
		StartedBy:      aws.String(startedBy),
		NetworkConfiguration: &ecstypes.NetworkConfiguration{
			AwsvpcConfiguration: &ecstypes.AwsVpcConfiguration{
				Subnets:        append([]string(nil), l.config.Subnets...),
				SecurityGroups: append([]string(nil), l.config.SecurityGroups...),
				AssignPublicIp: assignPublicIP,
			},
		},
		Overrides: &ecstypes.TaskOverride{ContainerOverrides: []ecstypes.ContainerOverride{container}},
		Tags:      tags,
	}
	if l.config.PlatformVersion != "" {
		input.PlatformVersion = aws.String(l.config.PlatformVersion)
	}
	return input, nil
}

func fargateKeyValuePairs(env map[string]string) []ecstypes.KeyValuePair {
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]ecstypes.KeyValuePair, 0, len(keys))
	for _, key := range keys {
		out = append(out, ecstypes.KeyValuePair{Name: aws.String(key), Value: aws.String(env[key])})
	}
	return out
}

func fargateFailures(failures []ecstypes.Failure) string {
	parts := make([]string, 0, len(failures))
	for _, failure := range failures {
		reason := aws.ToString(failure.Reason)
		if reason == "" {
			reason = "ECS reported a task failure"
		}
		if detail := aws.ToString(failure.Detail); detail != "" {
			reason += ": " + detail
		}
		parts = append(parts, reason)
	}
	return strings.Join(parts, "; ")
}

// fargateChild tracks one ECS task. Wait polls DescribeTasks until STOPPED;
// Stop and Kill use StopTask, the ECS task-lifecycle operation, and remain
// best-effort like the other Child implementations. ECS owns the container's
// stop signal and grace period; a second StopTask is the hard-stop request
// after the factory's grace has elapsed.
type fargateChild struct {
	client        FargateECSClient
	cluster       string
	taskARN       string
	itemID        string
	attemptID     string
	sessionID     string
	logPath       string
	containerName string
	pollInterval  time.Duration
	logObjects    logObjectStore
	logKey        string
	remoteLog     bool
	// workspaceSessionSynced is true when the remote supervisor owns the
	// workspace commit. Host log-merge failures are best-effort only after
	// that commit; without it they remain visible as attempt errors.
	workspaceSessionSynced bool

	waitOnce    sync.Once
	done        chan struct{}
	mu          sync.Mutex
	err         error
	stopReason  string
	stopErr     error
	taskStopped bool
}

func newFargateChild(client FargateECSClient, cluster, taskARN, itemID, attemptID, sessionID, logPath, containerName string, pollInterval time.Duration) *fargateChild {
	return &fargateChild{
		client: client, cluster: cluster, taskARN: taskARN, itemID: itemID,
		attemptID: attemptID, sessionID: sessionID, logPath: logPath,
		containerName: containerName, pollInterval: pollInterval, done: make(chan struct{}),
	}
}

// TaskARN returns the ECS task identity for recovery and diagnostics.
func (c *fargateChild) TaskARN() string { return c.taskARN }

// AttemptID returns the launch's durable attempt identity.
func (c *fargateChild) AttemptID() string { return c.attemptID }

func (c *fargateChild) Wait() error {
	c.waitOnce.Do(func() {
		err := c.waitForTask()
		c.mu.Lock()
		taskStopped := c.taskStopped
		c.mu.Unlock()
		fetched := false
		// If the watch did not observe a stopped task (including a failed
		// StopTask), do not fetch and upload a partial log over the remote task's
		// later final object. The stopped-task path still merges and uploads.
		skipLog := !taskStopped
		if c.remoteLog && !skipLog {
			var logErr error
			fetched, logErr = c.refreshFargateLog()
			if logErr != nil && (err != nil || !c.workspaceSessionSynced) {
				err = errors.Join(err, logErr)
			}
			// A clean ECS result is the supervisor's commit result when the
			// remote workspace is configured. A host-side log fetch/merge failure
			// must not turn that committed workspace into a failed attempt; without
			// a workspace commit it remains visible as a log error.
		}
		// StopTask is best-effort at the Child interface, but its failure is
		// still part of the attempt result. Re-read after the log merge so a
		// concurrent stop cannot be lost between the watch and completion.
		c.mu.Lock()
		stopErr := c.stopErr
		c.mu.Unlock()
		if stopErr != nil && !errors.Is(err, stopErr) {
			err = errors.Join(err, stopErr)
		}
		c.recordEnd(err)
		if fetched {
			if logErr := c.uploadFargateLog(); logErr != nil && (err != nil || !c.workspaceSessionSynced) {
				err = errors.Join(err, logErr)
			}
		}
		c.mu.Lock()
		c.err = err
		c.mu.Unlock()
		close(c.done)
	})
	<-c.done
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// refreshFargateLog merges the task's durable object into the host log. The
// host may already have launch or state notes that the task never saw; writing
// the fetched object over that file would silently discard them. The merged
// result is uploaded after the end note, so both copies converge without
// losing either side's output.
func (c *fargateChild) refreshFargateLog() (bool, error) {
	if c.logObjects == nil || c.logPath == "" {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), fargateAPITimeout)
	defer cancel()
	remote, ok, err := c.logObjects.fetch(ctx, c.logKey)
	if err != nil {
		return false, fmt.Errorf("reading the durable fargate log: %v", err)
	}
	local, readErr := os.ReadFile(c.logPath)
	if readErr != nil && !os.IsNotExist(readErr) {
		return false, fmt.Errorf("reading the host fargate log before merge: %v", readErr)
	}
	merged := mergeFargateLogContents(string(local), remote)
	if ok || len(local) > 0 {
		if err := os.WriteFile(c.logPath, []byte(merged), 0o600); err != nil {
			return false, fmt.Errorf("merging the host fargate log: %v", err)
		}
		// Even where the remote object is absent, the host copy is a useful
		// final durable fallback.
		return true, nil
	}
	return false, nil
}

// mergeFargateLogContents keeps host-only and task-only lines. A common
// launch-note prefix is emitted once; otherwise the two streams are joined
// with a newline boundary rather than one overwriting the other.
func mergeFargateLogContents(local, remote string) string {
	if local == "" {
		return remote
	}
	if remote == "" || local == remote {
		return local
	}
	if strings.HasPrefix(remote, local) {
		return remote
	}
	if strings.HasPrefix(local, remote) {
		return local
	}
	localLines := strings.SplitAfter(local, "\n")
	remoteLines := strings.SplitAfter(remote, "\n")
	common := 0
	for common < len(localLines) && common < len(remoteLines) && localLines[common] == remoteLines[common] {
		common++
	}
	if common > 0 {
		prefix := strings.Join(localLines[:common], "")
		localRest := strings.Join(localLines[common:], "")
		remoteRest := strings.Join(remoteLines[common:], "")
		return joinFargateLogParts(prefix+localRest, remoteRest)
	}
	return joinFargateLogParts(local, remote)
}

func joinFargateLogParts(left, right string) string {
	if left == "" {
		return right
	}
	if right == "" {
		return left
	}
	if !strings.HasSuffix(left, "\n") {
		left += "\n"
	}
	return left + right
}

func (c *fargateChild) uploadFargateLog() error {
	if c.logObjects == nil || c.logPath == "" {
		return nil
	}
	data, err := os.ReadFile(c.logPath)
	if err != nil {
		return fmt.Errorf("reading the merged fargate log: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), fargateAPITimeout)
	defer cancel()
	if err := c.logObjects.put(ctx, c.logKey, string(data)); err != nil {
		return fmt.Errorf("uploading the merged fargate log: %v", err)
	}
	return nil
}

func (c *fargateChild) waitForTask() error {
	// Ordinary Child.Wait retains its fail-fast behaviour after a failed stop
	// request. WorkList uses WaitForStop to confirm remote termination before
	// clearing an abort fence; hosted abort uses waitForTaskContext directly.
	return c.waitForTaskContextMode(context.Background(), false)
}

// waitForTaskContext polls until ECS reports the task STOPPED. A StopTask
// response is only a request: it does not prove termination, and an error can
// be a lost response after ECS applied the request. A background context gets
// a bounded grace period; hosted abort callers provide their own deadline.
func (c *fargateChild) waitForTaskContext(ctx context.Context) error {
	if ctx.Done() == nil {
		bounded, cancel := context.WithTimeout(ctx, fargateStopWaitTimeout)
		defer cancel()
		ctx = bounded
	}
	return c.waitForTaskContextMode(ctx, true)
}

// WaitForStop confirms the remote task reached STOPPED. It returns nil only
// for that observation, never merely because StopTask or Wait returned.
func (c *fargateChild) WaitForStop() error {
	err := c.waitForTaskContext(context.Background())
	c.mu.Lock()
	stopped := c.taskStopped
	c.mu.Unlock()
	if stopped {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("the ECS task stop was not confirmed")
}

func (c *fargateChild) waitForTaskContextMode(ctx context.Context, confirmStop bool) error {
	missing := 0
	var describeErr error
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		out, err := c.describeContext(ctx)
		if err != nil {
			describeErr = err
			missing++
			if missing >= 3 {
				return fmt.Errorf("describing fargate task %s: %w", c.taskARN, describeErr)
			}
		} else {
			describeErr = nil
			if out == nil {
				return fmt.Errorf("describing fargate task %s: ECS returned no response", c.taskARN)
			}
			var task *ecstypes.Task
			for i := range out.Tasks {
				if aws.ToString(out.Tasks[i].TaskArn) == c.taskARN {
					task = &out.Tasks[i]
					break
				}
			}
			if task == nil {
				if len(out.Failures) > 0 {
					return fmt.Errorf("describing fargate task %s: %s", c.taskARN, fargateFailures(out.Failures))
				}
				// RunTask and DescribeTasks are eventually consistent. Give a
				// missing task a few polls before declaring the watch failed.
				missing++
				if missing >= 3 {
					if describeErr != nil {
						return fmt.Errorf("describing fargate task %s: %w", c.taskARN, describeErr)
					}
					return fmt.Errorf("describing fargate task %s: ECS returned no task", c.taskARN)
				}
			} else {
				missing = 0
				if aws.ToString(task.LastStatus) == "STOPPED" {
					c.mu.Lock()
					c.taskStopped = true
					c.mu.Unlock()
					return c.taskResult(*task)
				}
				if !confirmStop {
					// A failed stop request must not leave ordinary Wait
					// polling forever while the task is still running. The
					// stopped-task path above still joins the task outcome and
					// the stop error. Hosted abort and WaitForStop confirm the
					// actual STOPPED observation instead.
					c.mu.Lock()
					stopErr := c.stopErr
					c.mu.Unlock()
					if stopErr != nil {
						return stopErr
					}
				}
			}
		}
		if c.pollInterval > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(c.pollInterval):
			}
		} else if err := ctx.Err(); err != nil {
			return err
		}
	}
}

func (c *fargateChild) describe() (*ecs.DescribeTasksOutput, error) {
	return c.describeContext(context.Background())
}

func (c *fargateChild) describeContext(ctx context.Context) (*ecs.DescribeTasksOutput, error) {
	if c.client == nil {
		return nil, errors.New("no ECS client")
	}
	describeCtx, cancel := context.WithTimeout(ctx, fargateAPITimeout)
	defer cancel()
	return c.client.DescribeTasks(describeCtx, &ecs.DescribeTasksInput{
		Cluster: aws.String(c.cluster),
		Tasks:   []string{c.taskARN},
	})
}

func (c *fargateChild) taskResult(task ecstypes.Task) error {
	var selected *ecstypes.Container
	for i := range task.Containers {
		if aws.ToString(task.Containers[i].Name) == c.containerName {
			selected = &task.Containers[i]
			break
		}
	}
	if selected == nil && len(task.Containers) > 0 {
		selected = &task.Containers[0]
	}
	var exitCode int32 = -1
	haveExitCode := false
	if selected != nil && selected.ExitCode != nil {
		exitCode = *selected.ExitCode
		haveExitCode = true
	}
	// A non-zero exit in any container is a failed task even when the named
	// supervisor container reports zero. ECS's task description does not carry
	// the task-definition Essential flag, so every reported non-zero exit is
	// conservatively surfaced.
	for i := range task.Containers {
		if task.Containers[i].ExitCode != nil && *task.Containers[i].ExitCode != 0 {
			exitCode = *task.Containers[i].ExitCode
			haveExitCode = true
			break
		}
	}
	reason := aws.ToString(task.StoppedReason)
	if reason == "" && selected != nil {
		reason = aws.ToString(selected.Reason)
	}
	c.mu.Lock()
	requested := c.stopReason
	c.mu.Unlock()
	if haveExitCode && exitCode != 0 {
		return &fargateTaskError{TaskARN: c.taskARN, ItemID: c.itemID, Reason: reason, Code: int(exitCode), HasExitCode: true}
	}
	if requested != "" {
		return &fargateTaskError{TaskARN: c.taskARN, ItemID: c.itemID, Reason: requested, Code: int(exitCode), HasExitCode: haveExitCode}
	}
	switch task.StopCode {
	case ecstypes.TaskStopCodeTaskFailedToStart, ecstypes.TaskStopCodeServiceSchedulerInitiated,
		ecstypes.TaskStopCodeSpotInterruption, ecstypes.TaskStopCodeTerminationNotice:
		return &fargateTaskError{TaskARN: c.taskARN, ItemID: c.itemID, Reason: reason, Code: int(exitCode), HasExitCode: haveExitCode}
	case ecstypes.TaskStopCodeEssentialContainerExited:
		// A normal one-shot container can have this stop code with exit code
		// zero. Without an exit code there is no clean result to report.
		if !haveExitCode {
			return &fargateTaskError{TaskARN: c.taskARN, ItemID: c.itemID, Reason: reason, Code: int(exitCode), HasExitCode: false}
		}
	case "":
		// Some ECS responses omit StopCode; a zero exit remains a clean
		// one-shot result, while the reason check below catches failures.
	default:
		// Never interpret a stop code introduced by ECS as a successful
		// exit merely because the supervisor happened to return zero.
		if reason == "" {
			reason = fmt.Sprintf("unknown ECS stop code %q", task.StopCode)
		} else {
			reason = fmt.Sprintf("unknown ECS stop code %q: %s", task.StopCode, reason)
		}
		return &fargateTaskError{TaskARN: c.taskARN, ItemID: c.itemID, Reason: reason, Code: int(exitCode), HasExitCode: haveExitCode}
	}
	if !haveExitCode && reason != "" {
		return &fargateTaskError{TaskARN: c.taskARN, ItemID: c.itemID, Reason: reason, Code: int(exitCode), HasExitCode: false}
	}
	return nil
}

// fargateTaskError is an ECS task outcome. Where ECS supplies an exit code it
// implements exitCoder, allowing the lifecycle wrapper's sentinel handling to
// work just as it does for process and Docker children.
type fargateTaskError struct {
	TaskARN     string
	ItemID      string
	Reason      string
	Code        int
	HasExitCode bool
}

func (e *fargateTaskError) Error() string {
	message := fmt.Sprintf("item %q: fargate task %s stopped", e.ItemID, e.TaskARN)
	if e.Reason != "" {
		message += ": " + e.Reason
	}
	if e.HasExitCode {
		message += fmt.Sprintf(" (exit code %d)", e.Code)
	}
	return message
}

func (e *fargateTaskError) ExitCode() int { return e.Code }

func (c *fargateChild) Stop() { c.stop("stop requested by the factory") }
func (c *fargateChild) Kill() { c.stop("kill requested by the factory") }

func (c *fargateChild) stop(reason string) {
	c.mu.Lock()
	if c.stopReason == "" {
		c.stopReason = reason
	}
	c.mu.Unlock()
	if c.client == nil {
		c.mu.Lock()
		c.stopErr = errors.Join(c.stopErr, errors.New("no ECS client"))
		c.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), fargateAPITimeout)
	defer cancel()
	_, err := c.client.StopTask(ctx, &ecs.StopTaskInput{
		Cluster: aws.String(c.cluster),
		Task:    aws.String(c.taskARN),
		Reason:  aws.String(reason),
	})
	if err != nil {
		c.mu.Lock()
		c.stopErr = errors.Join(c.stopErr, fmt.Errorf("stopping fargate task %s: %w", c.taskARN, err))
		c.mu.Unlock()
	}
}

func (c *fargateChild) recordEnd(err error) {
	if c.logPath == "" {
		return
	}
	message := fmt.Sprintf("fargate task %s ended (attempt %s", c.taskARN, c.attemptID)
	if c.sessionID != "" {
		message += ", session " + c.sessionID
	}
	message += ")"
	if err != nil {
		message += ": " + err.Error()
	}
	_ = appendNoteLine(c.logPath, noteLine(c.itemID, message))
}

func fargateSessionNote(sessionID string) string {
	if sessionID == "" {
		return ""
	}
	return ", session " + sessionID
}

func writeFargateStartLog(logPath, note string) error {
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_TRUNC|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(note)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}
