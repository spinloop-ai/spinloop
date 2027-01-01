package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
)

// DurableState is the hosted API's state seam. Every method reads the
// durable backend for that call; implementations must not keep a foreground
// WorkList-style in-memory view. Mutations return only after their durable
// transaction has committed, and describe acceptance rather than agent
// completion.
type DurableState interface {
	List(ctx context.Context) ([]ItemView, error)
	Log(ctx context.Context, id string) (string, bool, error)
	Add(ctx context.Context, item Item) error
	Remove(ctx context.Context, id string) error
	Abort(ctx context.Context, id string) error
	Retry(ctx context.Context, id string) error
	SetPriority(ctx context.Context, id string, priority int) error
}

// DurableStateOptions carries the configuration needed to turn an item into
// a launch without putting harness or credential material in the outbox.
type DurableStateOptions struct {
	ModelRules       ModelRules
	Workflows        map[string][]WorkflowStep
	WorkflowResolver WorkflowResolver
	ContextResolver  ContextResolver
	DefaultWorkflow  string
	BaseDir          string
	Log              *slog.Logger
	// WorkspaceBucket and WorkspacePrefix enable custom-runtime snapshot
	// promotion validation. They are empty for legacy/file-only state users.
	WorkspaceBucket string
	WorkspacePrefix string

	// Dispatch selects the hosted admission backend. The zero value retains the
	// existing Fargate outbox behaviour. AgentCore admission uses BeginAttempt
	// so the authored item, complete attempt and running async intent commit
	// together before the API acknowledges the mutation.
	Dispatch string
	// FactoryAPIURL and AttemptCredentialProvider are required for AgentCore
	// admission. They are configuration references, never raw credentials.
	FactoryAPIURL             string
	AttemptCredentialProvider AttemptCredentialProvider
}

// DynamoDurableState is the DynamoDB/S3 implementation of DurableState. It
// has no lease, scratch log, child process, or cached work list. Its derived
// workflow-definition snapshot cache is mutex-protected; the table and object
// store remain the durable seams, so tests can use the foreground fakes.
type DynamoDurableState struct {
	tbl     dynamoTable
	objects logObjectStore
	ns      string

	models                   ModelRules
	workflows                map[string][]WorkflowStep
	workflowResolver         WorkflowResolver
	contextResolver          ContextResolver
	defaultWorkflow          string
	workflowMu               sync.Mutex
	workflowInputs           map[string]workflowDefinitionSnapshot
	workflowInputGenerations map[string]dynamoWorkflowSnapshotGeneration
	workflowInputsDirtyIDs   map[string]bool
	workflowInputsLoaded     bool
	workflowInputsDirty      bool
	baseDir                  string
	log                      *slog.Logger
	attempts                 *DynamoAttemptStore
	dispatch                 string
	factoryAPIURL            string

	now       func() time.Time
	attemptID func() (string, error)
}

// NewDynamoDurableState builds a durable state over an existing table seam.
// It does not acquire the foreground run's lease or perform recovery; hosted
// API instances are stateless and supervisors own execution recovery.
func NewDynamoDurableState(tbl dynamoTable, ns string, objects logObjectStore, opts DurableStateOptions) *DynamoDurableState {
	log := opts.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	state := &DynamoDurableState{
		tbl: tbl, objects: objects, ns: ns,
		models: opts.ModelRules, workflows: opts.Workflows, workflowResolver: opts.WorkflowResolver, contextResolver: opts.ContextResolver, defaultWorkflow: opts.DefaultWorkflow, baseDir: opts.BaseDir, log: log,
		dispatch: opts.Dispatch, factoryAPIURL: opts.FactoryAPIURL,
		workflowInputs:           map[string]workflowDefinitionSnapshot{},
		workflowInputGenerations: map[string]dynamoWorkflowSnapshotGeneration{},
		workflowInputsDirtyIDs:   map[string]bool{},
		now:                      durableClock, attemptID: newDurableAttemptID,
	}
	state.attempts = NewDynamoAttemptStore(tbl, ns, objects, opts.Workflows)
	state.attempts.contextResolver = opts.ContextResolver
	if opts.Dispatch == DispatchAgentcore {
		state.attempts.workflowResolver = opts.WorkflowResolver
		state.attempts.defaultWorkflow = opts.DefaultWorkflow
	}
	state.attempts.WithAttemptCredentialProvider(opts.AttemptCredentialProvider)
	if opts.WorkspaceBucket != "" {
		state.attempts.WithWorkspaceConfig(opts.WorkspaceBucket, opts.WorkspacePrefix)
	}
	return state
}

// AttemptStore returns the asynchronous attempt boundary for this namespace.
func (s *DynamoDurableState) AttemptStore() AttemptStore { return s.attempts }

// CompleteAttempt and ValidateAttemptCredential expose the runtime completion
// boundary without making the rest of DurableState grow attempt-specific
// methods that existing hosted-state implementations would have to fake.
func (s *DynamoDurableState) CompleteAttempt(ctx context.Context, id, credential string, completion AttemptCompletion) (AttemptRecord, error) {
	if s.attempts == nil {
		return AttemptRecord{}, fmt.Errorf("the durable factory state has no asynchronous attempt store")
	}
	return s.completeHostedAttempt(ctx, id, credential, completion, "", false)
}

func (s *DynamoDurableState) CompleteAttemptWithIdempotencyKey(ctx context.Context, id, credential string, completion AttemptCompletion, key string) (AttemptRecord, error) {
	if s.attempts == nil {
		return AttemptRecord{}, fmt.Errorf("the durable factory state has no asynchronous attempt store")
	}
	return s.completeHostedAttempt(ctx, id, credential, completion, key, true)
}

func (s *DynamoDurableState) ValidateAttemptCredential(ctx context.Context, id, credential string) error {
	if s.attempts == nil {
		return fmt.Errorf("the durable factory state has no asynchronous attempt store")
	}
	return s.attempts.ValidateAttemptCredential(ctx, id, credential)
}

// HeartbeatAttempt forwards the hosted lease renewal to the same durable
// attempt store used by completion and credential validation.
func (s *DynamoDurableState) HeartbeatAttempt(ctx context.Context, id, claimID, credential string) error {
	if s.attempts == nil {
		return fmt.Errorf("the durable factory state has no asynchronous attempt store")
	}
	return s.attempts.HeartbeatAttempt(ctx, id, claimID, credential)
}

// StartAttempt forwards the runtime's atomic execution claim through the same
// factory-side store; hosted runtimes never receive DynamoDB credentials.
func (s *DynamoDurableState) StartAttempt(ctx context.Context, id, claimID, sessionID string) (AttemptStartResult, error) {
	if s.attempts == nil {
		return AttemptStartResult{}, fmt.Errorf("the durable factory state has no asynchronous attempt store")
	}
	return s.attempts.StartAttempt(ctx, id, claimID, sessionID)
}

// StartAttemptWithIdempotencyKey forwards a delivery-scoped start retry through
// the same authenticated factory-side transition. It never exposes DynamoDB to
// the runtime or bypasses the attempt/claim/session checks.
func (s *DynamoDurableState) StartAttemptWithIdempotencyKey(ctx context.Context, id, claimID, sessionID, key string) (AttemptStartResult, error) {
	if s.attempts == nil {
		return AttemptStartResult{}, fmt.Errorf("the durable factory state has no asynchronous attempt store")
	}
	return s.attempts.StartAttemptWithIdempotencyKey(ctx, id, claimID, sessionID, key)
}

// openDurableStateReadOnly opens only the table read needed for attempt
// credential and heartbeat checks. It performs no probe writes, log-bucket
// verification, lease acquisition, or backlog seeding.
func openDurableStateReadOnly(ctx context.Context, cfg *StateConfig, opts DurableStateOptions) (*DynamoDurableState, error) {
	if cfg == nil || cfg.StoreName() != StateDynamoDB {
		return nil, fmt.Errorf("the hosted factory API requires state.store: dynamodb with state.table and state.namespace")
	}
	ctx = withAWSRegion(ctx, cfg.Region)
	tbl, err := newDynamoTable(ctx, cfg.Table)
	if err != nil {
		return nil, err
	}
	if _, _, err := tbl.get(ctx, cfg.Namespace, dynamoRowItem+".probe"); err != nil {
		return nil, err
	}
	state := NewDynamoDurableState(tbl, cfg.Namespace, nil, opts)
	if cfg.LogsBucket != "" {
		state.attempts.WithLogConfig(cfg.LogsBucket, cfg.LogPrefix())
	}
	return state, nil
}

// OpenDurableState resolves the real table and optional S3 log mirror from a
// state section. Unlike OpenState it does not take the single-writer lease:
// the API is a collection of stateless request handlers, not a second run.
func OpenDurableState(ctx context.Context, cfg *StateConfig, opts DurableStateOptions) (state *DynamoDurableState, err error) {
	if cfg == nil || cfg.StoreName() != StateDynamoDB {
		return nil, fmt.Errorf("the hosted factory API requires state.store: dynamodb with state.table and state.namespace")
	}
	ctx = withAWSRegion(ctx, cfg.Region)
	tbl, err := newDynamoTable(ctx, cfg.Table)
	if err != nil {
		return nil, err
	}
	// Verify the table with a read-only get, not the foreground lease. A
	// missing table or denied identity fails at construction; no lease row is
	// read, acquired, renewed, or released by the hosted API.
	if _, _, err := tbl.get(ctx, cfg.Namespace, dynamoRowItem+".probe"); err != nil {
		return nil, err
	}
	// The state contract requires proof of write access as well as read
	// access. Use a unique abort-prefixed probe row so it cannot be mistaken
	// for an item, record or dispatch intent, and remove it before serving.
	probeID, err := newDurableAttemptID()
	if err != nil {
		return nil, err
	}
	probeKind := dynamoRowAbort + ".probe-" + probeID
	if err := tbl.put(ctx, cfg.Namespace, probeKind, map[string]types.AttributeValue{
		"id": sAttr(probeID), "updatedAt": sAttr(time.Now().UTC().Format(time.RFC3339Nano)),
	}); err != nil {
		return nil, err
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if cleanupErr := tbl.del(cleanupCtx, cfg.Namespace, probeKind); cleanupErr != nil && err == nil {
			state = nil
			err = fmt.Errorf("removing the hosted state probe: %w", cleanupErr)
		}
	}()
	var objects logObjectStore
	if cfg.LogsBucket != "" {
		objects, err = newLogObjects(ctx, cfg.LogsBucket, cfg.LogPrefix())
		if err != nil {
			return nil, err
		}
	}
	state = NewDynamoDurableState(tbl, cfg.Namespace, objects, opts)
	if cfg.LogsBucket != "" {
		state.attempts.WithLogConfig(cfg.LogsBucket, cfg.LogPrefix())
	}
	return state, nil
}

// durableSnapshot reads the two row families used by the API with strong
// per-row consistency. DynamoDB does not provide a multi-row read transaction
// here, so a concurrent mutation can land between the item and state queries;
// callers must use conditional writes for fencing rather than treating this as
// a linearizable snapshot.
type durableSnapshot struct {
	items     []Item
	records   map[string]ItemState
	itemRows  map[string]map[string]types.AttributeValue
	stateRows map[string]map[string]types.AttributeValue
}

