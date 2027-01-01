package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	awslambda "github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdaTypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
)

// AgentcoreDispatcherHandler is the Lambda-compatible EventBridge Pipe handler.
// The event contains only an attempt identity; durable rows remain authoritative.
type AgentcoreDispatcherHandler func(context.Context, json.RawMessage) error

type agentcoreRecoveryClient interface {
	Invoke(context.Context, *awslambda.InvokeInput, ...func(*awslambda.Options)) (*awslambda.InvokeOutput, error)
}

// AgentcoreDispatcher consumes durable AgentCore dispatch and abort intents.
type AgentcoreDispatcher struct {
	config              FactoryConfig
	table               dynamoTable
	attempts            *DynamoAttemptStore
	launcher            *agentcoreLauncher
	now                 func() time.Time
	recovery            agentcoreRecoveryClient
	recoveryFunctionARN string
}

func newAgentcoreDispatcher(hc FactoryConfig, tbl dynamoTable, attempts *DynamoAttemptStore, launcher *agentcoreLauncher) *AgentcoreDispatcher {
	now := durableClock
	if attempts != nil {
		if attempts.now == nil {
			attempts.now = durableClock
		}
		now = attempts.now
	}
	dispatcher := &AgentcoreDispatcher{config: hc, table: tbl, attempts: attempts, launcher: launcher, now: now}
	if launcher != nil {
		launcher.beforeInvoke = dispatcher.invocationFence
		launcher.afterInvoke = dispatcher.invocationReturnedFence
	}
	return dispatcher
}

func (d *AgentcoreDispatcher) nowTime() time.Time {
	if d.now != nil {
		return d.now()
	}
	return durableClock()
}

// NewAgentcoreDispatcherHandlerFromEnvironment constructs the Pipe handler from
// staged configuration and the CDK's non-secret identity environment.
func NewAgentcoreDispatcherHandlerFromEnvironment() (AgentcoreDispatcherHandler, error) {
	dispatcher, err := NewAgentcoreDispatcherFromEnvironment()
	if err != nil {
		return nil, err
	}
	return dispatcher.HandleEvent, nil
}

// NewAgentcoreDispatcherFromEnvironment is the hosted Lambda constructor. It
// does not start a foreground work list or read any raw API/gateway credential.
func NewAgentcoreDispatcherFromEnvironment() (*AgentcoreDispatcher, error) {
	ctx := context.Background()
	_, configPath, itemsPath, workflowsPath := hostedConfigPaths()
	hc, err := LoadFactoryConfig(configPath, itemsPath)
	if err != nil {
		return nil, fmt.Errorf("reading staged factory configuration %s: %v", configPath, err)
	}
	if hc.Path == "" {
		return nil, fmt.Errorf("hosted AgentCore configuration %s does not exist; stage factory.yaml or set %s", configPath, HostedConfigPathEnv)
	}
	items, err := loadHostedItemsForEnvironment(itemsPath, hc.DefaultWorkflow())
	if err != nil {
		return nil, fmt.Errorf("reading staged factory items %s: %v", itemsPath, err)
	}
	workflows, workflowResolver, err := LoadHostedWorkflows(workflowsPath, filepath.Dir(configPath))
	if err != nil {
		return nil, fmt.Errorf("reading staged factory workflows: %v", err)
	}
	workflows, workflowResolver, err = ResolveWorkflowReferencesWithDefault(items, workflows, hc.DefaultWorkflow(), workflowResolver)
	if err != nil {
		return nil, fmt.Errorf("resolving staged factory workflows: %v", err)
	}
	if err := ValidateWorkflows(workflows); err != nil {
		return nil, err
	}
	if err := CheckItemsWorkflows(items, workflows); err != nil {
		return nil, err
	}
	contextRegistry, contextResolver, err := loadHostedContext(configPath, itemsPath)
	if err != nil {
		return nil, fmt.Errorf("loading staged factory context: %v", err)
	}
	if err := ValidateWorkflowContexts(workflows, contextRegistry); err != nil {
		return nil, fmt.Errorf("validating staged factory workflow context: %v", err)
	}
	applyHostedEnvironment(&hc)
	if hc.Dispatch == "" {
		hc.Dispatch = DispatchAgentcore
	}
	if hc.Dispatch != DispatchAgentcore {
		return nil, fmt.Errorf("the AgentCore dispatcher requires dispatch: agentcore, not %q", hc.Dispatch)
	}
	_, deployment, err := configureHostedAgentcore(ctx, &hc, true)
	if err != nil {
		return nil, err
	}
	if err := ValidateHostedConfig(hc); err != nil {
		return nil, err
	}
	tbl, err := newDynamoTable(withAWSRegion(ctx, hc.State.Region), hc.State.Table)
	if err != nil {
		return nil, err
	}
	// The dispatcher only performs the invocation/stop handoff. It does not
	// read or write attempt evidence: the factory API owns completion and S3
	// verification. In particular, do not open the log mirror here because its
	// constructor probes with S3 writes that the dispatcher role does not have.
	attempts := NewDynamoAttemptStore(tbl, hc.State.Namespace, nil, workflows)
	attempts.workflowResolver = workflowResolver
	attempts.contextResolver = contextResolver
	attempts.defaultWorkflow = hc.DefaultWorkflow()
	// Invocation and stop use the recorded secret reference only. The
	// dispatcher must not need or derive the raw attempt credential; the custom
	// runtime reads that reference through its own execution role.
	if hc.Workspace != nil {
		attempts.WithWorkspaceConfig(hc.Workspace.Bucket, hc.Workspace.Prefix)
	}
	deploymentCopy := deployment
	launcher := &agentcoreLauncher{
		dispatchConfig:  dispatchConfig{factoryConfig: hc, baseDir: hc.BaseDir},
		attempts:        attempts,
		deployment:      &deploymentCopy,
		factoryAPIURL:   hc.DispatchAgentcoreFactoryAPIURL,
		contextResolver: contextResolver,
		invoke:          invokeAgentcoreRuntime,
		stop:            stopAgentcoreRuntimeSession,
	}
	dispatcher := newAgentcoreDispatcher(hc, tbl, attempts, launcher)
	if recoveryARN := os.Getenv(HostedRecoveryFunctionARNEnv); recoveryARN != "" {
		cfg, err := loadFactoryAWSConfig(withAWSRegion(ctx, hc.State.Region))
		if err != nil {
			return nil, fmt.Errorf("resolving the factory recovery client: %w", err)
		}
		dispatcher.recovery = awslambda.NewFromConfig(cfg)
		dispatcher.recoveryFunctionARN = recoveryARN
	}
	return dispatcher, nil
}

