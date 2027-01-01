package factory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
)

// attemptRecordRow serialises the durable attempt identity and its completion
// verifier. The document is authoritative; the indexed attributes let the API
// and recovery code find an attempt without scanning every row.
func attemptRecordRow(record AttemptRecord) (map[string]types.AttributeValue, error) {
	doc, err := json.Marshal(record)
	if err != nil {
		return nil, fmt.Errorf("encoding attempt %s: %v", record.AttemptID, err)
	}
	attrs := map[string]types.AttributeValue{
		"id": sAttr(record.ItemID), "itemId": sAttr(record.ItemID),
		"attemptId": sAttr(record.AttemptID), "claimId": sAttr(record.ClaimID),
		"namespace": sAttr(record.Namespace), "status": sAttr(record.Status),
		"doc": sAttr(string(doc)), "createdAt": sAttr(record.CreatedAt),
		"updatedAt": sAttr(record.UpdatedAt), "revision": nAttr(record.Revision),
	}
	if record.InvocationState != "" {
		attrs["invocationState"] = sAttr(record.InvocationState)
	}
	if record.InvocationCallState != "" {
		attrs["invocationCallState"] = sAttr(record.InvocationCallState)
	}
	if record.InvocationCallStartedAt != "" {
		attrs["invocationCallStartedAt"] = sAttr(record.InvocationCallStartedAt)
	}
	if record.InvocationCallExpiresAt != "" {
		attrs["invocationCallExpiresAt"] = sAttr(record.InvocationCallExpiresAt)
	}
	if record.InvocationCallReturnedAt != "" {
		attrs["invocationCallReturnedAt"] = sAttr(record.InvocationCallReturnedAt)
	}
	if record.InvocationCallOutcome != "" {
		attrs["invocationCallOutcome"] = sAttr(record.InvocationCallOutcome)
	}
	if record.ExecutionState != "" {
		attrs["executionState"] = sAttr(record.ExecutionState)
	}
	if record.StartKey != "" {
		attrs["startKey"] = sAttr(record.StartKey)
	}
	if record.RemoteStopState != "" {
		attrs["remoteStopState"] = sAttr(record.RemoteStopState)
	}
	if record.ClaimExpiresAt != "" {
		attrs["claimExpiresAt"] = sAttr(record.ClaimExpiresAt)
	}
	if record.CredentialHash != "" {
		attrs["credentialHash"] = sAttr(record.CredentialHash)
	}
	if record.CredentialRef != "" {
		attrs["credentialRef"] = sAttr(record.CredentialRef)
	}
	if record.CredentialVersion != "" {
		attrs["credentialVersion"] = sAttr(record.CredentialVersion)
	}
	if record.LogKey != "" {
		attrs["logKey"] = sAttr(record.LogKey)
	}
	if record.LogLocation != "" {
		attrs["logLocation"] = sAttr(record.LogLocation)
	}
	if record.CompletionKey != "" {
		attrs["completionKey"] = sAttr(record.CompletionKey)
	}
	if record.CompletionHash != "" {
		attrs["completionHash"] = sAttr(record.CompletionHash)
	}
	return attrs, nil
}

// attemptStringIndex reads an indexed string without conflating a missing or
// wrongly typed attribute with an empty legacy value. Callers use presence as
// part of the identity check: an index cannot silently disappear or change
// type between a read and a conditional write.
func attemptStringIndex(row map[string]types.AttributeValue, name string, required bool) (string, error) {
	value, present := row[name]
	if !present {
		if required {
			return "", fmt.Errorf("the attempt row is missing the %s index", name)
		}
		return "", nil
	}
	text, ok := value.(*types.AttributeValueMemberS)
	if !ok {
		return "", fmt.Errorf("the attempt row %s index has the wrong type", name)
	}
	return text.Value, nil
}

func attemptRowKey(row map[string]types.AttributeValue) string {
	if key := attrStr(row, "k"); key != "" {
		return key
	}
	if id := attrStr(row, "attemptId"); id != "" {
		return dynamoRowAttempt + id
	}
	return ""
}

// attemptRecordFromRowKey binds a decoded document to the exact table key that
// was requested. The row's optional k attribute is checked as well; a row read
// through a prefix query cannot be allowed to masquerade as another attempt.
func attemptRecordFromRowKey(row map[string]types.AttributeValue, requestedKey string) (AttemptRecord, error) {
	var record AttemptRecord
	if keyValue, present := row["k"]; present {
		key, ok := keyValue.(*types.AttributeValueMemberS)
		if !ok {
			return record, fmt.Errorf("the attempt row key has the wrong type")
		}
		if requestedKey != "" && key.Value != requestedKey {
			return record, fmt.Errorf("the attempt row key %q does not match requested key %q", key.Value, requestedKey)
		}
		if requestedKey == "" {
			requestedKey = key.Value
		}
	}
	if !strings.HasPrefix(requestedKey, dynamoRowAttempt) && requestedKey != "" {
		return record, fmt.Errorf("the attempt row key %q is not an attempt key", requestedKey)
	}
	keyAttemptID := strings.TrimPrefix(requestedKey, dynamoRowAttempt)

	doc, err := attemptStringIndex(row, "doc", true)
	if err != nil || doc == "" {
		if err == nil {
			err = fmt.Errorf("the attempt row has no record document")
		}
		return record, err
	}
	if err := json.Unmarshal([]byte(doc), &record); err != nil {
		return record, fmt.Errorf("the attempt row is not a record: %v", err)
	}

	attemptIndex, err := attemptStringIndex(row, "attemptId", true)
	if err != nil {
		return record, err
	}
	if attemptIndex == "" || record.AttemptID == "" || record.AttemptID != attemptIndex || keyAttemptID != "" && record.AttemptID != keyAttemptID {
		return record, fmt.Errorf("the attempt row key, index and document identity do not match")
	}
	itemIndex, itemErr := attemptStringIndex(row, "itemId", false)
	if itemErr != nil {
		return record, itemErr
	}
	idIndex, idErr := attemptStringIndex(row, "id", false)
	if idErr != nil {
		return record, idErr
	}
	if itemIndex == "" && idIndex == "" || record.ItemID == "" || itemIndex != "" && record.ItemID != itemIndex || idIndex != "" && record.ItemID != idIndex {
		return record, fmt.Errorf("the attempt row item identity does not match its document")
	}
	claimIndex, err := attemptStringIndex(row, "claimId", true)
	if err != nil {
		return record, err
	}
	if claimIndex == "" || record.ClaimID == "" || record.ClaimID != claimIndex {
		return record, fmt.Errorf("the attempt row claim identity does not match its document")
	}
	statusIndex, err := attemptStringIndex(row, "status", true)
	if err != nil {
		return record, err
	}
	if statusIndex == "" || record.Status == "" || record.Status != statusIndex {
		return record, fmt.Errorf("the attempt row status does not match its document")
	}

	// Every indexed scalar emitted by attemptRecordRow is compared with the
	// document. If a non-empty document field has no index, the row is corrupt
	// rather than an invitation to reconstruct identity from a partial row.
	for _, field := range []struct {
		name     string
		document string
	}{
		{"namespace", record.Namespace},
		{"createdAt", record.CreatedAt},
		{"updatedAt", record.UpdatedAt},
		{"invocationState", record.InvocationState},
		{"invocationCallState", record.InvocationCallState},
		{"invocationCallStartedAt", record.InvocationCallStartedAt},
		{"invocationCallExpiresAt", record.InvocationCallExpiresAt},
		{"invocationCallReturnedAt", record.InvocationCallReturnedAt},
		{"invocationCallOutcome", record.InvocationCallOutcome},
		{"executionState", record.ExecutionState},
		{"startKey", record.StartKey},
		{"remoteStopState", record.RemoteStopState},
		{"claimExpiresAt", record.ClaimExpiresAt},
		{"credentialHash", record.CredentialHash},
		{"credentialRef", record.CredentialRef},
		{"credentialVersion", record.CredentialVersion},
		{"logKey", record.LogKey},
		{"logLocation", record.LogLocation},
		{"completionKey", record.CompletionKey},
		{"completionHash", record.CompletionHash},
	} {
		indexed, present := row[field.name]
		if !present {
			// startKey is a delivery fence, not an optimization: without its
			// index a running row cannot prove which delivery won. Legacy
			// document-only claim expiry, invocation state and credential version
			// remain readable; aborted rows may also carry remote-stop state only
			// in the document.
			// The next write backfills these indexes. Other missing indexes fail
			// closed rather than reconstructing identity.
			legacyDocumentOnly := field.name == "claimExpiresAt" || field.name == "invocationState" ||
				field.name == "credentialVersion" ||
				(field.name == "remoteStopState" && record.Status == AttemptStatusAborted)
			if field.document != "" && !legacyDocumentOnly {
				return record, fmt.Errorf("the attempt row is missing the %s index", field.name)
			}
			continue
		}
		text, ok := indexed.(*types.AttributeValueMemberS)
		if !ok {
			return record, fmt.Errorf("the attempt row %s index has the wrong type", field.name)
		}
		if text.Value != field.document {
			return record, fmt.Errorf("the attempt row %s does not match its document", field.name)
		}
	}
	if revision, present := row["revision"]; present {
		number, ok := revision.(*types.AttributeValueMemberN)
		if !ok {
			return record, fmt.Errorf("the attempt row revision index has the wrong type")
		}
		value, parseErr := strconv.ParseInt(number.Value, 10, 64)
		if parseErr != nil || value != record.Revision {
			return record, fmt.Errorf("the attempt row revision does not match its document")
		}
	} else if record.Revision != 0 {
		return record, fmt.Errorf("the attempt row is missing the revision index")
	}

	if record.Dispatch.AttemptID != "" && record.Dispatch.AttemptID != record.AttemptID ||
		record.Dispatch.ItemID != "" && record.Dispatch.ItemID != record.ItemID ||
		record.Dispatch.Item.ID != "" && record.Dispatch.Item.ID != record.ItemID ||
		record.Dispatch.Namespace != "" && record.Namespace != "" && record.Dispatch.Namespace != record.Namespace ||
		record.Dispatch.Launch != nil && record.Dispatch.Launch.ID != "" && record.Dispatch.Launch.ID != record.ItemID {
		return record, fmt.Errorf("the attempt row dispatch identity does not match its document")
	}
	if record.State.AttemptID != "" && record.State.AttemptID != record.AttemptID ||
		record.State.ClaimID != "" && record.State.ClaimID != record.ClaimID {
		return record, fmt.Errorf("the attempt row state identity does not match its document")
	}
	if record.Completion != nil {
		if record.Completion.AttemptID != "" && record.Completion.AttemptID != record.AttemptID ||
			record.Completion.ClaimID != "" && record.Completion.ClaimID != record.ClaimID ||
			record.Completion.Claim != "" && record.Completion.Claim != record.ClaimID {
			return record, fmt.Errorf("the attempt row completion identity does not match its document")
		}
	}

	if err := validateAttemptLifecycleRecord(record); err != nil {
		return record, err
	}
	return record, nil
}

func attemptRecordFromRow(row map[string]types.AttributeValue) (AttemptRecord, error) {
	return attemptRecordFromRowKey(row, attemptRowKey(row))
}

func (s *DynamoAttemptStore) decodeAttemptRow(row map[string]types.AttributeValue, requestedKey string) (AttemptRecord, error) {
	record, err := attemptRecordFromRowKey(row, requestedKey)
	if err != nil {
		return record, err
	}
	if record.Namespace != s.ns {
		return AttemptRecord{}, fmt.Errorf("the attempt row namespace %q does not match %q", record.Namespace, s.ns)
	}
	return record, nil
}

// DynamoAttemptStore implements asynchronous attempts on the same table and
// namespace as the shared factory state. All state transitions are conditional
// DynamoDB transactions; the runtime only ever sees the HTTP completion API.
type DynamoAttemptStore struct {
	tbl       dynamoTable
	ns        string
	objects   logObjectStore
	workflows map[string][]WorkflowStep

	workflowResolver WorkflowResolver
	contextResolver  ContextResolver
	defaultWorkflow  string

	now           func() time.Time
	attemptID     func() (string, error)
	newCredential func() (string, string, error)
	credentials   AttemptCredentialProvider

	workspaceBucket    string
	workspacePrefix    string
	workspaceConfigErr error

	logBucket    string
	logPrefix    string
	logConfigErr error

	trustedLocalLogRoot    string
	trustedLocalLogRootErr error
}

func NewDynamoAttemptStore(tbl dynamoTable, ns string, objects logObjectStore, workflows map[string][]WorkflowStep) *DynamoAttemptStore {
	return &DynamoAttemptStore{
		tbl: tbl, ns: ns, objects: objects, workflows: workflows,
		now: durableClock, attemptID: newDurableAttemptID, newCredential: newAttemptCredential,
	}
}

func (s *DynamoAttemptStore) WithWorkflows(workflows map[string][]WorkflowStep) *DynamoAttemptStore {
	s.workflows = workflows
	return s
}

func (s *DynamoAttemptStore) WithContextResolver(resolver ContextResolver) *DynamoAttemptStore {
	s.contextResolver = resolver
	return s
}

// WithAttemptCredentialProvider supplies the deployment secret reference used
// to derive each attempt's bearer credential. It is required for DynamoDB
// admission; an unset provider fails before any durable claim is written.
func (s *DynamoAttemptStore) WithAttemptCredentialProvider(provider AttemptCredentialProvider) *DynamoAttemptStore {
	s.credentials = provider
	return s
}

