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
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsarn "github.com/aws/aws-sdk-go-v2/aws/arn"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrockagentcore"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	"github.com/spinloop-ai/spinloop/internal/harness"
	runtimecontract "github.com/spinloop-ai/spinloop/internal/runtime"
)

// agentcoreDeploymentMetadata is the non-secret Runtime V2 deployment record
// written by spinloop factory deploy. It is deliberately read here rather than
// through a managed-harness lookup: a harness ARN is never a valid substitute.
type agentcoreDeploymentMetadata struct {
	Version                 int    `json:"version,omitempty"`
	ScaffoldContractVersion int    `json:"scaffoldContractVersion,omitempty"`
	Project                 string `json:"project,omitempty"`
	Runtime                 string `json:"runtime"`
	RuntimeARN              string `json:"runtimeArn"`
	Region                  string `json:"region"`
	Target                  string `json:"target"`
	Account                 string `json:"account"`
	State                   string `json:"state"`
	Model                   string `json:"model,omitempty"`
	Endpoint                string `json:"endpoint,omitempty"`
	FactoryAPIURL           string `json:"factoryApiUrl"`
	FactoryAPISecretArn     string `json:"factoryApiSecretArn,omitempty"`
	MaxIterations           int    `json:"maxIterations,omitempty"`
	MaxTokens               int    `json:"maxTokens,omitempty"`
	TimeoutSeconds          int    `json:"timeoutSeconds,omitempty"`
	Workspace               struct {
		Bucket     string   `json:"bucket"`
		Prefix     string   `json:"prefix"`
		LogsBucket string   `json:"logsBucket"`
		LogsPrefix string   `json:"logsPrefix"`
		Excludes   []string `json:"excludes"`
	} `json:"workspace"`
}

func (d agentcoreDeploymentMetadata) runtimeDeployment() runtimecontract.Deployment {
	return runtimecontract.Deployment{
		Version: d.Version, ScaffoldContractVersion: d.ScaffoldContractVersion,
		Project: d.Project, Runtime: d.Runtime, RuntimeArn: d.RuntimeARN, Region: d.Region,
		Target: d.Target, Account: d.Account, State: d.State, Model: d.Model, Endpoint: d.Endpoint,
		FactoryAPIURL: d.FactoryAPIURL, FactoryAPISecretArn: d.FactoryAPISecretArn,
		MaxIterations: d.MaxIterations, MaxTokens: d.MaxTokens, TimeoutSeconds: d.TimeoutSeconds,
		Workspace: runtimecontract.WorkspaceConfig{
			Bucket: d.Workspace.Bucket, Prefix: d.Workspace.Prefix,
			LogsBucket: d.Workspace.LogsBucket, LogsPrefix: d.Workspace.LogsPrefix,
			Excludes: d.Workspace.Excludes,
		},
	}
}

func validateAgentcoreFactoryAPIURL(raw string) error {
	if raw == "" {
		return nil
	}
	if err := runtimecontract.ValidateHTTPURL(raw, "the factory API URL"); err != nil {
		return err
	}
	return nil
}

var agentcoreTargetNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func agentcoreQualifier(target string) (string, error) {
	if target == "" || target == "default" || target == "DEFAULT" {
		return "DEFAULT", nil
	}
	if !agentcoreTargetNamePattern.MatchString(target) {
		return "", fmt.Errorf("the custom runtime deployment target %q is invalid", target)
	}
	return target, nil
}

func sameAgentcoreFactoryURL(left, right string) bool {
	return strings.TrimRight(left, "/") == strings.TrimRight(right, "/")
}

func validateAgentcoreDeploymentMetadata(deployment *agentcoreDeploymentMetadata) error {
	if _, err := agentcoreQualifier(deployment.Target); err != nil {
		return err
	}
	if err := validateAgentcoreFactoryAPIURL(deployment.FactoryAPIURL); err != nil {
		return err
	}
	if deployment.Workspace.Bucket != "" || deployment.Workspace.LogsBucket != "" || deployment.Workspace.Prefix != "" || deployment.Workspace.LogsPrefix != "" {
		normalized, err := runtimecontract.NormalizeWorkspaceConfig(runtimecontract.WorkspaceConfig{
			Bucket: deployment.Workspace.Bucket, Prefix: deployment.Workspace.Prefix,
			LogsBucket: deployment.Workspace.LogsBucket, LogsPrefix: deployment.Workspace.LogsPrefix,
			Excludes: deployment.Workspace.Excludes,
		})
		if err != nil {
			return fmt.Errorf("the custom runtime deployment workspace is invalid: %v", err)
		}
		deployment.Workspace.Bucket = normalized.Bucket
		deployment.Workspace.Prefix = normalized.Prefix
		deployment.Workspace.LogsBucket = normalized.LogsBucket
		deployment.Workspace.LogsPrefix = normalized.LogsPrefix
		deployment.Workspace.Excludes = normalized.Excludes
	}
	return nil
}

func normalizeAgentcoreDeploymentIdentity(deployment *agentcoreDeploymentMetadata) {
	if deployment.Target == "" {
		deployment.Target = "default"
	}
	if deployment.RuntimeARN != "" {
		if parsed, err := awsarn.Parse(deployment.RuntimeARN); err == nil {
			if deployment.Region == "" {
				deployment.Region = parsed.Region
			}
			if deployment.Account == "" {
				deployment.Account = parsed.AccountID
			}
		}
	}
}

// ValidateAgentcoreDeploymentConfig checks explicit factory destinations
// against the recorded deployment before any AWS or state access. Omitted
// sections retain the deployment fallback; an explicitly different destination
// is refused rather than being discovered after an attempt has been admitted.
func ValidateAgentcoreDeploymentConfig(hc FactoryConfig, deployment runtimecontract.Deployment) error {
	recorded := deployment.Workspace
	if recorded.Bucket != "" || recorded.Prefix != "" || recorded.LogsBucket != "" || recorded.LogsPrefix != "" {
		normalized, err := runtimecontract.NormalizeWorkspaceConfig(recorded)
		if err != nil {
			return fmt.Errorf("the custom runtime deployment workspace is invalid: %v", err)
		}
		recorded = normalized
	}
	if hc.DispatchAgentcoreFactoryAPIURL != "" && deployment.FactoryAPIURL != "" &&
		!sameAgentcoreFactoryURL(hc.DispatchAgentcoreFactoryAPIURL, deployment.FactoryAPIURL) {
		return fmt.Errorf("the explicit factory API URL does not match the recorded deployment; redeploy with the same URL or use a new runtime/project")
	}
	if recorded.Bucket != "" && hc.Workspace != nil && hc.Workspace.StoreName() == "s3" {
		// A bucket is authored wherever the section names one. A prefix is
		// different: LoadFactoryConfig has already supplied its default, so use
		// the raw-YAML marker to avoid mistaking that default for an explicit
		// destination change. Programmatic configs retain the old nonempty-is-
		// explicit behavior.
		prefixExplicit := hc.workspacePrefixExplicit()
		if hc.Workspace.Bucket != "" && hc.Workspace.Bucket != recorded.Bucket {
			return fmt.Errorf("the explicit workspace destination does not match the recorded deployment; redeploy with the same destination or use a new runtime/project")
		}
		if prefixExplicit {
			normalizedPrefix, err := normalizeFactoryS3Prefix(hc.Workspace.Prefix, runtimecontract.DefaultWorkspacePrefix)
			if err != nil {
				return fmt.Errorf("the explicit workspace prefix is invalid: %v", err)
			}
			if normalizedPrefix != recorded.Prefix {
				return fmt.Errorf("the explicit workspace destination does not match the recorded deployment; redeploy with the same destination or use a new runtime/project")
			}
		}
	}
	if recorded.LogsBucket != "" && hc.State != nil && (hc.State.LogsBucket != "" || hc.State.LogsPrefix != "") {
		bucket := hc.State.LogsBucket
		prefix := hc.State.LogsPrefix
		prefixExplicit := hc.logsPrefixExplicit()
		if bucket == "" {
			bucket = recorded.LogsBucket
		}
		if !prefixExplicit {
			// The omitted prefix inherits the recorded destination, including
			// when the operator explicitly named the same logs bucket.
			prefix = recorded.LogsPrefix
		}
		normalizedPrefix, err := normalizeFactoryS3Prefix(prefix, DefaultLogPrefix)
		if err != nil {
			return fmt.Errorf("the explicit logs prefix is invalid: %v", err)
		}
		if bucket != recorded.LogsBucket || normalizedPrefix != recorded.LogsPrefix {
			return fmt.Errorf("the explicit logs destination does not match the recorded deployment; redeploy with the same destination or use a new runtime/project")
		}
	}
	return nil
}

