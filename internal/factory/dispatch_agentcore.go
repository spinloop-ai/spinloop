package factory

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrockagentcore"
	"github.com/spinloop-ai/spinloop/internal/harness"
)

// agentcoreDeploymentMetadata is the non-secret Runtime V2 deployment record
// written by spinloop runtime deploy. It is deliberately read here rather than
// through a managed-harness lookup: a harness ARN is never a valid substitute.
type agentcoreDeploymentMetadata struct {
	Runtime             string `json:"runtime"`
	RuntimeARN          string `json:"runtimeArn"`
	Region              string `json:"region"`
	Target              string `json:"target"`
	State               string `json:"state"`
	FactoryAPIURL       string `json:"factoryApiUrl"`
	FactoryAPISecretArn string `json:"factoryApiSecretArn,omitempty"`
	Workspace           struct {
		Bucket     string   `json:"bucket"`
		Prefix     string   `json:"prefix"`
		LogsBucket string   `json:"logsBucket"`
		LogsPrefix string   `json:"logsPrefix"`
		Excludes   []string `json:"excludes"`
	} `json:"workspace"`
}

func readAgentcoreDeployment(project, runtimeName string) (agentcoreDeploymentMetadata, error) {
	path := filepath.Join(project, "agentcore", "spinloop-runtime.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return agentcoreDeploymentMetadata{}, fmt.Errorf("the custom AgentCore runtime has no recorded deployment (%s): run `spinloop runtime deploy` in the project: %v", path, err)
	}
	var deployment agentcoreDeploymentMetadata
	if err := json.Unmarshal(data, &deployment); err != nil {
		return agentcoreDeploymentMetadata{}, fmt.Errorf("reading the custom runtime deployment %s: %v", path, err)
	}
	if deployment.Runtime == "" {
		return agentcoreDeploymentMetadata{}, fmt.Errorf("the custom runtime deployment %s names no runtime", path)
	}
	if runtimeName != "" && deployment.Runtime != runtimeName {
		return agentcoreDeploymentMetadata{}, fmt.Errorf("the project deployment is for runtime %q, not %q: redeploy with `spinloop runtime deploy`", deployment.Runtime, runtimeName)
	}
	if deployment.State != "" && deployment.State != "deployed" {
		return agentcoreDeploymentMetadata{}, fmt.Errorf("the custom runtime deployment is %s, not deployed: run `spinloop runtime deploy`", deployment.State)
	}
	if deployment.RuntimeARN == "" || !strings.Contains(deployment.RuntimeARN, ":runtime/") && !strings.Contains(deployment.RuntimeARN, ":agent/") {
		return agentcoreDeploymentMetadata{}, fmt.Errorf("the custom runtime deployment %s records no Runtime V2 ARN: run `spinloop runtime deploy`", path)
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
	sessionID string
	payload   []byte
}

type agentcoreRuntimeAcceptance struct {
	StatusCode int32
}

type agentcoreRuntimeClient interface {
	InvokeAgentRuntime(context.Context, *bedrockagentcore.InvokeAgentRuntimeInput, ...func(*bedrockagentcore.Options)) (*bedrockagentcore.InvokeAgentRuntimeOutput, error)
}

// agentcoreLauncher dispatches to a custom AgentCore Runtime V2. Launch and
// LaunchAttempt return after the runtime accepts the invocation; the returned
// child waits on durable attempt state, never on a managed invocation stream.
type agentcoreLauncher struct {
	dispatchConfig

	project     string
	runtimeName string

	mu     sync.Mutex
	arn    string
	region string

	resolve func(context.Context) (string, string, error)
	invoke  func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error)

	attempts      AttemptStore
	factoryAPIURL string
	workflows     map[string][]WorkflowStep
}

func NewAgentcoreLauncher(h harness.Harness, gateway, token, project, runtimeName string, createItemDirs bool) *agentcoreLauncher {
	l := &agentcoreLauncher{
		dispatchConfig: dispatchConfig{h: h, gateway: gateway, token: token, createItemDirs: createItemDirs},
		project:        project,
		runtimeName:    runtimeName,
	}
	l.resolve = l.resolveDeployment
	l.invoke = invokeAgentcoreRuntime
	return l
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

func (l *agentcoreLauncher) WithBaseDir(dir string) *agentcoreLauncher {
	l.baseDir = dir
	return l
}

// The custom runtime owns its S3 workspace and transcript writes.
func (*agentcoreLauncher) sessionSyncedWorkspace() bool { return true }
func (*agentcoreLauncher) AttemptCapable() bool         { return true }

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
	attempt, err := l.attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, SessionID: sessionID,
		FactoryAPIURL: l.factoryAPIURL, Workflows: l.workflows,
	})
	if err != nil {
		return nil, "", err
	}
	return l.LaunchAttempt(item, logPath, attempt)
}