// WithWorkspaceConfig pins the only bucket and prefix from which a custom
// runtime may promote an immutable staged snapshot. It is intentionally not a
// general workspace-store interface: other backends retain their fixed-key
// contract, while custom attempts use this attempt-scoped promotion path.
func (s *DynamoAttemptStore) WithWorkspaceConfig(bucket, prefix string) *DynamoAttemptStore {
	s.workspaceBucket = bucket
	if err := validateFactoryS3Bucket(bucket); err != nil {
		s.workspaceConfigErr = err
		return s
	}
	normalized, err := normalizeFactoryS3Prefix(prefix, "workspaces")
	s.workspacePrefix = normalized
	s.workspaceConfigErr = err
	return s
}

// WithLogConfig pins the exact bucket and prefix from which runtime evidence
// may be read. It is separate from the workspace promotion destination.
func (s *DynamoAttemptStore) WithLogConfig(bucket, prefix string) *DynamoAttemptStore {
	s.logBucket = bucket
	s.logConfigErr = nil
	if err := validateFactoryS3Bucket(bucket); err != nil {
		s.logConfigErr = err
		return s
	}
	normalized := ""
	var err error
	if prefix != "" {
		normalized, err = normalizeFactoryS3Prefix(prefix, "")
	}
	s.logPrefix = normalized
	s.logConfigErr = err
	return s
}

// WithTrustedLocalAttemptLogRoot explicitly opts a legacy embedder into
// reading local files below root. Runtime completion and recovery evidence
// still use the S3-only boundary above.
func (s *DynamoAttemptStore) WithTrustedLocalAttemptLogRoot(root string) *DynamoAttemptStore {
	s.trustedLocalLogRoot = root
	s.trustedLocalLogRootErr = nil
	if root != "" {
		if _, err := filepath.Abs(root); err != nil {
			s.trustedLocalLogRootErr = err
		}
	}
	return s
}

func (s *DynamoAttemptStore) validateWorkspaceLocation(record AttemptRecord, location string) error {
	if s.workspaceConfigErr != nil {
		return s.workspaceConfigErr
	}
	if location == "" {
		return nil
	}
	if s.workspaceBucket == "" {
		return fmt.Errorf("the attempt has no configured workspace promotion bucket")
	}
	prefix := s.workspacePrefix
	if prefix == "" {
		prefix = "workspaces"
	}
	key, err := factoryLocationKey(location, s.workspaceBucket, prefix)
	if err != nil {
		return fmt.Errorf("the staged workspace location %q is invalid: %v", location, err)
	}
	relative := "staging/" + url.PathEscape(record.ItemID) + "/" +
		url.PathEscape(record.AttemptID) + "/" + url.PathEscape(record.ClaimID) + ".tar.gz"
	expected, err := joinFactoryS3Key(prefix, relative)
	if err != nil {
		return fmt.Errorf("the attempt has an unsafe immutable staging identity: %v", err)
	}
	if key != expected {
		return fmt.Errorf("the staged workspace location %q is not the attempt's immutable staging object", location)
	}
	return nil
}

// validateAttemptLogLocation validates runtime evidence before any durable
// state is changed. Only S3 URIs are accepted, and an explicitly configured
// log destination confines both the bucket and prefix.
func (s *DynamoAttemptStore) validateAttemptLogLocation(location string) error {
	if location == "" {
		return nil
	}
	if err := validateRuntimeAttemptLogLocation(location); err != nil {
		return err
	}
	if s.logConfigErr != nil {
		return s.logConfigErr
	}
	if s.logBucket != "" {
		_, err := factoryLocationKey(location, s.logBucket, s.logPrefix)
		return err
	}
	if s.objects == nil {
		return fmt.Errorf("the attempt log location %q requires a configured object store", location)
	}
	validator, ok := s.objects.(interface{ validateLocation(string) error })
	if !ok {
		return fmt.Errorf("the durable attempt log store cannot validate exact location %q", location)
	}
	return validator.validateLocation(location)
}

// validateAttemptRequestLogLocation is the factory-admission counterpart to
// the runtime evidence boundary. A legacy local path is accepted only when an
// embedder explicitly configured its trusted root; completion and recovery
// never use this relaxed path.
func (s *DynamoAttemptStore) validateAttemptRequestLogLocation(location string) error {
	if location == "" || strings.HasPrefix(location, "s3://") {
		return s.validateAttemptLogLocation(location)
	}
	if s.trustedLocalLogRootErr != nil {
		return s.trustedLocalLogRootErr
	}
	_, err := trustedLocalAttemptLogPath(s.trustedLocalLogRoot, location)
	return err
}

// readAttemptLogLocation reads an exact S3 object. It never falls back to the
// original relative key or to a local file when an exact object is missing.
func (s *DynamoAttemptStore) readAttemptLogLocation(ctx context.Context, location string) (string, bool, error) {
	if location == "" {
		return "", false, nil
	}
	if err := s.validateAttemptLogLocation(location); err != nil {
		return "", false, err
	}
	if s.objects == nil {
		return "", false, fmt.Errorf("the attempt log location %q requires a configured object store", location)
	}
	objects, ok := s.objects.(logLocationObjectStore)
	if !ok {
		return "", false, fmt.Errorf("the durable attempt log store cannot read exact location %q", location)
	}
	return objects.fetchLocation(ctx, location)
}

// readTrustedAttemptLogLocation is reserved for legacy records read through
// the explicitly configured local root. It is not used for completion or
// recovery evidence, which call readAttemptLogLocation instead.
func (s *DynamoAttemptStore) readTrustedAttemptLogLocation(ctx context.Context, location string) (string, bool, error) {
	if location == "" {
		return "", false, nil
	}
	if strings.HasPrefix(location, "s3://") {
		return s.readAttemptLogLocation(ctx, location)
	}
	if s.trustedLocalLogRootErr != nil {
		return "", false, s.trustedLocalLogRootErr
	}
	path, err := trustedLocalAttemptLogPath(s.trustedLocalLogRoot, location)
	if err != nil {
		return "", false, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	return string(data), true, nil
}

func (s *DynamoAttemptStore) timestamp() string {
	return s.now().UTC().Format(time.RFC3339Nano)
}

func (s *DynamoAttemptStore) transactor() (dynamoTransactor, error) {
	tx, ok := s.tbl.(dynamoTransactor)
	if !ok {
		return nil, fmt.Errorf("asynchronous factory attempts require DynamoDB transactions")
	}
	return tx, nil
}

func (s *DynamoAttemptStore) attemptForSession(ctx context.Context, itemID, sessionID string) (AttemptRecord, bool, error) {
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowAttempt)
	if err != nil {
		return AttemptRecord{}, false, err
	}
	var found AttemptRecord
	foundAny := false
	for _, row := range rows {
		record, err := s.decodeAttemptRow(row, attemptRowKey(row))
		if err != nil {
			return AttemptRecord{}, false, err
		}
		if record.ItemID != itemID || record.SessionID != sessionID {
			continue
		}
		if foundAny {
			return AttemptRecord{}, false, &errConflict{msg: fmt.Sprintf("item %q has multiple attempts for session %q", itemID, sessionID)}
		}
		found, foundAny = record, true
	}
	return found, foundAny, nil
}

func (s *DynamoAttemptStore) checkAttemptReplayOwnership(ctx context.Context, itemID string, existing AttemptRecord, current ItemState, hasState bool, stateRow map[string]types.AttributeValue) error {
	if !hasState {
		return &errConflict{msg: fmt.Sprintf("item %q's state row is missing while attempt %s is active", itemID, existing.AttemptID)}
	}
	current, currentAttempt, currentClaim, err := decodeStateRow(stateRow, itemID)
	if err != nil {
		return err
	}
	if currentAttempt != existing.AttemptID || currentClaim != "" && currentClaim != existing.ClaimID || current.State != StateRunning {
		return &errConflict{msg: fmt.Sprintf("item %q no longer belongs to active attempt %s", itemID, existing.AttemptID)}
	}
	fenced, err := s.attemptFenced(ctx, itemID)
	if err != nil {
		return err
	}
	if fenced {
		return &errConflict{msg: fmt.Sprintf("item %q has an abort or removal fence", itemID)}
	}
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowAttempt)
	if err != nil {
		return err
	}
	for _, row := range rows {
		record, err := s.decodeAttemptRow(row, attemptRowKey(row))
		if err != nil {
			return err
		}
		if record.ItemID == itemID && (record.Status == AttemptStatusActive || attemptRemoteStopPending(record)) && record.AttemptID != existing.AttemptID {
			return &errConflict{msg: fmt.Sprintf("item %q is still running under attempt %s", itemID, record.AttemptID)}
		}
	}
	return nil
}