// RunAgentcoreDispatcherFromEnvironment is the binary entrypoint for the Pipe
// Lambda. Invocation and stop failures are returned to EventBridge for DLQ/retry.
func RunAgentcoreDispatcherFromEnvironment() error {
	dispatcher, err := NewAgentcoreDispatcherFromEnvironment()
	if err != nil {
		return err
	}
	lambda.Start(dispatcher.HandleEvent)
	return nil
}

// agentcoreInvocationResult is outcome-aware so a hosted Pipe can retry an
// ambiguous invocation while the foreground launcher retains its watch behavior.
type agentcoreInvocationResult struct {
	record       AttemptRecord
	won          bool
	fenced       bool
	invokeCalled bool
	claimErr     error
	fenceErr     error
	invokeErr    error
	acceptErr    error
}

// invokeDurableAttempt performs the atomic claimed -> invoking -> accepted
// transitions shared with the foreground launcher. The hosted branch adds a
// durable local-call lease and returned marker; the foreground branch retains
// its original watch policy and does not install the hosted callbacks.
func (l *agentcoreLauncher) invokeDurableAttempt(ctx context.Context, item Item, attempt Attempt) (agentcoreInvocationResult, error) {
	result := agentcoreInvocationResult{record: attempt.AttemptRecord}
	if l.attempts == nil {
		return result, fmt.Errorf("the AgentCore dispatcher needs a durable attempt store")
	}
	invocation := normalizedAttemptInvocationState(attempt.AttemptRecord)
	execution := normalizedAttemptExecutionState(attempt.AttemptRecord)
	if IsAttemptTerminal(attempt.Status) || attempt.Reused && invocation != AttemptInvocationClaimed ||
		invocation == AttemptInvocationInvoking || invocation == AttemptInvocationAccepted || execution == AttemptExecutionRunning {
		return result, nil
	}
	deployment, err := l.runtimeMetadata(ctx)
	if err != nil {
		return result, err
	}
	payload, err := l.runtimePayload(item, attempt)
	if err != nil {
		return result, err
	}
	invocations, ok := l.attempts.(AttemptInvocationStore)
	if !ok {
		return result, fmt.Errorf("the attempt store cannot atomically claim a runtime invocation")
	}
	if l.invoke == nil {
		return result, fmt.Errorf("the AgentCore invocation client is not configured")
	}
	won, claimErr := invocations.TryMarkAttemptInvoking(ctx, attempt.AttemptID, attempt.ClaimID)
	if claimErr != nil {
		result.claimErr = claimErr
		return result, nil
	}
	if !won {
		current, getErr := l.attempts.GetAttempt(ctx, attempt.AttemptID)
		if getErr != nil {
			// A lost read is not proof that another delivery owns the attempt.
			// Return it to the synchronous Pipe so the delivery is retried or
			// sent to the DLQ instead of being acknowledged as a duplicate.
			result.fenceErr = getErr
			return result, nil
		}
		result.record = current
		return result, nil
	}
	result.won = true
	hosted := l.beforeInvoke != nil
	var callStore AttemptInvocationCallStore
	if hosted {
		var ok bool
		callStore, ok = l.attempts.(AttemptInvocationCallStore)
		if !ok {
			return result, fmt.Errorf("the attempt store cannot track a hosted invocation call")
		}
		current, getErr := l.attempts.GetAttempt(ctx, attempt.AttemptID)
		if getErr != nil {
			result.fenceErr = getErr
			return result, nil
		}
		result.record = current
		callRecord, began, beginErr := callStore.BeginAttemptInvocationCall(ctx, attempt.AttemptID, attempt.ClaimID)
		if beginErr != nil {
			result.fenceErr = beginErr
			return result, nil
		}
		result.record = callRecord
		if !began {
			// Another delivery or a fence won after the invocation claim. The
			// dispatcher reconciles the durable state rather than invoking again.
			result.fenced = true
			return result, nil
		}
	}
	if l.beforeInvoke != nil {
		fenced, err := l.beforeInvoke(ctx, result.record)
		if err != nil {
			result.fenceErr = err
			return result, nil
		}
		if fenced {
			result.fenced = true
			return result, nil
		}
		latest, getErr := l.attempts.GetAttempt(ctx, attempt.AttemptID)
		if getErr != nil {
			result.fenceErr = getErr
			return result, nil
		}
		result.record = latest
		if latest.Status != AttemptStatusActive {
			result.fenced = true
			return result, nil
		}
	}
	if !hosted {
		_, result.invokeErr = l.invoke(ctx, agentcoreRuntimeInvocation{
			arn: deployment.RuntimeARN, region: deployment.Region, target: deployment.Target,
			sessionID: attempt.SessionID, payload: payload,
		})
		if result.invokeErr != nil {
			return result, nil
		}
		result.acceptErr = invocations.MarkAttemptAccepted(ctx, attempt.AttemptID, attempt.ClaimID)
		return result, nil
	}

	attemptedRecord, attempted, attemptErr := callStore.MarkAttemptInvocationAttempted(ctx, attempt.AttemptID, attempt.ClaimID)
	if attemptErr != nil {
		result.fenceErr = attemptErr
		return result, nil
	}
	result.record = attemptedRecord
	if !attempted {
		result.fenced = true
		return result, nil
	}
	// The attempted marker is written before entering the client. If the
	// process dies in this small window, recovery uses the exact session stop;
	// a not-found stop is a confirmation, not a reason to invoke again.
	result.invokeCalled = true
	l.markInvocationOutstanding(attempt.AttemptID, attempt.ClaimID)
	callCtx, stopHeartbeat := l.hostedInvocationCallContext(ctx, callStore, attempt.AttemptID, attempt.ClaimID)
	_, result.invokeErr = l.invoke(callCtx, agentcoreRuntimeInvocation{
		arn: deployment.RuntimeARN, region: deployment.Region, target: deployment.Target,
		sessionID: attempt.SessionID, payload: payload,
	})
	l.clearInvocationOutstanding(attempt.AttemptID)
	stopHeartbeat()
	outcome := AttemptInvocationCallAccepted
	if result.invokeErr != nil {
		outcome = AttemptInvocationCallFailed
	}
	returnedRecord, returnErr := callStore.ReturnAttemptInvocationCall(ctx, attempt.AttemptID, attempt.ClaimID, outcome)
	if returnErr != nil {
		result.fenceErr = returnErr
		return result, nil
	}
	result.record = returnedRecord

	if l.afterInvoke != nil {
		fenced, err := l.afterInvoke(ctx, result.record)
		if err != nil {
			result.fenceErr = err
			return result, nil
		}
		if fenced {
			result.fenced = true
			return result, nil
		}
	}
	latest, getErr := l.attempts.GetAttempt(ctx, attempt.AttemptID)
	if getErr != nil {
		result.fenceErr = getErr
		return result, nil
	}
	result.record = latest
	if latest.Status == AttemptStatusDone || latest.Status == AttemptStatusFailed {
		if !attemptRemoteStopPending(latest) {
			// A valid runtime completion wins even if the invoke response was
			// lost or acceptance had not yet been recorded.
			return result, nil
		}
		result.fenced = true
		return result, nil
	}
	if latest.Status != AttemptStatusActive || attemptRemoteStopPending(latest) {
		result.fenced = true
		return result, nil
	}
	if result.invokeErr != nil {
		return result, nil
	}
	result.acceptErr = invocations.MarkAttemptAccepted(ctx, attempt.AttemptID, attempt.ClaimID)
	return result, nil
}