func (s *DynamoDurableState) snapshot(ctx context.Context) (*durableSnapshot, error) {
	if s.tbl == nil {
		return nil, fmt.Errorf("the durable factory state has no table")
	}
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	itemRows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowItem)
	if err != nil {
		return nil, err
	}
	itemIDs := make([]string, 0, len(itemRows))
	for _, row := range itemRows {
		itemIDs = append(itemIDs, attrStr(row, "id"))
	}
	if !s.workflowInputsDirty {
		inputs, generations, err := loadDynamoWorkflowInputState(ctx, s.tbl, s.ns, itemIDs...)
		if err != nil {
			return nil, err
		}
		s.workflowInputs = cloneWorkflowInputs(inputs)
		s.workflowInputGenerations = generations
		s.workflowInputsDirtyIDs = map[string]bool{}
		s.workflowInputsLoaded = true
	} else {
		// A dirty cache already represents an earlier observation. Fill only
		// ids that were not observed by that load; never replace an existing
		// generation with a newer row read here.
		for _, id := range itemIDs {
			if err := s.ensureWorkflowInputGenerationLocked(ctx, id); err != nil {
				return nil, err
			}
		}
	}
	stateRows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowState)
	if err != nil {
		return nil, err
	}
	sortItemsByPos(itemRows,
		func(row map[string]types.AttributeValue) int64 { return attrNum(row, "pos") },
		func(row map[string]types.AttributeValue) string { return attrStr(row, "id") })
	files := make([]fileItem, 0, len(itemRows))
	snap := &durableSnapshot{
		records: map[string]ItemState{}, itemRows: map[string]map[string]types.AttributeValue{},
		stateRows: map[string]map[string]types.AttributeValue{},
	}
	for _, row := range itemRows {
		if err := rejectLegacyItemRow(row); err != nil {
			return nil, err
		}
		priority := int(attrNum(row, "priority"))
		files = append(files, fileItem{
			ID: attrStr(row, "id"), Prompt: attrStr(row, "prompt"),
			Workflow: attrStr(row, "workflow"), Dir: attrStr(row, "dir"),
			Model: attrStr(row, "model"), Tags: attrList(row, "tags"), Priority: &priority,
		})
		snap.itemRows[attrStr(row, "id")] = row
	}
	items, err := parseItems(marshalFiles(files), s.defaultWorkflow)
	if err != nil {
		return nil, fmt.Errorf("the backlog of namespace %q: %v", s.ns, err)
	}
	attachWorkflowInputsToItems(items, s.workflowInputs)
	snap.items = items
	for _, row := range stateRows {
		id := attrStr(row, "id")
		var state ItemState
		if err := rejectLegacyJSONInstructions([]byte(attrStr(row, "doc")), fmt.Sprintf("durable record for item %q", id), true); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(attrStr(row, "doc")), &state); err != nil {
			return nil, fmt.Errorf("the record for item %q in namespace %q is not a record: %v", id, s.ns, err)
		}
		snap.records[id] = state
		snap.stateRows[id] = row
	}
	for id, state := range snap.records {
		if state.State != StateRunning || state.AttemptID == "" || len(state.Steps) == 0 {
			continue
		}
		item, found := s.item(snap, id)
		if !found || item.Workflow == "" {
			continue
		}
		defs, defined := s.workflows[item.Workflow]
		if !defined {
			continue
		}
		snapshot, hasSnapshot := s.workflowInputs[id]
		recovered, err := s.intentWorkflowSnapshot(ctx, id, state.AttemptID)
		if err != nil {
			return nil, err
		}
		if recovered != nil {
			if hasSnapshot && !sameWorkflowDefinitionSnapshot(snapshot, *recovered) {
				return nil, fmt.Errorf("item %q has conflicting durable workflow definition snapshots", id)
			}
			snapshot = cloneWorkflowDefinitionSnapshot(*recovered)
			hasSnapshot = true
		}
		if !hasSnapshot {
			return nil, legacyWorkflowSnapshotError(id)
		}
		if !snapshot.matches(item.Workflow, defs) {
			return nil, fmt.Errorf("item %q's workflow %q definition changed under its recorded step progress (step name, kind, or input)", id, item.Workflow)
		}
	}
	return snap, nil
}

func (s *DynamoDurableState) item(snap *durableSnapshot, id string) (Item, bool) {
	for _, item := range snap.items {
		if item.ID == id {
			return item, true
		}
	}
	return Item{}, false
}

func missingItem(id string) error {
	return &errMissing{msg: fmt.Sprintf("the durable backlog carries no item with id %q", id)}
}

// List joins the current table rows with their current records. It does not
// consult WorkList.items, WorkList.records, or any launch state.
func (s *DynamoDurableState) List(ctx context.Context) ([]ItemView, error) {
	snap, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return Join(snap.items, snap.records), nil
}

// Log reads the durable S3 mirror directly. For a workflow item whose current
// step is running, the live step object is appended to the canonical object,
// matching the foreground API's assembled-log shape without local scratch.
func (s *DynamoDurableState) Log(ctx context.Context, id string) (string, bool, error) {
	snap, err := s.snapshot(ctx)
	if err != nil {
		return "", false, err
	}
	item, ok := s.item(snap, id)
	if !ok {
		return "", false, missingItem(id)
	}
	if s.objects == nil {
		return "", false, nil
	}
	state, recorded := snap.records[id]
	if withWorkflowDefault(item, s.defaultWorkflow).Workflow != "" {
		return s.workflowLog(ctx, id, item, state, recorded)
	}
	canonical, ok, err := s.objects.fetch(ctx, id+".log")
	if err != nil {
		return "", false, err
	}
	if recorded && state.State == StateRunning && state.Step != "" {
		// Only a step actually marked running is live output. A pending step
		// between attempts must not append a stale object to the canonical log.
		for _, step := range state.Steps {
			if step.Name == state.Step && step.State == StepRunning {
				data, stepOK, err := s.objects.fetch(ctx, id+"/"+state.Step+".log")
				if err != nil {
					return "", false, err
				}
				if stepOK {
					canonical += data
					ok = true
				}
				break
			}
		}
	}
	return canonical, ok, nil
}

// workflowDispatchIntents returns every hosted workflow dispatch for an item
// in attempt creation order. The outbox is the index for attempt-aware log
// objects; S3 does not need a list API or a read/modify/write append race.
func (s *DynamoDurableState) workflowDispatchIntents(ctx context.Context, itemID string) ([]DispatchIntent, error) {
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowOutbox)
	if err != nil {
		return nil, err
	}
	var intents []DispatchIntent
	for _, row := range rows {
		intent, err := durableIntentFromRow(row)
		if err != nil {
			return nil, err
		}
		if intent.ItemID != itemID || intent.Operation != OutboxOperationDispatch || intent.Step == "" {
			continue
		}
		if err := validateDurableIntentNamespace(intent, s.ns); err != nil {
			return nil, err
		}
		intents = append(intents, intent)
	}
	sort.SliceStable(intents, func(i, j int) bool {
		left, leftErr := time.Parse(time.RFC3339Nano, intents[i].CreatedAt)
		right, rightErr := time.Parse(time.RFC3339Nano, intents[j].CreatedAt)
		if leftErr == nil && rightErr == nil && !left.Equal(right) {
			return left.Before(right)
		}
		if intents[i].CreatedAt != intents[j].CreatedAt {
			return intents[i].CreatedAt < intents[j].CreatedAt
		}
		return intents[i].AttemptID < intents[j].AttemptID
	})
	return intents, nil
}

// workflowLog assembles the canonical item log and every retained workflow
// step/attempt object. Pending steps are included when an object exists: an
// abort or retry deliberately moves that step back to pending. Legacy fixed
// step keys remain readable, while new attempts use distinct keys.
func (s *DynamoDurableState) workflowLog(ctx context.Context, id string, item Item, state ItemState, recorded bool) (string, bool, error) {
	intents, err := s.workflowDispatchIntents(ctx, id)
	if err != nil {
		return "", false, err
	}
	byStep := make(map[string][]DispatchIntent)
	for _, intent := range intents {
		byStep[intent.Step] = append(byStep[intent.Step], intent)
	}

	stepNames := []string{}
	seenSteps := map[string]bool{}
	addStep := func(name string) {
		if name == "" || seenSteps[name] {
			return
		}
		seenSteps[name] = true
		stepNames = append(stepNames, name)
	}
	if recorded {
		for _, step := range state.Steps {
			addStep(step.Name)
		}
	}
	if defs, ok := s.workflows[withWorkflowDefault(item, s.defaultWorkflow).Workflow]; ok {
		for _, def := range defs {
			addStep(def.Name)
		}
	}
	for _, intent := range intents {
		addStep(intent.Step)
	}

	canonical, canonicalOK, err := s.objects.fetch(ctx, id+".log")
	if err != nil {
		return "", false, err
	}
	var assembled strings.Builder
	found := canonicalOK
	if canonicalOK {
		assembled.WriteString(canonical)
	}
	seenKeys := map[string]bool{}
	appendObject := func(key string, legacy bool) error {
		if seenKeys[key] {
			return nil
		}
		seenKeys[key] = true
		data, ok, err := s.objects.fetch(ctx, key)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		found = true
		// A legacy canonical log may already contain the fixed step object
		// from the foreground assembler. Do not emit that object twice. New
		// attempt objects are never deduplicated by their contents.
		if legacy && canonicalOK && data != "" && strings.Contains(canonical, data) {
			return nil
		}
		assembled.WriteString(data)
		return nil
	}
	for _, stepName := range stepNames {
		attempts := byStep[stepName]
		if len(attempts) == 0 {
			// With no attempt index, the fixed key is the only available
			// history (including objects written by an older supervisor).
			if err := appendObject(id+"/"+stepName+".log", true); err != nil {
				return "", false, err
			}
		}
		for _, intent := range attempts {
			if err := appendObject(hostedFargateStepLogKey(id, stepName, intent.AttemptID), false); err != nil {
				return "", false, err
			}
		}
	}
	if found {
		return assembled.String(), true, nil
	}
	return "", false, nil
}

func (s *DynamoDurableState) commit(ctx context.Context, writes []durableWrite) error {
	tx, ok := s.tbl.(dynamoTransactor)
	if !ok {
		return fmt.Errorf("the durable factory API requires DynamoDB transactions; the configured table seam does not support them")
	}
	if err := transactDurableWrites(ctx, tx, s.ns, writes); err != nil {
		return durableConditionalConflict(err)
	}
	return nil
}

func (s *DynamoDurableState) timestamp() string {
	return s.now().UTC().Format(time.RFC3339Nano)
}

// ensureWorkflowInputGenerationLocked records the generation observed for an
// id. The caller holds workflowMu. An existing observation is never replaced
// by a later read: that is what makes a stale delete fail closed.
func (s *DynamoDurableState) ensureWorkflowInputGenerationLocked(ctx context.Context, id string) error {
	if generation, ok := s.workflowInputGenerations[id]; ok && generation.observed {
		return nil
	}
	if s.tbl == nil {
		return fmt.Errorf("the durable workflow definition state has no table")
	}
	row, found, err := s.tbl.get(ctx, s.ns, dynamoRowWorkflow+id)
	if err != nil {
		return err
	}
	if found {
		return &errConflict{msg: fmt.Sprintf("workflow definition snapshot for item %q has no observed generation; reload it before rewriting", id)}
	}
	if s.workflowInputGenerations == nil {
		s.workflowInputGenerations = map[string]dynamoWorkflowSnapshotGeneration{}
	}
	s.workflowInputGenerations[id] = dynamoWorkflowSnapshotGeneration{
		row: cloneDynamoWorkflowRow(row), found: found, observed: true,
	}
	return nil
}

func durableRemovalWritePresent(writes []durableWrite, id string) bool {
	kind := dynamoRowRemoval + id
	for _, write := range writes {
		if write.kind == kind {
			return true
		}
	}
	return false
}