// BeginAttempt commits the complete attempt (including claim, session and
// credential verifier), running item state and running async outbox intent in
// one transaction. Hosted Add/EnsureBacklog can include the authored item row
// and Retry can include its backlog transition in that same transaction. No
// runtime invocation is made until the transaction has committed.
func (s *DynamoAttemptStore) BeginAttempt(ctx context.Context, req AttemptRequest) (Attempt, error) {
	if req.Item.ID == "" {
		return Attempt{}, &errInvalid{msg: "an asynchronous attempt needs an item id"}
	}
	normalizeAttemptRequestAuthoredModel(&req)
	if req.HostedAdmission {
		if req.FactoryAPIURL == "" {
			return Attempt{}, &errInvalid{msg: "hosted AgentCore admission needs a factory API URL"}
		}
		if err := validateAgentcoreFactoryAPIURL(req.FactoryAPIURL); err != nil {
			return Attempt{}, &errInvalid{msg: fmt.Sprintf("hosted AgentCore admission has an invalid factory API URL: %v", err)}
		}
	}
	if s.workspaceConfigErr != nil {
		return Attempt{}, &errInvalid{msg: s.workspaceConfigErr.Error()}
	}
	if req.HostedAdmission {
		if err := s.checkAgentcoreDrainAdmission(ctx); err != nil {
			return Attempt{}, err
		}
	}
	if req.LogKey != "" {
		if err := validateFactoryS3Key(req.LogKey); err != nil {
			return Attempt{}, &errInvalid{msg: fmt.Sprintf("the attempt log key is unsafe: %v", err)}
		}
	}
	if err := s.validateAttemptRequestLogLocation(req.LogLocation); err != nil {
		return Attempt{}, &errInvalid{msg: fmt.Sprintf("the attempt log location is not allowed: %v", err)}
	}
	tx, err := s.transactor()
	if err != nil {
		return Attempt{}, err
	}
	workflows := req.Workflows
	if workflows == nil {
		workflows = s.workflows
	}
	contextResolver := req.ContextResolver
	if contextResolver == nil {
		contextResolver = s.contextResolver
	}
	ds := NewDynamoDurableState(s.tbl, s.ns, s.objects, DurableStateOptions{
		Workflows: workflows, WorkflowResolver: s.workflowResolver, ContextResolver: contextResolver, DefaultWorkflow: s.defaultWorkflow,
	})
	ds.now = s.now
	ds.attemptID = s.attemptID

	stateRow, hasState, err := s.tbl.get(ctx, s.ns, dynamoRowState+req.Item.ID)
	if err != nil {
		return Attempt{}, err
	}
	var current ItemState
	if hasState {
		decoded, _, _, decodeErr := decodeStateRow(stateRow, req.Item.ID)
		if decodeErr != nil {
			return Attempt{}, fmt.Errorf("reading the item record for %q: %v", req.Item.ID, decodeErr)
		}
		current = decoded
	}
	if req.Retry {
		if !hasState || current.State != StateFailed {
			return Attempt{}, &errConflict{msg: fmt.Sprintf("item %q is not failed and cannot be retried through attempt admission", req.Item.ID)}
		}
		if req.RetryState == nil {
			return Attempt{}, &errInvalid{msg: "retrying an attempt needs its backlog state"}
		}
		current = cloneItemState(*req.RetryState)
		if current.State != StateBacklog {
			return Attempt{}, &errInvalid{msg: "retry attempt admission requires a backlog state"}
		}
	} else if hasState && (current.State == StateDone || current.State == StateFailed) {
		return Attempt{}, &errConflict{msg: fmt.Sprintf("item %q is already %s and cannot be dispatched", req.Item.ID, current.State)}
	}

	launch := req.Launch
	if launch.ID == "" {
		launch = req.Item
	}
	if req.Item.Workflow == "" && launch.Workflow == "" && s.defaultWorkflow != "" {
		launch.Workflow = s.defaultWorkflow
	}
	// Item remains the authored backlog snapshot. Launch may carry an
	// inherited workflow and the effective step, so use that effective name
	// only to resolve the workflow; never write it back into Item.
	workflowItem := req.Item
	workflowItem.Context = nil
	if launch.Context != nil {
		workflowItem.Context = launch.Context
	}
	if workflowItem.Workflow == "" && launch.Workflow != "" {
		workflowItem.Workflow = launch.Workflow
	}
	step := req.Step
	stepIndex := req.StepIndex
	var launchPointer *DispatchItem
	if workflowItem.Workflow != "" {
		canonicalLaunch, canonicalStep, canonicalIndex, _, err := ds.durableWorkflowLaunch(workflowItem, statePointer(current, hasState))
		if err != nil {
			return Attempt{}, err
		}
		if canonicalLaunch.ID == "" || canonicalIndex < 0 {
			return Attempt{}, &errConflict{msg: fmt.Sprintf("item %q has no pending workflow step", req.Item.ID)}
		}
		if step != "" && step != canonicalStep || stepIndex != canonicalIndex && req.Step != "" {
			return Attempt{}, &errConflict{msg: fmt.Sprintf("item %q attempt names a stale workflow step", req.Item.ID)}
		}
		canonical := canonicalLaunch.item()
		// The canonical step owns instructions, tags and workflow identity. An
		// explicitly effective launch may still carry the factory's model
		// override (including a default-workflow launch), which is carried
		// separately from the authored item row.
		if req.HostedAdmission && launch.Model != "" {
			canonical.Model = launch.Model
		}
		launch = canonical
		step = canonicalStep
		stepIndex = canonicalIndex
		launchDispatch := dispatchItemFromItem(launch)
		launchPointer = &launchDispatch
	} else {
		step = ""
		stepIndex = -1
		if launch.ID != "" && launch.ID != req.Item.ID {
			return Attempt{}, &errInvalid{msg: fmt.Sprintf("launch item %q does not match authored item %q", launch.ID, req.Item.ID)}
		}
		if launch.Workflow != "" && launch.Workflow != req.Item.Workflow {
			return Attempt{}, &errInvalid{msg: fmt.Sprintf("launch workflow %q does not match authored item %q", workflowrepo.SafeReferenceForError(launch.Workflow), workflowrepo.SafeReferenceForError(req.Item.Workflow))}
		}
		// Keep the authored item as the stale-intent fence. The effective
		// launch (including an AgentCore model override) is carried separately
		// and is never substituted for the authored row.
		launchDispatch := dispatchItemFromItem(launch)
		launchPointer = &launchDispatch
	}

	if req.SessionID != "" {
		existing, found, err := s.attemptForSession(ctx, req.Item.ID, req.SessionID)
		if err != nil {
			return Attempt{}, err
		}
		if found {
			if !sameAttemptAdmission(existing, req, launch, step, stepIndex) {
				return Attempt{}, &errConflict{msg: fmt.Sprintf("session %q was already used for different work on item %q", req.SessionID, req.Item.ID)}
			}
			if existing.Status != AttemptStatusActive {
				return Attempt{}, &errConflict{msg: fmt.Sprintf("attempt %s for session %q is already %s", existing.AttemptID, req.SessionID, existing.Status)}
			}
			if err := s.checkAttemptReplayOwnership(ctx, req.Item.ID, existing, current, hasState, stateRow); err != nil {
				return Attempt{}, err
			}
			if existing.CredentialHash == "" {
				return Attempt{}, fmt.Errorf("attempt %s has no stored credential verifier; redeploy or drain it before reuse", existing.AttemptID)
			}
			credential, credentialRef, credentialVersion, err := s.credentialForAttempt(ctx, existing.AttemptID, existing.CredentialHash, existing.CredentialRef, existing.CredentialVersion)
			if err != nil {
				return Attempt{}, err
			}
			if existing.CredentialVersion == "" && credentialVersion != "" {
				if err := s.backfillAttemptCredentialVersion(ctx, existing, credentialVersion); err != nil {
					return Attempt{}, fmt.Errorf("backfilling the attempt credential version: %v", err)
				}
			}
			existing.CredentialRef = credentialRef
			existing.CredentialVersion = credentialVersion
			return Attempt{AttemptRecord: existing, Credential: credential, Reused: true}, nil
		}
	}

	intent, err := ds.newIntent(req.Item, OutboxOperationDispatch, "", statePointer(current, hasState), launchPointer)
	if err != nil {
		return Attempt{}, err
	}
	intent = withAuthoredModel(intent, *req.AuthoredModel)
	intent.Async = true
	intent.Step = step
	if step != "" {
		intent.StepIndex = &stepIndex
	}
	now := intent.CreatedAt
	if req.SessionID == "" {
		req.SessionID, err = newAgentcoreSessionID()
		if err != nil {
			return Attempt{}, err
		}
	}
	credential, credentialRef, credentialVersion, err := s.credentialForAttempt(ctx, intent.AttemptID, "", "", "")
	if err != nil {
		return Attempt{}, err
	}
	hash := attemptCredentialHash(credential)
	logKey := req.LogKey
	if logKey == "" {
		// The Runtime V2 scaffold writes one transcript per attempt under the
		// configured log prefix. logObjectStore already carries that prefix, so
		// the durable key is relative to it.
		logKey = "attempts/" + url.PathEscape(intent.AttemptID) + "/transcript.json"
	}
	record := AttemptRecord{
		Version: 1, Namespace: s.ns, ItemID: req.Item.ID, AttemptID: intent.AttemptID,
		SessionID: req.SessionID, Step: step, Dispatch: intent,
		Status: AttemptStatusActive, Revision: 1, InvocationState: AttemptInvocationClaimed,
		ExecutionState: AttemptExecutionUnclaimed,
		ClaimExpiresAt: s.now().Add(AttemptClaimLease).UTC().Format(time.RFC3339Nano),
		CredentialHash: hash, CredentialRef: credentialRef, CredentialVersion: credentialVersion,
		FactoryAPIURL: req.FactoryAPIURL, LogKey: logKey, LogLocation: req.LogLocation,
		CreatedAt: now, UpdatedAt: now,
	}
	if step != "" {
		record.StepIndex = &stepIndex
	}
	// A pending remote stop is an admission fence even if its item state row
	// has already returned to backlog. The abort marker is the primary fence;
	// this secondary check also protects callers that retry admission directly.
	pending, err := s.PendingAttemptStops(ctx)
	if err != nil {
		return Attempt{}, err
	}
	for _, previous := range pending {
		if previous.ItemID == req.Item.ID && previous.AttemptID != record.AttemptID {
			return Attempt{}, &errConflict{msg: fmt.Sprintf("item %q is waiting for attempt %s to confirm its remote stop", req.Item.ID, previous.AttemptID)}
		}
	}
	// There is no pending-row transaction before this one. The running
	// outbox intent, item record, claim and attempt record commit together,
	// so a stream consumer can never observe an async intent that Fargate
	// could start before the custom runtime has been invoked.
	spec := fargateLaunchSpec{
		ItemID: req.Item.ID, AttemptID: intent.AttemptID, SessionID: req.SessionID,
		AttemptRecord: &record, CreateIntent: true, Context: launch.Context,
	}
	if req.Retry {
		spec.retryState = req.RetryState
		spec.retryFromFailed = true
	}
	if req.CreateItem || req.ClearRemoval {
		if !req.CreateItem {
			return Attempt{}, &errInvalid{msg: "clearing a removal tombstone requires creating the authored item"}
		}
		_, itemFound, err := s.tbl.get(ctx, s.ns, dynamoRowItem+req.Item.ID)
		if err != nil {
			return Attempt{}, err
		}
		if itemFound {
			return Attempt{}, &errConflict{msg: fmt.Sprintf("the durable backlog already carries an item with id %q", req.Item.ID)}
		}
		removalRow, removalFound, err := s.tbl.get(ctx, s.ns, dynamoRowRemoval+req.Item.ID)
		if err != nil {
			return Attempt{}, err
		}
		if removalFound && !req.ClearRemoval {
			return Attempt{}, &errConflict{msg: fmt.Sprintf("item %q has a removal tombstone; explicit re-add is required", req.Item.ID)}
		}
		itemWrite := durableWrite{
			kind:  dynamoRowItem + req.Item.ID,
			attrs: durableItemAttrs(fileItemFromItem(req.Item), req.ItemPosition, now),
		}
		condition, names, values := durablePutIfAbsent()
		itemWrite.condition, itemWrite.names, itemWrite.values = condition, names, values
		spec.additionalWrites = append(spec.additionalWrites, itemWrite)
		var removalWrite durableWrite
		if removalFound {
			removalWrite = durableDeleteWrite(dynamoRowRemoval+req.Item.ID, removalRow, true)
		} else {
			removalWrite = durableRemovalAbsentDelete(req.Item.ID)
		}
		spec.removalWrite = &removalWrite
	}
	if req.HostedAdmission {
		spec.additionalWrites = append(spec.additionalWrites, durableAgentcoreDrainAbsentGuard())
	}
	run, err := beginHostedFargateRunWithDefault(ctx, tx, s.tbl, s.ns, intent, spec, workflows, s.defaultWorkflow, contextResolver)
	if err != nil {
		return Attempt{}, err
	}
	record.ClaimID = run.claimID
	record.State = run.state
	record.UpdatedAt = now
	return Attempt{AttemptRecord: record, Credential: credential}, nil
}

// cleanupPending removes only a pending row that this begin did not claim. If
// another recovery claimed it first, the condition fails and the row is left
// alone; this is what makes a lost response safe to retry.
func (s *DynamoAttemptStore) cleanupPending(ctx context.Context, tx dynamoTransactor, attemptID string) error {
	write := durableWrite{
		delete: true, kind: dynamoRowOutbox + attemptID,
		condition: "#s = :pending", names: map[string]string{"#s": "status"},
		values: map[string]types.AttributeValue{":pending": sAttr(OutboxStatusPending)},
	}
	if err := tx.transact(ctx, s.ns, []durableWrite{write}); err != nil {
		return durableConditionalConflict(err)
	}
	return nil
}

func (s *DynamoAttemptStore) beginFailure(ctx context.Context, tx dynamoTransactor, attemptID string, cause error) error {
	if cleanupErr := s.cleanupPending(ctx, tx, attemptID); cleanupErr != nil {
		return errors.Join(cause, cleanupErr)
	}
	return cause
}

func (s *DynamoAttemptStore) GetAttempt(ctx context.Context, id string) (AttemptRecord, error) {
	row, found, err := s.tbl.get(ctx, s.ns, dynamoRowAttempt+id)
	if err != nil {
		return AttemptRecord{}, err
	}
	if !found {
		return AttemptRecord{}, &errMissing{msg: fmt.Sprintf("the factory carries no attempt with id %q", id)}
	}
	return s.decodeAttemptRow(row, dynamoRowAttempt+id)
}

func (s *DynamoAttemptStore) ValidateAttemptCredential(ctx context.Context, id, credential string) error {
	record, err := s.GetAttempt(ctx, id)
	if err != nil {
		return err
	}
	if !attemptCredentialMatches(record.CredentialHash, credential) {
		return &errUnauthorized{msg: "missing or invalid attempt-scoped credential"}
	}
	return nil
}

// credentialForAttempt resolves a credential without ever pairing a stored
// hash with a different secret value. Versioned providers pin the exact
// version; legacy providers are accepted only when their current credential
// still matches the stored hash (and they cannot supply a version).
func (s *DynamoAttemptStore) credentialForAttempt(ctx context.Context, attemptID, expectedHash, expectedRef, expectedVersion string) (string, string, string, error) {
	if s.credentials == nil {
		return "", "", "", fmt.Errorf("the asynchronous attempt credential provider is not configured; run `spinloop factory deploy` and restart the factory")
	}
	if provider, ok := s.credentials.(AttemptVersionedCredentialProvider); ok {
		credential, secretRef, version, err := provider.CredentialForVersion(ctx, attemptID, expectedVersion)
		if err != nil {
			return "", "", "", fmt.Errorf("providing the attempt credential: %v", err)
		}
		if credential == "" || secretRef == "" || version == "" {
			return "", "", "", fmt.Errorf("the attempt credential provider returned an incomplete versioned credential")
		}
		if expectedVersion != "" && version != expectedVersion {
			return "", "", "", fmt.Errorf("the attempt credential provider returned secret version %q, not pinned version %q", version, expectedVersion)
		}
		if expectedHash != "" && !attemptCredentialMatches(expectedHash, credential) {
			return "", "", "", fmt.Errorf("the attempt credential does not match the stored hash for secret version %q; redeploy or rotate with a drain before reusing this attempt", version)
		}
		if expectedRef != "" && secretRef != expectedRef {
			return "", "", "", fmt.Errorf("the attempt credential reference does not match the recorded deployment")
		}
		return credential, secretRef, version, nil
	}
	if expectedVersion != "" {
		return "", "", "", fmt.Errorf("the attempt credential provider cannot read pinned secret version %q; redeploy with versioned credentials", expectedVersion)
	}
	credential, secretRef, err := s.credentials.Credential(ctx, attemptID)
	if err != nil {
		return "", "", "", fmt.Errorf("providing the attempt credential: %v", err)
	}
	if credential == "" || secretRef == "" {
		return "", "", "", fmt.Errorf("the attempt credential provider returned an incomplete credential")
	}
	if expectedHash != "" && !attemptCredentialMatches(expectedHash, credential) {
		return "", "", "", fmt.Errorf("the attempt credential does not match the stored hash; the deployment secret may have rotated, so this attempt cannot be safely reused")
	}
	if expectedRef != "" && secretRef != expectedRef {
		return "", "", "", fmt.Errorf("the attempt credential reference does not match the recorded deployment")
	}
	return credential, secretRef, "", nil
}