// ApplyAgentcoreDeploymentFallback canonicalizes a recorded deployment and
// fills only destinations the operator omitted. It is shared by command
// startup and the launcher so the factory store, log mirror and invocation
// payload always use the same bucket and canonical prefixes. Explicit
// destinations are canonicalized but not replaced, and are checked separately
// by ValidateAgentcoreDeploymentConfig.
func ApplyAgentcoreDeploymentFallback(hc *FactoryConfig, deployment *runtimecontract.Deployment) error {
	if hc == nil || deployment == nil {
		return errors.New("the agentcore deployment fallback needs a factory config and deployment")
	}
	recorded := deployment.Workspace
	if recorded.Bucket != "" || recorded.Prefix != "" || recorded.LogsBucket != "" || recorded.LogsPrefix != "" {
		normalized, err := runtimecontract.NormalizeWorkspaceConfig(recorded)
		if err != nil {
			return fmt.Errorf("the custom runtime deployment workspace is invalid: %v", err)
		}
		deployment.Workspace = normalized
		recorded = normalized
	}
	// YAML loading normally canonicalizes these already. Programmatic configs
	// do not pass through that loader, so canonicalize their authored prefixes
	// here too; otherwise the store could concatenate a raw /team/ prefix while
	// the runtime payload used team.
	if hc.Workspace != nil && hc.Workspace.Prefix != "" {
		prefix, err := normalizeFactoryS3Prefix(hc.Workspace.Prefix, runtimecontract.DefaultWorkspacePrefix)
		if err != nil {
			return fmt.Errorf("the workspace prefix is invalid: %v", err)
		}
		hc.Workspace.Prefix = prefix
	}
	if hc.State != nil && hc.State.LogsPrefix != "" {
		prefix, err := normalizeFactoryS3Prefix(hc.State.LogsPrefix, DefaultLogPrefix)
		if err != nil {
			return fmt.Errorf("the logs prefix is invalid: %v", err)
		}
		hc.State.LogsPrefix = prefix
	}
	if hc.Workspace != nil && deployment.Region != "" {
		hc.Workspace.Region = deployment.Region
	}
	if hc.State != nil && deployment.Region != "" {
		hc.State.Region = deployment.Region
	}
	if hc.Workspace == nil && recorded.Bucket != "" {
		hc.Workspace = &WorkspaceConfig{
			Store: "s3", Bucket: recorded.Bucket, Prefix: recorded.Prefix,
			Excludes: recorded.Excludes, Region: deployment.Region,
		}
	} else if hc.Workspace != nil && hc.Workspace.StoreName() == "s3" && recorded.Bucket != "" {
		if hc.Workspace.Bucket == "" {
			hc.Workspace.Bucket = recorded.Bucket
		}
		if !hc.workspacePrefixExplicit() {
			hc.Workspace.Prefix = recorded.Prefix
		}
		if hc.Workspace.Excludes == nil {
			hc.Workspace.Excludes = slices.Clone(recorded.Excludes)
		}
	}
	if hc.State == nil && recorded.LogsBucket != "" {
		hc.State = &StateConfig{LogsBucket: recorded.LogsBucket, LogsPrefix: recorded.LogsPrefix, Region: deployment.Region}
	} else if hc.State != nil && recorded.LogsBucket != "" {
		if hc.State.LogsBucket == "" {
			hc.State.LogsBucket = recorded.LogsBucket
		}
		if !hc.logsPrefixExplicit() {
			hc.State.LogsPrefix = recorded.LogsPrefix
		}
		if deployment.Region != "" {
			hc.State.Region = deployment.Region
		}
	}
	return nil
}