func sortedWorkflowInputIDs(inputs map[string]workflowDefinitionSnapshot) []string {
	ids := make([]string, 0, len(inputs))
	for id := range inputs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (s *DynamoDurableState) markWorkflowInputDirty(id string) {
	if s.workflowInputsDirtyIDs == nil {
		s.workflowInputsDirtyIDs = map[string]bool{}
	}
	s.workflowInputsDirtyIDs[id] = true
	s.workflowInputsDirty = true
}

func (s *DynamoDurableState) clearWorkflowInputDirty(id string) {
	delete(s.workflowInputsDirtyIDs, id)
	if len(s.workflowInputsDirtyIDs) == 0 {
		s.workflowInputsDirty = false
	} else {
		s.workflowInputsDirty = true
	}
}

// commitWithWorkflowSnapshots adds the dirty snapshot puts and requested
// deletes to the lifecycle transaction. A removal write already in writes is
// the fence for that id; otherwise a ConditionCheck on the removal tombstone
// is added. Thus a snapshot cannot be recreated after a removal commits, and
// a snapshot delete cannot be separated from the removal that requested it.
// The returned put plan is retained on error for idempotent cold-start
// verification by EnsureBacklog.
func (s *DynamoDurableState) commitWithWorkflowSnapshots(ctx context.Context, writes []durableWrite, excludePut string, deletes map[string]bool, putIDs ...string) (map[string]workflowDefinitionSnapshot, error) {
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()

	// A bool-only writer from an older test or embedder starts with every
	// cached snapshot dirty. New code marks IDs individually as it changes
	// them, so a lifecycle transaction never grows with the whole cache.
	if len(s.workflowInputsDirtyIDs) == 0 && s.workflowInputsDirty {
		if s.workflowInputsDirtyIDs == nil {
			s.workflowInputsDirtyIDs = map[string]bool{}
		}
		for id := range s.workflowInputs {
			s.workflowInputsDirtyIDs[id] = true
		}
	}
	selected := map[string]bool{}
	if putIDs != nil {
		for _, id := range putIDs {
			selected[id] = true
		}
	}
	puts := map[string]workflowDefinitionSnapshot{}
	for id, snapshot := range s.workflowInputs {
		if id == excludePut || !s.workflowInputsDirtyIDs[id] {
			continue
		}
		if putIDs != nil && !selected[id] {
			continue
		}
		puts[id] = cloneWorkflowDefinitionSnapshot(snapshot)
	}
	if len(writes) == 0 && len(puts) == 0 && len(deletes) == 0 {
		if len(s.workflowInputsDirtyIDs) == 0 {
			s.workflowInputsDirty = false
			s.workflowInputsLoaded = true
		}
		return puts, nil
	}

	allWrites := append([]durableWrite(nil), writes...)
	committed := map[string]dynamoWorkflowSnapshotGeneration{}
	for _, id := range sortedWorkflowInputIDs(puts) {
		if err := s.ensureWorkflowInputGenerationLocked(ctx, id); err != nil {
			return puts, err
		}
		generation := s.workflowInputGenerations[id]
		write, err := dynamoWorkflowSnapshotPutWrite(id, puts[id], generation)
		if err != nil {
			return puts, err
		}
		removalFenced := durableRemovalWritePresent(allWrites, id)
		allWrites = append(allWrites, write)
		if !removalFenced {
			allWrites = append(allWrites, durableRemovalGuard(id))
		}
		row := cloneDynamoWorkflowRow(write.attrs)
		if row != nil {
			if _, present := row["id"]; !present {
				row["id"] = sAttr(id)
			}
		}
		committed[id] = dynamoWorkflowSnapshotGeneration{row: row, found: true, observed: true}
	}

	deleteIDs := make([]string, 0, len(deletes))
	for id := range deletes {
		if deletes[id] {
			deleteIDs = append(deleteIDs, id)
		}
	}
	sort.Strings(deleteIDs)
	for _, id := range deleteIDs {
		if err := s.ensureWorkflowInputGenerationLocked(ctx, id); err != nil {
			return puts, err
		}
		write, err := dynamoWorkflowSnapshotDeleteWrite(id, s.workflowInputGenerations[id])
		if err != nil {
			return puts, err
		}
		removalFenced := durableRemovalWritePresent(allWrites, id)
		allWrites = append(allWrites, write)
		if !removalFenced {
			allWrites = append(allWrites, durableRemovalGuard(id))
		}
		committed[id] = dynamoWorkflowSnapshotGeneration{observed: true}
	}

	if err := s.commit(ctx, allWrites); err != nil {
		return puts, err
	}
	for id, snapshot := range puts {
		s.workflowInputs[id] = cloneWorkflowDefinitionSnapshot(snapshot)
		s.clearWorkflowInputDirty(id)
	}
	for id, remove := range deletes {
		if remove {
			delete(s.workflowInputs, id)
			s.clearWorkflowInputDirty(id)
		}
	}
	if s.workflowInputGenerations == nil {
		s.workflowInputGenerations = map[string]dynamoWorkflowSnapshotGeneration{}
	}
	for id, generation := range committed {
		s.workflowInputGenerations[id] = generation
	}
	s.workflowInputsLoaded = true
	if len(s.workflowInputsDirtyIDs) == 0 {
		s.workflowInputsDirty = false
	} else {
		s.workflowInputsDirty = true
	}
	return puts, nil
}

// verifyWorkflowSnapshotCommit proves that a lost conditional transaction is
// only an idempotent cold-start race: every desired document is present and
// no corresponding removal tombstone exists. Different or missing documents
// remain conflicts and are never acknowledged.
func (s *DynamoDurableState) verifyWorkflowSnapshotCommit(ctx context.Context, puts map[string]workflowDefinitionSnapshot) error {
	for _, id := range sortedWorkflowInputIDs(puts) {
		doc, err := json.Marshal(puts[id])
		if err != nil {
			return err
		}
		row, found, err := s.tbl.get(ctx, s.ns, dynamoRowWorkflow+id)
		if err != nil {
			return err
		}
		if !found || attrStr(row, "doc") != string(doc) {
			return &errConflict{msg: fmt.Sprintf("workflow definition snapshot for item %q was not committed with the requested document", id)}
		}
		_, removed, err := s.tbl.get(ctx, s.ns, dynamoRowRemoval+id)
		if err != nil {
			return err
		}
		if removed {
			return &errConflict{msg: fmt.Sprintf("workflow definition snapshot for item %q cannot be restored after removal", id)}
		}
	}
	return nil
}

func (s *DynamoDurableState) persistWorkflowInputs(ctx context.Context) error {
	s.workflowMu.Lock()
	ids := make([]string, 0, len(s.workflowInputs))
	if len(s.workflowInputsDirtyIDs) > 0 {
		for id, dirty := range s.workflowInputsDirtyIDs {
			if dirty {
				if _, found := s.workflowInputs[id]; found {
					ids = append(ids, id)
				}
			}
		}
	} else if s.workflowInputsDirty {
		// Bool-only callers from older tests and embedders start with the
		// whole cache dirty. New code marks IDs individually.
		for id := range s.workflowInputs {
			ids = append(ids, id)
		}
	}
	s.workflowMu.Unlock()
	sort.Strings(ids)
	if len(ids) == 0 {
		_, err := s.commitWithWorkflowSnapshots(ctx, nil, "", nil, []string{}...)
		return err
	}
	for _, id := range ids {
		puts, err := s.commitWithWorkflowSnapshots(ctx, nil, "", nil, id)
		if err == nil {
			continue
		}
		if _, conflict := err.(*errConflict); conflict && len(puts) > 0 {
			if verifyErr := s.verifyWorkflowSnapshotCommit(ctx, puts); verifyErr == nil {
				// The desired row is already present. Clear only this verified
				// ID and force a fresh observation before any later delete;
				// other dirty IDs remain for the next bounded pass.
				s.workflowMu.Lock()
				delete(s.workflowInputsDirtyIDs, id)
				s.workflowInputsDirty = len(s.workflowInputsDirtyIDs) > 0
				s.workflowInputsLoaded = false
				s.workflowMu.Unlock()
				return nil
			}
		}
		return err
	}
	return nil
}

func (s *DynamoDurableState) newIntent(item Item, operation, targetAttempt string, state *ItemState, launch *DispatchItem) (DispatchIntent, error) {
	if operation == OutboxOperationDispatch {
		effective := item
		if launch != nil {
			effective = launch.item()
		}
		if err := validateAttemptContext(item, effective); err != nil {
			return DispatchIntent{}, err
		}
	}
	attempt, err := s.attemptID()
	if err != nil {
		return DispatchIntent{}, err
	}
	intent := DispatchIntent{
		Version: 1, Namespace: s.ns, ItemID: item.ID, AttemptID: attempt,
		TargetAttemptID: targetAttempt, Operation: operation,
		Dispatch: operation != OutboxOperationPriority,
		Item:     authoredDispatchItemFromItem(item), Launch: launch, State: state,
		CreatedAt: s.timestamp(),
	}
	// The default is the authored value for callers such as attempts and
	// priority/abort intents. Callers that resolved a copy for launch override
	// it with the original row value below.
	intent = withAuthoredModel(intent, item.Model)
	if item.Workflow != "" {
		if defs, defined := s.workflows[item.Workflow]; defined {
			snapshot := snapshotWorkflowDefinition(item.Workflow, defs)
			intent.Item.DefinitionSnapshot = &snapshot
		}
	}
	return intent, nil
}

func (s *DynamoDurableState) outboxWrite(intent DispatchIntent) (durableWrite, error) {
	attrs, err := durableIntentRow(intent, OutboxStatusPending)
	if err != nil {
		return durableWrite{}, err
	}
	condition, names, values := durablePutIfAbsent()
	return durableWrite{
		kind: dynamoRowOutbox + intent.AttemptID, attrs: attrs,
		condition: condition, names: names, values: values,
	}, nil
}

func durableItemAttrs(item fileItem, pos int, updatedAt string) map[string]types.AttributeValue {
	attrs := map[string]types.AttributeValue{
		"id": sAttr(item.ID), "prompt": sAttr(item.Prompt),
		"dir": sAttr(item.Dir), "pos": nAttr(int64(pos)),
		"priority": nAttr(int64(derefInt(item.Priority))), "updatedAt": sAttr(updatedAt),
	}
	if item.Workflow != "" {
		attrs["workflow"] = sAttr(item.Workflow)
	}
	if item.Model != "" {
		attrs["model"] = sAttr(item.Model)
	}
	if len(item.Tags) > 0 {
		attrs["tags"] = &types.AttributeValueMemberSS{Value: append([]string(nil), item.Tags...)}
	}
	return attrs
}

func durableStateAttrs(id string, state ItemState, updatedAt string) (map[string]types.AttributeValue, error) {
	doc, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	return map[string]types.AttributeValue{
		"id": sAttr(id), "doc": sAttr(string(doc)), "updatedAt": sAttr(updatedAt),
	}, nil
}

// durableStateAttrsForAttempt records the hosted attempt identity beside the
// whole state document. It is table metadata rather than a new item-view
// field, so the existing file/state JSON contract remains unchanged.
func durableStateAttrsForAttempt(id string, state ItemState, updatedAt, attemptID string) (map[string]types.AttributeValue, error) {
	attrs, err := durableStateAttrs(id, state, updatedAt)
	if err != nil {
		return nil, err
	}
	if attemptID != "" {
		attrs["attemptId"] = sAttr(attemptID)
	}
	return attrs, nil
}

// durableStateAttrsPreservingRow retains an existing hosted attempt identity
// when the API moves a workflow item between running, backlog and failed.
func durableStateAttrsPreservingRow(id string, state ItemState, updatedAt string, row map[string]types.AttributeValue) (map[string]types.AttributeValue, error) {
	return durableStateAttrsForAttempt(id, state, updatedAt, attrStr(row, "attemptId"))
}

func durableConditionForRow(row map[string]types.AttributeValue, exists bool) (string, map[string]string, map[string]types.AttributeValue) {
	if !exists {
		return "", nil, nil
	}
	if updatedAt := attrStr(row, "updatedAt"); updatedAt != "" {
		return durableUpdatedAtCondition(updatedAt)
	}
	return "attribute_exists(#k)", map[string]string{"#k": "k"}, nil
}

func durableDeleteWrite(kind string, row map[string]types.AttributeValue, exists bool) durableWrite {
	condition, names, values := durableConditionForRow(row, exists)
	return durableWrite{delete: true, kind: kind, condition: condition, names: names, values: values}
}

func durablePutWrite(kind string, attrs map[string]types.AttributeValue, row map[string]types.AttributeValue, exists bool) durableWrite {
	condition, names, values := durableConditionForRow(row, exists)
	return durableWrite{kind: kind, attrs: attrs, condition: condition, names: names, values: values}
}

// durableAttemptCondition fences a read-modify-write to the hosted attempt
// that read the row. The empty-attempt form also refuses a concurrent hosted
// claim appearing after the read.
func durableAttemptCondition(write *durableWrite, attemptID string) {
	if write.condition != "" {
		write.condition += " AND "
	}
	if attemptID != "" {
		write.condition += "#attempt = :attempt"
		if write.names == nil {
			write.names = map[string]string{}
		}
		if write.values == nil {
			write.values = map[string]types.AttributeValue{}
		}
		write.names["#attempt"] = "attemptId"
		write.values[":attempt"] = sAttr(attemptID)
		return
	}
	write.condition += "attribute_not_exists(#attempt)"
	if write.names == nil {
		write.names = map[string]string{}
	}
	write.names["#attempt"] = "attemptId"
}

// stateAttemptOwner reads the attempt ownership from both the indexed
// attribute and the legacy document. Older rows may carry only the document;
// a disagreement between the two is never safe to resolve by preference.
func stateAttemptOwner(row map[string]types.AttributeValue, current ItemState) (string, error) {
	indexed := attrStr(row, "attemptId")
	documented := current.AttemptID
	if indexed != "" && documented != "" && indexed != documented {
		return "", fmt.Errorf("the item state row and its document name different attempts %q and %q", indexed, documented)
	}
	if indexed != "" {
		return indexed, nil
	}
	return documented, nil
}

// durableAttemptConditionAllowMissing is the legacy-row counterpart of
// durableAttemptCondition. A document-only owner is valid, but a concurrently
// introduced indexed owner still fails the condition. The row's updatedAt
// condition remains in place to fence document-only concurrent writers.
func durableAttemptConditionAllowMissing(write *durableWrite, attemptID string) {
	if attemptID == "" {
		durableAttemptCondition(write, "")
		return
	}
	if write.condition != "" {
		write.condition += " AND "
	}
	write.condition += "(attribute_not_exists(#attempt) OR #attempt = :attempt)"
	if write.names == nil {
		write.names = map[string]string{}
	}
	if write.values == nil {
		write.values = map[string]types.AttributeValue{}
	}
	write.names["#attempt"] = "attemptId"
	write.values[":attempt"] = sAttr(attemptID)
}

// durableAttemptConditionAllowMissingRow is the row-aware form for legacy
// ownership. A present empty index is pinned as empty; only an absent index
// may use the document-derived fallback.
func durableAttemptConditionAllowMissingRow(write *durableWrite, row map[string]types.AttributeValue, attemptID string) {
	if _, present := row["attemptId"]; !present {
		durableAttemptConditionAllowMissing(write, attemptID)
		return
	}
	if write.condition != "" {
		write.condition += " AND "
	}
	write.condition += "#attempt = :attempt"
	if write.names == nil {
		write.names = map[string]string{}
	}
	if write.values == nil {
		write.values = map[string]types.AttributeValue{}
	}
	write.names["#attempt"] = "attemptId"
	write.values[":attempt"] = sAttr(attrStr(row, "attemptId"))
}

func nextDurablePosition(rows map[string]map[string]types.AttributeValue) int {
	next := 0
	for _, row := range rows {
		if pos := int(attrNum(row, "pos")) + 1; pos > next {
			next = pos
		}
	}
	return next
}

// latestDispatchIntent finds the most recent dispatch intent for an item,
// including the ECS task ARN a supervisor registered before starting work.
func (s *DynamoDurableState) latestDispatchIntent(ctx context.Context, itemID string) (DispatchIntent, error) {
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowOutbox)
	if err != nil {
		return DispatchIntent{}, err
	}
	var latest DispatchIntent
	found := false
	for _, row := range rows {
		rowItem := attrStr(row, "itemId")
		if rowItem == "" {
			rowItem = attrStr(row, "id")
		}
		if rowItem != "" && rowItem != itemID {
			continue
		}
		intent, err := durableIntentFromRow(row)
		if err != nil {
			return DispatchIntent{}, err
		}
		if intent.ItemID != itemID || intent.Operation != OutboxOperationDispatch {
			continue
		}
		if err := validateDurableIntentNamespace(intent, s.ns); err != nil {
			return DispatchIntent{}, err
		}
		if !found || dispatchIntentNewer(intent, latest) {
			latest, found = intent, true
		}
	}
	if !found {
		return DispatchIntent{}, nil
	}
	return latest, nil
}