// backfillAttemptCredentialVersion records a version only after the exact
// credential has been proven to match the stored hash. The write is conditional
// on the same row generation and on the version index still being absent or empty, so a
// concurrent writer or rotation cannot make the backfill authoritative for a
// different credential.
func (s *DynamoAttemptStore) backfillAttemptCredentialVersion(ctx context.Context, record AttemptRecord, version string) error {
	if record.CredentialVersion != "" || version == "" {
		return nil
	}
	next := record
	next.CredentialVersion = version
	attrs, err := attemptRecordRow(next)
	if err != nil {
		return err
	}
	tx, err := s.transactor()
	if err != nil {
		return err
	}
	updatedCondition := "#updatedAt = :updated"
	if record.UpdatedAt == "" {
		// Legacy rows may have either no updatedAt index or an explicitly empty
		// one. Pin that exact shape rather than rejecting the backfill merely
		// because the attribute is present but empty.
		updatedCondition = "(attribute_not_exists(#updatedAt) OR #updatedAt = :updated)"
	}
	write := durableWrite{
		kind: dynamoRowAttempt + record.AttemptID, attrs: attrs,
		condition: "#claim = :claim AND " + updatedCondition + " AND (attribute_not_exists(#revision) OR #revision = :revision) AND (attribute_not_exists(#credentialVersion) OR #credentialVersion = :empty)",
		names: map[string]string{
			"#claim": "claimId", "#updatedAt": "updatedAt", "#revision": "revision", "#credentialVersion": "credentialVersion",
		},
		values: map[string]types.AttributeValue{
			":claim": sAttr(record.ClaimID), ":updated": sAttr(record.UpdatedAt), ":revision": nAttr(record.Revision), ":empty": sAttr(""),
		},
	}
	if err := tx.transact(ctx, s.ns, []durableWrite{write}); err != nil {
		readCtx, cancel := attemptOperationContext(ctx)
		defer cancel()
		latest, getErr := s.GetAttempt(readCtx, record.AttemptID)
		if getErr == nil && latest.CredentialVersion == version && latest.CredentialHash == record.CredentialHash {
			return nil
		}
		return durableConditionalConflict(err)
	}
	return nil
}

func (s *DynamoAttemptStore) updateInvocation(ctx context.Context, id, claimID, state, credential string, authenticate bool, expectedState ...string) error {
	record, err := s.GetAttempt(ctx, id)
	if err != nil {
		return err
	}
	if authenticate && !attemptCredentialMatches(record.CredentialHash, credential) {
		return &errUnauthorized{msg: "missing or invalid attempt-scoped credential"}
	}
	if claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", id)}
	}
	if record.Status != AttemptStatusActive {
		if IsAttemptTerminal(record.Status) {
			return &errConflict{msg: fmt.Sprintf("attempt %s is already %s", id, record.Status)}
		}
		return &errConflict{msg: fmt.Sprintf("attempt %s has unknown status %q", id, record.Status)}
	}
	fenced, err := s.attemptFenced(ctx, record.ItemID)
	if err != nil {
		return err
	}
	if fenced {
		return &errConflict{msg: fmt.Sprintf("attempt %s is fenced by an abort or removal", id)}
	}
	stateRow, current, err := s.attemptStateOwnership(ctx, record)
	if err != nil {
		return err
	}
	if record.ClaimExpiresAt != "" {
		expiry, err := time.Parse(time.RFC3339Nano, record.ClaimExpiresAt)
		if err != nil || !s.now().Before(expiry) {
			return &errConflict{msg: fmt.Sprintf("attempt %s claim has expired", id)}
		}
	}
	if state == "" {
		state = record.InvocationState
	}
	if state == "" {
		state = AttemptInvocationClaimed
	}
	stateRank := map[string]int{AttemptInvocationClaimed: 0, AttemptInvocationInvoking: 1, AttemptInvocationAccepted: 2}
	currentState := record.InvocationState
	if currentState == "" {
		currentState = AttemptInvocationClaimed
	}
	if len(expectedState) > 0 && currentState != expectedState[0] {
		return &errConflict{msg: fmt.Sprintf("attempt %s invocation state is %s, not %s", id, currentState, expectedState[0])}
	}
	currentRank, currentKnown := stateRank[currentState]
	nextRank, nextKnown := stateRank[state]
	if !currentKnown || !nextKnown || nextRank < currentRank {
		return &errConflict{msg: fmt.Sprintf("attempt %s invocation state cannot move backwards", id)}
	}
	previousUpdatedAt := record.UpdatedAt
	previousRevision := record.Revision
	record.Revision = previousRevision + 1
	record.InvocationState = state
	record.ClaimExpiresAt = s.now().Add(AttemptClaimLease).UTC().Format(time.RFC3339Nano)
	record.UpdatedAt = s.timestamp()
	attrs, err := attemptRecordRow(record)
	if err != nil {
		return err
	}
	tx, err := s.transactor()
	if err != nil {
		return err
	}
	write := durableWrite{
		kind: dynamoRowAttempt + id, attrs: attrs,
		condition: "#s = :active AND #claim = :claim",
		names:     map[string]string{"#s": "status", "#claim": "claimId"},
		values: map[string]types.AttributeValue{
			":active": sAttr(AttemptStatusActive), ":claim": sAttr(record.ClaimID),
		},
	}
	if previousUpdatedAt != "" {
		write.condition += " AND #updated = :updated"
		write.names["#updated"] = "updatedAt"
		write.values[":updated"] = sAttr(previousUpdatedAt)
	}
	// The revision is the optimistic-concurrency token. The attribute_not_exists
	// branch admits pre-revision rows once; after the first writer commits, a
	// stale writer cannot pass with the same coarse timestamp.
	write.condition += " AND (attribute_not_exists(#revision) OR #revision = :revision)"
	write.names["#revision"] = "revision"
	write.values[":revision"] = nAttr(previousRevision)
	if len(expectedState) > 0 {
		// Legacy rows may keep invocationState only in the document. A newer
		// top-level value still fails this expected-state condition.
		write.condition += " AND (attribute_not_exists(#invocation) OR #invocation = :expectedInvocation)"
		write.names["#invocation"] = "invocationState"
		write.values[":expectedInvocation"] = sAttr(expectedState[0])
	}
	stateCheck, err := stateOwnershipCheck(stateRow, current, record)
	if err != nil {
		return err
	}
	if err := tx.transact(ctx, s.ns, []durableWrite{write, stateCheck, durableAbortAbsentGuard(record.ItemID), durableRemovalGuard(record.ItemID)}); err != nil {
		return durableConditionalConflict(err)
	}
	return nil
}

func (s *DynamoAttemptStore) attemptStateOwnership(ctx context.Context, record AttemptRecord) (map[string]types.AttributeValue, ItemState, error) {
	stateRow, found, err := s.tbl.get(ctx, s.ns, dynamoRowState+record.ItemID)
	if err != nil {
		return nil, ItemState{}, err
	}
	if !found {
		return nil, ItemState{}, &errConflict{msg: fmt.Sprintf("attempt %s item %s has no current state row", record.AttemptID, record.ItemID)}
	}
	current, owner, claim, err := decodeStateRow(stateRow, record.ItemID)
	if err != nil {
		return nil, ItemState{}, fmt.Errorf("reading the item record for %q: %v", record.ItemID, err)
	}
	if owner != record.AttemptID || current.State != StateRunning || claim != "" && claim != record.ClaimID {
		return nil, ItemState{}, &errConflict{msg: fmt.Sprintf("attempt %s no longer owns item %s", record.AttemptID, record.ItemID)}
	}
	return stateRow, current, nil
}

func (s *DynamoAttemptStore) checkAttemptItemOwnership(ctx context.Context, record AttemptRecord) error {
	_, _, err := s.attemptStateOwnership(ctx, record)
	return err
}

// stateOwnershipCheck is a ConditionCheck, not another write. It pins the
// exact state row version and both observed ownership fields while the attempt
// row transition commits, so an ownership swap between read and transaction
// cannot renew or accept a stale claim.
func stateOwnershipCheck(row map[string]types.AttributeValue, current ItemState, record AttemptRecord) (durableWrite, error) {
	_, owner, claim, err := decodeStateRow(row, record.ItemID)
	if err != nil {
		return durableWrite{}, err
	}
	if owner != record.AttemptID || claim != "" && claim != record.ClaimID {
		return durableWrite{}, &errConflict{msg: fmt.Sprintf("attempt %s state ownership changed", record.AttemptID)}
	}
	condition, names, values := stateRowExactCondition(row, owner, claim)
	return durableWrite{check: true, kind: dynamoRowState + record.ItemID, condition: condition, names: names, values: values}, nil
}