func validateAgentcoreScaffoldFile(project, runtimeName string, contractVersion int) error {
	path := filepath.Join(project, "app", runtimeName, "package.json")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		// Metadata-only and externally packaged deployments remain supported;
		// when a generated scaffold is present, its marker must agree.
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the custom runtime scaffold %s: %v", path, err)
	}
	var pkg struct {
		ScaffoldContractVersion *int `json:"scaffoldContractVersion"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return fmt.Errorf("reading the custom runtime scaffold contract %s: %v", path, err)
	}
	if pkg.ScaffoldContractVersion == nil || *pkg.ScaffoldContractVersion != contractVersion {
		return fmt.Errorf("the custom runtime scaffold at %s has a missing or unsupported contract version; run `spinloop factory deploy` again or use a new runtime/project", path)
	}
	return nil
}

func readAgentcoreDeployment(project, runtimeName string) (agentcoreDeploymentMetadata, error) {
	path := filepath.Join(project, "agentcore", "spinloop-runtime.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			if _, markerErr := os.Stat(filepath.Join(project, "agentcore", "agentcore.json")); os.IsNotExist(markerErr) {
				name := filepath.Base(filepath.Clean(project))
				if name == "" || name == "." || name == string(filepath.Separator) {
					name = "PROJECT"
				}
				return agentcoreDeploymentMetadata{}, fmt.Errorf("the custom AgentCore project %q is not initialised: run `spinloop factory init %s` before `spinloop factory deploy` (%s: %v)", project, name, path, err)
			}
		}
		return agentcoreDeploymentMetadata{}, fmt.Errorf("the custom AgentCore runtime has no recorded deployment (%s): run `spinloop factory deploy` in the project: %v", path, err)
	}
	var deployment agentcoreDeploymentMetadata
	if err := json.Unmarshal(data, &deployment); err != nil {
		return agentcoreDeploymentMetadata{}, fmt.Errorf("reading the custom runtime deployment %s: %v", path, err)
	}
	if deployment.Runtime == "" {
		return agentcoreDeploymentMetadata{}, fmt.Errorf("the custom runtime deployment %s names no runtime", path)
	}
	if runtimeName != "" && deployment.Runtime != runtimeName {
		return agentcoreDeploymentMetadata{}, fmt.Errorf("the project deployment is for runtime %q, not %q: redeploy with `spinloop factory deploy`", deployment.Runtime, runtimeName)
	}
	if deployment.State != "" && deployment.State != "deployed" {
		return agentcoreDeploymentMetadata{}, fmt.Errorf("the custom runtime deployment is %s, not deployed: run `spinloop factory deploy`", deployment.State)
	}
	if deployment.RuntimeARN == "" {
		return agentcoreDeploymentMetadata{}, fmt.Errorf("the custom runtime deployment %s records no Runtime V2 ARN: run `spinloop factory deploy`", path)
	}
	normalizeAgentcoreDeploymentIdentity(&deployment)
	if err := runtimecontract.ValidateScaffoldContractVersion(deployment.ScaffoldContractVersion); err != nil {
		return agentcoreDeploymentMetadata{}, fmt.Errorf("the custom runtime deployment %s: %v", path, err)
	}
	if err := validateAgentcoreScaffoldFile(project, deployment.Runtime, deployment.ScaffoldContractVersion); err != nil {
		return agentcoreDeploymentMetadata{}, err
	}
	if err := runtimecontract.ValidateRuntimeARNIdentity(deployment.RuntimeARN, deployment.Region, deployment.Account, deployment.Runtime); err != nil {
		return agentcoreDeploymentMetadata{}, fmt.Errorf("the custom runtime deployment %s has an invalid runtime ARN: %v", path, err)
	}
	if deployment.FactoryAPISecretArn != "" {
		if err := runtimecontract.ValidateSecretARN(deployment.FactoryAPISecretArn, deployment.Region, deployment.Account, deployment.Runtime, "factory-api"); err != nil {
			return agentcoreDeploymentMetadata{}, fmt.Errorf("the custom runtime deployment %s has an invalid factory API secret ARN: %v", path, err)
		}
	}
	if err := validateAgentcoreDeploymentMetadata(&deployment); err != nil {
		return agentcoreDeploymentMetadata{}, fmt.Errorf("the custom runtime deployment %s is invalid: %v", path, err)
	}
	return deployment, nil
}

// CheckAgentcoreDeployment refuses a project without a custom Runtime V2
// deployment before any item is admitted.
func CheckAgentcoreDeployment(project string, runtimeName ...string) error {
	name := ""
	if len(runtimeName) > 0 {
		name = runtimeName[0]
	}
	_, err := readAgentcoreDeployment(project, name)
	return err
}

// agentcoreRuntimeInvocation is one InvokeAgentRuntime call. Payload is the
// custom runtime's acceptance contract, not a managed harness message stream.
type agentcoreRuntimeInvocation struct {
	arn       string
	region    string
	target    string
	sessionID string
	payload   []byte
}

type agentcoreRuntimeAcceptance struct {
	StatusCode int32
}

type agentcoreRuntimeStopInvocation struct {
	arn         string
	region      string
	target      string
	sessionID   string
	clientToken string
}

type agentcoreRuntimeClient interface {
	InvokeAgentRuntime(context.Context, *bedrockagentcore.InvokeAgentRuntimeInput, ...func(*bedrockagentcore.Options)) (*bedrockagentcore.InvokeAgentRuntimeOutput, error)
}

type agentcoreRuntimeStopClient interface {
	StopRuntimeSession(context.Context, *bedrockagentcore.StopRuntimeSessionInput, ...func(*bedrockagentcore.Options)) (*bedrockagentcore.StopRuntimeSessionOutput, error)
}

// agentcoreLauncher dispatches to a custom AgentCore Runtime V2. Launch and
// LaunchAttempt return after the runtime accepts the invocation; the returned
// child waits on durable attempt state, never on a managed invocation stream.
type agentcoreLauncher struct {
	dispatchConfig

	project     string
	runtimeName string

	mu              sync.Mutex
	arn             string
	region          string
	target          string
	deployment      *agentcoreDeploymentMetadata
	contractVersion int

	resolve func(context.Context) (string, string, error)
	invoke  func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error)
	stop    func(context.Context, agentcoreRuntimeStopInvocation) error
	// beforeInvoke is installed by the hosted dispatcher to recheck durable
	// fences immediately before and after the runtime call. Foreground launchers
	// retain their existing watch policy and do not install this callback.
	beforeInvoke func(context.Context, AttemptRecord) (bool, error)
	afterInvoke  func(context.Context, AttemptRecord) (bool, error)

	// invocationCalls distinguishes a live hosted call in this process from a
	// crashed caller whose durable call lease has expired.
	invocationCalls sync.Map

	attempts        AttemptStore
	factoryAPIURL   string
	workflows       map[string][]WorkflowStep
	contextResolver ContextResolver
}

func NewAgentcoreLauncher(h harness.Harness, gateway, token, project, runtimeName string, createItemDirs bool) *agentcoreLauncher {
	l := &agentcoreLauncher{
		dispatchConfig: dispatchConfig{h: h, gateway: gateway, token: token, createItemDirs: createItemDirs},
		project:        project,
		runtimeName:    runtimeName,
	}
	l.resolve = l.resolveDeployment
	l.invoke = invokeAgentcoreRuntime
	l.stop = stopAgentcoreRuntimeSession
	return l
}

const (
	agentcoreLaunchTimeout = 2 * time.Minute
	agentcoreInvokeTimeout = 2 * time.Minute
	agentcoreStopTimeout   = 15 * time.Second
)

func agentcoreBackgroundOperationContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), timeout)
}

// agentcoreOperationContext preserves an earlier caller deadline and supplies
// one when a direct AWS seam is called with a background or nil context.
func agentcoreOperationContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}

func (l *agentcoreLauncher) WithAttemptStore(store AttemptStore) *agentcoreLauncher {
	l.attempts = store
	return l
}

func (l *agentcoreLauncher) WithFactoryAPIURL(url string) *agentcoreLauncher {
	l.factoryAPIURL = url
	return l
}

func (l *agentcoreLauncher) WithFactoryConfig(hc FactoryConfig) *agentcoreLauncher {
	l.factoryConfig = hc
	if l.factoryAPIURL == "" {
		l.factoryAPIURL = hc.DispatchAgentcoreFactoryAPIURL
	}
	return l
}

func (l *agentcoreLauncher) WithWorkflows(workflows map[string][]WorkflowStep) *agentcoreLauncher {
	l.workflows = workflows
	return l
}

func (l *agentcoreLauncher) WithContextResolver(resolver ContextResolver) *agentcoreLauncher {
	l.contextResolver = resolver
	return l
}

func (l *agentcoreLauncher) WithBaseDir(dir string) *agentcoreLauncher {
	l.baseDir = dir
	return l
}

// The custom runtime owns its S3 workspace and transcript writes.
func (*agentcoreLauncher) sessionSyncedWorkspace() bool { return true }
func (*agentcoreLauncher) AttemptCapable() bool         { return true }

// canonicalAgentcoreAttemptItem binds an invocation to the effective launch
// recorded by BeginAttempt. The supplied item may be the authored snapshot, but
// it can never replace the recorded prompt or context. A supplied context which
// disagrees with that record is a mismatch, not something to silently repair.
func canonicalAgentcoreAttemptItem(item Item, attempt Attempt) (Item, error) {
	if err := validateContextManifest(item.Context); err != nil {
		return Item{}, &errInvalid{msg: fmt.Sprintf("supplied context manifest is invalid: %v", err)}
	}
	if attempt.Dispatch.Item.ID != "" && attempt.Dispatch.Item.ID != item.ID {
		return Item{}, &errConflict{msg: fmt.Sprintf("attempt %s dispatch item %q does not match %q", attempt.AttemptID, attempt.Dispatch.Item.ID, item.ID)}
	}
	if attempt.Dispatch.Item.Context != nil {
		return Item{}, &errConflict{msg: fmt.Sprintf("attempt %s carries context in its authored dispatch", attempt.AttemptID)}
	}
	if attempt.Dispatch.Launch == nil {
		if attempt.Step != "" {
			return Item{}, &errConflict{msg: fmt.Sprintf("attempt %s has no recorded effective workflow launch", attempt.AttemptID)}
		}
		if attempt.Dispatch.Item.ID == "" {
			return item, nil
		}
		recorded := attempt.Dispatch.Item.item()
		if recorded.ID != item.ID || attempt.ItemID != "" && attempt.ItemID != item.ID {
			return Item{}, &errConflict{msg: fmt.Sprintf("attempt %s dispatch identity does not match item %q", attempt.AttemptID, item.ID)}
		}
		if item.Context != nil && !sameContextManifest(item.Context, recorded.Context) {
			return Item{}, &errConflict{msg: fmt.Sprintf("attempt %s context does not match its recorded dispatch", attempt.AttemptID)}
		}
		return recorded, nil
	}
	recorded := attempt.Dispatch.Launch.item()
	if recorded.ID == "" || recorded.ID != item.ID || attempt.ItemID != "" && attempt.ItemID != item.ID {
		return Item{}, &errConflict{msg: fmt.Sprintf("attempt %s launch identity does not match item %q", attempt.AttemptID, item.ID)}
	}
	if err := validateContextManifest(recorded.Context); err != nil {
		return Item{}, &errConflict{msg: fmt.Sprintf("attempt %s has an invalid recorded context manifest: %v", attempt.AttemptID, err)}
	}
	if item.Context != nil && !sameContextManifest(item.Context, recorded.Context) {
		return Item{}, &errConflict{msg: fmt.Sprintf("attempt %s context does not match its recorded launch", attempt.AttemptID)}
	}
	if item.Context != nil && contextManifestHasAssets(item.Context) {
		// A staged resolver may reattach process-local assets after the durable
		// JSON manifest was recorded. The canonical items and hash are identical;
		// only the delivery-local Asset references are refreshed.
		recorded.Context = item.Context
	}
	return recorded, nil
}

// Launch is the direct Launcher form. WorkList normally calls LaunchAttempt
// after BeginAttempt so the item record and claim are committed first.
func (l *agentcoreLauncher) Launch(item Item, logPath string) (Child, string, error) {
	if l.attempts == nil {
		return nil, "", fmt.Errorf("item %q: the agentcore backend needs a durable attempt store", item.ID)
	}
	if _, err := resolveItemDir(l.dispatchConfig, item); err != nil {
		return nil, "", err
	}
	sessionID, err := newAgentcoreSessionID()
	if err != nil {
		return nil, "", err
	}
	ctx, cancel := agentcoreBackgroundOperationContext(agentcoreLaunchTimeout)
	defer cancel()
	attempt, err := l.attempts.BeginAttempt(ctx, AttemptRequest{
		Item: item, Launch: item, SessionID: sessionID,
		FactoryAPIURL: l.factoryAPIURL, Workflows: l.workflows, ContextResolver: l.contextResolver,
	})
	if err != nil {
		return nil, "", err
	}
	return l.LaunchAttempt(item, logPath, attempt)
}

// LaunchAttempt invokes the custom runtime with the already-durable attempt
// identity and claim. Acceptance is the only response consumed here.
func (l *agentcoreLauncher) LaunchAttempt(item Item, logPath string, attempt Attempt) (child Child, sessionID string, retErr error) {
	if l.attempts == nil {
		return nil, "", fmt.Errorf("item %q: the agentcore backend needs a durable attempt store", item.ID)
	}
	ctx, cancel := agentcoreBackgroundOperationContext(agentcoreLaunchTimeout)
	defer cancel()
	mayInvoke := false
	watch := func(record AttemptRecord) (Child, string, error) {
		if record.AttemptID == "" {
			record = attempt.AttemptRecord
		}
		return l.watchAttempt(item, logPath, record)
	}
	defer func() {
		// Errors before the atomic invocation claim are safe to fence only when
		// this exact claimed/unclaimed revision is still current. If another
		// launcher won, watch that durable attempt instead of failing it.
		if retErr == nil || mayInvoke {
			return
		}
		if fencer, ok := l.attempts.(AttemptConditionalFencer); ok {
			fenceCtx, fenceCancel := agentcoreBackgroundOperationContext(agentcoreLaunchTimeout)
			defer fenceCancel()
			if fenceErr := fencer.FailAttemptIfClaimed(fenceCtx, attempt.AttemptID, attempt.ClaimID, attempt.Revision, retErr); fenceErr != nil {
				current, getErr := l.attempts.GetAttempt(fenceCtx, attempt.AttemptID)
				if getErr == nil && current.Status == AttemptStatusActive {
					child, sessionID, retErr = watch(current)
				}
			}
		}
	}()
	canonicalItem, canonicalErr := canonicalAgentcoreAttemptItem(item, attempt)
	if canonicalErr == nil {
		item = canonicalItem
	}
	if canonicalErr != nil {
		return nil, "", canonicalErr
	}
	invocation := normalizedAttemptInvocationState(attempt.AttemptRecord)
	execution := normalizedAttemptExecutionState(attempt.AttemptRecord)
	if IsAttemptTerminal(attempt.Status) || attempt.Reused && invocation != AttemptInvocationClaimed ||
		invocation == AttemptInvocationInvoking || invocation == AttemptInvocationAccepted || execution == AttemptExecutionRunning {
		// A replay that already reached the runtime, a running execution, or a
		// terminal record is watched; only a claimed, unclaimed execution may
		// win the atomic invocation transition below.
		return watch(attempt.AttemptRecord)
	}
	if _, err := resolveItemDir(l.dispatchConfig, item); err != nil {
		return nil, "", err
	}
	// Use the same outcome-aware claim/invoke/accept service as the hosted
	// dispatcher. The foreground caller retains its watch and fencing policy;
	// the hosted caller instead returns invocation failures to EventBridge.
	result, err := l.invokeDurableAttempt(ctx, item, attempt)
	mayInvoke = result.won
	if err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	if result.claimErr != nil {
		// A transport/transaction error is not proof that another launcher
		// won. If the durable record is still claimed/unclaimed, return the
		// error so the exact pre-invocation fence can decide whether it is safe
		// to fail this attempt. A revision race is handled by the outer recovery
		// path; invoking/accepted/running or terminal records are watched.
		current, getErr := l.attempts.GetAttempt(ctx, attempt.AttemptID)
		if getErr != nil {
			return nil, "", fmt.Errorf("reading the attempt after invocation-claim failure: %w", getErr)
		}
		if current.Status == AttemptStatusActive && normalizedAttemptInvocationState(current) == AttemptInvocationClaimed && normalizedAttemptExecutionState(current) == AttemptExecutionUnclaimed {
			return nil, "", fmt.Errorf("claiming the runtime invocation: %w", result.claimErr)
		}
		return watch(current)
	}
	if !result.won {
		// Another launcher may have won, or the record may have completed while
		// this snapshot was in flight. Watch the latest durable identity and
		// never call InvokeAgentRuntime from this path.
		return watch(result.record)
	}
	// Once the invocation claim is won, an ambiguous invoke or acceptance
	// outcome is watched rather than fenced or invoked again. Acceptance is
	// observability; the runtime's durable start gate remains authoritative.
	return watch(attempt.AttemptRecord)
}

// AttemptWatcher reattaches an existing durable invocation without invoking
// the runtime again. WorkList uses it for ambiguous recovery so the returned
// child retains the remote stop-confirmation capability.
func (l *agentcoreLauncher) WatchAttempt(item Item, logPath string, record AttemptRecord) (Child, string, error) {
	return l.watchAttempt(item, logPath, record)
}

func (l *agentcoreLauncher) watchAttempt(item Item, logPath string, record AttemptRecord) (Child, string, error) {
	child := newAgentcoreAttemptChild(record, l.attempts)
	remote := &remoteAttemptChild{agentcoreAttemptChild: child}
	identity := record
	remote.stopRemote = func(ctx context.Context, current AttemptRecord) error {
		return l.stopAttempt(ctx, identity, current)
	}
	return withItemLogCopy(remote, logPath, ItemLogFile(ResolveItemDir(l.baseDir, item.Dir))), record.SessionID, nil
}

// stopAttempt persists the abort intent before asking AgentCore to stop the
// exact session. Both the AWS request and the durable confirmation are
// idempotent under the attempt/claim-derived client token and revision fence.
func (l *agentcoreLauncher) stopAttempt(ctx context.Context, identity, current AttemptRecord) error {
	sameIdentity := func(record AttemptRecord) bool {
		return record.AttemptID == identity.AttemptID && record.ClaimID == identity.ClaimID && record.ItemID == identity.ItemID
	}
	if !sameIdentity(current) {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim or item changed before remote stop", identity.AttemptID)}
	}
	if current.Status == AttemptStatusActive {
		if err := l.attempts.AbortAttempt(ctx, identity.ItemID, identity.AttemptID, identity.ClaimID); err != nil {
			readCtx, cancelRead := attemptOperationContext(ctx)
			latest, getErr := l.attempts.GetAttempt(readCtx, identity.AttemptID)
			cancelRead()
			if getErr != nil {
				return err
			}
			current = latest
			if !sameIdentity(current) {
				return &errConflict{msg: fmt.Sprintf("attempt %s claim or item changed during remote stop", identity.AttemptID)}
			}
			if current.Status == AttemptStatusActive {
				return err
			}
		} else {
			readCtx, cancelRead := attemptOperationContext(ctx)
			latest, getErr := l.attempts.GetAttempt(readCtx, identity.AttemptID)
			cancelRead()
			if getErr != nil {
				return getErr
			}
			current = latest
			if !sameIdentity(current) {
				return &errConflict{msg: fmt.Sprintf("attempt %s claim or item changed during remote stop", identity.AttemptID)}
			}
		}
	}
	pending := attemptRemoteStopPending(current)
	if !pending {
		if IsAttemptTerminal(current.Status) {
			return nil
		}
		if current.Status != AttemptStatusAborted {
			return fmt.Errorf("attempt %s cannot be stopped from status %q", current.AttemptID, current.Status)
		}
		// Claimed/unclaimed aborts and already-confirmed stops need no AWS
		// call, but the durable abort transaction has still been committed.
		return nil
	}
	// Pending intent wins over done/failed/removed status. Those rows can be
	// legacy rows whose remote stop was never confirmed; returning here would
	// release the admission fence while the remote session may still live.
	if current.Status != AttemptStatusActive && current.Status != AttemptStatusAborted && !IsAttemptTerminal(current.Status) {
		return fmt.Errorf("attempt %s cannot be stopped from status %q", current.AttemptID, current.Status)
	}
	if l.stop == nil {
		return errors.New("remote runtime termination is not configured")
	}
	deployment, err := l.runtimeMetadata(ctx)
	if err != nil {
		return err
	}
	stopCtx, stopCancel := agentcoreOperationContext(ctx, agentcoreStopTimeout)
	defer stopCancel()
	if err := l.stop(stopCtx, agentcoreRuntimeStopInvocation{
		arn: deployment.RuntimeARN, region: deployment.Region, target: deployment.Target,
		sessionID: current.SessionID, clientToken: agentcoreStopClientToken(current.AttemptID, current.ClaimID),
	}); err != nil {
		return err
	}
	confirmer, ok := l.attempts.(AttemptStopConfirmationStore)
	if !ok {
		return errors.New("the attempt store cannot durably confirm remote termination")
	}
	if _, err := confirmer.ConfirmAttemptStop(ctx, current.ItemID, current.AttemptID, current.ClaimID); err != nil {
		readCtx, cancelRead := attemptOperationContext(ctx)
		defer cancelRead()
		latest, getErr := l.attempts.GetAttempt(readCtx, current.AttemptID)
		if getErr == nil && sameIdentity(latest) &&
			(latest.RemoteStopState == AttemptRemoteStopConfirmed || latest.RemoteStopState == AttemptRemoteStopNotRequired) {
			return nil
		}
		return err
	}
	return nil
}

func (l *agentcoreLauncher) runtimeMetadata(ctx context.Context) (agentcoreDeploymentMetadata, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.deployment != nil {
		if err := runtimecontract.ValidateScaffoldContractVersion(l.deployment.ScaffoldContractVersion); err != nil {
			return agentcoreDeploymentMetadata{}, err
		}
		if err := ValidateAgentcoreDeploymentConfig(l.factoryConfig, l.deployment.runtimeDeployment()); err != nil {
			return agentcoreDeploymentMetadata{}, err
		}
		return *l.deployment, nil
	}
	if l.arn != "" {
		return agentcoreDeploymentMetadata{RuntimeARN: l.arn, Region: l.region, Target: l.target, ScaffoldContractVersion: l.contractVersion}, nil
	}
	if l.resolve == nil {
		return agentcoreDeploymentMetadata{}, errors.New("the custom runtime deployment resolver is not configured")
	}
	arn, region, err := l.resolve(ctx)
	if err != nil {
		return agentcoreDeploymentMetadata{}, err
	}
	// resolveDeployment records the complete metadata itself. A test or
	// embedder resolve seam returns only ARN/region; retain the legacy
	// per-attempt fallback for that case rather than inventing a deployment.
	if l.deployment != nil {
		if err := runtimecontract.ValidateScaffoldContractVersion(l.deployment.ScaffoldContractVersion); err != nil {
			return agentcoreDeploymentMetadata{}, err
		}
		return *l.deployment, nil
	}
	if l.arn == "" {
		l.arn, l.region = arn, region
	}
	return agentcoreDeploymentMetadata{RuntimeARN: arn, Region: region, Target: l.target, ScaffoldContractVersion: l.contractVersion}, nil
}

func (l *agentcoreLauncher) runtime(ctx context.Context) (string, string, error) {
	deployment, err := l.runtimeMetadata(ctx)
	if err != nil {
		return "", "", err
	}
	return deployment.RuntimeARN, deployment.Region, nil
}

func (l *agentcoreLauncher) resolveDeployment(ctx context.Context) (string, string, error) {
	deployment, err := readAgentcoreDeployment(l.project, l.runtimeName)
	if err != nil {
		return "", "", err
	}
	if err := ValidateAgentcoreDeploymentConfig(l.factoryConfig, deployment.runtimeDeployment()); err != nil {
		return "", "", err
	}
	if deployment.Region == "" || deployment.Account == "" {
		return "", "", fmt.Errorf("the custom runtime deployment records no region or account")
	}
	if deployment.FactoryAPISecretArn == "" {
		return "", "", fmt.Errorf("the custom runtime deployment has no factory API secret reference")
	}
	if err := runtimecontract.ValidateSecretARN(deployment.FactoryAPISecretArn, deployment.Region, deployment.Account, deployment.Runtime, "factory-api"); err != nil {
		return "", "", fmt.Errorf("the custom runtime deployment has an invalid factory API secret identity: %v", err)
	}
	if err := validateAgentcoreFactoryAPIURL(deployment.FactoryAPIURL); err != nil {
		return "", "", err
	}
	identityCtx, cancel := agentcoreOperationContext(ctx, factoryDeploymentAccountCheckTimeout)
	defer cancel()
	cfg, err := loadAgentcoreAWSConfig(identityCtx, deployment.Region)
	if err != nil {
		return "", "", fmt.Errorf("loading AWS configuration for the custom runtime invocation: %v", err)
	}
	account, err := agentcoreCallerAccountFn(identityCtx, cfg)
	if err != nil {
		return "", "", fmt.Errorf("verifying the custom runtime invocation account: %v", err)
	}
	if account != deployment.Account {
		return "", "", fmt.Errorf("the custom runtime deployment belongs to account %s, but the AWS caller is account %s", deployment.Account, account)
	}
	// Use the same fallback as command startup. In particular, a prefix
	// defaulted by LoadFactoryConfig is not an authored destination change,
	// and legacy recorded prefixes are canonical before they reach either the
	// factory config or the invocation payload.
	deploymentCopy := deployment
	runtimeDeployment := deploymentCopy.runtimeDeployment()
	if err := ApplyAgentcoreDeploymentFallback(&l.factoryConfig, &runtimeDeployment); err != nil {
		return "", "", err
	}
	deploymentCopy.Workspace.Bucket = runtimeDeployment.Workspace.Bucket
	deploymentCopy.Workspace.Prefix = runtimeDeployment.Workspace.Prefix
	deploymentCopy.Workspace.LogsBucket = runtimeDeployment.Workspace.LogsBucket
	deploymentCopy.Workspace.LogsPrefix = runtimeDeployment.Workspace.LogsPrefix
	deploymentCopy.Workspace.Excludes = runtimeDeployment.Workspace.Excludes
	// Cache the complete validated record, not just its ARN. A later payload
	// or stop call must not silently fall back to a different deployment after
	// the first resolution.
	l.deployment = &deploymentCopy
	l.contractVersion = deployment.ScaffoldContractVersion
	l.arn, l.region, l.target = deployment.RuntimeARN, deployment.Region, deployment.Target
	if l.factoryAPIURL == "" {
		l.factoryAPIURL = deployment.FactoryAPIURL
	}
	return deployment.RuntimeARN, deployment.Region, nil
}

// agentcoreRuntimeInput matches the Node.js Runtime V2 scaffold's AttemptInput
// contract. Only the stable secret reference is supplied in this invocation
// payload; the derived bearer value stays in the runtime's memory and is never
// written to the project, deployment package, or durable attempt row.
type agentcoreRuntimeInput struct {
	AttemptID               string    `json:"attemptId"`
	Claim                   string    `json:"claim"`
	Prompt                  string    `json:"prompt,omitempty"`
	Run                     string    `json:"run,omitempty"`
	Workflow                string    `json:"workflow,omitempty"`
	Step                    string    `json:"step,omitempty"`
	StepIndex               int       `json:"stepIndex,omitempty"`
	StepCount               int       `json:"stepCount,omitempty"`
	FactoryAPIURL           string    `json:"factoryApiUrl"`
	FactoryAPISecretArn     string    `json:"factoryApiSecretArn"`
	FactoryAPISecretVersion string    `json:"factoryApiSecretVersion,omitempty"`
	ItemID                  string    `json:"itemId,omitempty"`
	LogKey                  string    `json:"logKey,omitempty"`
	WorkspaceBucket         string    `json:"workspaceBucket,omitempty"`
	WorkspacePrefix         string    `json:"workspacePrefix,omitempty"`
	WorkspaceExcludes       *[]string `json:"workspaceExcludes,omitempty"`
	ContextBundle           string    `json:"contextBundle,omitempty"`
	ContextHash             string    `json:"contextHash,omitempty"`
	ContextManifestHash     string    `json:"contextManifestHash,omitempty"`
	LogBucket               string    `json:"logBucket,omitempty"`
	LogPrefix               string    `json:"logPrefix,omitempty"`
	MaxIterations           int       `json:"maxIterations,omitempty"`
	MaxTokens               int       `json:"maxTokens,omitempty"`
	TimeoutSeconds          int       `json:"timeoutSeconds,omitempty"`
	SessionID               string    `json:"sessionId,omitempty"`
}

func (l *agentcoreLauncher) runtimePayload(item Item, attempt Attempt) ([]byte, error) {
	canonicalItem, err := canonicalAgentcoreAttemptItem(item, attempt)
	if err != nil {
		return nil, err
	}
	item = canonicalItem
	if err := validateContextManifest(item.Context); err != nil {
		return nil, &errInvalid{msg: fmt.Sprintf("item %q has an invalid context manifest: %v", item.ID, err)}
	}
	if item.Context != nil {
		// Durable JSON deliberately omits process-local Asset paths. Reattach
		// them from the staged resolver before creating the bundle; otherwise a
		// hosted invocation could fall back to a network Git clone.
		resolved, err := reattachRecordedContextManifest(l.contextResolver, item.Context)
		if err != nil {
			return nil, fmt.Errorf("reattaching context for item %q: %w", item.ID, err)
		}
		item.Context = resolved
	}
	if item.Prompt != "" && item.Run != "" {
		return nil, fmt.Errorf("item %q carries both prompt and run", item.ID)
	}
	prompt := item.Prompt
	if item.Run == "" && prompt == "" {
		prompt = item.ID
	}
	payloadCtx, cancel := agentcoreOperationContext(context.Background(), agentcoreInvokeTimeout)
	defer cancel()
	deployment, err := l.runtimeMetadata(payloadCtx)
	if err != nil {
		return nil, err
	}
	if item.Run != "" {
		if err := runtimecontract.ValidateShellScaffoldContractVersion(deployment.ScaffoldContractVersion); err != nil {
			return nil, err
		}
	}
	if l.deployment == nil && l.arn != "" {
		if err := runtimecontract.ValidateScaffoldContractVersion(deployment.ScaffoldContractVersion); err != nil {
			return nil, err
		}
	}
	// A cached deployment may have been installed by a test or an embedder
	// without going through resolveDeployment. Apply the same fallback to a
	// payload-local copy so that path cannot bypass destination inheritance or
	// mutate the launcher config concurrently with another invocation.
	factoryConfig := l.factoryConfig
	if factoryConfig.Workspace != nil {
		workspace := *factoryConfig.Workspace
		workspace.Excludes = slices.Clone(factoryConfig.Workspace.Excludes)
		factoryConfig.Workspace = &workspace
	}
	if factoryConfig.State != nil {
		state := *factoryConfig.State
		factoryConfig.State = &state
	}
	if l.deployment != nil {
		runtimeDeployment := l.deployment.runtimeDeployment()
		if err := ApplyAgentcoreDeploymentFallback(&factoryConfig, &runtimeDeployment); err != nil {
			return nil, err
		}
	}

	// The recorded deployment is the trust anchor. Every supplied attempt or
	// launcher value must agree with it; an omitted value may use the recorded
	// one, while an omitted recorded value retains the legacy fallback chain.
	factoryURL := ""
	for _, candidate := range []struct {
		label string
		value string
	}{
		{"attempt", attempt.FactoryAPIURL},
		{"launcher", l.factoryAPIURL},
		{"factory configuration", factoryConfig.DispatchAgentcoreFactoryAPIURL},
	} {
		if candidate.value == "" {
			continue
		}
		if err := validateAgentcoreFactoryAPIURL(candidate.value); err != nil {
			return nil, fmt.Errorf("the %s factory API URL is invalid: %v", candidate.label, err)
		}
		if factoryURL == "" {
			factoryURL = candidate.value
		} else if !sameAgentcoreFactoryURL(factoryURL, candidate.value) {
			if deployment.FactoryAPIURL != "" {
				return nil, fmt.Errorf("the %s factory API URL does not match the recorded deployment", candidate.label)
			}
			return nil, fmt.Errorf("the %s factory API URL does not match the other invocation values", candidate.label)
		}
	}
	if deployment.FactoryAPIURL != "" {
		if factoryURL != "" && !sameAgentcoreFactoryURL(factoryURL, deployment.FactoryAPIURL) {
			return nil, fmt.Errorf("the invocation factory API URL does not match the recorded deployment")
		}
		factoryURL = deployment.FactoryAPIURL
	}
	if factoryURL == "" {
		return nil, errors.New("the agentcore backend needs a reachable factory API URL")
	}

	secretRef := attempt.CredentialRef
	if deployment.FactoryAPISecretArn != "" {
		if secretRef != "" && secretRef != deployment.FactoryAPISecretArn {
			return nil, fmt.Errorf("the attempt credential reference does not match the recorded deployment")
		}
		if deployment.Runtime != "" {
			if err := runtimecontract.ValidateSecretARN(deployment.FactoryAPISecretArn, deployment.Region, deployment.Account, deployment.Runtime, "factory-api"); err != nil {
				return nil, fmt.Errorf("the recorded factory API secret reference is invalid: %v", err)
			}
		}
		secretRef = deployment.FactoryAPISecretArn
	}
	if secretRef == "" {
		return nil, errors.New("the agentcore backend needs a secret reference for the attempt credential")
	}
	if deployment.FactoryAPISecretArn != "" && attempt.CredentialHash != "" && attempt.CredentialVersion == "" {
		return nil, fmt.Errorf("the attempt has no pinned factory API secret version; redeploy with versioned credentials or drain the attempt before rotation")
	}

	input := agentcoreRuntimeInput{
		AttemptID: attempt.AttemptID, Claim: attempt.ClaimID, Prompt: prompt, Run: item.Run,
		Workflow: item.Workflow, Step: item.Step, StepIndex: item.StepIndex, StepCount: item.StepCount,
		FactoryAPIURL: strings.TrimRight(factoryURL, "/"), FactoryAPISecretArn: secretRef,
		FactoryAPISecretVersion: attempt.CredentialVersion,
		ItemID:                  item.ID, SessionID: attempt.SessionID, LogKey: attempt.LogKey,
		MaxIterations: factoryConfig.MaxIterations, MaxTokens: factoryConfig.MaxTokens,
		TimeoutSeconds: factoryConfig.TimeoutSeconds,
	}
	if input.LogKey != "" {
		if err := validateFactoryS3Key(input.LogKey); err != nil {
			return nil, fmt.Errorf("the attempt log key is unsafe: %v", err)
		}
	}
	if workspace := factoryConfig.Workspace; workspace != nil {
		if workspace.Bucket != "" {
			if err := validateFactoryS3Bucket(workspace.Bucket); err != nil {
				return nil, err
			}
			input.WorkspaceBucket = workspace.Bucket
		}
		prefix, err := normalizeFactoryS3Prefix(workspace.Prefix, "workspaces")
		if err != nil {
			return nil, fmt.Errorf("the workspace prefix is unsafe: %v", err)
		}
		input.WorkspacePrefix = prefix
		if workspace.StoreName() == "s3" && input.WorkspaceBucket == "" {
			return nil, errors.New("the s3 workspace store needs a bucket")
		}
		if workspace.Excludes != nil {
			excludes := append([]string{}, workspace.Excludes...)
			input.WorkspaceExcludes = &excludes
		}
	}
	if state := factoryConfig.State; state != nil {
		if state.LogsPrefix != "" {
			prefix, err := normalizeFactoryS3Prefix(state.LogsPrefix, DefaultLogPrefix)
			if err != nil {
				return nil, fmt.Errorf("the log prefix is unsafe: %v", err)
			}
			state.LogsPrefix = prefix
		}
		if state.LogsBucket != "" {
			if err := validateFactoryS3Bucket(state.LogsBucket); err != nil {
				return nil, err
			}
			input.LogBucket = state.LogsBucket
			input.LogPrefix, err = normalizeFactoryS3Prefix(state.LogsPrefix, DefaultLogPrefix)
			if err != nil {
				return nil, fmt.Errorf("the log prefix is unsafe: %v", err)
			}
		}
	}
	if input.LogBucket == "" && input.WorkspaceBucket != "" {
		input.LogBucket = input.WorkspaceBucket
		input.LogPrefix = DefaultLogPrefix
	}
	if item.Context != nil && len(item.Context.Items) > 0 {
		if deployment.ScaffoldContractVersion < contextBundleContractVersion {
			return nil, fmt.Errorf("the custom runtime does not support context bundles; run `spinloop factory deploy` again before dispatching context-enabled work")
		}
		if input.WorkspaceBucket == "" || input.WorkspacePrefix == "" {
			return nil, fmt.Errorf("the agentcore backend needs a workspace bucket and prefix for context bundles")
		}
		bundle, err := createContextBundle(item.Context)
		if err != nil {
			return nil, fmt.Errorf("creating the context bundle for item %q: %v", item.ID, err)
		}
		objects, err := newContextBundleObjects(payloadCtx, input.WorkspaceBucket, input.WorkspacePrefix, deployment.Region)
		if err != nil {
			return nil, fmt.Errorf("opening the context bundle store for item %q: %v", item.ID, err)
		}
		key := "attempts/" + url.PathEscape(attempt.AttemptID) + "/context.tar.gz"
		if err := objects.put(payloadCtx, key, string(bundle)); err != nil {
			return nil, fmt.Errorf("uploading the context bundle for item %q: %v", item.ID, err)
		}
		input.ContextBundle = "s3://" + input.WorkspaceBucket + "/" + strings.Trim(input.WorkspacePrefix, "/") + "/" + key
		digest := sha256.Sum256(bundle)
		input.ContextHash = hex.EncodeToString(digest[:])
		input.ContextManifestHash = contextHash(item.Context)
	}
	return json.Marshal(input)
}

// invokeAgentcoreRuntime calls Runtime V2 and closes the acceptance response
// immediately. It does not read a final agent response or use after_invocation
// as a completion signal.
func invokeAgentcoreRuntime(ctx context.Context, inv agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
	ctx, cancel := agentcoreOperationContext(ctx, agentcoreInvokeTimeout)
	defer cancel()
	cfg, err := loadAgentcoreAWSConfig(ctx, inv.region)
	if err != nil {
		return agentcoreRuntimeAcceptance{}, err
	}
	return invokeAgentcoreRuntimeWithClient(ctx, inv, bedrockagentcore.NewFromConfig(cfg))
}

func invokeAgentcoreRuntimeWithClient(ctx context.Context, inv agentcoreRuntimeInvocation, client agentcoreRuntimeClient) (agentcoreRuntimeAcceptance, error) {
	ctx, cancel := agentcoreOperationContext(ctx, agentcoreInvokeTimeout)
	defer cancel()
	qualifier, err := agentcoreQualifier(inv.target)
	if err != nil {
		return agentcoreRuntimeAcceptance{}, err
	}
	out, err := client.InvokeAgentRuntime(ctx, &bedrockagentcore.InvokeAgentRuntimeInput{
		AgentRuntimeArn: aws.String(inv.arn), Qualifier: aws.String(qualifier),
		RuntimeSessionId: aws.String(inv.sessionID), Payload: inv.payload,
		ContentType: aws.String("application/json"), Accept: aws.String("application/json"),
	})
	if err != nil {
		return agentcoreRuntimeAcceptance{}, err
	}
	if out == nil {
		return agentcoreRuntimeAcceptance{}, errors.New("the runtime returned no acceptance response")
	}
	if out.Response != nil {
		_ = out.Response.Close()
	}
	if out.StatusCode != nil && (*out.StatusCode < 200 || *out.StatusCode >= 300) {
		return agentcoreRuntimeAcceptance{}, fmt.Errorf("the runtime returned HTTP %d", *out.StatusCode)
	}
	return agentcoreRuntimeAcceptance{StatusCode: aws.ToInt32(out.StatusCode)}, nil
}

// agentcoreStopClientToken is stable across retries and contains only the
// alphanumeric/hyphen characters accepted by AgentCore's ClientToken grammar.
// Durable IDs may contain '_' and ':', so they must not be used verbatim.
func agentcoreStopClientToken(attemptID, claimID string) string {
	sum := sha256.Sum256([]byte(attemptID + "\x00" + claimID))
	return fmt.Sprintf("stop-%x", sum)
}

// stopAgentcoreRuntimeSessionWithClient asks AgentCore to stop the exact
// runtime session and validates the complete confirmation, not just an HTTP
// success status. The client seam keeps the response contract testable without
// making a live AWS call.
func stopAgentcoreRuntimeSessionWithClient(ctx context.Context, inv agentcoreRuntimeStopInvocation, client agentcoreRuntimeStopClient) error {
	if inv.arn == "" || inv.sessionID == "" {
		return errors.New("the runtime stop needs an ARN and session id")
	}
	if inv.clientToken == "" {
		return errors.New("the runtime stop needs an idempotency token")
	}
	ctx, cancel := agentcoreOperationContext(ctx, agentcoreStopTimeout)
	defer cancel()
	qualifier, err := agentcoreQualifier(inv.target)
	if err != nil {
		return err
	}
	input := &bedrockagentcore.StopRuntimeSessionInput{
		AgentRuntimeArn: aws.String(inv.arn), RuntimeSessionId: aws.String(inv.sessionID), Qualifier: aws.String(qualifier),
		ClientToken: aws.String(inv.clientToken),
	}
	out, err := client.StopRuntimeSession(ctx, input)
	if err != nil {
		var apiErr smithy.APIError
		if errors.As(err, &apiErr) {
			switch apiErr.ErrorCode() {
			case "ResourceNotFoundException", "NotFoundException", "ResourceNotFound":
				// The exact session is already absent. This is the safe
				// confirmation for a crash between the attempted marker and the
				// AWS call, and makes a repeated stop idempotent.
				return nil
			}
		}
		return err
	}
	if out == nil {
		return errors.New("the runtime returned no stop confirmation")
	}
	if out.StatusCode == nil || *out.StatusCode != 200 {
		return fmt.Errorf("the runtime stop returned HTTP %d", aws.ToInt32(out.StatusCode))
	}
	if out.RuntimeSessionId == nil || *out.RuntimeSessionId != inv.sessionID {
		return fmt.Errorf("the runtime stop confirmed session %q, not %q", aws.ToString(out.RuntimeSessionId), inv.sessionID)
	}
	return nil
}

// stopAgentcoreRuntimeSession asks AgentCore to stop the exact runtime session.
// A successful response is the remote termination confirmation WorkList needs;
// errors leave the durable admission fence in place for a later retry.
func stopAgentcoreRuntimeSession(ctx context.Context, inv agentcoreRuntimeStopInvocation) error {
	ctx, cancel := agentcoreOperationContext(ctx, agentcoreStopTimeout)
	defer cancel()
	cfg, err := loadAgentcoreAWSConfig(ctx, inv.region)
	if err != nil {
		return err
	}
	return stopAgentcoreRuntimeSessionWithClient(ctx, inv, bedrockagentcore.NewFromConfig(cfg))
}

func loadAgentcoreAWSConfig(ctx context.Context, region string) (aws.Config, error) {
	ctx, cancel := agentcoreOperationContext(ctx, factoryDeploymentAccountCheckTimeout)
	defer cancel()
	if region != "" {
		return awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	}
	return awsconfig.LoadDefaultConfig(ctx)
}

// agentcoreCallerAccountFn verifies the ambient invocation identity once when
// a deployment is first resolved. Tests replace this seam; production uses STS.
var agentcoreCallerAccountFn = func(ctx context.Context, cfg aws.Config) (string, error) {
	ctx, cancel := agentcoreOperationContext(ctx, factoryDeploymentAccountCheckTimeout)
	defer cancel()
	out, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.Account), nil
}

func newAgentcoreSessionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("making a session id: %v", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