func dispatchIntentNewer(candidate, current DispatchIntent) bool {
	candidateTime, candidateErr := time.Parse(time.RFC3339Nano, candidate.CreatedAt)
	currentTime, currentErr := time.Parse(time.RFC3339Nano, current.CreatedAt)
	if candidateErr == nil && currentErr == nil && !candidateTime.Equal(currentTime) {
		return candidateTime.After(currentTime)
	}
	if candidate.CreatedAt != current.CreatedAt {
		return candidate.CreatedAt > current.CreatedAt
	}
	return candidate.AttemptID > current.AttemptID
}

// activeDispatchIntent returns the running attempt an abort may stop. The
// state row's attemptId is authoritative when it is present: a latest-created
// row can already be done, and stale running rows must not become abort
// targets merely because they happen to be newer or older.
func (s *DynamoDurableState) activeDispatchIntent(ctx context.Context, itemID string) (DispatchIntent, error) {
	current := ""
	if row, found, err := s.tbl.get(ctx, s.ns, dynamoRowState+itemID); err != nil {
		return DispatchIntent{}, err
	} else if found {
		current = attrStr(row, "attemptId")
	}
	return s.activeDispatchIntentForAttempt(ctx, itemID, current)
}

func (s *DynamoDurableState) runningDispatchIntents(ctx context.Context, itemID string) ([]DispatchIntent, error) {
	return s.dispatchIntentsWithStatus(ctx, itemID, func(status string) bool {
		return status == OutboxStatusRunning
	})
}

// liveDispatchIntents includes every non-terminal dispatch row. A pending,
// claiming or aborting row can become a harness before an abort replacement is
// safe, so it must participate in the same ambiguity fence as a running row.
func (s *DynamoDurableState) liveDispatchIntents(ctx context.Context, itemID string) ([]DispatchIntent, error) {
	return s.dispatchIntentsWithStatus(ctx, itemID, func(status string) bool {
		switch status {
		case OutboxStatusPending, OutboxStatusRunning, OutboxStatusClaiming, OutboxStatusAborting:
			return true
		default:
			return false
		}
	})
}

func (s *DynamoDurableState) dispatchIntentsWithStatus(ctx context.Context, itemID string, include func(string) bool) ([]DispatchIntent, error) {
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowOutbox)
	if err != nil {
		return nil, err
	}
	var active []DispatchIntent
	for _, row := range rows {
		if !include(attrStr(row, "status")) {
			continue
		}
		rowItem := attrStr(row, "itemId")
		if rowItem == "" {
			rowItem = attrStr(row, "id")
		}
		if rowItem != "" && rowItem != itemID {
			continue
		}
		intent, err := durableIntentFromRow(row)
		if err != nil {
			return nil, err
		}
		if intent.ItemID == itemID && intent.Operation == OutboxOperationDispatch {
			if err := validateDurableIntentNamespace(intent, s.ns); err != nil {
				return nil, err
			}
			active = append(active, intent)
		}
	}
	return active, nil
}

func (s *DynamoDurableState) activeDispatchIntentForAttempt(ctx context.Context, itemID, currentAttempt string) (DispatchIntent, error) {
	active, err := s.runningDispatchIntents(ctx, itemID)
	if err != nil {
		return DispatchIntent{}, err
	}
	if currentAttempt != "" {
		var current []DispatchIntent
		for _, intent := range active {
			if intent.AttemptID == currentAttempt {
				current = append(current, intent)
			}
		}
		if len(current) == 1 {
			return current[0], nil
		}
		if len(current) > 1 {
			return DispatchIntent{}, &errConflict{msg: fmt.Sprintf("item %q has duplicate running rows for current attempt %s", itemID, currentAttempt)}
		}
		// Do not fall back to another running row: the record says a
		// different attempt owns the item, so aborting one would be wrong.
		return DispatchIntent{}, nil
	}
	if len(active) == 0 {
		return DispatchIntent{}, nil
	}
	if len(active) > 1 {
		return DispatchIntent{}, &errConflict{msg: fmt.Sprintf("item %q has %d running dispatch attempts and no current-attempt identity; abort was refused rather than guessing a target", itemID, len(active))}
	}
	return active[0], nil
}

// latestAttempt is retained for callers that only need the attempt identity.
func (s *DynamoDurableState) latestAttempt(ctx context.Context, itemID string) (string, error) {
	latest, err := s.latestDispatchIntent(ctx, itemID)
	if err != nil {
		return "", err
	}
	return latest.AttemptID, nil
}

// intentWorkflowSnapshot finds a definition snapshot already persisted in the
// current attempt's dispatch or attempt document. Outbox and attempt rows are
// both considered: custom attempts can outlive the row a hosted supervisor last
// wrote. Removed rows and other attempts belong to an earlier item generation
// and are never recovery evidence. Without a current attempt identity there is
// no safe fallback; the caller must require a sidecar or migration instead.
func (s *DynamoDurableState) intentWorkflowSnapshot(ctx context.Context, itemID string, currentAttempt ...string) (*workflowDefinitionSnapshot, error) {
	if s.tbl == nil || len(currentAttempt) == 0 || currentAttempt[0] == "" {
		return nil, nil
	}
	attemptID := currentAttempt[0]
	var found *workflowDefinitionSnapshot
	consider := func(item DispatchItem) error {
		if item.DefinitionSnapshot == nil {
			return nil
		}
		snapshot := cloneWorkflowDefinitionSnapshot(*item.DefinitionSnapshot)
		if found != nil && !sameWorkflowDefinitionSnapshot(*found, snapshot) {
			return &errConflict{msg: fmt.Sprintf("item %q has conflicting durable workflow definition snapshots", itemID)}
		}
		found = &snapshot
		return nil
	}
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowOutbox)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		intent, err := durableIntentFromRow(row)
		if err != nil {
			return nil, err
		}
		if intent.ItemID != itemID || intent.Operation != OutboxOperationDispatch || intent.AttemptID != attemptID || attrStr(row, "status") == OutboxStatusRemoved {
			continue
		}
		if err := consider(intent.Item); err != nil {
			return nil, err
		}
		if intent.Launch != nil {
			if err := consider(*intent.Launch); err != nil {
				return nil, err
			}
		}
	}
	attemptRows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowAttempt)
	if err != nil {
		return nil, err
	}
	for _, row := range attemptRows {
		record, err := attemptRecordFromRow(row)
		if err != nil {
			return nil, err
		}
		if record.ItemID != itemID || record.Dispatch.Operation != OutboxOperationDispatch || record.AttemptID != attemptID || record.Status == AttemptStatusRemoved {
			continue
		}
		if err := consider(record.Dispatch.Item); err != nil {
			return nil, err
		}
		if record.Dispatch.Launch != nil {
			if err := consider(*record.Dispatch.Launch); err != nil {
				return nil, err
			}
		}
	}
	return found, nil
}