// attemptFenced reports whether an item-level abort or removal fence stands.
// The transaction also checks both rows, so a fence cannot appear between the
// read and the conditional attempt write.
func (s *DynamoAttemptStore) attemptFenced(ctx context.Context, itemID string) (bool, error) {
	for _, kind := range []string{dynamoRowAbort, dynamoRowRemoval} {
		_, found, err := s.tbl.get(ctx, s.ns, kind+itemID)
		if err != nil {
			return false, err
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// transitionDynamoAttempt performs the new invocation/execution transitions
// with the same revision fence as heartbeat updates. A conditional conflict is
// resolved by rereading: another winner, completion, abort, or removal becomes
// a no-start; a heartbeat-only revision change retries while still eligible.
// A mutation returning false denotes an idempotent replay and returns the
// original decision without writing or renewing the claim.
func (s *DynamoAttemptStore) transitionDynamoAttempt(
	ctx context.Context, id, claimID, sessionID string,
	eligible func(AttemptRecord, time.Time) (bool, error),
	mutate func(*AttemptRecord) bool,
) (AttemptStartResult, error) {
	const maxAttempts = 3
	for attempt := 0; attempt < maxAttempts; attempt++ {
		record, err := s.GetAttempt(ctx, id)
		if err != nil {
			return AttemptStartResult{}, err
		}
		if claimID == "" || claimID != record.ClaimID {
			return AttemptStartResult{}, &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", id)}
		}
		if sessionID != "" && record.SessionID != sessionID {
			return AttemptStartResult{}, &errConflict{msg: fmt.Sprintf("attempt %s session does not match", id)}
		}
		if record.Status != AttemptStatusActive {
			if IsAttemptTerminal(record.Status) {
				return AttemptStartResult{Record: record}, nil
			}
			return AttemptStartResult{}, &errConflict{msg: fmt.Sprintf("attempt %s has unknown status %q", id, record.Status)}
		}
		// An abort or removal fence is a successful no-start decision even if
		// the item row was already removed or moved to backlog. Check the fence
		// before item ownership so a stale row cannot turn that decision into a
		// 409 or renew the old claim.
		fenced, err := s.attemptFenced(ctx, record.ItemID)
		if err != nil {
			return AttemptStartResult{}, err
		}
		if fenced {
			return AttemptStartResult{Record: record}, nil
		}
		stateRow, current, err := s.attemptStateOwnership(ctx, record)
		if err != nil {
			return AttemptStartResult{}, err
		}
		now := s.now()
		allowed, err := eligible(record, now)
		if err != nil {
			return AttemptStartResult{}, err
		}
		if !allowed {
			return AttemptStartResult{Record: record}, nil
		}

		next := record
		if !mutate(&next) {
			return AttemptStartResult{Started: true, Record: record}, nil
		}
		next.Revision++
		next.ClaimExpiresAt = now.Add(AttemptClaimLease).UTC().Format(time.RFC3339Nano)
		next.UpdatedAt = now.UTC().Format(time.RFC3339Nano)
		attrs, err := attemptRecordRow(next)
		if err != nil {
			return AttemptStartResult{}, err
		}
		previousUpdatedAt := record.UpdatedAt
		previousRevision := record.Revision
		write := durableWrite{
			kind: dynamoRowAttempt + id, attrs: attrs,
			condition: "#s = :active AND #claim = :claim",
			names:     map[string]string{"#s": "status", "#claim": "claimId"},
			values: map[string]types.AttributeValue{
				":active": sAttr(AttemptStatusActive), ":claim": sAttr(record.ClaimID),
			},
		}
		if previousUpdatedAt != "" {
			write.condition += " AND #updated = :updated"
			write.names["#updated"] = "updatedAt"
			write.values[":updated"] = sAttr(previousUpdatedAt)
		}
		// Revision is the optimistic-concurrency token. Together with the
		// active/claim condition it fences completion and abort writes too.
		write.condition += " AND (attribute_not_exists(#revision) OR #revision = :revision)"
		write.names["#revision"] = "revision"
		write.values[":revision"] = nAttr(previousRevision)
		if record.ClaimExpiresAt != "" {
			// Eligibility and the write use one decision timestamp. Pin the
			// observed expiry so a stale read cannot renew an already-expired
			// claim after a heartbeat or another writer changed it.
			write.condition += " AND #claimExpiry = :claimExpiry"
			write.names["#claimExpiry"] = "claimExpiresAt"
			write.values[":claimExpiry"] = sAttr(record.ClaimExpiresAt)
		}
		tx, err := s.transactor()
		if err != nil {
			return AttemptStartResult{}, err
		}
		stateCheck, checkErr := stateOwnershipCheck(stateRow, current, record)
		if checkErr != nil {
			return AttemptStartResult{}, checkErr
		}
		err = tx.transact(ctx, s.ns, []durableWrite{
			write, stateCheck, durableAbortAbsentGuard(record.ItemID), durableRemovalGuard(record.ItemID),
		})
		if err == nil {
			return AttemptStartResult{Started: true, Record: next}, nil
		}
		var conflict *errConflict
		if !isConditionalTransactionError(err) && !errors.As(err, &conflict) {
			return AttemptStartResult{}, err
		}
		// A conditional failure is not proof of a lost race. The next read
		// distinguishes another winner/fence from a heartbeat-only revision.
	}
	return AttemptStartResult{}, &errConflict{msg: fmt.Sprintf("attempt %s changed repeatedly during its durable transition", id)}
}

func (s *DynamoAttemptStore) TryMarkAttemptInvoking(ctx context.Context, id, claimID string) (bool, error) {
	result, err := s.transitionDynamoAttempt(ctx, id, claimID, "", func(record AttemptRecord, now time.Time) (bool, error) {
		execution := normalizedAttemptExecutionState(record)
		if execution == AttemptExecutionRunning {
			return false, nil
		}
		if execution != AttemptExecutionUnclaimed {
			return false, &errConflict{msg: fmt.Sprintf("attempt %s has unknown execution state %q", id, execution)}
		}
		if attemptLeaseExpired(record, now) {
			return false, nil
		}
		invocation := normalizedAttemptInvocationState(record)
		if !validAttemptInvocationState(invocation) {
			return false, &errConflict{msg: fmt.Sprintf("attempt %s has unknown invocation state %q", id, invocation)}
		}
		return invocation == AttemptInvocationClaimed, nil
	}, func(record *AttemptRecord) bool {
		record.InvocationState = AttemptInvocationInvoking
		return true
	})
	return result.Started, err
}

// MarkAttemptInvoking retains the original signature for embedders and older
// tests, but has the same single-winner semantics as TryMarkAttemptInvoking.
func (s *DynamoAttemptStore) MarkAttemptInvoking(ctx context.Context, id, claimID string) error {
	won, err := s.TryMarkAttemptInvoking(ctx, id, claimID)
	if err != nil {
		return err
	}
	if !won {
		return &errConflict{msg: fmt.Sprintf("attempt %s invocation was already claimed or is no longer active", id)}
	}
	return nil
}

func (s *DynamoAttemptStore) StartAttempt(ctx context.Context, id, claimID, sessionID string) (AttemptStartResult, error) {
	return s.startAttempt(ctx, id, claimID, sessionID, "")
}

func (s *DynamoAttemptStore) StartAttemptWithIdempotencyKey(ctx context.Context, id, claimID, sessionID, key string) (AttemptStartResult, error) {
	if key == "" {
		return AttemptStartResult{}, &errInvalid{msg: "attempt start requires an idempotency key"}
	}
	return s.startAttempt(ctx, id, claimID, sessionID, key)
}

func (s *DynamoAttemptStore) startAttempt(ctx context.Context, id, claimID, sessionID, key string) (AttemptStartResult, error) {
	if sessionID == "" {
		return AttemptStartResult{}, &errInvalid{msg: "attempt start requires a session identity"}
	}
	return s.transitionDynamoAttempt(ctx, id, claimID, sessionID, func(record AttemptRecord, now time.Time) (bool, error) {
		// Expiry precedes the running/start-key replay fast path. A lost
		// response must never renew an expired lease.
		if attemptLeaseExpired(record, now) {
			return false, nil
		}
		execution := normalizedAttemptExecutionState(record)
		deliveryKey := key
		if deliveryKey == "" {
			deliveryKey = legacyAttemptStartKey(record)
		}
		if execution == AttemptExecutionRunning {
			// The same keyed delivery may recover its original decision after
			// a lost response. Legacy calls report a duplicate without
			// renewing the lease because they cannot prove delivery identity.
			if key == "" {
				return false, nil
			}
			return record.StartKey == deliveryKey, nil
		}
		if execution != AttemptExecutionUnclaimed {
			return false, &errConflict{msg: fmt.Sprintf("attempt %s has unknown execution state %q", id, execution)}
		}
		invocation := normalizedAttemptInvocationState(record)
		if !validAttemptInvocationState(invocation) {
			return false, &errConflict{msg: fmt.Sprintf("attempt %s has unknown invocation state %q", id, invocation)}
		}
		return invocation == AttemptInvocationInvoking || invocation == AttemptInvocationAccepted, nil
	}, func(record *AttemptRecord) bool {
		if key != "" && normalizedAttemptExecutionState(*record) == AttemptExecutionRunning && record.StartKey == key {
			return false
		}
		record.ExecutionState = AttemptExecutionRunning
		deliveryKey := key
		if deliveryKey == "" {
			deliveryKey = legacyAttemptStartKey(*record)
		}
		record.StartKey = deliveryKey
		return true
	})
}

func (s *DynamoAttemptStore) MarkAttemptAccepted(ctx context.Context, id, claimID string) error {
	record, err := s.GetAttempt(ctx, id)
	if err != nil {
		return err
	}
	if claimID == "" || claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", id)}
	}
	if record.Status != AttemptStatusActive {
		return &errConflict{msg: fmt.Sprintf("attempt %s is already %s", id, record.Status)}
	}
	fenced, err := s.attemptFenced(ctx, record.ItemID)
	if err != nil {
		return err
	}
	if fenced {
		return &errConflict{msg: fmt.Sprintf("attempt %s is fenced by an abort or removal", id)}
	}
	if err := s.checkAttemptItemOwnership(ctx, record); err != nil {
		return err
	}
	state := normalizedAttemptInvocationState(record)
	if state == AttemptInvocationAccepted {
		return nil
	}
	if state != AttemptInvocationInvoking {
		return &errConflict{msg: fmt.Sprintf("attempt %s cannot be accepted from %s", id, state)}
	}
	err = s.updateInvocation(ctx, id, claimID, AttemptInvocationAccepted, "", false, AttemptInvocationInvoking)
	if err != nil {
		latest, getErr := s.GetAttempt(ctx, id)
		if getErr == nil && normalizedAttemptInvocationState(latest) == AttemptInvocationAccepted {
			if latest.Status != AttemptStatusActive {
				return &errConflict{msg: fmt.Sprintf("attempt %s is already %s", id, latest.Status)}
			}
			if latest.ClaimID != claimID {
				return &errConflict{msg: fmt.Sprintf("attempt %s claim changed during acceptance", id)}
			}
			// An idempotent acceptance is still a durable transition decision:
			// recheck the fences and current item owner before acknowledging it.
			fenced, fenceErr := s.attemptFenced(ctx, latest.ItemID)
			if fenceErr != nil {
				return fenceErr
			}
			if fenced {
				return &errConflict{msg: fmt.Sprintf("attempt %s is fenced by an abort or removal", id)}
			}
			if ownershipErr := s.checkAttemptItemOwnership(ctx, latest); ownershipErr != nil {
				return ownershipErr
			}
			return nil
		}
	}
	return err
}

func (s *DynamoAttemptStore) HeartbeatAttempt(ctx context.Context, id, claimID, credential string) error {
	record, err := s.GetAttempt(ctx, id)
	if err != nil {
		return err
	}
	if claimID == "" || claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", id)}
	}
	return s.updateInvocation(ctx, id, claimID, record.InvocationState, credential, true)
}

func attemptReplacementLater(candidateCreated, candidateUpdated, currentCreated, currentUpdated string) bool {
	if candidateCreated != currentCreated {
		candidate, candidateErr := time.Parse(time.RFC3339Nano, candidateCreated)
		current, currentErr := time.Parse(time.RFC3339Nano, currentCreated)
		if candidateErr == nil && currentErr == nil {
			return candidate.After(current)
		}
		return candidateCreated > currentCreated
	}
	if candidateUpdated != currentUpdated {
		candidate, candidateErr := time.Parse(time.RFC3339Nano, candidateUpdated)
		current, currentErr := time.Parse(time.RFC3339Nano, currentUpdated)
		if candidateErr == nil && currentErr == nil {
			return candidate.After(current)
		}
		return candidateUpdated > currentUpdated
	}
	// Equal or missing timestamps cannot establish that a terminal row is
	// older. Fail closed rather than acknowledging a replay behind it.
	return true
}

func (s *DynamoAttemptStore) replacementAttemptExists(ctx context.Context, record AttemptRecord) (bool, error) {
	// Attempt rows are authoritative even when a replacement's state or
	// outbox row is missing. Terminal and aborted replacements count too;
	// only rows proven to predate this attempt are ignored.
	attemptRows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowAttempt)
	if err != nil {
		return false, err
	}
	for _, row := range attemptRows {
		other, err := s.decodeAttemptRow(row, attemptRowKey(row))
		if err != nil {
			return false, err
		}
		if other.ItemID != record.ItemID || other.AttemptID == record.AttemptID {
			continue
		}
		if other.Status == AttemptStatusActive || attemptRemoteStopPending(other) || !IsAttemptTerminal(other.Status) ||
			attemptReplacementLater(other.CreatedAt, other.UpdatedAt, record.CreatedAt, record.UpdatedAt) {
			return true, nil
		}
	}
	stateRow, found, err := s.tbl.get(ctx, s.ns, dynamoRowState+record.ItemID)
	if err != nil {
		return false, err
	}
	if found {
		_, currentAttempt, _, err := decodeStateRow(stateRow, record.ItemID)
		if err != nil {
			return false, fmt.Errorf("reading the item record for %q: %v", record.ItemID, err)
		}
		if currentAttempt != "" && currentAttempt != record.AttemptID {
			return true, nil
		}
	}
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowOutbox)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		intent, err := durableIntentFromRow(row)
		if err != nil {
			return false, err
		}
		if intent.ItemID != record.ItemID || intent.Operation != OutboxOperationDispatch || !intent.Dispatch {
			// Priority and abort-control intents are not replacement attempts.
			continue
		}
		attemptID := intent.AttemptID
		if attemptID == "" || attemptID == record.AttemptID {
			continue
		}
		statusValue, present := row["status"]
		status, ok := statusValue.(*types.AttributeValueMemberS)
		if !present || !ok || status.Value == "" {
			return false, fmt.Errorf("the outbox row for attempt %s has a missing or invalid status", attemptID)
		}
		switch status.Value {
		case OutboxStatusPending, OutboxStatusRunning, OutboxStatusClaiming, OutboxStatusAborting:
			return true, nil
		case OutboxStatusDone, OutboxStatusFailed, OutboxStatusAborted, OutboxStatusRemoved:
			if attemptReplacementLater(intent.CreatedAt, attrStr(row, "updatedAt"), record.CreatedAt, record.UpdatedAt) {
				return true, nil
			}
		default:
			return false, fmt.Errorf("the outbox row for attempt %s has unknown status %q", attemptID, status.Value)
		}
	}
	return false, nil
}

func (s *DynamoAttemptStore) CompleteAttempt(ctx context.Context, id, credential string, completion AttemptCompletion) (AttemptRecord, error) {
	return s.complete(ctx, id, credential, completion, true)
}

func (s *DynamoAttemptStore) CompleteAttemptWithIdempotencyKey(ctx context.Context, id, credential string, completion AttemptCompletion, key string) (AttemptRecord, error) {
	if key == "" {
		return AttemptRecord{}, &errInvalid{msg: "attempt completion requires an idempotency key"}
	}
	return s.completeWithOptions(ctx, id, credential, completion, true, attemptCompletionOptions{completionKey: key, completionKeyRequired: true})
}

func (s *DynamoAttemptStore) FailAttempt(ctx context.Context, id, claimID string, runErr error) error {
	if runErr == nil {
		runErr = errors.New("the runtime dispatch failed")
	}
	_, err := s.complete(ctx, id, "", AttemptCompletion{
		ClaimID: claimID, Status: AttemptStatusFailed, Error: runErr.Error(),
	}, false)
	return err
}

// FailAttemptIfClaimed conditionally fences a pre-invocation failure. The
// revision condition is part of the completion transaction, so a concurrent
// invocation winner cannot be failed by the loser.
func (s *DynamoAttemptStore) FailAttemptIfClaimed(ctx context.Context, id, claimID string, expectedRevision int64, runErr error) error {
	record, err := s.GetAttempt(ctx, id)
	if err != nil {
		return err
	}
	if claimID != record.ClaimID || record.Revision != expectedRevision || normalizedAttemptInvocationState(record) != AttemptInvocationClaimed || normalizedAttemptExecutionState(record) != AttemptExecutionUnclaimed {
		return &errConflict{msg: fmt.Sprintf("attempt %s changed before the pre-invocation fence", id)}
	}
	if record.Status != AttemptStatusActive && record.Status != AttemptStatusFailed {
		return &errConflict{msg: fmt.Sprintf("attempt %s changed before the pre-invocation fence", id)}
	}
	if runErr == nil {
		runErr = errors.New("the runtime dispatch failed")
	}
	revision := record.Revision
	_, err = s.completeWithOptions(ctx, id, "", AttemptCompletion{
		ClaimID: claimID, Status: AttemptStatusFailed, Error: runErr.Error(),
	}, false, attemptCompletionOptions{expectedAttemptRevision: &revision})
	return err
}

// FailExpiredAttempt is the recovery-only fence for an expired claim. The
// caller supplies the expiry it observed; the transaction must still match both
// that expiry and its revision, so a concurrent heartbeat makes recovery retry.
func (s *DynamoAttemptStore) FailExpiredAttempt(ctx context.Context, id, claimID string, runErr error) error {
	record, err := s.GetAttempt(ctx, id)
	if err != nil {
		return err
	}
	if claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", id)}
	}
	if (record.Status == AttemptStatusActive && attemptRemoteStopRequired(record)) || attemptRemoteStopPending(record) {
		return &errConflict{msg: fmt.Sprintf("attempt %s has a remote session that must be stopped before expiry recovery", id)}
	}
	if record.ClaimExpiresAt == "" {
		return &errConflict{msg: fmt.Sprintf("attempt %s has no claim expiry to fence", id)}
	}
	expiry, parseErr := time.Parse(time.RFC3339Nano, record.ClaimExpiresAt)
	if parseErr == nil && s.now().Before(expiry) {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim was renewed", id)}
	}
	if runErr == nil {
		runErr = errors.New("the attempt claim expired before completion")
	}
	revision := record.Revision
	_, err = s.completeWithOptions(ctx, id, "", AttemptCompletion{
		ClaimID: claimID, Status: AttemptStatusFailed, Error: runErr.Error(),
	}, false, attemptCompletionOptions{expectedAttemptRevision: &revision, expectedClaimExpiry: record.ClaimExpiresAt})
	return err
}