func (l *agentcoreLauncher) markInvocationOutstanding(attemptID, claimID string) {
	l.invocationCalls.Store(attemptID, claimID)
}

func (l *agentcoreLauncher) clearInvocationOutstanding(attemptID string) {
	l.invocationCalls.Delete(attemptID)
}

func (l *agentcoreLauncher) invocationOutstanding(record AttemptRecord) bool {
	claim, ok := l.invocationCalls.Load(record.AttemptID)
	return ok && claim == record.ClaimID
}

// hostedInvocationCallContext starts the renewal sidecar for one outstanding
// AWS call. Renewal failures cancel the call context; the returned marker is
// still written after the client returns, and recovery handles a crashed caller.
func (l *agentcoreLauncher) hostedInvocationCallContext(ctx context.Context, store AttemptInvocationCallStore, attemptID, claimID string) (context.Context, func()) {
	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(agentcoreInvokeTimeout / 3)
		defer ticker.Stop()
		for {
			select {
			case <-callCtx.Done():
				return
			case <-ticker.C:
				renewCtx, renewCancel := context.WithTimeout(callCtx, attemptOperationTimeout)
				err := store.RenewAttemptInvocationCall(renewCtx, attemptID, claimID)
				renewCancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	return callCtx, func() {
		cancel()
		<-done
	}
}

// HandleEvent parses one Pipe delivery and dispatches it. No event body, payload
// or credential is logged.
func (d *AgentcoreDispatcher) HandleEvent(ctx context.Context, event json.RawMessage) error {
	drain, err := agentcoreDrainRequested(event)
	if err != nil {
		return err
	}
	if drain {
		return d.DrainAgentcoreAttempts(ctx)
	}
	attemptID, err := ParseAgentcoreDispatcherAttemptID(event)
	if err != nil {
		return err
	}
	return d.DispatchAttempt(ctx, attemptID)
}

// DispatchAttempt reads the outbox row first so abort control identities are
// distinguishable from dispatch attempt identities.
func (d *AgentcoreDispatcher) DispatchAttempt(ctx context.Context, attemptID string) error {
	if d == nil || d.table == nil || d.attempts == nil || d.config.State == nil {
		return fmt.Errorf("the AgentCore dispatcher is not configured")
	}
	if attemptID == "" {
		return fmt.Errorf("the AgentCore pipe event has no attempt identity")
	}
	row, found, err := d.table.get(ctx, d.config.State.Namespace, dynamoRowOutbox+attemptID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the AgentCore outbox intent %s is not present", attemptID)
	}
	intent, err := durableIntentFromRow(row)
	if err != nil {
		return err
	}
	if intent.AttemptID != attemptID {
		return fmt.Errorf("the AgentCore outbox key and intent identity do not match")
	}
	if err := validateDurableIntentNamespace(intent, d.config.State.Namespace); err != nil {
		return err
	}
	if intent.Operation == OutboxOperationDispatch || intent.Operation == OutboxOperationAbort {
		// The stream filter and the direct handler must agree on the indexed
		// backend flags. A document cannot be invoked when its row says it is
		// not an async dispatch/control row.
		for _, name := range []string{"dispatch", "async"} {
			value, ok := row[name].(*types.AttributeValueMemberBOOL)
			if !ok || !value.Value {
				return fmt.Errorf("the AgentCore outbox row %s has an invalid %s index", attemptID, name)
			}
		}
	}
	switch intent.Operation {
	case OutboxOperationDispatch:
		if !intent.Async || !intent.Dispatch {
			return fmt.Errorf("the AgentCore dispatcher refused non-async dispatch %s", attemptID)
		}
		return d.dispatchAgentcoreAttempt(ctx, attemptID, intent, row)
	case OutboxOperationAbort:
		if !intent.Async || !intent.Dispatch {
			return fmt.Errorf("the AgentCore dispatcher refused non-async abort %s", attemptID)
		}
		return d.abortAgentcoreAttempt(ctx, intent, row)
	case OutboxOperationPriority:
		return nil
	default:
		return fmt.Errorf("the AgentCore outbox intent %s has unknown operation %q", attemptID, intent.Operation)
	}
}

func (d *AgentcoreDispatcher) dispatchAgentcoreAttempt(ctx context.Context, attemptID string, intent DispatchIntent, outboxRow map[string]types.AttributeValue) error {
	if !intent.Async || !intent.Dispatch {
		return fmt.Errorf("the AgentCore dispatcher refused non-async dispatch %s", attemptID)
	}
	record, err := d.attempts.GetAttempt(ctx, attemptID)
	if err != nil {
		return err
	}
	drained, err := agentcoreDrainMarkerPresent(ctx, d.table, d.config.State.Namespace)
	if err != nil {
		return err
	}
	if drained {
		return fmt.Errorf("AgentCore dispatch is quiesced for factory destroy; retry after a successful deploy")
	}
	if attemptRemoteStopPending(record) {
		return d.reconcileAgentcoreInvocation(ctx, record, false, nil)
	}
	if record.ItemID != intent.ItemID || !sameAgentcoreDispatchIdentity(record.Dispatch, intent) {
		return fmt.Errorf("the AgentCore attempt and outbox identities do not match for %s", attemptID)
	}
	status := attrStr(outboxRow, "status")
	switch status {
	case OutboxStatusDone, OutboxStatusFailed, OutboxStatusAborted, OutboxStatusRemoved:
		if attemptTerminal(record) {
			return d.reconcileAgentcoreDelivery(ctx, record)
		}
		return d.reconcileAgentcoreInvocation(ctx, record, false, nil)
	case OutboxStatusClaiming, OutboxStatusAborting:
		// Claiming/aborting rows are owned by another delivery. A duplicate is
		// acknowledged without invoking.
		return nil
	case OutboxStatusRunning:
		// Hosted AgentCore invocation is eligible only after the async row has
		// been claimed into its running state, and that exact claim owns both
		// the outbox row and the attempt record.
		if attrStr(outboxRow, "claimId") != record.ClaimID {
			return fmt.Errorf("the AgentCore outbox intent %s has a different claim", attemptID)
		}
	default:
		// Pending and unknown rows are not invocation eligible. Direct callers
		// must not bypass the pipe's running-only filter.
		return fmt.Errorf("the AgentCore outbox intent %s has non-running status %q", attemptID, status)
	}
	if record.Status != AttemptStatusActive {
		if attemptTerminal(record) {
			return d.reconcileAgentcoreDelivery(ctx, record)
		}
		return d.reconcileAgentcoreInvocation(ctx, record, false, nil)
	}
	fenced, err := d.agentcoreAttemptFenced(ctx, record.ItemID)
	if err != nil {
		return err
	}
	if fenced {
		return d.reconcileAgentcoreInvocation(ctx, record, false, nil)
	}
	stateRow, found, err := d.table.get(ctx, d.config.State.Namespace, dynamoRowState+record.ItemID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the AgentCore attempt %s has no current item state", attemptID)
	}
	current, owner, claim, err := decodeStateRow(stateRow, record.ItemID)
	if err != nil {
		return err
	}
	if owner != record.AttemptID || claim != "" && claim != record.ClaimID || current.State != StateRunning {
		// A newer attempt or a backlog transition owns the item. The old row is
		// stale and must not invoke or be failed over a live replacement.
		return nil
	}
	replaced, err := d.agentcoreAttemptReplaced(ctx, record)
	if err != nil {
		return err
	}
	if replaced {
		return nil
	}
	if attemptLeaseExpired(record, d.nowTime()) || attemptInvocationCallExpired(record, d.nowTime()) {
		return d.recoverExpiredAgentcoreAttempt(ctx, record)
	}
	invocation := normalizedAttemptInvocationState(record)
	execution := normalizedAttemptExecutionState(record)
	if invocation != AttemptInvocationClaimed || execution != AttemptExecutionUnclaimed {
		// Accepted and running executions are normal idempotent duplicates.
		// Every other non-claimed state goes through the same reconciliation as
		// a lost claim, including returned/accepted and expired call leases.
		return d.reconcileAgentcoreDelivery(ctx, record)
	}
	item := record.Dispatch.Item.item()
	if record.Dispatch.Launch != nil {
		item = record.Dispatch.Launch.item()
	}
	if item.ID == "" {
		item.ID = record.ItemID
	}
	if d.launcher == nil {
		return fmt.Errorf("the AgentCore invocation client is not configured")
	}
	result, err := d.launcher.invokeDurableAttempt(ctx, item, Attempt{AttemptRecord: record})
	if err != nil {
		return err
	}
	if result.fenceErr != nil {
		return result.fenceErr
	}
	if result.claimErr != nil {
		return fmt.Errorf("claiming the AgentCore invocation for %s: %w", attemptID, result.claimErr)
	}
	if result.fenced || result.invokeErr != nil || result.acceptErr != nil {
		cause := result.invokeErr
		if cause == nil {
			cause = result.acceptErr
		}
		return d.reconcileAgentcoreInvocation(ctx, result.record, result.invokeCalled, cause)
	}
	if !result.won {
		// The winner may have changed the row between our read and conditional
		// claim. Reconcile that fresh record instead of acknowledging an
		// unresolved invocation owned by the other delivery.
		return d.reconcileAgentcoreDelivery(ctx, result.record)
	}
	return nil
}

// reconcileAgentcoreDelivery applies the same outcome decision to an ordinary
// delivery and to a delivery that lost the conditional invocation claim. A
// live accepted/running execution is an idempotent duplicate; an invoking
// unclaimed execution must be reconciled rather than acknowledged and left for
// a later crash to discover.
func (d *AgentcoreDispatcher) reconcileAgentcoreDelivery(ctx context.Context, record AttemptRecord) error {
	// The claim loser and duplicate-delivery paths may both hold stale snapshots.
	// Re-read before deciding that an accepted/running execution is harmless:
	// an abort, removal or exact-session stop may have won in the meantime.
	latest, err := d.attempts.GetAttempt(ctx, record.AttemptID)
	if err != nil {
		return err
	}
	record = latest
	if attemptRemoteStopPending(record) {
		return d.reconcileAgentcoreInvocation(ctx, record, false, nil)
	}
	fenced, err := d.invocationReturnedFence(ctx, record)
	if err != nil {
		return err
	}
	if fenced {
		return d.reconcileAgentcoreInvocation(ctx, record, false, nil)
	}
	if attemptTerminal(record) {
		return d.reconcileTerminalAgentcoreDelivery(ctx, record)
	}
	if attemptLeaseExpired(record, d.nowTime()) || attemptInvocationCallExpired(record, d.nowTime()) {
		return d.recoverExpiredAgentcoreAttempt(ctx, record)
	}
	invocation := normalizedAttemptInvocationState(record)
	execution := normalizedAttemptExecutionState(record)
	if invocation == AttemptInvocationInvoking && execution == AttemptExecutionUnclaimed {
		return d.reconcileAgentcoreInvocation(ctx, record, false, nil)
	}
	return nil
}

func (d *AgentcoreDispatcher) agentcoreAttemptFenced(ctx context.Context, itemID string) (bool, error) {
	for _, kind := range []string{dynamoRowAbort, dynamoRowRemoval} {
		_, found, err := d.table.get(ctx, d.config.State.Namespace, kind+itemID)
		if err != nil {
			return false, err
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

func (d *AgentcoreDispatcher) agentcoreAttemptReplaced(ctx context.Context, record AttemptRecord) (bool, error) {
	rows, err := d.table.queryPrefix(ctx, d.config.State.Namespace, dynamoRowAttempt)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		other, err := d.attempts.decodeAttemptRow(row, attemptRowKey(row))
		if err != nil {
			return false, err
		}
		if other.ItemID == record.ItemID && other.AttemptID != record.AttemptID &&
			(other.Status == AttemptStatusActive || attemptRemoteStopPending(other)) {
			return true, nil
		}
	}
	return false, nil
}

// recoverAttemptFromFactory asks the factory API to perform evidence recovery.
// The production dispatcher has no evidence store or credential provider, so
// it must use the IAM-invoked factory entrypoint. The local branch exists only
// for package fixtures and foreground-style stores which already possess those
// permissions; it does not widen the Lambda role.
func (d *AgentcoreDispatcher) recoverAttemptFromFactory(ctx context.Context, record AttemptRecord) (HostedRecoveryResult, error) {
	if d.recovery != nil && d.recoveryFunctionARN != "" {
		payload, err := json.Marshal(HostedRecoveryEvent{
			AttemptID: record.AttemptID, ClaimID: record.ClaimID, ExpectedRevision: record.Revision,
		})
		if err != nil {
			return HostedRecoveryResult{}, err
		}
		out, err := d.recovery.Invoke(ctx, &awslambda.InvokeInput{
			FunctionName: aws.String(d.recoveryFunctionARN), InvocationType: lambdaTypes.InvocationTypeRequestResponse, Payload: payload,
		})
		if err != nil {
			return HostedRecoveryResult{}, fmt.Errorf("invoking the factory recovery entrypoint: %w", err)
		}
		if out == nil {
			return HostedRecoveryResult{}, fmt.Errorf("the factory recovery entrypoint returned no response")
		}
		if out.FunctionError != nil {
			// Do not forward a function error payload: it can contain AWS or
			// configuration details. A synchronous failure is retryable/DLQ-bound.
			return HostedRecoveryResult{}, fmt.Errorf("the factory recovery entrypoint failed")
		}
		if out.StatusCode != 200 {
			return HostedRecoveryResult{}, fmt.Errorf("the factory recovery entrypoint returned status %d", out.StatusCode)
		}
		result, err := decodeHostedRecoveryResult(out.Payload)
		if err != nil {
			return HostedRecoveryResult{}, err
		}
		if result.AttemptID != record.AttemptID || result.ClaimID != record.ClaimID {
			return HostedRecoveryResult{}, fmt.Errorf("the factory recovery response identity does not match the attempt")
		}
		if result.Terminal && !IsAttemptTerminal(result.Status) || result.Recovered && !result.Terminal {
			return HostedRecoveryResult{}, fmt.Errorf("the factory recovery response has an inconsistent outcome")
		}
		if IsAttemptTerminal(result.Status) && !result.Terminal {
			return HostedRecoveryResult{}, fmt.Errorf("the factory recovery response retains a pending remote stop")
		}
		if err := d.validateHostedRecoveryResult(ctx, record, result); err != nil {
			return HostedRecoveryResult{}, err
		}
		return result, nil
	}
	if d.attempts != nil && d.attempts.credentials != nil {
		state, err := d.localHostedRecoveryState()
		if err != nil {
			return HostedRecoveryResult{}, err
		}
		latest, recovered, err := state.RecoverHostedAttempt(ctx, HostedRecoveryEvent{
			AttemptID: record.AttemptID, ClaimID: record.ClaimID, ExpectedRevision: record.Revision,
		})
		if err != nil {
			return HostedRecoveryResult{}, err
		}
		result := HostedRecoveryResult{
			AttemptID: latest.AttemptID, ClaimID: latest.ClaimID, Revision: latest.Revision,
			Status: latest.Status, Recovered: recovered,
			Terminal: IsAttemptTerminal(latest.Status) && !attemptRemoteStopPending(latest),
		}
		if err := d.validateHostedRecoveryResult(ctx, record, result); err != nil {
			return HostedRecoveryResult{}, err
		}
		return result, nil
	}
	return HostedRecoveryResult{}, fmt.Errorf("the AgentCore factory recovery entrypoint is not configured")
}

func (d *AgentcoreDispatcher) recoverExpiredAgentcoreAttempt(ctx context.Context, record AttemptRecord) error {
	// Evidence recovery precedes failure or remote stop. A transient recovery
	// error is returned to the Pipe; it is never treated as proof that no
	// transcript exists or that a live session may be abandoned.
	recovery, err := d.recoverAttemptFromFactory(ctx, record)
	if err != nil {
		return err
	}
	latest, err := d.attempts.GetAttempt(ctx, record.AttemptID)
	if err != nil {
		return err
	}
	if latest.AttemptID != record.AttemptID || latest.ClaimID != record.ClaimID {
		// Another claim owns the attempt; do not fail or stop its replacement.
		return nil
	}
	if recovery.Terminal {
		if !attemptTerminal(latest) {
			return fmt.Errorf("the factory recovery response is inconsistent with the durable attempt")
		}
		return d.reconcileTerminalAgentcoreDelivery(ctx, latest)
	}
	if attemptTerminal(latest) {
		return nil
	}
	if !attemptLeaseExpired(latest, d.nowTime()) && !attemptInvocationCallExpired(latest, d.nowTime()) {
		return nil
	}
	record = latest
	if !attemptRemoteStopRequired(record) {
		// A claimed/unclaimed attempt never reached the runtime. Fail only the
		// exact expired revision so the item cannot remain active forever or be
		// invoked again by a late delivery.
		err := d.attempts.FailExpiredAttempt(ctx, record.AttemptID, record.ClaimID, fmt.Errorf("the AgentCore attempt claim expired before invocation"))
		if err != nil {
			latest, getErr := d.attempts.GetAttempt(ctx, record.AttemptID)
			if getErr == nil && attemptTerminal(latest) {
				return nil
			}
			return err
		}
		return nil
	}
	if d.launcher == nil {
		return fmt.Errorf("the AgentCore stop client is not configured")
	}
	// stopAttempt persists the abort fence before StopRuntimeSession and commits
	// confirmation only after the exact session has been stopped.
	return d.launcher.stopAttempt(ctx, record, record)
}

func sameAgentcoreDispatchIdentity(left, right DispatchIntent) bool {
	if left.Namespace != right.Namespace || left.ItemID != right.ItemID || left.AttemptID != right.AttemptID ||
		left.Operation != right.Operation || left.Dispatch != right.Dispatch || left.Async != right.Async ||
		left.Step != right.Step || !equalStepIndex(left.StepIndex, right.StepIndex) {
		return false
	}
	return reflect.DeepEqual(normalizeDispatchItemForComparison(left.Item), normalizeDispatchItemForComparison(right.Item)) &&
		reflect.DeepEqual(normalizeDispatchLaunchForComparison(left.Launch), normalizeDispatchLaunchForComparison(right.Launch))
}

func equalStepIndex(left, right *int) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func normalizeDispatchItemForComparison(item DispatchItem) DispatchItem {
	if len(item.Tags) == 0 {
		item.Tags = nil
	}
	return item
}

func normalizeDispatchLaunchForComparison(launch *DispatchItem) *DispatchItem {
	if launch == nil {
		return nil
	}
	copy := normalizeDispatchItemForComparison(*launch)
	return &copy
}

// abortAgentcoreAttempt consumes the async control row written by
// DynamoAttemptStore.AbortAttempt. The target attempt, not an ECS TaskARN, is
// the remote stop identity.
func (d *AgentcoreDispatcher) abortAgentcoreAttempt(ctx context.Context, intent DispatchIntent, controlRow map[string]types.AttributeValue) error {
	if intent.TargetAttemptID == "" {
		return fmt.Errorf("the AgentCore abort intent %s has no target attempt", intent.AttemptID)
	}
	target, err := d.attempts.GetAttempt(ctx, intent.TargetAttemptID)
	if err != nil {
		return err
	}
	if target.ItemID != intent.ItemID || !target.Dispatch.Async || !target.Dispatch.Dispatch || target.Dispatch.Operation != OutboxOperationDispatch {
		return fmt.Errorf("the AgentCore abort target %s is not an async dispatch for item %s", target.AttemptID, intent.ItemID)
	}
	targetRow, found, err := d.table.get(ctx, d.config.State.Namespace, dynamoRowOutbox+target.AttemptID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the AgentCore abort target outbox row %s is not present", target.AttemptID)
	}
	targetIntent, err := durableIntentFromRow(targetRow)
	if err != nil {
		return err
	}
	if targetIntent.AttemptID != target.AttemptID || targetIntent.ItemID != target.ItemID || !sameAgentcoreDispatchIdentity(target.Dispatch, targetIntent) {
		return fmt.Errorf("the AgentCore abort target identities do not match")
	}
	if err := validateDurableIntentNamespace(targetIntent, d.config.State.Namespace); err != nil {
		return err
	}
	controlStatus := attrStr(controlRow, "status")
	if controlStatus != OutboxStatusPending && controlStatus != OutboxStatusDone {
		return fmt.Errorf("the AgentCore abort control row %s has status %q", intent.AttemptID, controlStatus)
	}
	if controlStatus == OutboxStatusDone {
		// A late duplicate is inert after the marker and control have been
		// removed by the first successful reconciliation.
		return nil
	}
	markerRow, markerFound, err := d.table.get(ctx, d.config.State.Namespace, dynamoRowAbort+target.ItemID)
	if err != nil {
		return err
	}
	if !markerFound || !durableAbortMarkerMatches(markerRow, intent) {
		return fmt.Errorf("the AgentCore abort marker for %s does not match control %s", target.ItemID, intent.AttemptID)
	}
	if err := d.reconcileAgentcoreInvocation(ctx, target, false, nil); err != nil {
		return err
	}
	if err := d.finishAgentcoreAbort(ctx, intent, controlRow); err != nil {
		return err
	}
	// Abort returns the item to backlog. It never admits the next workflow step;
	// only a successful completion chains, and an explicit retry admits work.
	return nil
}

func (d *AgentcoreDispatcher) finishAgentcoreAbort(ctx context.Context, intent DispatchIntent, controlRow map[string]types.AttributeValue) error {
	markerRow, markerFound, err := d.table.get(ctx, d.config.State.Namespace, dynamoRowAbort+intent.ItemID)
	if err != nil {
		return err
	}
	if markerFound && !durableAbortMarkerMatches(markerRow, intent) {
		return fmt.Errorf("the AgentCore abort marker does not match control intent %s", intent.AttemptID)
	}
	markerGuard := durableAbortMarkerGuard(dynamoRowAbort+intent.ItemID, markerRow, markerFound, intent)
	tx, ok := d.table.(dynamoTransactor)
	if !ok {
		return fmt.Errorf("the AgentCore dispatcher requires DynamoDB transactions")
	}
	if attrStr(controlRow, "status") == OutboxStatusDone {
		if !markerFound {
			return nil
		}
		// A prior transaction may have committed the control while its response
		// was lost. Remove only the matching residual marker; never consume a
		// marker for a different request.
		if err := tx.transact(ctx, d.config.State.Namespace, []durableWrite{markerGuard, durableRemovalGuard(intent.ItemID)}); err != nil {
			_, found, getErr := d.table.get(ctx, d.config.State.Namespace, dynamoRowAbort+intent.ItemID)
			if getErr == nil && !found {
				return nil
			}
			return durableConditionalConflict(err)
		}
		return nil
	}
	attrs, err := durableIntentRow(intent, OutboxStatusDone)
	if err != nil {
		return err
	}
	attrs["updatedAt"] = sAttr(d.nowTime().UTC().Format(time.RFC3339Nano))
	controlWrite := durableWrite{
		kind: dynamoRowOutbox + intent.AttemptID, attrs: attrs,
		condition: "#s = :pending", names: map[string]string{"#s": "status"},
		values: map[string]types.AttributeValue{":pending": sAttr(OutboxStatusPending)},
	}
	if err := tx.transact(ctx, d.config.State.Namespace, []durableWrite{controlWrite, markerGuard, durableRemovalGuard(intent.ItemID)}); err != nil {
		latest, _, getErr := d.table.get(ctx, d.config.State.Namespace, dynamoRowOutbox+intent.AttemptID)
		if getErr == nil && attrStr(latest, "status") == OutboxStatusDone {
			return nil
		}
		return durableConditionalConflict(err)
	}
	return nil
}

// ParseAgentcoreDispatcherAttemptID accepts a direct projected object and the
// common EventBridge Pipe/DynamoDB Stream wrappers. Only attempt identity is
// extracted; item documents and credentials are never used as invocation input.
func ParseAgentcoreDispatcherAttemptID(event json.RawMessage) (string, error) {
	var value any
	decoder := json.NewDecoder(strings.NewReader(string(event)))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return "", fmt.Errorf("parsing the AgentCore pipe event: %v", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return "", fmt.Errorf("parsing the AgentCore pipe event: trailing JSON")
	}
	ids := map[string]struct{}{}
	var walk func(any, int) error
	walk = func(value any, depth int) error {
		if depth > 12 {
			return fmt.Errorf("the AgentCore pipe event is nested too deeply")
		}
		switch value := value.(type) {
		case []any:
			for _, child := range value {
				if err := walk(child, depth+1); err != nil {
					return err
				}
			}
		case map[string]any:
			for key, child := range value {
				switch key {
				case "attemptId", "attemptID", "attempt_id":
					if id, ok := agentcoreAttemptIDValue(child); ok {
						ids[id] = struct{}{}
					}
				case "k", "key":
					if id, ok := agentcoreAttemptIDFromKey(child); ok {
						ids[id] = struct{}{}
					}
				case "id":
					if id, ok := agentcoreAttemptIDValue(child); ok && strings.HasPrefix(id, "att_") {
						ids[id] = struct{}{}
					}
				}
				if err := walk(child, depth+1); err != nil {
					return err
				}
			}
		case string:
			trimmed := strings.TrimSpace(value)
			if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
				var embedded any
				if json.Unmarshal([]byte(trimmed), &embedded) == nil {
					return walk(embedded, depth+1)
				}
			}
		}
		return nil
	}
	if err := walk(value, 0); err != nil {
		return "", err
	}
	if len(ids) == 0 {
		return "", fmt.Errorf("the AgentCore pipe event has no attempt id")
	}
	if len(ids) != 1 {
		return "", fmt.Errorf("the AgentCore pipe event names multiple attempt ids")
	}
	for id := range ids {
		return id, nil
	}
	return "", fmt.Errorf("the AgentCore pipe event has no attempt id")
}

func agentcoreAttemptIDValue(value any) (string, bool) {
	switch value := value.(type) {
	case string:
		return normalizeAgentcoreAttemptID(value)
	case map[string]any:
		if raw, ok := value["S"].(string); ok {
			return normalizeAgentcoreAttemptID(raw)
		}
	}
	return "", false
}

func agentcoreAttemptIDFromKey(value any) (string, bool) {
	id, ok := agentcoreAttemptIDValue(value)
	if !ok {
		return "", false
	}
	for _, prefix := range []string{dynamoRowOutbox, dynamoRowAttempt} {
		if strings.HasPrefix(id, prefix) {
			return normalizeAgentcoreAttemptID(strings.TrimPrefix(id, prefix))
		}
	}
	return normalizeAgentcoreAttemptID(id)
}

func normalizeAgentcoreAttemptID(raw string) (string, bool) {
	id := strings.TrimSpace(raw)
	for _, prefix := range []string{dynamoRowOutbox, dynamoRowAttempt} {
		id = strings.TrimPrefix(id, prefix)
	}
	if id == "" || !strings.HasPrefix(id, "att_") || len(id) > 256 || strings.ContainsAny(id, "/\\\r\n\t ") {
		return "", false
	}
	return id, true
}