// transientContextResolutionError marks a failure to obtain context from its
// resolver. It is deliberately not an errInvalid/errConflict: a temporary Git,
// network, or staged-asset failure must leave the recorded workflow retryable.
type transientContextResolutionError struct{ err error }

func (e *transientContextResolutionError) Error() string { return e.err.Error() }
func (e *transientContextResolutionError) Unwrap() error { return e.err }

func contextResolutionFailure(err error) error {
	if err == nil {
		return nil
	}
	var transient *transientContextResolutionError
	if errors.As(err, &transient) {
		return err
	}
	if isPermanentContextError(err) {
		return permanentContextFailure(err)
	}
	return &transientContextResolutionError{err: err}
}

func isTransientContextResolutionError(err error) bool {
	var transient *transientContextResolutionError
	return errors.As(err, &transient)
}

// permanentContextResolutionError marks validation/change failures separately
// from workflow or table failures. The wrapped errInvalid/errConflict retains
// the existing API and hosted-stale behaviour.
type permanentContextResolutionError struct{ err error }

func (e *permanentContextResolutionError) Error() string { return e.err.Error() }
func (e *permanentContextResolutionError) Unwrap() error { return e.err }

func permanentContextFailure(err error) error {
	if err == nil || isTransientContextResolutionError(err) || isPermanentContextResolutionError(err) {
		return err
	}
	return &permanentContextResolutionError{err: err}
}

func isPermanentContextResolutionError(err error) bool {
	var permanent *permanentContextResolutionError
	return errors.As(err, &permanent)
}

func isPermanentContextError(err error) bool {
	if isTransientContextResolutionError(err) {
		return false
	}
	if isPermanentContextResolutionError(err) {
		return true
	}
	var invalid *errInvalid
	var conflict *errConflict
	return errors.As(err, &invalid) || errors.As(err, &conflict)
}

// resolveDispatchContextManifest is the dispatch-side counterpart of
// resolveContextManifest. It keeps resolver failures distinguishable from
// validation failures without changing the context package's public contract.
func resolveDispatchContextManifest(resolver ContextResolver, ids []string) (*ContextManifest, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if resolver == nil {
		return nil, permanentContextFailure(&errInvalid{msg: fmt.Sprintf("context items %s require context.yaml", strings.Join(ids, ", "))})
	}
	manifest, err := resolver.ResolveContext(ids)
	if err != nil {
		return nil, contextResolutionFailure(err)
	}
	if manifest == nil || !sameContextIDs(manifest, ids) {
		return nil, permanentContextFailure(&errInvalid{msg: fmt.Sprintf("context resolver returned a different selection for %s", strings.Join(ids, ", "))})
	}
	resolved := *manifest
	if resolved.Hash == "" {
		// Only a resolver-produced empty hash is normalised. A non-empty
		// incorrect hash is untrusted durable input and is rejected below.
		resolved.withHash()
	}
	if err := validateContextManifest(&resolved); err != nil {
		return nil, permanentContextFailure(&errInvalid{msg: err.Error()})
	}
	return &resolved, nil
}

// reattachRecordedContextManifest reuses the immutable manifest recorded in an
// effective launch. Ordinary resolvers are not called again: doing so could
// fetch a new commit or change the content under recorded progress. The staged
// hosted resolver is the exception; it reattaches process-local assets and is
// still required to prove the same canonical manifest.
func reattachRecordedContextManifest(resolver ContextResolver, recorded *ContextManifest) (*ContextManifest, error) {
	if recorded == nil {
		return nil, nil
	}
	if err := validateContextManifest(recorded); err != nil {
		return nil, permanentContextFailure(&errConflict{msg: fmt.Sprintf("recorded context manifest is invalid: %v", err)})
	}
	_, staged := resolver.(*StagedContextResolver)
	if !staged {
		return recorded.withHash(), nil
	}
	resolved, err := resolveDispatchContextManifest(resolver, contextIDs(recorded))
	if err != nil {
		return nil, err
	}
	if !sameContextManifest(recorded, resolved) {
		return nil, permanentContextFailure(&errConflict{msg: "staged context resolver returned a different manifest"})
	}
	return resolved, nil
}

// hasRecordedWorkflowProgress is the fail-closed legacy-progress predicate.
// Steps and any non-backlog state are durable progress; Step also covers older
// records which carried only the current-step identity. Pending steps alone do
// not establish a context version; workflowProgressContextSelected distinguishes
// them from completed, failed, or running context-selected work.
func hasRecordedWorkflowProgress(state *ItemState) bool {
	return state != nil && (len(state.Steps) > 0 || state.Step != "" || state.State != "" && state.State != StateBacklog)
}

func workflowContextSelected(defs []WorkflowStep) bool {
	for _, def := range defs {
		if len(def.Context) > 0 {
			return true
		}
	}
	return false
}

func workflowProgressContextSelected(state *ItemState, defs []WorkflowStep) bool {
	if state == nil {
		return false
	}
	selected := func(name string) bool {
		for _, def := range defs {
			if def.Name == name && len(def.Context) > 0 {
				return true
			}
		}
		return false
	}
	for _, step := range state.Steps {
		if step.State != StepPending && selected(step.Name) {
			return true
		}
	}
	if len(state.Steps) == 0 && state.Step != "" {
		// Step-only legacy records have no per-step states to inspect.
		return selected(state.Step)
	}
	// A legacy running record with no step list cannot prove which context
	// version it established. Fail closed rather than inventing one.
	return state.State == StateRunning && len(state.Steps) == 0 && workflowContextSelected(defs)
}

func validateWorkflowContextProgress(state *ItemState, defs []WorkflowStep) error {
	if !hasRecordedWorkflowProgress(state) || state.ContextHash != "" || !workflowProgressContextSelected(state, defs) {
		return nil
	}
	return &errConflict{msg: "recorded workflow progress has no context hash; refusing to mix context versions"}
}

// validatedContextHash never computes an identity from a manifest whose own
// hash or contents failed validation. In particular, a non-empty incorrect
// Hash is rejected rather than silently repaired by withHash.
func validatedContextHash(manifest *ContextManifest) (string, error) {
	if manifest == nil {
		return "", nil
	}
	if err := validateContextManifest(manifest); err != nil {
		return "", err
	}
	return contextHash(manifest), nil
}

// validateAttemptContext keeps authored and effective context from being
// silently dropped or substituted while an attempt is admitted.
func validateAttemptContext(item, launch Item) error {
	if err := validateContextManifest(item.Context); err != nil {
		return permanentContextFailure(&errInvalid{msg: fmt.Sprintf("authored context manifest is invalid: %v", err)})
	}
	if err := validateContextManifest(launch.Context); err != nil {
		return permanentContextFailure(&errInvalid{msg: fmt.Sprintf("effective context manifest is invalid: %v", err)})
	}
	if item.Context != nil && !sameContextManifest(item.Context, launch.Context) {
		return permanentContextFailure(&errInvalid{msg: "authored and effective context manifests differ"})
	}
	return nil
}

// durableWorkflowLaunch resolves the next step without changing the durable
// record. The returned launch is the exact item a supervisor should run for
// this attempt; the original item remains in DispatchIntent.Item.
func (s *DynamoDurableState) durableWorkflowLaunch(item Item, state *ItemState) (DispatchItem, string, int, []StepState, error) {
	item = withWorkflowDefault(item, s.defaultWorkflow)
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	defs, ok := s.workflows[item.Workflow]
	if isQualifiedWorkflow(item.Workflow) && (!ok || s.workflowResolver == nil || hasStagedWorkflowResolver(s.workflowResolver)) {
		// A staged hosted resolver must always be consulted, even when an
		// authored or previously overlaid map entry exists. A nil resolver also
		// cannot make an unresolved qualified map entry authoritative.
		var err error
		defs, err = s.resolveWorkflowLocked(item)
		if err != nil {
			return DispatchItem{}, "", -1, nil, &errInvalid{msg: err.Error()}
		}
		ok = true
	}
	if !ok {
		return DispatchItem{}, "", -1, nil, &errInvalid{msg: fmt.Sprintf("item %q names the workflow %q, which workflows.yaml does not define", item.ID, workflowrepo.SafeReferenceForError(item.Workflow))}
	}
	if s.tbl != nil && !s.workflowInputsLoaded && !s.workflowInputsDirty {
		inputs, generations, err := loadDynamoWorkflowInputState(context.Background(), s.tbl, s.ns, item.ID)
		if err != nil {
			return DispatchItem{}, "", -1, nil, err
		}
		s.workflowInputs = cloneWorkflowInputs(inputs)
		s.workflowInputGenerations = generations
		s.workflowInputsDirtyIDs = map[string]bool{}
		s.workflowInputsLoaded = true
	}
	if s.tbl != nil {
		if err := s.ensureWorkflowInputGenerationLocked(context.Background(), item.ID); err != nil {
			return DispatchItem{}, "", -1, nil, err
		}
	}
	sidecarSnapshot, hasSidecarSnapshot := s.workflowInputs[item.ID]
	snapshot := sidecarSnapshot
	hasSnapshot := hasSidecarSnapshot
	recordedProgress := state != nil && len(state.Steps) > 0
	if !recordedProgress {
		// A fresh item has no step history to preserve. Its sidecar or an
		// attached authored snapshot may belong to an earlier item generation;
		// take the current definition instead of applying progress fencing.
		// Durable fresh hosted intents are handled before this function and keep
		// their own exact launch, so this does not weaken that replay contract.
		snapshot = snapshotWorkflowDefinition(item.Workflow, defs)
		hasSnapshot = true
		hasSidecarSnapshot = false
		item.DefinitionSnapshot = nil
	} else {
		if !hasSidecarSnapshot && item.DefinitionSnapshot == nil {
			attemptID := ""
			if state != nil {
				attemptID = state.AttemptID
			}
			recovered, err := s.intentWorkflowSnapshot(context.Background(), item.ID, attemptID)
			if err != nil {
				return DispatchItem{}, "", -1, nil, err
			}
			if recovered != nil {
				snapshot = cloneWorkflowDefinitionSnapshot(*recovered)
				hasSnapshot = true
			}
		}
		if item.DefinitionSnapshot != nil {
			if hasSidecarSnapshot && !sameWorkflowDefinitionSnapshot(sidecarSnapshot, *item.DefinitionSnapshot) {
				return DispatchItem{}, "", -1, nil, &errConflict{msg: fmt.Sprintf("item %q has conflicting durable workflow definition snapshots", item.ID)}
			}
			if !item.DefinitionSnapshot.matches(item.Workflow, defs) {
				return DispatchItem{}, "", -1, nil, &errConflict{msg: fmt.Sprintf("item %q's workflow %q definition changed under its recorded step progress (step name, kind, or input)", item.ID, item.Workflow)}
			}
			snapshot = cloneWorkflowDefinitionSnapshot(*item.DefinitionSnapshot)
			hasSnapshot = true
		}
		if hasSnapshot && !snapshot.matches(item.Workflow, defs) {
			return DispatchItem{}, "", -1, nil, &errConflict{msg: fmt.Sprintf("item %q's workflow %q definition changed under its recorded step progress (step name, kind, or input)", item.ID, item.Workflow)}
		}
	}
	var steps []StepState
	if recordedProgress {
		steps = append([]StepState(nil), state.Steps...)
		if !sameStepNames(recordedStepNames(steps), definitionStepNames(defs)) {
			return DispatchItem{}, "", -1, nil, &errConflict{msg: fmt.Sprintf("item %q's workflow steps no longer match its record", item.ID)}
		}
		if !hasSnapshot {
			return DispatchItem{}, "", -1, nil, &errConflict{msg: legacyWorkflowSnapshotError(item.ID).Error()}
		}
		if !hasSidecarSnapshot {
			if s.workflowInputs == nil {
				s.workflowInputs = map[string]workflowDefinitionSnapshot{}
			}
			s.workflowInputs[item.ID] = cloneWorkflowDefinitionSnapshot(snapshot)
			s.markWorkflowInputDirty(item.ID)
		}
	} else {
		if s.workflowInputs == nil {
			s.workflowInputs = map[string]workflowDefinitionSnapshot{}
		}
		s.workflowInputs[item.ID] = cloneWorkflowDefinitionSnapshot(snapshot)
		s.markWorkflowInputDirty(item.ID)
		steps = initSteps(defs)
	}
	index := nextPendingIndex(steps)
	if index < 0 {
		return DispatchItem{}, "", -1, steps, nil
	}
	step := defs[index]
	if err := validateWorkflowContextProgress(state, defs); err != nil {
		return DispatchItem{}, "", -1, nil, permanentContextFailure(&errConflict{msg: fmt.Sprintf("item %q: %v", item.ID, err)})
	}
	if err := validateContextManifest(item.Context); err != nil {
		return DispatchItem{}, "", -1, nil, permanentContextFailure(&errConflict{msg: fmt.Sprintf("item %q carries an invalid context manifest: %v", item.ID, err)})
	}
	var manifest *ContextManifest
	var err error
	if state != nil && state.ContextHash != "" && item.Context != nil && !sameContextIDs(item.Context, step.Context) {
		return DispatchItem{}, "", -1, nil, permanentContextFailure(&errConflict{msg: fmt.Sprintf("item %q's workflow context selection changed under recorded progress", item.ID)})
	}
	if item.Context != nil && sameContextIDs(item.Context, step.Context) {
		manifest, err = reattachRecordedContextManifest(s.contextResolver, item.Context)
	} else {
		manifest, err = resolveDispatchContextManifest(s.contextResolver, step.Context)
	}
	if err != nil {
		return DispatchItem{}, "", -1, nil, err
	}
	if err := validateContextManifest(manifest); err != nil {
		return DispatchItem{}, "", -1, nil, permanentContextFailure(&errConflict{msg: fmt.Sprintf("item %q has an invalid resolved context manifest: %v", item.ID, err)})
	}
	manifestHash, err := validatedContextHash(manifest)
	if err != nil {
		return DispatchItem{}, "", -1, nil, permanentContextFailure(&errConflict{msg: fmt.Sprintf("item %q has an invalid resolved context manifest: %v", item.ID, err)})
	}
	if state != nil && state.ContextHash != "" && manifestHash != state.ContextHash {
		return DispatchItem{}, "", -1, nil, permanentContextFailure(&errConflict{msg: fmt.Sprintf("item %q's workflow context no longer matches its record", item.ID)})
	}
	launch := item
	launch.DefinitionSnapshot = cloneWorkflowDefinitionSnapshotPtr(&snapshot)
	launch.Context = manifest
	prompt, err := workflowStepPrompt(item, defs, index)
	if err != nil {
		return DispatchItem{}, "", -1, nil, &errInvalid{msg: err.Error()}
	}
	launch.Prompt = prompt
	launch.Run = step.Run
	launch = withStepMetadata(launch, step, index, steps)
	launch.Tags = stepTags(step, item)
	return dispatchItemFromItem(launch), step.Name, index, steps, nil
}