type attemptCompletionOptions struct {
	expectedAttemptRevision *int64
	expectedClaimExpiry     string
	completionKey           string
	completionKeyRequired   bool
}

func (s *DynamoAttemptStore) complete(ctx context.Context, id, credential string, completion AttemptCompletion, authenticate bool) (AttemptRecord, error) {
	return s.completeWithOptions(ctx, id, credential, completion, authenticate, attemptCompletionOptions{})
}

func (s *DynamoAttemptStore) checkCompletionFences(ctx context.Context, itemID string) error {
	if _, found, err := s.tbl.get(ctx, s.ns, dynamoRowRemoval+itemID); err != nil {
		return err
	} else if found {
		return &errConflict{msg: fmt.Sprintf("attempt belongs to a removed item %s", itemID)}
	}
	if _, found, err := s.tbl.get(ctx, s.ns, dynamoRowAbort+itemID); err != nil {
		return err
	} else if found {
		return &errConflict{msg: fmt.Sprintf("attempt belongs to an item with a pending abort %s", itemID)}
	}
	return nil
}

func (s *DynamoAttemptStore) completeWithOptions(ctx context.Context, id, credential string, completion AttemptCompletion, authenticate bool, opts attemptCompletionOptions) (AttemptRecord, error) {
	if s.workspaceConfigErr != nil {
		return AttemptRecord{}, &errInvalid{msg: s.workspaceConfigErr.Error()}
	}
	record, err := s.GetAttempt(ctx, id)
	if err != nil {
		return AttemptRecord{}, err
	}
	if authenticate && !attemptCredentialMatches(record.CredentialHash, credential) {
		return AttemptRecord{}, &errUnauthorized{msg: "missing or invalid attempt-scoped credential"}
	}
	if opts.expectedAttemptRevision == nil {
		revision := record.Revision
		opts.expectedAttemptRevision = &revision
	}
	normalized, err := completion.normalized()
	if err != nil {
		return AttemptRecord{}, err
	}
	if normalized.Status == AttemptStatusFailed && normalized.Error == "" {
		if message, ok := normalized.Result.(string); ok {
			normalized.Error = message
		}
	}
	if completion.AttemptID != "" && completion.AttemptID != id {
		return AttemptRecord{}, &errInvalid{msg: fmt.Sprintf("completion attempt id %q does not match %q", completion.AttemptID, id)}
	}
	normalized.AttemptID = id
	if normalized.ClaimID != record.ClaimID {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s claim does not match the active claim", id)}
	}
	key := opts.completionKey
	expectedKey := expectedAttemptCompletionKey(record.AttemptID, record.ClaimID)
	if opts.completionKeyRequired && key == "" {
		return AttemptRecord{}, &errInvalid{msg: "attempt completion requires an idempotency key"}
	}
	if key != "" && key != expectedKey {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s completion idempotency key does not match its attempt and claim", id)}
	}
	if key == "" {
		// Recovery and factory-owned completion paths have no HTTP delivery
		// header. Deriving the deterministic key from the durable identity is
		// the explicitly safe legacy fallback.
		key = expectedKey
	}
	digest, err := attemptCompletionDigest(normalized)
	if err != nil {
		return AttemptRecord{}, &errInvalid{msg: fmt.Sprintf("the attempt completion cannot be canonicalized: %v", err)}
	}

	if record.Status != AttemptStatusActive {
		if !IsAttemptTerminal(record.Status) {
			return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s has unknown status %q", id, record.Status)}
		}
		if record.Completion != nil {
			if record.Completion.AttemptID != "" && record.Completion.AttemptID != id ||
				record.Completion.ClaimID != "" && record.Completion.ClaimID != record.ClaimID ||
				record.Completion.Claim != "" && record.Completion.Claim != record.ClaimID {
				return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s stored completion identity does not match", id)}
			}
		}
		// A terminal replay is answered from the durable record. It must not
		// reread or revalidate evidence, but every later fence still applies.
		if err := s.checkCompletionFences(ctx, record.ItemID); err != nil {
			return AttemptRecord{}, err
		}
		if attemptRemoteStopPending(record) {
			return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s is waiting for exact-session stop confirmation", id)}
		}
		if record.Status == AttemptStatusDone || record.Status == AttemptStatusFailed {
			if err := recordedCompletionMatches(record, normalized, key, digest); err != nil {
				return AttemptRecord{}, err
			}
			replaced, err := s.replacementAttemptExists(ctx, record)
			if err != nil {
				return AttemptRecord{}, err
			}
			if replaced {
				return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s has been replaced by a newer attempt", id)}
			}
			return record, nil
		}
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s is already %s", id, record.Status)}
	}

	if err := s.validateAttemptLogLocation(normalized.LogLocation); err != nil {
		return AttemptRecord{}, &errInvalid{msg: fmt.Sprintf("the attempt log location is not allowed: %v", err)}
	}
	if normalized.Status == AttemptStatusDone && normalized.WorkspaceLocation != "" && !normalized.WorkspaceCommitted {
		return AttemptRecord{}, &errInvalid{msg: "a successful completion with a staged workspace requires workspaceCommitted: true"}
	}
	if normalized.Status == AttemptStatusDone && normalized.WorkspaceCommitted && normalized.WorkspaceLocation == "" {
		return AttemptRecord{}, &errInvalid{msg: "workspaceCommitted: true requires an immutable staged workspace location"}
	}
	if normalized.Status == AttemptStatusDone && s.workspaceBucket != "" && (!normalized.WorkspaceCommitted || normalized.WorkspaceLocation == "") {
		return AttemptRecord{}, &errInvalid{msg: "a successful custom runtime completion requires workspaceCommitted: true and an immutable staged workspace location"}
	}
	if normalized.Status == AttemptStatusDone && s.workspaceBucket != "" && normalized.LogLocation == "" {
		return AttemptRecord{}, &errInvalid{msg: "a successful custom runtime completion requires a durable final log location"}
	}
	if err := s.validateWorkspaceLocation(record, normalized.WorkspaceLocation); err != nil {
		return AttemptRecord{}, &errInvalid{msg: err.Error()}
	}
	if err := s.checkCompletionFences(ctx, record.ItemID); err != nil {
		return AttemptRecord{}, err
	}

	outboxRow, found, err := s.tbl.get(ctx, s.ns, dynamoRowOutbox+id)
	if err != nil {
		return AttemptRecord{}, err
	}
	if !found || attrStr(outboxRow, "status") != OutboxStatusRunning || attrStr(outboxRow, "claimId") != record.ClaimID {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s is no longer the active claimed dispatch", id)}
	}
	stateRow, stateFound, err := s.tbl.get(ctx, s.ns, dynamoRowState+record.ItemID)
	if err != nil {
		return AttemptRecord{}, err
	}
	if !stateFound {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s no longer owns item %q", id, record.ItemID)}
	}
	current, currentAttempt, currentClaim, err := decodeStateRow(stateRow, record.ItemID)
	if err != nil {
		return AttemptRecord{}, fmt.Errorf("reading the item record for %q: %v", record.ItemID, err)
	}
	if currentAttempt != id {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s no longer owns item %q", id, record.ItemID)}
	}
	if current.State != StateRunning {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s cannot complete item %q from state %s", id, record.ItemID, current.State)}
	}
	if currentClaim != "" && currentClaim != record.ClaimID {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s claim does not match the item's current claim", id)}
	}
	stepIndex := -1
	if record.StepIndex != nil {
		stepIndex = *record.StepIndex
	}
	startedAt := attrStr(stateRow, "updatedAt")
	if startedAt == "" {
		startedAt = record.UpdatedAt
	}
	if err := s.validateAttemptCompletionEvidence(ctx, record, normalized); err != nil {
		return AttemptRecord{}, err
	}
	tx, err := s.transactor()
	if err != nil {
		return AttemptRecord{}, err
	}
	run := &hostedFargateRun{
		intent: record.Dispatch, claimID: record.ClaimID, state: current,
		stateRow: stateRow, hasState: true, stepIndex: stepIndex, startedAt: startedAt,
		workflows: s.workflows, workflow: record.Dispatch.workflowOrDefault(s.defaultWorkflow), attemptRecord: &record, completion: &normalized,
		workspaceLocation: normalized.WorkspaceLocation,
		completionKey:     key, completionHash: digest,
		expectedAttemptRevision: opts.expectedAttemptRevision, expectedClaimExpiry: opts.expectedClaimExpiry,
	}
	if err := finishHostedFargateRun(ctx, tx, run, completionError(normalized)); err != nil {
		// A lost transaction response is safe to retry: if the same completion
		// is visible, return its recorded success rather than applying it again.
		readCtx, cancelRead := attemptOperationContext(ctx)
		latest, getErr := s.GetAttempt(readCtx, id)
		if getErr == nil && (latest.Status == AttemptStatusDone || latest.Status == AttemptStatusFailed) {
			matchErr := recordedCompletionMatches(latest, normalized, key, digest)
			if matchErr == nil {
				fenceErr := s.checkCompletionFences(readCtx, latest.ItemID)
				if fenceErr == nil {
					replaced, replacementErr := s.replacementAttemptExists(readCtx, latest)
					cancelRead()
					if replacementErr != nil {
						return AttemptRecord{}, replacementErr
					}
					if !replaced {
						return latest, nil
					}
				}
			}
		}
		cancelRead()
		return AttemptRecord{}, durableConditionalConflict(err)
	}
	finalCtx, cancelFinal := attemptOperationContext(ctx)
	defer cancelFinal()
	return s.GetAttempt(finalCtx, id)
}

func attemptResultsMatch(raw json.RawMessage, completionResult any) (bool, error) {
	var transcriptResult any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &transcriptResult); err != nil {
			return false, err
		}
	}
	left, err := json.Marshal(transcriptResult)
	if err != nil {
		return false, err
	}
	right, err := json.Marshal(completionResult)
	if err != nil {
		return false, err
	}
	return bytes.Equal(left, right), nil
}

func (s *DynamoAttemptStore) verifyStagedWorkspaceObject(ctx context.Context, record AttemptRecord, location string) error {
	if err := s.validateWorkspaceLocation(record, location); err != nil {
		return &errInvalid{msg: err.Error()}
	}
	if s.objects == nil {
		return &errInvalid{msg: "a successful custom runtime completion requires a configured object store for HeadObject verification"}
	}
	heads, ok := s.objects.(attemptObjectHeadStore)
	if !ok {
		return &errInvalid{msg: "the durable attempt object store cannot verify the staged workspace with HeadObject"}
	}
	_, found, err := heads.headLocation(ctx, location)
	if err != nil {
		return err
	}
	if !found {
		return &errInvalid{msg: "the staged workspace object does not exist at the exact completion location"}
	}
	return nil
}