// LaunchAttempt invokes the custom runtime with the already-durable attempt
// identity and claim. Acceptance is the only response consumed here.
func (l *agentcoreLauncher) LaunchAttempt(item Item, logPath string, attempt Attempt) (child Child, sessionID string, retErr error) {
	defer func() {
		if retErr != nil {
			if fencer, ok := l.attempts.(AttemptFencer); ok {
				_ = fencer.FailAttempt(context.Background(), attempt.AttemptID, attempt.ClaimID, retErr)
			}
		}
	}()
	if l.attempts == nil {
		return nil, "", fmt.Errorf("item %q: the agentcore backend needs a durable attempt store", item.ID)
	}
	if attempt.Reused || attempt.InvocationState == AttemptInvocationInvoking || attempt.InvocationState == AttemptInvocationAccepted {
		// A replayed admission may already have reached the runtime. Watch the
		// durable attempt instead of invoking a second agent; recovery will
		// reconcile an ambiguous invocation without starting a duplicate.
		child := newAgentcoreAttemptChild(attempt.AttemptRecord, l.attempts)
		return withItemLogCopy(child, logPath, ItemLogFile(ResolveItemDir(l.baseDir, item.Dir))), attempt.SessionID, nil
	}
	if attempt.CredentialRef == "" {
		return nil, "", fmt.Errorf("item %q: the asynchronous attempt has no secret reference for its scoped credential", item.ID)
	}
	if _, err := resolveItemDir(l.dispatchConfig, item); err != nil {
		return nil, "", err
	}
	arn, region, err := l.runtime(context.Background())
	if err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	payload, err := l.runtimePayload(item, attempt)
	if err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	if invocations, ok := l.attempts.(AttemptInvocationStore); ok {
		if err := invocations.MarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil {
			return nil, "", fmt.Errorf("item %q: recording the runtime invocation: %v", item.ID, err)
		}
	}
	_, invokeErr := l.invoke(context.Background(), agentcoreRuntimeInvocation{
		arn: arn, region: region, sessionID: attempt.SessionID, payload: payload,
	})
	child = newAgentcoreAttemptChild(attempt.AttemptRecord, l.attempts)
	if invokeErr != nil {
		// The response may have been lost after acceptance. Keep the durable
		// claim and let recovery fail an unconfirmed invocation or observe the
		// runtime's completion; never claim that the agent did not start.
		return withItemLogCopy(child, logPath, ItemLogFile(ResolveItemDir(l.baseDir, item.Dir))), attempt.SessionID, nil
	}
	if invocations, ok := l.attempts.(AttemptInvocationStore); ok {
		if err := invocations.MarkAttemptAccepted(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil {
			// Acceptance may already have committed. The child still watches the
			// durable attempt, and recovery will reconcile the unconfirmed state.
			return withItemLogCopy(child, logPath, ItemLogFile(ResolveItemDir(l.baseDir, item.Dir))), attempt.SessionID, nil
		}
	}
	return withItemLogCopy(child, logPath, ItemLogFile(ResolveItemDir(l.baseDir, item.Dir))), attempt.SessionID, nil
}

func (l *agentcoreLauncher) runtime(ctx context.Context) (string, string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.arn != "" {
		return l.arn, l.region, nil
	}
	arn, region, err := l.resolve(ctx)
	if err != nil {
		return "", "", err
	}
	l.arn, l.region = arn, region
	return arn, region, nil
}

func (l *agentcoreLauncher) resolveDeployment(ctx context.Context) (string, string, error) {
	deployment, err := readAgentcoreDeployment(l.project, l.runtimeName)
	if err != nil {
		return "", "", err
	}
	_ = ctx // metadata is local; AWS configuration is resolved at invocation
	if l.factoryAPIURL == "" {
		l.factoryAPIURL = deployment.FactoryAPIURL
	}
	if l.factoryConfig.Workspace == nil && deployment.Workspace.Bucket != "" {
		l.factoryConfig.Workspace = &WorkspaceConfig{
			Store: "s3", Bucket: deployment.Workspace.Bucket, Prefix: deployment.Workspace.Prefix,
			Excludes: deployment.Workspace.Excludes,
		}
	}
	if l.factoryConfig.State == nil && deployment.Workspace.LogsBucket != "" {
		l.factoryConfig.State = &StateConfig{LogsBucket: deployment.Workspace.LogsBucket, LogsPrefix: deployment.Workspace.LogsPrefix}
	} else if l.factoryConfig.State != nil && l.factoryConfig.State.LogsBucket == "" && deployment.Workspace.LogsBucket != "" {
		l.factoryConfig.State.LogsBucket = deployment.Workspace.LogsBucket
		if l.factoryConfig.State.LogsPrefix == "" {
			l.factoryConfig.State.LogsPrefix = deployment.Workspace.LogsPrefix
		}
	}
	return deployment.RuntimeARN, deployment.Region, nil
}

// agentcoreRuntimeInput matches the Node.js Runtime V2 scaffold's AttemptInput
// contract. Only the stable secret reference is supplied in this invocation
// payload; the derived bearer value stays in the runtime's memory and is never
// written to the project, deployment package, or durable attempt row.
type agentcoreRuntimeInput struct {
	AttemptID           string    `json:"attemptId"`
	Claim               string    `json:"claim"`
	Prompt              string    `json:"prompt"`
	FactoryAPIURL       string    `json:"factoryApiUrl"`
	FactoryAPISecretArn string    `json:"factoryApiSecretArn"`
	ItemID              string    `json:"itemId,omitempty"`
	LogKey              string    `json:"logKey,omitempty"`
	WorkspaceBucket     string    `json:"workspaceBucket,omitempty"`
	WorkspacePrefix     string    `json:"workspacePrefix,omitempty"`
	WorkspaceExcludes   *[]string `json:"workspaceExcludes,omitempty"`
	LogBucket           string    `json:"logBucket,omitempty"`
	LogPrefix           string    `json:"logPrefix,omitempty"`
	MaxIterations       int       `json:"maxIterations,omitempty"`
	MaxTokens           int       `json:"maxTokens,omitempty"`
	TimeoutSeconds      int       `json:"timeoutSeconds,omitempty"`
	SessionID           string    `json:"sessionId,omitempty"`
}

func (l *agentcoreLauncher) runtimePayload(item Item, attempt Attempt) ([]byte, error) {
	prompt := item.Instructions
	if prompt == "" {
		prompt = item.ID
	}
	factoryURL := l.factoryAPIURL
	if factoryURL == "" {
		factoryURL = attempt.FactoryAPIURL
	}
	if factoryURL == "" {
		factoryURL = l.factoryConfig.DispatchAgentcoreFactoryAPIURL
	}
	if factoryURL == "" {
		return nil, errors.New("the agentcore backend needs a reachable factory API URL")
	}
	if attempt.CredentialRef == "" {
		return nil, errors.New("the agentcore backend needs a secret reference for the attempt credential")
	}
	input := agentcoreRuntimeInput{
		AttemptID: attempt.AttemptID, Claim: attempt.ClaimID, Prompt: prompt,
		FactoryAPIURL: strings.TrimRight(factoryURL, "/"), FactoryAPISecretArn: attempt.CredentialRef,
		ItemID: item.ID, SessionID: attempt.SessionID, LogKey: attempt.LogKey,
		MaxIterations: l.factoryConfig.MaxIterations, MaxTokens: l.factoryConfig.MaxTokens,
		TimeoutSeconds: l.factoryConfig.TimeoutSeconds,
	}
	if l.factoryConfig.Workspace != nil {
		input.WorkspaceBucket = l.factoryConfig.Workspace.Bucket
		input.WorkspacePrefix = l.factoryConfig.Workspace.Prefix
		if input.WorkspacePrefix == "" {
			input.WorkspacePrefix = "workspaces"
		}
		if l.factoryConfig.Workspace.Excludes != nil {
			excludes := append([]string{}, l.factoryConfig.Workspace.Excludes...)
			input.WorkspaceExcludes = &excludes
		}
	}
	if l.factoryConfig.State != nil && l.factoryConfig.State.LogsBucket != "" {
		input.LogBucket = l.factoryConfig.State.LogsBucket
		input.LogPrefix = l.factoryConfig.State.LogPrefix()
	} else if input.WorkspaceBucket != "" {
		input.LogBucket = input.WorkspaceBucket
		input.LogPrefix = DefaultLogPrefix
	}
	return json.Marshal(input)
}

// invokeAgentcoreRuntime calls Runtime V2 and closes the acceptance response
// immediately. It does not read a final agent response or use after_invocation
// as a completion signal.
func invokeAgentcoreRuntime(ctx context.Context, inv agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
	cfg, err := loadAgentcoreAWSConfig(ctx, inv.region)
	if err != nil {
		return agentcoreRuntimeAcceptance{}, err
	}
	client := bedrockagentcore.NewFromConfig(cfg)
	out, err := client.InvokeAgentRuntime(ctx, &bedrockagentcore.InvokeAgentRuntimeInput{
		AgentRuntimeArn: aws.String(inv.arn), Qualifier: aws.String("DEFAULT"),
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

func loadAgentcoreAWSConfig(ctx context.Context, region string) (aws.Config, error) {
	if region != "" {
		return awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	}
	return awsconfig.LoadDefaultConfig(ctx)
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