// resolveWorkflowLocked resolves a qualified workflow for durable dispatch.
// The caller holds workflowMu, which also protects the map update.
func (s *DynamoDurableState) resolveWorkflowLocked(item Item) ([]WorkflowStep, error) {
	if s.workflowResolver == nil {
		resolver, err := newWorkflowResolver()
		if err != nil {
			return nil, fmt.Errorf("item %q names workflow %q: %w", item.ID, workflowrepo.SafeReferenceForError(item.Workflow), err)
		}
		s.workflowResolver = resolver
	}
	ref, err := workflowrepo.ParseID(item.Workflow)
	if err != nil {
		return nil, fmt.Errorf("item %q names workflow %q: %w", item.ID, workflowrepo.SafeReferenceForError(item.Workflow), err)
	}
	def, err := s.workflowResolver.Resolve(ref)
	if err != nil {
		return nil, fmt.Errorf("item %q names workflow %q: %w", item.ID, workflowrepo.SafeReferenceForError(item.Workflow), err)
	}
	steps, err := factoryWorkflowSteps(def.ApplyContext())
	if err != nil {
		return nil, fmt.Errorf("item %q names workflow %q: %w", item.ID, item.Workflow, err)
	}
	if s.workflows == nil {
		s.workflows = map[string][]WorkflowStep{}
	}
	s.workflows[item.Workflow] = steps
	return steps, nil
}

func statePointer(state ItemState, present bool) *ItemState {
	if !present {
		return nil
	}
	copy := cloneItemState(state)
	return &copy
}

// Add validates and writes the authored item row and its dispatch intent in
// one transaction. The item row keeps the authored model; the intent carries
// the effective model used by the supervisor.
func (s *DynamoDurableState) Add(ctx context.Context, item Item) error {
	file := fileItemFromItem(item)
	if file.ID == "" {
		return &errInvalid{msg: "the item has no id"}
	}
	if err := checkItemWithWorkflowDefault(file, s.defaultWorkflow); err != nil {
		return &errInvalid{msg: err.Error()}
	}
	if item.Workflow != "" {
		return &errInvalid{msg: fmt.Sprintf("an item naming the workflow %q enters through the items file: the add path carries plain items", workflowrepo.SafeReferenceForError(item.Workflow))}
	}
	snap, err := s.snapshot(ctx)
	if err != nil {
		return err
	}
	removalRow, removalFound, err := s.tbl.get(ctx, s.ns, dynamoRowRemoval+item.ID)
	if err != nil {
		return err
	}
	if _, exists := s.item(snap, item.ID); exists {
		return &errConflict{msg: fmt.Sprintf("the durable backlog already carries an item with id %q", item.ID)}
	}
	record, recorded := snap.records[item.ID]
	if recorded && (record.State == StateDone || record.State == StateFailed) {
		return &errConflict{msg: fmt.Sprintf("item %q is recorded %s: an ended item is not added again", item.ID, record.State)}
	}
	work := item
	if _, err := s.models.resolve(&work); err != nil {
		return &errInvalid{msg: err.Error()}
	}
	work = withWorkflowDefault(work, s.defaultWorkflow)
	var launch *DispatchItem
	var step string
	var stepIndex *int
	if work.Workflow != "" {
		launchItem, stepName, index, _, err := s.durableWorkflowLaunch(work, statePointer(record, recorded))
		if err != nil {
			return err
		}
		if launchItem.ID == "" {
			return &errConflict{msg: fmt.Sprintf("item %q has no pending workflow step", item.ID)}
		}
		launch = &launchItem
		step, stepIndex = stepName, &index
	}
	if s.dispatch == DispatchAgentcore {
		launchItem := work
		if launch != nil {
			launchItem = launch.item()
		}
		stepIndexValue := -1
		if stepIndex != nil {
			stepIndexValue = *stepIndex
		}
		_, err := s.attempts.BeginAttempt(ctx, AttemptRequest{
			Item: item, Launch: launchItem, Step: step, StepIndex: stepIndexValue,
			FactoryAPIURL: s.factoryAPIURL, Workflows: s.workflows, HostedAdmission: true,
			CreateItem: true, ItemPosition: nextDurablePosition(snap.itemRows), ClearRemoval: removalFound,
		})
		return err
	}
	intent, err := s.newIntent(work, OutboxOperationDispatch, "", statePointer(record, recorded), launch)
	if err != nil {
		return err
	}
	// The durable item row and this authored snapshot stay workflow-less;
	// only the step Launch carries an inherited workflow. The authored model
	// remains separate from the effective model used by the launch.
	setIntentAuthoredWorkflow(&intent, item.Workflow)
	intent = withAuthoredModel(intent, item.Model)
	intent.Step, intent.StepIndex = step, stepIndex
	outbox, err := s.outboxWrite(intent)
	if err != nil {
		return err
	}
	now := intent.CreatedAt
	itemWrite := durableWrite{
		kind:  dynamoRowItem + item.ID,
		attrs: durableItemAttrs(fileItemFromItem(item), nextDurablePosition(snap.itemRows), now),
	}
	condition, names, values := durablePutIfAbsent()
	itemWrite.condition, itemWrite.names, itemWrite.values = condition, names, values
	// Re-adding an explicitly removed id is allowed, but the transaction must
	// also prove that no newer removal tombstone appeared after our read. Old
	// outbox rows were marked removed by Remove, so they cannot run against the
	// new item when this fence is cleared.
	fenceWrite := durableRemovalAbsentDelete(item.ID)
	if removalFound {
		fenceWrite = durableDeleteWrite(dynamoRowRemoval+item.ID, removalRow, true)
	}
	return s.commit(ctx, []durableWrite{itemWrite, outbox, fenceWrite})
}

// Remove takes an item out of the hosted durable work list. The item and
// record deletes, the removal tombstone and every pending dispatch/control
// row are committed in one transaction. A tombstone is also the claim fence:
// supervisors include a ConditionCheck for its absence, so a late delivery
// cannot slip between the read and the harness claim. No machine-local path
// is touched; the S3 mirror is cleaned after the durable commit, as in the
// foreground removal contract.
func (s *DynamoDurableState) Remove(ctx context.Context, id string) error {
	snap, err := s.snapshot(ctx)
	if err != nil {
		return err
	}
	_, ok := s.item(snap, id)
	if !ok {
		return missingItem(id)
	}
	state, recorded := snap.records[id]
	if recorded && state.State == StateRunning {
		return &errConflict{msg: fmt.Sprintf("item %q is running: abort it first, then remove it", id)}
	}
	if s.dispatch == DispatchAgentcore {
		pending, err := s.attempts.PendingAttemptStops(ctx)
		if err != nil {
			return err
		}
		for _, attempt := range pending {
			if attempt.ItemID == id {
				return &errConflict{msg: fmt.Sprintf("item %q is waiting for attempt %s to confirm its remote stop before removal", id, attempt.AttemptID)}
			}
		}
		_, markerFound, err := s.tbl.get(ctx, s.ns, dynamoRowAbort+id)
		if err != nil {
			return err
		}
		if markerFound {
			return &errConflict{msg: fmt.Sprintf("item %q still has an abort fence; wait for the AgentCore stop confirmation before removal", id)}
		}
	}

	// Pending work can be removed safely because Remove fences its rows. A
	// running, claiming or aborting attempt cannot: the caller must abort it
	// first, otherwise a harness or a replacement could outlive the removal.
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowOutbox)
	if err != nil {
		return err
	}
	now := s.timestamp()
	writes := make([]durableWrite, 0, len(rows)+3)
	for _, row := range rows {
		intent, err := durableIntentFromRow(row)
		if err != nil {
			return err
		}
		if intent.ItemID != id {
			continue
		}
		if err := validateDurableIntentNamespace(intent, s.ns); err != nil {
			return err
		}
		status := attrStr(row, "status")
		switch status {
		case OutboxStatusRunning, OutboxStatusClaiming, OutboxStatusAborting:
			if intent.Operation == OutboxOperationDispatch || intent.Operation == OutboxOperationAbort {
				return &errConflict{msg: fmt.Sprintf("item %q has an active hosted attempt: abort it first, then remove it", id)}
			}
		case OutboxStatusPending:
			if intent.Operation != OutboxOperationDispatch && intent.Operation != OutboxOperationAbort {
				continue
			}
			attrs, err := durableIntentRow(intent, OutboxStatusRemoved)
			if err != nil {
				return err
			}
			attrs["updatedAt"] = sAttr(now)
			writes = append(writes, durableWrite{
				kind: dynamoRowOutbox + intent.AttemptID, attrs: attrs,
				condition: "#s = :pending", names: map[string]string{"#s": "status"},
				values: map[string]types.AttributeValue{":pending": sAttr(OutboxStatusPending)},
			})
		}
	}

	itemWrite := durableDeleteWrite(dynamoRowItem+id, snap.itemRows[id], true)
	stateWrite := durableDeleteWrite(dynamoRowState+id, snap.stateRows[id], recorded)
	if !recorded {
		// A delete with no condition would also succeed if a concurrent claim
		// created the record after our snapshot. Refuse that race instead.
		stateWrite.condition = "attribute_not_exists(#k)"
		stateWrite.names = map[string]string{"#k": "k"}
		stateWrite.values = nil
	} else {
		durableAttemptCondition(&stateWrite, attrStr(snap.stateRows[id], "attemptId"))
	}
	condition, names, values := durablePutIfAbsent()
	fenceWrite := durableWrite{
		kind: dynamoRowRemoval + id,
		attrs: map[string]types.AttributeValue{
			"id": sAttr(id), "removedAt": sAttr(now), "updatedAt": sAttr(now),
			"itemUpdatedAt": sAttr(attrStr(snap.itemRows[id], "updatedAt")),
		},
		condition: condition, names: names, values: values,
	}
	writes = append([]durableWrite{itemWrite, stateWrite, fenceWrite}, writes...)
	if _, err := s.commitWithWorkflowSnapshots(ctx, writes, id, map[string]bool{id: true}, []string{}...); err != nil {
		return err
	}

	if s.objects != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		for _, prefix := range []string{id + ".log", id + "/"} {
			if err := s.objects.deletePrefix(cleanupCtx, prefix); err != nil {
				// The foreground store treats log cleanup as best-effort after
				// the item has left the work list. Keep that contract rather
				// than returning a second, misleading removal refusal.
				s.log.Error("removing the kept output", slog.String("item", id), slog.String("error", err.Error()))
			}
		}
	}
	return nil
}