// validateAttemptCompletionEvidence checks a recognized runtime transcript
// before a new completion transition. Legacy opaque log objects remain valid
// for embedders without the custom workspace evidence contract; custom runtime
// completions require the final object, identity, and committed workspace.
func (s *DynamoAttemptStore) validateAttemptCompletionEvidence(ctx context.Context, record AttemptRecord, completion AttemptCompletion) error {
	customWorkspace := s.workspaceBucket != "" || completion.WorkspaceCommitted || completion.WorkspaceLocation != ""
	if completion.LogLocation == "" {
		if customWorkspace && completion.Status == AttemptStatusDone {
			return &errInvalid{msg: "a successful custom runtime completion requires a durable final log location"}
		}
		// A failed legacy completion need not invent an object when its log
		// write failed.
		return nil
	}
	if customWorkspace && completion.Status == AttemptStatusDone && !strings.HasPrefix(completion.LogLocation, "s3://") {
		return &errInvalid{msg: "a successful custom runtime completion requires a durable S3 final log location"}
	}
	body, found, err := s.readAttemptLogLocation(ctx, completion.LogLocation)
	if err != nil {
		return err
	}
	if !found {
		if customWorkspace && completion.Status == AttemptStatusDone {
			return &errInvalid{msg: "a successful custom runtime completion requires a final durable transcript"}
		}
		return nil
	}
	var log runtimeAttemptLog
	if json.Unmarshal([]byte(body), &log) != nil || log.Status == "" {
		if customWorkspace && completion.Status == AttemptStatusDone {
			return &errInvalid{msg: "the attempt completion does not name a valid final runtime transcript"}
		}
		// Older embedders may use opaque text logs. They are not runtime
		// recovery evidence, but they remain valid for the legacy API and for
		// failed completions whose object writes did not produce a transcript.
		return nil
	}
	location, locationErr := log.location()
	if locationErr != nil {
		return &errInvalid{msg: "the attempt completion log location aliases do not match its transcript"}
	}
	if location == "" {
		if customWorkspace && completion.Status == AttemptStatusDone {
			return &errInvalid{msg: "the attempt completion log location does not match its transcript"}
		}
		// Pre-evidence runtime/log embedders could write a JSON status without
		// an exact location. Keep that legacy completion path readable; custom
		// workspace promotion never takes this branch.
		return nil
	}
	if location != completion.LogLocation {
		return &errInvalid{msg: "the attempt completion log location does not match its transcript"}
	}
	if log.AttemptID != record.AttemptID || log.Claim != record.ClaimID {
		if log.AttemptID != "" || log.Claim != "" || customWorkspace {
			return &errInvalid{msg: "the attempt completion transcript identity does not match"}
		}
	}
	switch log.Status {
	case "succeeded", "done", "completed", "failed", "error":
		matches, matchErr := attemptResultsMatch(log.Result, completion.Result)
		if matchErr != nil {
			return &errInvalid{msg: "the attempt completion transcript result is not valid JSON"}
		}
		if !matches {
			return &errInvalid{msg: "the attempt completion result does not match the transcript"}
		}
	}
	switch log.Status {
	case "staged":
		if customWorkspace || completion.Status == AttemptStatusDone {
			return &errInvalid{msg: "a staged transcript cannot complete an attempt"}
		}
		return nil
	case "succeeded", "done", "completed":
		if completion.Status != AttemptStatusDone {
			return &errInvalid{msg: "the attempt completion status does not match its transcript"}
		}
		if customWorkspace || log.WorkspaceCommitted || log.WorkspaceLocation != "" {
			if !log.WorkspaceCommitted || log.WorkspaceLocation == "" || !completion.WorkspaceCommitted || completion.WorkspaceLocation == "" {
				return &errInvalid{msg: "a successful transcript requires a committed immutable workspace"}
			}
			// The transcript and the completion request must name the same
			// immutable object. This also covers logUri-only transcripts,
			// whose location() alias was normalized above.
			if log.WorkspaceLocation != completion.WorkspaceLocation {
				return &errInvalid{msg: "the transcript workspace location does not match the completion"}
			}
			if err := s.validateWorkspaceLocation(record, log.WorkspaceLocation); err != nil {
				return &errInvalid{msg: err.Error()}
			}
		}
	case "failed", "error":
		if completion.Status != AttemptStatusFailed {
			return &errInvalid{msg: "the attempt completion status does not match its transcript"}
		}
		// A failed completion may omit evidence. When both sides name a
		// workspace, however, they must not describe different objects.
		if log.WorkspaceLocation != "" && completion.WorkspaceLocation != "" && log.WorkspaceLocation != completion.WorkspaceLocation {
			return &errInvalid{msg: "the transcript workspace location does not match the completion"}
		}
	default:
		if customWorkspace && completion.Status == AttemptStatusDone {
			return &errInvalid{msg: "the attempt transcript has an unknown terminal status"}
		}
	}
	if completion.Status == AttemptStatusDone && customWorkspace {
		if err := s.verifyStagedWorkspaceObject(ctx, record, completion.WorkspaceLocation); err != nil {
			return err
		}
	}
	return nil
}

func completionError(completion AttemptCompletion) error {
	if completion.Status != AttemptStatusFailed {
		return nil
	}
	if completion.Error != "" {
		return errors.New(completion.Error)
	}
	return errors.New("the runtime attempt failed")
}

// AbortAttempt writes the abort marker, abort intent, target outbox fence and
// item transition atomically. It does not attempt to terminate a remote agent;
// the durable fence is what prevents a late completion from reviving the item.
func (s *DynamoAttemptStore) AbortAttempt(ctx context.Context, itemID, attemptID, claimID string) error {
	if !agentcoreDrainContextEnabled(ctx) {
		if err := s.checkAgentcoreDrainAdmission(ctx); err != nil {
			return err
		}
	}
	record, err := s.GetAttempt(ctx, attemptID)
	if err != nil {
		return err
	}
	if record.ItemID != itemID {
		return &errMissing{msg: fmt.Sprintf("attempt %s does not belong to item %q", attemptID, itemID)}
	}
	if claimID != "" && claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", attemptID)}
	}
	if IsAttemptTerminal(record.Status) {
		if record.Status == AttemptStatusAborted || record.Status == AttemptStatusRemoved {
			return nil
		}
		return &errConflict{msg: fmt.Sprintf("attempt %s is already %s", attemptID, record.Status)}
	}
	tx, err := s.transactor()
	if err != nil {
		return err
	}
	outboxRow, found, err := s.tbl.get(ctx, s.ns, dynamoRowOutbox+attemptID)
	if err != nil {
		return err
	}
	if !found || attrStr(outboxRow, "status") != OutboxStatusRunning || attrStr(outboxRow, "claimId") != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s is not an active claimed dispatch", attemptID)}
	}
	if _, found, err := s.tbl.get(ctx, s.ns, dynamoRowRemoval+itemID); err != nil {
		return err
	} else if found {
		return &errConflict{msg: fmt.Sprintf("item %q has already been removed", itemID)}
	}
	stateRow, hasState, err := s.tbl.get(ctx, s.ns, dynamoRowState+itemID)
	if err != nil {
		return err
	}
	var current ItemState
	currentAttempt := ""
	if hasState {
		var currentClaim string
		var err error
		current, currentAttempt, currentClaim, err = decodeStateRow(stateRow, itemID)
		if err != nil {
			return err
		}
		if currentAttempt != "" && currentAttempt != attemptID || currentClaim != "" && currentClaim != record.ClaimID {
			return &errConflict{msg: fmt.Sprintf("item %q now belongs to a different attempt or claim", itemID)}
		}
	}
	markerRow, markerFound, err := s.tbl.get(ctx, s.ns, dynamoRowAbort+itemID)
	if err != nil {
		return err
	}
	if markerFound {
		marker, err := attemptAbortMarkerFromRowChecked(markerRow)
		if err != nil {
			return err
		}
		if marker.TargetAttemptID == "" {
			return &errConflict{msg: fmt.Sprintf("item %q has an abort marker without a target attempt", itemID)}
		}
		// Adoption of an attempt-targeted marker is never allowed to fill in
		// a missing or malformed claim. The marker must name this exact claim.
		if marker.TargetAttemptID != attemptID || marker.ClaimID == "" || marker.ClaimID != record.ClaimID {
			return &errConflict{msg: fmt.Sprintf("item %q has an abort marker for a different attempt or claim", itemID)}
		}
		if marker.RequestedAt == "" {
			return &errConflict{msg: fmt.Sprintf("item %q has an abort marker without a request timestamp", itemID)}
		}
	}
	controlID, err := s.attemptID()
	if err != nil {
		return err
	}
	if markerFound && attrStr(markerRow, "attemptId") != "" {
		// Preserve the control identity of an existing marker rather than
		// creating a second abort intent for the same logical request.
		controlID = attrStr(markerRow, "attemptId")
	}
	now := s.timestamp()
	nextState := cloneItemState(current)
	if hasState && current.State == StateRunning {
		if record.Dispatch.workflowOrDefault("") != "" {
			nextState = backToBacklogLocked(current, record.Step)
		} else {
			nextState = ItemState{}
		}
	}
	previousRevision := record.Revision
	previousUpdatedAt := record.UpdatedAt
	record.Status = AttemptStatusAborted
	if record.RemoteStopState != AttemptRemoteStopPending {
		record.RemoteStopState = AttemptRemoteStopNotRequired
		if attemptInvocationAmbiguous(record) {
			record.RemoteStopState = AttemptRemoteStopPending
		}
	}
	record.Revision = previousRevision + 1
	record.UpdatedAt = now
	record.CompletedAt = now
	record.State = nextState
	record.Completion = &AttemptCompletion{ClaimID: record.ClaimID, Status: AttemptStatusFailed, Error: "the attempt was aborted", LogLocation: record.LogLocation}
	attemptAttrs, err := attemptRecordRow(record)
	if err != nil {
		return err
	}
	attemptWrite := durableWrite{
		kind: dynamoRowAttempt + attemptID, attrs: attemptAttrs,
		condition: "#s = :active AND #claim = :claim",
		names:     map[string]string{"#s": "status", "#claim": "claimId"},
		values:    map[string]types.AttributeValue{":active": sAttr(AttemptStatusActive), ":claim": sAttr(record.ClaimID)},
	}
	// The abort decision is based on the invocation state just read. A
	// concurrent invocation, heartbeat or completion must win the revision
	// race rather than being overwritten by this abort snapshot.
	if previousUpdatedAt != "" {
		attemptWrite.condition += " AND #updated = :updated"
		attemptWrite.names["#updated"] = "updatedAt"
		attemptWrite.values[":updated"] = sAttr(previousUpdatedAt)
	}
	attemptWrite.condition += " AND (attribute_not_exists(#revision) OR #revision = :revision)"
	attemptWrite.names["#revision"] = "revision"
	attemptWrite.values[":revision"] = nAttr(previousRevision)
	targetAttrs := make(map[string]types.AttributeValue, len(outboxRow)+2)
	for name, value := range outboxRow {
		targetAttrs[name] = value
	}
	targetAttrs["status"] = sAttr(OutboxStatusAborted)
	targetAttrs["updatedAt"] = sAttr(now)
	targetAttrs["abortAttemptId"] = sAttr(controlID)
	targetWrite := durableWrite{
		kind: dynamoRowOutbox + attemptID, attrs: targetAttrs,
		condition: "#s = :running AND #claim = :claim",
		names:     map[string]string{"#s": "status", "#claim": "claimId"},
		values:    map[string]types.AttributeValue{":running": sAttr(OutboxStatusRunning), ":claim": sAttr(record.ClaimID)},
	}
	markerAttrs := map[string]types.AttributeValue{
		"id": sAttr(itemID), "requestedAt": sAttr(now), "attemptId": sAttr(controlID),
		"targetAttemptId": sAttr(attemptID), "claimId": sAttr(record.ClaimID),
	}
	condition, names, values := durablePutIfAbsent()
	if markerFound {
		// AskAbortMarker may already have written an item-level marker. Adopt
		// that exact marker only when every identity and its request timestamp
		// are unchanged. A different marker or a deleted marker makes the
		// transaction fail rather than being overwritten by this abort.
		for name, value := range markerRow {
			markerAttrs[name] = value
		}
		markerAttrs["attemptId"] = sAttr(controlID)
		markerAttrs["targetAttemptId"] = sAttr(attemptID)
		markerAttrs["claimId"] = sAttr(record.ClaimID)
		condition, names, values = exactAbortMarkerCondition(markerRow)
	}
	markerWrite := durableWrite{kind: dynamoRowAbort + itemID, attrs: markerAttrs, condition: condition, names: names, values: values}
	abortIntent := DispatchIntent{
		Version: 1, Namespace: s.ns, ItemID: itemID, AttemptID: controlID,
		TargetAttemptID: attemptID, Operation: OutboxOperationAbort, Dispatch: true,
		Async: record.Dispatch.Async,
		Item:  record.Dispatch.Item, State: statePointer(current, hasState), CreatedAt: now,
	}
	inheritAuthoredModel(&abortIntent, record.Dispatch)
	abortAttrs, err := durableIntentRow(abortIntent, OutboxStatusPending)
	if err != nil {
		return err
	}
	condition, names, values = durablePutIfAbsent()
	abortWrite := durableWrite{kind: dynamoRowOutbox + controlID, attrs: abortAttrs, condition: condition, names: names, values: values}
	writes := []durableWrite{attemptWrite, targetWrite, markerWrite, abortWrite, durableRemovalGuard(itemID)}
	if !agentcoreDrainContextEnabled(ctx) {
		writes = append(writes, durableAgentcoreDrainAbsentGuard())
	}
	if hasState && currentAttempt == attemptID && current.State == StateRunning {
		if record.Dispatch.workflowOrDefault("") != "" {
			attrs, err := durableStateAttrsForAttempt(itemID, nextState, now, currentAttempt)
			if err != nil {
				return err
			}
			stateWrite := durablePutWrite(dynamoRowState+itemID, attrs, stateRow, true)
			durableAttemptConditionAllowMissingRow(&stateWrite, stateRow, attemptID)
			writes = append(writes, stateWrite)
		} else {
			stateWrite := durableDeleteWrite(dynamoRowState+itemID, stateRow, true)
			durableAttemptConditionAllowMissingRow(&stateWrite, stateRow, attemptID)
			writes = append(writes, stateWrite)
		}
	}
	if err := tx.transact(ctx, s.ns, writes); err != nil {
		return durableConditionalConflict(err)
	}
	return nil
}

// RecoverPending fails custom async intents that were written but never
// claimed. A pending row has not reached InvokeAgentRuntime, so failing it
// cannot duplicate an agent; a concurrent claim wins the conditional write or
// leaves an attempt row for the normal recovery path.
func (s *DynamoAttemptStore) RecoverPending(ctx context.Context) error {
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowOutbox)
	if err != nil {
		return err
	}
	var tx dynamoTransactor
	for _, row := range rows {
		if attrStr(row, "status") != OutboxStatusPending {
			continue
		}
		intent, err := durableIntentFromRow(row)
		if err != nil {
			return err
		}
		if !intent.Async || intent.Operation != OutboxOperationDispatch {
			continue
		}
		if _, found, err := s.tbl.get(ctx, s.ns, dynamoRowAttempt+intent.AttemptID); err != nil {
			return err
		} else if found {
			continue
		}
		attrs, err := durableIntentRow(intent, OutboxStatusFailed)
		if err != nil {
			return err
		}
		attrs["updatedAt"] = sAttr(s.timestamp())
		write := durableWrite{
			kind: dynamoRowOutbox + intent.AttemptID, attrs: attrs,
			condition: "#s = :pending", names: map[string]string{"#s": "status"},
			values: map[string]types.AttributeValue{":pending": sAttr(OutboxStatusPending)},
		}
		if tx == nil {
			tx, err = s.transactor()
			if err != nil {
				return err
			}
		}
		if err := tx.transact(ctx, s.ns, []durableWrite{write}); err != nil {
			if _, conflict := err.(*errConflict); conflict || isConditionalTransactionError(err) {
				continue
			}
			return err
		}
	}
	return nil
}