// agentcoreDispatchCommitted reports whether another hosted admission has
// already committed a dispatch for the item. It is used only to make concurrent
// EnsureBacklog cold starts idempotent; it never turns a different error into a
// successful seed.
func (s *DynamoDurableState) agentcoreDispatchCommitted(ctx context.Context, authored Item) (bool, error) {
	itemRow, found, err := s.tbl.get(ctx, s.ns, dynamoRowItem+authored.ID)
	if err != nil || !found {
		return false, err
	}
	priority := int(attrNum(itemRow, "priority"))
	current := Item{
		ID: attrStr(itemRow, "id"), Prompt: attrStr(itemRow, "prompt"),
		Workflow: attrStr(itemRow, "workflow"), Dir: attrStr(itemRow, "dir"),
		Model: attrStr(itemRow, "model"), Tags: attrList(itemRow, "tags"), Priority: priority,
	}
	if current.ID == "" {
		current.ID = authored.ID
	}
	if current.Model != authored.Model || current.Priority != authored.Priority ||
		!sameDispatchLaunch(dispatchItemFromItem(current), dispatchItemFromItem(authored)) {
		return false, nil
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
		if err := validateDurableIntentNamespace(intent, s.ns); err != nil {
			return false, err
		}
		if intent.ItemID == authored.ID && intent.Operation == OutboxOperationDispatch &&
			intent.Async && intent.Dispatch && intent.Item.Priority == authored.Priority &&
			sameDispatchLaunch(intent.Item, dispatchItemFromItem(authored)) {
			return true, nil
		}
	}
	return false, nil
}

// EnsureBacklog seeds the staged items into a newly provisioned namespace.
// It is deliberately additive: an existing item, record or dispatch is never
// rewritten, and an ended or actively running item is left for the normal
// recovery/reconciliation path. Each missing item and its first dispatch are
// committed in one conditional transaction, so another API cold start can
// safely repeat the seed.
func (s *DynamoDurableState) EnsureBacklog(ctx context.Context, items []Item) error {
	if err := ValidateWorkflows(s.workflows); err != nil {
		return fmt.Errorf("validating staged factory workflows: %v", err)
	}
	if s.defaultWorkflow != "" && !isQualifiedWorkflow(s.defaultWorkflow) {
		if _, ok := s.workflows[s.defaultWorkflow]; !ok {
			return fmt.Errorf("workflow.default names the workflow %q, which workflows.yaml does not define", workflowrepo.SafeReferenceForError(s.defaultWorkflow))
		}
	}
	if err := CheckItemsWorkflows(items, s.workflows); err != nil {
		return fmt.Errorf("validating staged factory items: %v", err)
	}
	if err := ValidateHostedModelsWithRules(items, s.models); err != nil {
		return err
	}
	snap, err := s.snapshot(ctx)
	if err != nil {
		return err
	}
	outboxRows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowOutbox)
	if err != nil {
		return err
	}
	hasDispatch := map[string]bool{}
	for _, row := range outboxRows {
		intent, err := durableIntentFromRow(row)
		if err != nil {
			return err
		}
		if intent.Operation == OutboxOperationDispatch {
			hasDispatch[intent.ItemID] = true
		}
	}

	nextPos := nextDurablePosition(snap.itemRows)
	for _, authored := range items {
		work := authored
		if _, err := s.models.resolve(&work); err != nil {
			return &errInvalid{msg: err.Error()}
		}
		work = withWorkflowDefault(work, s.defaultWorkflow)
		record, recorded := snap.records[authored.ID]
		_, itemExists := s.item(snap, authored.ID)
		_, removalFound, err := s.tbl.get(ctx, s.ns, dynamoRowRemoval+authored.ID)
		if err != nil {
			return err
		}
		// A staged file is an initial/backfill source, not a reason to
		// resurrect an ended, removed or already-dispatched item. An explicit
		// API add is the only operation that clears a removal fence.
		if removalFound || hasDispatch[authored.ID] || (recorded && record.State != StateBacklog) {
			continue
		}

		var launch *DispatchItem
		var step string
		var stepIndex *int
		if work.Workflow != "" {
			launchItem, stepName, index, _, err := s.durableWorkflowLaunch(work, statePointer(record, recorded))
			if err != nil {
				return err
			}
			if launchItem.ID == "" {
				continue
			}
			launch = &launchItem
			step, stepIndex = stepName, &index
		}
		if s.dispatch == DispatchAgentcore {
			// Infrastructure-only bootstrap has no runtime credential reference.
			// Leave staged items unseeded until deploy configures admission; an
			// explicit API Add/Retry still fails closed through BeginAttempt.
			if s.attempts.credentials == nil {
				continue
			}
			launchItem := work
			if launch != nil {
				launchItem = launch.item()
			}
			stepIndexValue := -1
			if stepIndex != nil {
				stepIndexValue = *stepIndex
			}
			_, err := s.attempts.BeginAttempt(ctx, AttemptRequest{
				Item: authored, Launch: launchItem, Step: step, StepIndex: stepIndexValue,
				FactoryAPIURL: s.factoryAPIURL, Workflows: s.workflows, HostedAdmission: true,
				CreateItem: !itemExists, ItemPosition: nextPos,
			})
			if err != nil {
				_, conflict := err.(*errConflict)
				if conflict || err == errHostedFargateSuperseded {
					_, removalNow, removalErr := s.tbl.get(ctx, s.ns, dynamoRowRemoval+authored.ID)
					if removalErr != nil {
						return removalErr
					}
					if removalNow {
						continue
					}
					committed, checkErr := s.agentcoreDispatchCommitted(ctx, authored)
					if checkErr != nil {
						return checkErr
					}
					if committed {
						if !itemExists {
							nextPos++
						}
						continue
					}
				}
				return err
			}
			if !itemExists {
				nextPos++
			}
			continue
		}
		intent, err := s.newIntent(work, OutboxOperationDispatch, "", statePointer(record, recorded), launch)
		if err != nil {
			return err
		}
		setIntentAuthoredWorkflow(&intent, authored.Workflow)
		intent = withAuthoredModel(intent, authored.Model)
		intent.Step, intent.StepIndex = step, stepIndex
		outbox, err := s.outboxWrite(intent)
		if err != nil {
			return err
		}
		writes := []durableWrite{outbox, durableRemovalAbsentDelete(authored.ID)}
		if !itemExists {
			itemWrite := durableWrite{
				kind:  dynamoRowItem + authored.ID,
				attrs: durableItemAttrs(fileItemFromItem(authored), nextPos, intent.CreatedAt),
			}
			condition, names, values := durablePutIfAbsent()
			itemWrite.condition, itemWrite.names, itemWrite.values = condition, names, values
			writes = append([]durableWrite{itemWrite}, writes...)
		}
		snapshotPuts, commitErr := s.commitWithWorkflowSnapshots(ctx, writes, "", nil, authored.ID)
		if commitErr != nil {
			// A concurrent cold start may have won the same conditional
			// seed. Treat that as success only when the lifecycle rows and
			// every snapshot in this transaction are actually visible with
			// the requested documents and no removal tombstone.
			if _, conflict := commitErr.(*errConflict); conflict {
				if err := s.verifyWorkflowSnapshotCommit(ctx, snapshotPuts); err != nil {
					return commitErr
				}
				_, removalNow, removalErr := s.tbl.get(ctx, s.ns, dynamoRowRemoval+authored.ID)
				if removalErr != nil {
					return removalErr
				}
				if removalNow {
					continue
				}
				if itemExists {
					if _, found, getErr := s.tbl.get(ctx, s.ns, dynamoRowOutbox+intent.AttemptID); getErr != nil {
						return getErr
					} else if found {
						continue
					}
				} else {
					_, itemFound, itemErr := s.tbl.get(ctx, s.ns, dynamoRowItem+authored.ID)
					if itemErr != nil {
						return itemErr
					}
					_, outboxFound, outboxErr := s.tbl.get(ctx, s.ns, dynamoRowOutbox+intent.AttemptID)
					if outboxErr != nil {
						return outboxErr
					}
					if itemFound && outboxFound {
						continue
					}
				}
			}
			return commitErr
		}
		if !itemExists {
			nextPos++
		}
	}
	// Each admitted item commits its own snapshot with its lifecycle rows.
	// Do not flush unrelated dirty cache entries here: a large backlog must
	// not turn one seed into a DynamoDB-sized transaction.
	return nil
}

// SetPriority changes only the item row and writes a non-dispatch audit
// intent in the same transaction. Other fields and the record stay untouched.
func (s *DynamoDurableState) SetPriority(ctx context.Context, id string, priority int) error {
	snap, err := s.snapshot(ctx)
	if err != nil {
		return err
	}
	item, ok := s.item(snap, id)
	if !ok {
		return missingItem(id)
	}
	row := snap.itemRows[id]
	item.Priority = priority
	record, recorded := snap.records[id]
	intent, err := s.newIntent(item, OutboxOperationPriority, "", statePointer(record, recorded), nil)
	if err != nil {
		return err
	}
	outbox, err := s.outboxWrite(intent)
	if err != nil {
		return err
	}
	attrs := make(map[string]types.AttributeValue, len(row)+2)
	for name, value := range row {
		attrs[name] = value
	}
	attrs["priority"] = nAttr(int64(priority))
	attrs["updatedAt"] = sAttr(intent.CreatedAt)
	itemWrite := durablePutWrite(dynamoRowItem+id, attrs, row, true)
	return s.commit(ctx, []durableWrite{itemWrite, outbox, durableRemovalGuard(id)})
}