func (s *DynamoAttemptStore) ActiveAttempts(ctx context.Context) ([]AttemptRecord, error) {
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowAttempt)
	if err != nil {
		return nil, err
	}
	out := make([]AttemptRecord, 0)
	for _, row := range rows {
		record, err := s.decodeAttemptRow(row, attemptRowKey(row))
		if err != nil {
			return nil, err
		}
		if record.Status == AttemptStatusActive {
			// Return every active row, including one whose item/outbox row is
			// inconsistent. Recovery must reconcile it rather than making it
			// invisible and allowing a second invocation.
			out = append(out, record)
		}
	}
	return out, nil
}

// PendingAttemptStops is separate from ActiveAttempts because an abort
// transaction may already have returned the item state to backlog or deleted
// it. Recovery must nevertheless see the old attempt and its remote session.
func (s *DynamoAttemptStore) PendingAttemptStops(ctx context.Context) ([]AttemptRecord, error) {
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowAttempt)
	if err != nil {
		return nil, err
	}
	out := make([]AttemptRecord, 0)
	for _, row := range rows {
		record, err := s.decodeAttemptRow(row, attemptRowKey(row))
		if err != nil {
			return nil, err
		}
		if attemptRemoteStopPending(record) {
			out = append(out, record)
		}
	}
	return out, nil
}

// ConfirmAttemptStop commits only the exact aborted attempt/claim/revision
// observed after StopRuntimeSession succeeded. A lost response is safe to
// retry: the next read returns the already-confirmed record without another
// state transition.
func (s *DynamoAttemptStore) ConfirmAttemptStop(ctx context.Context, itemID, attemptID, claimID string) (AttemptRecord, error) {
	record, err := s.GetAttempt(ctx, attemptID)
	if err != nil {
		return AttemptRecord{}, err
	}
	if record.ItemID != itemID {
		return AttemptRecord{}, &errMissing{msg: fmt.Sprintf("attempt %s does not belong to item %q", attemptID, itemID)}
	}
	if claimID == "" || claimID != record.ClaimID {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", attemptID)}
	}
	if record.RemoteStopState == AttemptRemoteStopConfirmed || record.RemoteStopState == AttemptRemoteStopNotRequired {
		if record.Status == AttemptStatusAborted || IsAttemptTerminal(record.Status) {
			return record, nil
		}
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s has no aborted remote stop to confirm", attemptID)}
	}
	if !attemptRemoteStopPending(record) {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s has no pending remote stop", attemptID)}
	}
	previousRevision := record.Revision
	previousUpdatedAt := record.UpdatedAt
	previousRemoteStopState := record.RemoteStopState
	record.RemoteStopState = AttemptRemoteStopConfirmed
	record.Revision = previousRevision + 1
	record.UpdatedAt = s.timestamp()
	attrs, err := attemptRecordRow(record)
	if err != nil {
		return AttemptRecord{}, err
	}
	remoteCondition := "(attribute_not_exists(#remote) OR #remote = :pending)"
	if previousRemoteStopState == "" {
		// Older aborted rows may have no remoteStopState in either representation.
		// An explicitly empty index is the same legacy shape, not a conflicting
		// confirmed/not-required fence.
		remoteCondition = "(attribute_not_exists(#remote) OR #remote = :empty)"
	}
	values := map[string]types.AttributeValue{
		":claim": sAttr(claimID), ":revision": nAttr(previousRevision),
	}
	if previousRemoteStopState == "" {
		values[":empty"] = sAttr("")
	} else {
		values[":pending"] = sAttr(AttemptRemoteStopPending)
	}
	write := durableWrite{
		kind: dynamoRowAttempt + attemptID, attrs: attrs,
		// A legacy aborted row can have a pending stop only in its document.
		// Missing or empty remoteStopState is therefore a valid legacy pending
		// marker; a present confirmed/not-required value still fails this condition.
		condition: "#claim = :claim AND " + remoteCondition + " AND (attribute_not_exists(#revision) OR #revision = :revision)",
		names:     map[string]string{"#claim": "claimId", "#remote": "remoteStopState", "#revision": "revision"},
		values:    values,
	}
	if previousUpdatedAt != "" {
		write.condition += " AND #updated = :updated"
		write.names["#updated"] = "updatedAt"
		write.values[":updated"] = sAttr(previousUpdatedAt)
	}
	tx, err := s.transactor()
	if err != nil {
		return AttemptRecord{}, err
	}
	if err := tx.transact(ctx, s.ns, []durableWrite{write}); err != nil {
		readCtx, cancelRead := attemptOperationContext(ctx)
		defer cancelRead()
		latest, getErr := s.GetAttempt(readCtx, attemptID)
		if getErr == nil && latest.ItemID == itemID && latest.ClaimID == claimID &&
			(latest.RemoteStopState == AttemptRemoteStopConfirmed || latest.RemoteStopState == AttemptRemoteStopNotRequired) {
			return latest, nil
		}
		return AttemptRecord{}, durableConditionalConflict(err)
	}
	return record, nil
}

func (s *DynamoAttemptStore) ReadAttemptLog(ctx context.Context, record AttemptRecord) (string, bool, error) {
	if record.LogLocation != "" {
		return s.readTrustedAttemptLogLocation(ctx, record.LogLocation)
	}
	if s.objects != nil && record.LogKey != "" {
		if err := validateFactoryS3Key(record.LogKey); err != nil {
			return "", false, fmt.Errorf("the attempt log key is unsafe: %v", err)
		}
		body, ok, err := s.objects.fetch(ctx, record.LogKey)
		if err != nil || ok {
			return body, ok, err
		}
	}
	return "", false, nil
}

// runtimeAttemptLog is the durable final object written by the generated
// runtime. It deliberately contains no credential; the factory derives the
// same attempt credential from its deployment secret when recovering delivery.
type runtimeAttemptLog struct {
	AttemptID          string          `json:"attemptId"`
	Claim              string          `json:"claim"`
	Status             string          `json:"status"`
	Result             json.RawMessage `json:"result"`
	LogLocation        string          `json:"logLocation"`
	LogURI             string          `json:"logUri"`
	WorkspaceCommitted bool            `json:"workspaceCommitted"`
	WorkspaceLocation  string          `json:"workspaceLocation,omitempty"`
}

func (l runtimeAttemptLog) location() (string, error) {
	if l.LogLocation != "" && l.LogURI != "" && l.LogLocation != l.LogURI {
		return "", fmt.Errorf("attempt log has conflicting logLocation and logUri aliases")
	}
	if l.LogLocation != "" {
		return l.LogLocation, nil
	}
	return l.LogURI, nil
}

// RecoverAttempt completes an attempt whose final transcript exists but whose
// completion request was lost. The log key is attempt-scoped, and both identities
// are checked before the normal conditional completion transaction runs.
func (s *DynamoAttemptStore) RecoverAttempt(ctx context.Context, record AttemptRecord) (AttemptRecord, bool, error) {
	if s.workspaceConfigErr != nil {
		return record, false, &errInvalid{msg: s.workspaceConfigErr.Error()}
	}
	if IsAttemptTerminal(record.Status) {
		if attemptRemoteStopPending(record) {
			return record, false, &errConflict{msg: fmt.Sprintf("attempt %s is waiting for exact-session stop confirmation", record.AttemptID)}
		}
		return record, false, nil
	}
	if s.credentials == nil {
		return record, false, nil
	}
	// Recovery evidence has the same S3-only boundary as completion. In
	// particular, ReadAttemptLog also supports explicitly trusted legacy local
	// files for log display; those files must never authorize a durable recovery
	// transition or an expired-claim failure.
	var body string
	var ok bool
	var err error
	if record.LogLocation != "" {
		body, ok, err = s.readAttemptLogLocation(ctx, record.LogLocation)
	} else {
		body, ok, err = s.ReadAttemptLog(ctx, record)
	}
	if err != nil || !ok {
		return record, false, err
	}
	var log runtimeAttemptLog
	if json.Unmarshal([]byte(body), &log) != nil || log.Status == "" {
		return record, false, nil
	}
	if log.AttemptID != record.AttemptID || log.Claim != record.ClaimID {
		return record, false, &errConflict{msg: fmt.Sprintf("attempt %s final log identity does not match", record.AttemptID)}
	}
	// The final object itself must name its exact durable location. Falling
	// back to the original intent key would allow a staged transcript to be
	// mistaken for final evidence without a final object at that location.
	location, locationErr := log.location()
	if locationErr != nil {
		return record, false, &errConflict{msg: fmt.Sprintf("attempt %s final log aliases do not match", record.AttemptID)}
	}
	if location == "" {
		return record, false, nil
	}
	if record.LogLocation != "" && location != record.LogLocation {
		return record, false, &errConflict{msg: fmt.Sprintf("attempt %s final log location does not match", record.AttemptID)}
	}
	if location == "" {
		return record, false, nil
	}
	stagedIntent := log.Status == "staged"
	if record.LogLocation == "" {
		// The original key may contain a staged intent. Read the exact final
		// object named by that intent rather than trusting its status or result.
		// If no valid final object exists, retain the staged intent for the
		// recovery decision below instead of returning before that decision.
		finalBody, found, err := s.readAttemptLogLocation(ctx, location)
		if err != nil {
			return record, false, err
		}
		if !found {
			if !stagedIntent {
				return record, false, nil
			}
		} else {
			var finalLog runtimeAttemptLog
			if json.Unmarshal([]byte(finalBody), &finalLog) != nil || finalLog.Status == "" {
				if !stagedIntent {
					return record, false, nil
				}
			} else {
				if finalLog.AttemptID != record.AttemptID || finalLog.Claim != record.ClaimID {
					return record, false, &errConflict{msg: fmt.Sprintf("attempt %s final log identity does not match", record.AttemptID)}
				}
				finalLocation, aliasErr := finalLog.location()
				if aliasErr != nil || finalLocation == "" || finalLocation != location {
					return record, false, &errConflict{msg: fmt.Sprintf("attempt %s final log location does not match", record.AttemptID)}
				}
				log = finalLog
			}
		}
	}
	if log.Status == "staged" {
		// A staged object is only an intent, never a successful result. While
		// the claim is live the runtime may still replace it with a final
		// transcript. An ambiguous invocation must instead go through the
		// remote-stop path; failing it here could strand a live session. For an
		// expired claim that never reached an ambiguous invocation, reconcile
		// the intent as a conditional factory-side failure rather than leaving
		// the attempt invisible forever.
		if !attemptLeaseExpired(record, s.now()) || attemptRemoteStopRequired(record) {
			return record, false, nil
		}
		if err := s.FailExpiredAttempt(ctx, record.AttemptID, record.ClaimID, errors.New("workspace finalization did not produce a final transcript")); err != nil {
			return record, false, err
		}
		readCtx, cancelRead := attemptOperationContext(ctx)
		defer cancelRead()
		latest, getErr := s.GetAttempt(readCtx, record.AttemptID)
		if getErr != nil {
			return record, false, getErr
		}
		return latest, true, nil
	}
	if log.Status == "succeeded" || log.Status == "done" || log.Status == "completed" {
		if !log.WorkspaceCommitted || log.WorkspaceLocation == "" {
			return record, false, nil
		}
		if record.WorkspaceCommitted && record.WorkspaceLocation != log.WorkspaceLocation {
			return record, false, &errConflict{msg: fmt.Sprintf("attempt %s final workspace location does not match its durable commit", record.AttemptID)}
		}
	}
	var result any
	if len(log.Result) > 0 {
		if err := json.Unmarshal(log.Result, &result); err != nil {
			return record, false, nil
		}
	}
	completion := AttemptCompletion{
		AttemptID: record.AttemptID, ClaimID: record.ClaimID, Status: log.Status,
		Result: result, LogLocation: location, WorkspaceLocation: log.WorkspaceLocation,
		WorkspaceCommitted: log.WorkspaceCommitted,
	}
	if completion.Status == AttemptStatusFailed {
		if message, ok := result.(string); ok {
			completion.Error = message
		}
	}
	if _, err := completion.normalized(); err != nil {
		return record, false, nil
	}
	if record.CredentialHash == "" {
		return record, false, fmt.Errorf("attempt %s has no stored credential verifier; redeploy or drain it before recovery", record.AttemptID)
	}
	credential, _, credentialVersion, err := s.credentialForAttempt(ctx, record.AttemptID, record.CredentialHash, record.CredentialRef, record.CredentialVersion)
	if err != nil {
		return record, false, err
	}
	if record.CredentialVersion == "" && credentialVersion != "" {
		if err := s.backfillAttemptCredentialVersion(ctx, record, credentialVersion); err != nil {
			return record, false, fmt.Errorf("backfilling the attempt credential version: %v", err)
		}
		record.CredentialVersion = credentialVersion
	}
	completed, err := s.complete(ctx, record.AttemptID, credential, completion, true)
	if err != nil {
		return record, false, err
	}
	return completed, true, nil
}