// recordedWorkflowLaunchContext recovers the effective manifest from the
// durable dispatch history. Snapshot item rows deliberately contain no resolved
// context, so Retry must not reconstruct one from the authored row alone.
func (s *DynamoDurableState) recordedWorkflowLaunchContext(ctx context.Context, id string, state *ItemState) (*ContextManifest, error) {
	if state == nil || state.ContextHash == "" {
		return nil, nil
	}
	latest, err := s.latestDispatchIntent(ctx, id)
	if err != nil {
		return nil, err
	}
	if latest.Item.Context != nil {
		return nil, permanentContextFailure(&errConflict{msg: fmt.Sprintf("item %q has context in its authored dispatch", id)})
	}
	if latest.Launch == nil || latest.Launch.Context == nil {
		if s.attempts != nil {
			manifest, err := s.attempts.AttemptContextManifest(ctx, id, state.ContextHash)
			if err != nil {
				return nil, err
			}
			if manifest != nil {
				return manifest, nil
			}
		}
		// A context-bearing progress row must never fall back to a fresh Git
		// resolution. The history read can lag the attempt write, so leave the
		// failed item retryable and let a later Retry recover the recorded
		// manifest instead of mixing a newly resolved commit into progress.
		return nil, &transientContextResolutionError{err: fmt.Errorf("item %q's recorded context manifest is not available yet", id)}
	}
	hash, err := validatedContextHash(latest.Launch.Context)
	if err != nil {
		return nil, permanentContextFailure(&errConflict{msg: fmt.Sprintf("item %q has an invalid recorded launch context: %v", id, err)})
	}
	if hash != state.ContextHash {
		return nil, permanentContextFailure(&errConflict{msg: fmt.Sprintf("item %q's recorded launch context no longer matches its progress", id)})
	}
	return latest.Launch.Context, nil
}

// Retry returns a failed item to the backlog and writes a fresh dispatch
// intent. A workflow's failed steps become pending, preserving completed
// steps, and the launch names the step that will run next.
func (s *DynamoDurableState) Retry(ctx context.Context, id string) error {
	snap, err := s.snapshot(ctx)
	if err != nil {
		return err
	}
	item, ok := s.item(snap, id)
	if !ok {
		return missingItem(id)
	}
	state, recorded := snap.records[id]
	if !recorded || state.State != StateFailed {
		current := StateBacklog
		if recorded {
			current = state.State
		}
		return &errConflict{msg: fmt.Sprintf("item %q is not failed: it is %s", id, current)}
	}
	work := item
	if _, err := s.models.resolve(&work); err != nil {
		return &errInvalid{msg: err.Error()}
	}
	work = withWorkflowDefault(work, s.defaultWorkflow)
	workflow := work.Workflow != ""
	if workflow && recorded {
		recordedContext, err := s.recordedWorkflowLaunchContext(ctx, id, &state)
		if err != nil {
			return err
		}
		work.Context = recordedContext
	}
	hasSteps := workflow && hasRecordedWorkflowProgress(&state)
	var nextState ItemState
	var stateWrite durableWrite
	var launch *DispatchItem
	var step string
	var stepIndex *int
	if !workflow && len(state.Steps) > 0 {
		// A removed workflow must not turn retry into deletion of the record
		// that binds the old steps to their definition snapshot. An inherited
		// default is still an effective workflow and is handled by hasSteps.
		return &errConflict{msg: fmt.Sprintf("item %q has recorded workflow steps but no longer names a workflow; restore the workflow or remove the item", id)}
	}
	if hasSteps {
		nextState = cloneItemState(state)
		nextState.State = StateBacklog
		nextState.Why = ""
		nextState.EndedAt = ""
		nextState.Session = ""
		for i := range nextState.Steps {
			if nextState.Steps[i].State == StepFailed {
				nextState.Steps[i] = StepState{Name: nextState.Steps[i].Name, State: StepPending}
			}
		}
		syncStep(&nextState)
		attrs, err := durableStateAttrsPreservingRow(id, nextState, s.timestamp(), snap.stateRows[id])
		if err != nil {
			return err
		}
		stateWrite = durablePutWrite(dynamoRowState+id, attrs, snap.stateRows[id], true)
	} else {
		stateWrite = durableDeleteWrite(dynamoRowState+id, snap.stateRows[id], recorded)
	}
	if workflow {
		launchItem, stepName, index, _, err := s.durableWorkflowLaunch(work, statePointer(nextState, hasSteps))
		if err != nil {
			return err
		}
		if launchItem.ID != "" {
			launch = &launchItem
			step, stepIndex = stepName, &index
		} else if item.Workflow == "" {
			return &errConflict{msg: fmt.Sprintf("item %q has no pending step in its default workflow", id)}
		}
	}
	if s.dispatch == DispatchAgentcore {
		launchItem := work
		if launch != nil {
			launchItem = launch.item()
		}
		stepIndexValue := -1
		if stepIndex != nil {
			stepIndexValue = *stepIndex
		}
		retryState := ItemState{State: StateBacklog}
		if hasSteps {
			retryState = nextState
		}
		_, err := s.attempts.BeginAttempt(ctx, AttemptRequest{
			Item: item, Launch: launchItem, Step: step, StepIndex: stepIndexValue,
			FactoryAPIURL: s.factoryAPIURL, Workflows: s.workflows, HostedAdmission: true,
			Retry: true, RetryState: &retryState,
		})
		return err
	}
	durableAttemptCondition(&stateWrite, attrStr(snap.stateRows[id], "attemptId"))
	intent, err := s.newIntent(work, OutboxOperationDispatch, "", statePointer(nextState, hasSteps), launch)
	if err != nil {
		return err
	}
	setIntentAuthoredWorkflow(&intent, item.Workflow)
	intent = withAuthoredModel(intent, item.Model)
	intent.Step, intent.StepIndex = step, stepIndex
	outbox, err := s.outboxWrite(intent)
	if err != nil {
		return err
	}
	// Use one timestamp for the record and intent where a record stands.
	if hasSteps {
		attrs, err := durableStateAttrsPreservingRow(id, nextState, intent.CreatedAt, snap.stateRows[id])
		if err != nil {
			return err
		}
		stateWrite.attrs = attrs
	}
	_, err = s.commitWithWorkflowSnapshots(ctx, []durableWrite{stateWrite, outbox, durableRemovalGuard(id)}, "", nil, id)
	return err
}

// Abort records the backlog transition, an abort ask, and an abort intent in
// one transaction. The hosted API cannot signal a local child; the supervisor
// consumes the intent and owns the actual ECS task stop. The state and marker
// conditions make this a claim: a concurrent abort cannot overwrite the
// current attempt or consume a newer request.
func (s *DynamoDurableState) Abort(ctx context.Context, id string) error {
	snap, err := s.snapshot(ctx)
	if err != nil {
		return err
	}
	item, ok := s.item(snap, id)
	if !ok {
		return missingItem(id)
	}
	state, recorded := snap.records[id]
	if !recorded || state.State != StateRunning {
		current := StateBacklog
		if recorded {
			current = state.State
		}
		return &errConflict{msg: fmt.Sprintf("item %q is not running: it is %s", id, current)}
	}
	currentAttempt := attrStr(snap.stateRows[id], "attemptId")
	active, err := s.activeDispatchIntentForAttempt(ctx, id, currentAttempt)
	if err != nil {
		return err
	}
	if active.AttemptID == "" {
		return &errConflict{msg: fmt.Sprintf("item %q has no active hosted dispatch attempt to abort", id)}
	}
	if s.dispatch == DispatchAgentcore {
		if !active.Async {
			return &errConflict{msg: fmt.Sprintf("item %q's active dispatch is not an AgentCore attempt", id)}
		}
		live, err := s.liveDispatchIntents(ctx, id)
		if err != nil {
			return err
		}
		if len(live) > 1 {
			return &errConflict{msg: fmt.Sprintf("item %q has %d active dispatch attempts; abort was refused before changing state", id, len(live))}
		}
		// AbortAttempt writes the attempt fence, abort marker and async control
		// intent atomically. The AgentCore pipe dispatcher performs the remote
		// stop; no ECS TaskARN is invented for a custom runtime session.
		return s.attempts.AbortAttempt(ctx, id, active.AttemptID, "")
	}
	if active.TaskARN == "" {
		return &errConflict{msg: fmt.Sprintf("item %q's supervisor has not registered its ECS task yet: retry the abort", id)}
	}
	if !validECSTaskARN(active.TaskARN) {
		return &errConflict{msg: fmt.Sprintf("item %q's active dispatch has an invalid ECS task ARN", id)}
	}
	// A running row is not proof that its ECS task is dead. Refuse an
	// ambiguous abort before changing the record, marker or outbox: starting a
	// replacement behind another potentially live harness could duplicate work.
	live, err := s.liveDispatchIntents(ctx, id)
	if err != nil {
		return err
	}
	if len(live) > 1 {
		return &errConflict{msg: fmt.Sprintf("item %q has %d active dispatch attempts; abort was refused before changing state", id, len(live))}
	}
	var nextState ItemState
	var stateWrite durableWrite
	workflow := withWorkflowDefault(item, s.defaultWorkflow).Workflow != "" && len(state.Steps) > 0
	if workflow {
		nextState = backToBacklogLocked(state, state.Step)
		attrs, err := durableStateAttrsPreservingRow(id, nextState, s.timestamp(), snap.stateRows[id])
		if err != nil {
			return err
		}
		stateWrite = durablePutWrite(dynamoRowState+id, attrs, snap.stateRows[id], true)
	} else {
		stateWrite = durableDeleteWrite(dynamoRowState+id, snap.stateRows[id], recorded)
	}
	durableAttemptCondition(&stateWrite, currentAttempt)
	abortItem := item
	switch {
	case active.AuthoredModel != nil:
		// New intents distinguish the authored value from the effective one;
		// preserve the effective value exactly, including an explicitly empty
		// one, rather than resolving a newer default. Async AgentCore launches
		// may carry their effective override on Launch.
		if active.Async && active.Launch != nil {
			abortItem.Model = active.Launch.Model
		} else {
			if active.Launch != nil && active.Launch.Model != active.Item.Model {
				return &errConflict{msg: fmt.Sprintf("item %q has conflicting effective models in its active dispatch; back up the state and rewrite the intent", id)}
			}
			abortItem.Model = active.Item.Model
		}
	case active.Item.Model != "":
		abortItem.Model = active.Item.Model
	case active.Launch != nil && active.Launch.Model != "":
		abortItem.Model = active.Launch.Model
	case item.Model != "":
		abortItem.Model = item.Model
	default:
		return &errInvalid{msg: fmt.Sprintf("item %q has no unambiguous effective model in its active dispatch; back up the state and rewrite the intent before aborting", id)}
	}
	intent, err := s.newIntent(abortItem, OutboxOperationAbort, active.AttemptID, statePointer(state, recorded), nil)
	if err != nil {
		return err
	}
	intent = withAuthoredModel(intent, item.Model)
	intent.TargetTaskARN = active.TaskARN
	if workflow {
		attrs, err := durableStateAttrsPreservingRow(id, nextState, intent.CreatedAt, snap.stateRows[id])
		if err != nil {
			return err
		}
		stateWrite.attrs = attrs
	}
	outbox, err := s.outboxWrite(intent)
	if err != nil {
		return err
	}
	condition, names, values := durablePutIfAbsent()
	abortWrite := durableWrite{
		kind: dynamoRowAbort + id,
		attrs: map[string]types.AttributeValue{
			"id": sAttr(id), "requestedAt": sAttr(intent.CreatedAt),
			"attemptId": sAttr(intent.AttemptID), "targetAttemptId": sAttr(active.AttemptID),
			"targetTaskArn": sAttr(active.TaskARN),
		},
		condition: condition, names: names, values: values,
	}
	return s.commit(ctx, []durableWrite{stateWrite, abortWrite, outbox, durableRemovalGuard(id)})
}
