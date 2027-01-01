// The shared state: the backlog, the records, the abort asks and the
// lease, standing in one namespace of one DynamoDB table, with the kept
// logs mirrored to S3 where the section names a bucket. The lease is what
// keeps the single-writer contract true across machines: one factory holds
// it, heartbeats it every pass, and a second factory is refused naming the
// holder. The state is machine-portable by intent — the namespace names
// the work, not the path — so a process that dies anywhere leaves the work
// where another process, on any machine that can reach the table, can pick
// it up with the same eyes.
package factory

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/smithy-go"
)

// Row kinds key the namespace's rows by sort-key prefix.
const (
	dynamoRowItem     = "item#"
	dynamoRowState    = "state#"
	dynamoRowAbort    = "abort#"
	dynamoRowLease    = "lease"
	dynamoRowWorkflow = "workflow#"
)

// dynamoTable is the seam the shared state works the table through.
// The lease's conditional writes carry its own verbs rather than
// expression strings, so the semantics a fake answers for are the lease's,
// not a parser's; the AWS implementation builds the expressions.
type dynamoTable interface {
	// get reads one row; ok false where it stands nowhere.
	get(ctx context.Context, ns, kind string) (map[string]types.AttributeValue, bool, error)
	put(ctx context.Context, ns, kind string, attrs map[string]types.AttributeValue) error
	del(ctx context.Context, ns, kind string) error
	// queryPrefix reads every row whose kind key starts with prefix.
	queryPrefix(ctx context.Context, ns, prefix string) ([]map[string]types.AttributeValue, error)
	// acquireLease takes the namespace's lease: ok where it is now held,
	// false with the current holder named where it is not. A lease whose
	// heartbeat has lapsed is acquirable; the holder's own lease is
	// re-taken, so a crash-restart on the same machine is not locked out
	// by its own ghost.
	acquireLease(ctx context.Context, ns, holder string, expiresAt int64) (bool, string, error)
	// renewLease heartbeats the lease: ok false with the current holder
	// named where the lease is no longer ours.
	renewLease(ctx context.Context, ns, holder string, expiresAt int64) (bool, string, error)
	// releaseLease gives up the lease, best-effort: only our own.
	releaseLease(ctx context.Context, ns, holder string)
}

// dynamoConditionalWriter is implemented by the real AWS table. Lifecycle
// snapshot changes use dynamoTransactor; this seam also supports conditional
// standalone deletes without an unconditional fallback.
type dynamoConditionalWriter interface {
	putIfAbsent(ctx context.Context, ns string, write durableWrite) error
	deleteIfMatches(ctx context.Context, ns string, write durableWrite) error
}

// newDynamoTable resolves the client the shared state signs with and
// names the table it works. A test seam.
var newDynamoTable = func(ctx context.Context, table string) (dynamoTable, error) {
	cfg, err := loadFactoryAWSConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("resolving the AWS configuration for the state table %s: %v", table, err)
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	return &awsTable{table: table, client: dynamodb.NewFromConfig(cfg)}, nil
}

// errUnreachable wraps the table reads that say the table is not there to
// be worked, naming the shape it needs.
func errUnreachable(table string, err error) error {
	var ae smithy.APIError
	if errors.As(err, &ae) && (ae.ErrorCode() == "ResourceNotFoundException" || ae.ErrorCode() == "AccessDeniedException" || ae.ErrorCode() == "UnrecognizedClientException") {
		return fmt.Errorf("the state table %s does not answer: %v — stand the table up first (partition key ns, sort key k, both strings) and grant the run's identity read-write access; spinloop never creates it", table, err)
	}
	return fmt.Errorf("working the state table %s: %v", table, err)
}

// awsTable is the real seam: one DynamoDB table, expressions built here.
type awsTable struct {
	table  string
	client *dynamodb.Client
}

func (t *awsTable) key(ns, kind string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{
		"ns": &types.AttributeValueMemberS{Value: ns},
		"k":  &types.AttributeValueMemberS{Value: kind},
	}
}

func (t *awsTable) get(ctx context.Context, ns, kind string) (map[string]types.AttributeValue, bool, error) {
	out, err := t.client.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      aws.String(t.table),
		Key:            t.key(ns, kind),
		ConsistentRead: aws.Bool(true),
	})
	if err != nil {
		return nil, false, errUnreachable(t.table, err)
	}
	if out.Item == nil {
		return nil, false, nil
	}
	return out.Item, true, nil
}

func (t *awsTable) put(ctx context.Context, ns, kind string, attrs map[string]types.AttributeValue) error {
	item := t.key(ns, kind)
	for k, v := range attrs {
		item[k] = v
	}
	_, err := t.client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(t.table),
		Item:      item,
	})
	if err != nil {
		return errUnreachable(t.table, err)
	}
	return nil
}

func (t *awsTable) del(ctx context.Context, ns, kind string) error {
	_, err := t.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: aws.String(t.table),
		Key:       t.key(ns, kind),
	})
	if err != nil {
		return errUnreachable(t.table, err)
	}
	return nil
}

// putIfAbsent applies the condition carried by write. New snapshot rows use
// durablePutIfAbsent; an identical existing row uses its generation condition
// so a compare-and-write cannot resurrect or overwrite a concurrent generation.
// It returns the SDK error so the caller can distinguish a lost race from a
// table fault without adding a transaction to the surrounding state change.
func (t *awsTable) putIfAbsent(ctx context.Context, ns string, write durableWrite) error {
	item := t.key(ns, write.kind)
	for name, value := range write.attrs {
		item[name] = value
	}
	condition := write.condition
	if condition == "" {
		condition = "attribute_not_exists(#k)"
	}
	input := &dynamodb.PutItemInput{
		TableName:           aws.String(t.table),
		Item:                item,
		ConditionExpression: aws.String(condition),
	}
	if len(write.names) > 0 {
		input.ExpressionAttributeNames = write.names
	} else {
		input.ExpressionAttributeNames = map[string]string{"#k": "k"}
	}
	if len(write.values) > 0 {
		input.ExpressionAttributeValues = write.values
	}
	_, err := t.client.PutItem(ctx, input)
	return err
}

// deleteIfMatches applies the condition read by the snapshot writer. The
// document condition is included by the caller for legacy rows as well.
func (t *awsTable) deleteIfMatches(ctx context.Context, ns string, write durableWrite) error {
	input := &dynamodb.DeleteItemInput{
		TableName: aws.String(t.table),
		Key:       t.key(ns, write.kind),
	}
	if write.condition != "" {
		input.ConditionExpression = aws.String(write.condition)
	}
	if len(write.names) > 0 {
		input.ExpressionAttributeNames = write.names
	}
	if len(write.values) > 0 {
		input.ExpressionAttributeValues = write.values
	}
	_, err := t.client.DeleteItem(ctx, input)
	return err
}

func (t *awsTable) queryPrefix(ctx context.Context, ns, prefix string) ([]map[string]types.AttributeValue, error) {
	var out []map[string]types.AttributeValue
	var start map[string]types.AttributeValue
	for {
		resp, err := t.client.Query(ctx, &dynamodb.QueryInput{
			TableName:              aws.String(t.table),
			ConsistentRead:         aws.Bool(true),
			KeyConditionExpression: aws.String("#ns = :ns AND begins_with (#k, :p)"),
			ExpressionAttributeNames: map[string]string{
				"#ns": "ns", "#k": "k",
			},
			ExpressionAttributeValues: map[string]types.AttributeValue{
				":ns": &types.AttributeValueMemberS{Value: ns},
				":p":  &types.AttributeValueMemberS{Value: prefix},
			},
			ExclusiveStartKey: start,
		})
		if err != nil {
			return nil, errUnreachable(t.table, err)
		}
		out = append(out, resp.Items...)
		if resp.LastEvaluatedKey == nil {
			return out, nil
		}
		start = resp.LastEvaluatedKey
	}
}

// leaseWrite is the lease's conditional write. DynamoDB faults an
// ExpressionAttributeValues entry or ExpressionAttributeNames alias the
// expressions do not mention — an error only a real table (or a faithful
// emulator) ever shows — so every part rides along only when its own
// expression names it. The epoch bumps on acquisition alone; a renewal
// must not look like a new hold, so `fresh` adorns the acquire write and
// nothing else, and both conditions check the clock with :now so a
// renewal whose heartbeat arrived after its term is lost, not silent.
func (t *awsTable) leaseWrite(ctx context.Context, ns, holder string, expiresAt int64, condition string, fresh bool) error {
	values := map[string]types.AttributeValue{
		":holder": &types.AttributeValueMemberS{Value: holder},
		":exp":    &types.AttributeValueMemberN{Value: strconv.FormatInt(expiresAt, 10)},
		":now":    &types.AttributeValueMemberN{Value: strconv.FormatInt(time.Now().UTC().Unix(), 10)},
	}
	set := "SET #h = :holder, #x = :exp"
	names := map[string]string{"#h": "holder", "#x": "expiresAt"}
	if fresh {
		values[":zero"] = &types.AttributeValueMemberN{Value: "0"}
		values[":one"] = &types.AttributeValueMemberN{Value: "1"}
		set += ", #e = if_not_exists(#e, :zero) + :one"
		names["#e"] = "epoch"
	}
	_, err := t.client.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                 aws.String(t.table),
		Key:                       t.key(ns, dynamoRowLease),
		UpdateExpression:          aws.String(set),
		ConditionExpression:       aws.String(condition),
		ExpressionAttributeNames:  names,
		ExpressionAttributeValues: values,
	})
	return err
}

func (t *awsTable) acquireLease(ctx context.Context, ns, holder string, expiresAt int64) (bool, string, error) {
	// Take the lease where it stands unheld, lapsed, or our own.
	err := t.leaseWrite(ctx, ns, holder, expiresAt,
		"attribute_not_exists(#h) OR #h = :holder OR #x < :now", true)
	if err == nil {
		return true, "", nil
	}
	var ae smithy.APIError
	if errors.As(err, &ae) && ae.ErrorCode() == "ConditionalCheckFailedException" {
		held, who := t.leaseHolder(ctx, ns)
		if held {
			return false, who, nil
		}
		return false, "", errUnreachable(t.table, err)
	}
	return false, "", errUnreachable(t.table, err)
}

func (t *awsTable) renewLease(ctx context.Context, ns, holder string, expiresAt int64) (bool, string, error) {
	// Renew where the lease still stands ours and in its term: a
	// heartbeat that arrives after the term has lapsed is a loss, so the
	// next holder's open never races a still-working predecessor.
	err := t.leaseWrite(ctx, ns, holder, expiresAt, "#h = :holder AND #x >= :now", false)
	if err == nil {
		return true, "", nil
	}
	var ae smithy.APIError
	if errors.As(err, &ae) && ae.ErrorCode() == "ConditionalCheckFailedException" {
		held, who := t.leaseHolder(ctx, ns)
		// Our own name on a failed renewal is the lapse, not a rival:
		// answer unnamed, the way Renew words a lapse.
		if held && who != holder {
			return false, who, nil
		}
		return false, "", nil
	}
	return false, "", errUnreachable(t.table, err)
}

// leaseHolder reads who stands on the lease now, for the error that names
// them. An unparseable read answers "unknown" — the refusal stands, the
// name is a courtesy.
func (t *awsTable) leaseHolder(ctx context.Context, ns string) (bool, string) {
	row, ok, err := t.get(ctx, ns, dynamoRowLease)
	if err != nil || !ok {
		return false, ""
	}
	return true, attrStr(row, "holder")
}

func (t *awsTable) releaseLease(ctx context.Context, ns, holder string) {
	_, _ = t.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName:                aws.String(t.table),
		Key:                      t.key(ns, dynamoRowLease),
		ConditionExpression:      aws.String("#h = :holder"),
		ExpressionAttributeNames: map[string]string{"#h": "holder"},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":holder": &types.AttributeValueMemberS{Value: holder},
		},
	})
}

// attrStr / attrNum / attrList read one attribute out of a row, an absent
// or oddly-typed attribute reading as zero.
func attrStr(row map[string]types.AttributeValue, name string) string {
	if s, ok := row[name].(*types.AttributeValueMemberS); ok {
		return s.Value
	}
	return ""
}

// rejectLegacyItemRow checks presence, not just a non-empty value. An old row
// with an empty instructions attribute is still a row that must be migrated,
// not a prompt-less item to reinterpret.
func rejectLegacyItemRow(row map[string]types.AttributeValue) error {
	if _, found := row["instructions"]; !found {
		return nil
	}
	return legacyInstructionsError(fmt.Sprintf("durable item row %q", attrStr(row, "id")), true)
}

// dynamoWorkflowSnapshotGeneration is the row shape observed when a
// snapshot was loaded. observed distinguishes an observed absence from a
// cache entry that has never been read. The document and updatedAt attributes
// pin the generation in subsequent conditional writes and deletes.
type dynamoWorkflowSnapshotGeneration struct {
	row      map[string]types.AttributeValue
	found    bool
	observed bool
}

func cloneDynamoWorkflowRow(row map[string]types.AttributeValue) map[string]types.AttributeValue {
	if row == nil {
		return nil
	}
	cloned := make(map[string]types.AttributeValue, len(row))
	for name, value := range row {
		cloned[name] = value
	}
	return cloned
}

// loadDynamoWorkflowInputState reads the sidecar rows used to bind recorded
// workflow progress to the exact step inputs that produced it. ids are the
// item ids whose absence was observed by the same query; recording those
// absences lets a later delete fail if a new generation appears before it.
func loadDynamoWorkflowInputState(ctx context.Context, tbl dynamoTable, ns string, ids ...string) (map[string]workflowDefinitionSnapshot, map[string]dynamoWorkflowSnapshotGeneration, error) {
	inputs := map[string]workflowDefinitionSnapshot{}
	generations := map[string]dynamoWorkflowSnapshotGeneration{}
	if tbl == nil {
		return inputs, generations, nil
	}
	rows, err := tbl.queryPrefix(ctx, ns, dynamoRowWorkflow)
	if err != nil {
		return nil, nil, err
	}
	for _, row := range rows {
		id := attrStr(row, "id")
		doc := attrStr(row, "doc")
		if id == "" || doc == "" {
			return nil, nil, legacyWorkflowSnapshotError(id)
		}
		var snapshot workflowDefinitionSnapshot
		if err := rejectLegacyJSONInstructions([]byte(doc), fmt.Sprintf("durable workflow definition row %q", id), true); err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal([]byte(doc), &snapshot); err != nil {
			return nil, nil, fmt.Errorf("the durable workflow definition row for item %q is invalid: %v", id, err)
		}
		if snapshot.Workflow == "" || len(snapshot.Steps) == 0 {
			return nil, nil, legacyWorkflowSnapshotError(id)
		}
		for _, step := range snapshot.Steps {
			if step.Name == "" || (step.Kind != "prompt" && step.Kind != "run") || step.Fingerprint == "" {
				return nil, nil, legacyWorkflowSnapshotError(id)
			}
		}
		inputs[id] = snapshot
		generations[id] = dynamoWorkflowSnapshotGeneration{row: cloneDynamoWorkflowRow(row), found: true, observed: true}
	}
	for _, id := range ids {
		if _, found := generations[id]; !found {
			generations[id] = dynamoWorkflowSnapshotGeneration{observed: true}
		}
	}
	return cloneWorkflowInputs(inputs), generations, nil
}

// loadDynamoWorkflowInputs retains the read-only helper used by backlog
// loading. Writers use loadDynamoWorkflowInputState so they retain the exact
// generations they observed.
func loadDynamoWorkflowInputs(ctx context.Context, tbl dynamoTable, ns string) (map[string]workflowDefinitionSnapshot, error) {
	inputs, _, err := loadDynamoWorkflowInputState(ctx, tbl, ns)
	return inputs, err
}

// workflowSnapshotGenerationCondition pins row presence, the complete
// snapshot document, and the complete updatedAt presence/value. In
// particular, an absent updatedAt is not a wildcard for a timestamped
// replacement row.
func workflowSnapshotGenerationCondition(row map[string]types.AttributeValue, doc string) (string, map[string]string, map[string]types.AttributeValue) {
	condition := "attribute_exists(#k) AND #doc = :doc"
	names := map[string]string{"#k": "k", "#doc": "doc"}
	values := map[string]types.AttributeValue{":doc": sAttr(doc)}
	if updatedAt, present := row["updatedAt"]; present {
		condition += " AND #updatedAt = :updatedAt"
		names["#updatedAt"] = "updatedAt"
		values[":updatedAt"] = updatedAt
	} else {
		condition += " AND attribute_not_exists(#updatedAt)"
		names["#updatedAt"] = "updatedAt"
	}
	return condition, names, values
}

// addWorkflowSnapshotGenerationCondition is retained for callers that build
// a durableWrite incrementally. New snapshot writes use the complete helper
// above so row presence is explicit as well.
func addWorkflowSnapshotGenerationCondition(write *durableWrite, row map[string]types.AttributeValue, doc string) {
	if write.condition != "" {
		write.condition += " AND "
	}
	write.condition += "#doc = :doc"
	if write.names == nil {
		write.names = map[string]string{}
	}
	write.names["#doc"] = "doc"
	if write.values == nil {
		write.values = map[string]types.AttributeValue{}
	}
	write.values[":doc"] = sAttr(doc)
	if _, present := row["updatedAt"]; !present {
		write.condition += " AND attribute_not_exists(#updatedAt)"
		write.names["#updatedAt"] = "updatedAt"
	} else if attrStr(row, "updatedAt") == "" {
		// Preserve an explicitly present empty legacy timestamp as a value,
		// rather than treating it as an absent attribute.
		write.condition += " AND #updatedAt = :updatedAt"
		write.names["#updatedAt"] = "updatedAt"
		write.values[":updatedAt"] = row["updatedAt"]
	}
}

func dynamoWorkflowSnapshotPutWrite(id string, snapshot workflowDefinitionSnapshot, generation dynamoWorkflowSnapshotGeneration) (durableWrite, error) {
	if !generation.observed {
		return durableWrite{}, fmt.Errorf("workflow definition snapshot for item %q has no observed generation", id)
	}
	doc, err := json.Marshal(snapshot)
	if err != nil {
		return durableWrite{}, err
	}
	kind := dynamoRowWorkflow + id
	if generation.found {
		if generation.row == nil {
			return durableWrite{}, fmt.Errorf("workflow definition snapshot for item %q has an invalid observed generation", id)
		}
		// Pin the observed old document, not the requested new one. A valid
		// definition edit must be able to replace its snapshot, while a writer
		// holding an older generation still fails after a replacement lands.
		condition, names, values := workflowSnapshotGenerationCondition(generation.row, attrStr(generation.row, "doc"))
		return durableWrite{kind: kind, attrs: map[string]types.AttributeValue{
			"id": sAttr(id), "workflow": sAttr(snapshot.Workflow), "doc": sAttr(string(doc)), "updatedAt": sAttr(stampClock()),
		}, condition: condition, names: names, values: values}, nil
	}
	condition, names, values := durablePutIfAbsent()
	return durableWrite{kind: kind, attrs: map[string]types.AttributeValue{
		"id": sAttr(id), "workflow": sAttr(snapshot.Workflow), "doc": sAttr(string(doc)), "updatedAt": sAttr(stampClock()),
	}, condition: condition, names: names, values: values}, nil
}

func dynamoWorkflowSnapshotDeleteWrite(id string, generation dynamoWorkflowSnapshotGeneration) (durableWrite, error) {
	if !generation.observed {
		return durableWrite{}, fmt.Errorf("workflow definition snapshot for item %q has no observed generation", id)
	}
	kind := dynamoRowWorkflow + id
	if generation.found {
		if generation.row == nil {
			return durableWrite{}, fmt.Errorf("workflow definition snapshot for item %q has an invalid observed generation", id)
		}
		condition, names, values := workflowSnapshotGenerationCondition(generation.row, attrStr(generation.row, "doc"))
		return durableWrite{delete: true, kind: kind, condition: condition, names: names, values: values}, nil
	}
	// An observed absence is a fence too: a row installed after that
	// observation makes the conditional delete fail instead of deleting the
	// new generation. When the row is still absent this is a successful no-op.
	condition, names, values := durablePutIfAbsent()
	return durableWrite{delete: true, kind: kind, condition: condition, names: names, values: values}, nil
}

// saveDynamoWorkflowInputsWithGenerations persists snapshots and their
// removal fences. When observed is supplied, its generations are authoritative:
// reading a row at save time could otherwise bless a newer generation and let
// this writer overwrite it. Each snapshot is committed with its removal guard
// in a separate bounded transaction; standalone persistence is not one
// lifecycle transition and must not exceed DynamoDB's 100-action limit.
func saveDynamoWorkflowInputsWithGenerations(ctx context.Context, tbl dynamoTable, ns string, inputs map[string]workflowDefinitionSnapshot, observed ...map[string]dynamoWorkflowSnapshotGeneration) (map[string]dynamoWorkflowSnapshotGeneration, error) {
	if tbl == nil {
		return nil, fmt.Errorf("the durable workflow definition state has no table")
	}
	if len(observed) > 1 {
		return nil, fmt.Errorf("snapshot persistence accepts at most one observed-generation map")
	}
	var observedGenerations map[string]dynamoWorkflowSnapshotGeneration
	if len(observed) == 1 {
		observedGenerations = observed[0]
	}
	generations := make(map[string]dynamoWorkflowSnapshotGeneration, len(inputs))
	missing := make([]string, 0, len(inputs))
	for id := range inputs {
		if observedGenerations != nil {
			if generation, ok := observedGenerations[id]; ok {
				if !generation.observed {
					return nil, fmt.Errorf("workflow definition snapshot for item %q has an invalid observed generation", id)
				}
				generations[id] = generation
				continue
			}
		}
		missing = append(missing, id)
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		_, loaded, err := loadDynamoWorkflowInputState(ctx, tbl, ns, missing...)
		if err != nil {
			return nil, err
		}
		for _, id := range missing {
			generation, ok := loaded[id]
			if !ok {
				// The loader records an observed absence for every requested id.
				generation = dynamoWorkflowSnapshotGeneration{observed: true}
			}
			generations[id] = generation
		}
	}

	committed := make(map[string]dynamoWorkflowSnapshotGeneration, len(inputs))
	for _, id := range sortedWorkflowInputIDs(inputs) {
		state := &DynamoDurableState{
			tbl: tbl, ns: ns,
			workflowInputs:           map[string]workflowDefinitionSnapshot{id: cloneWorkflowDefinitionSnapshot(inputs[id])},
			workflowInputGenerations: map[string]dynamoWorkflowSnapshotGeneration{id: generations[id]},
			workflowInputsDirtyIDs:   map[string]bool{id: true},
			workflowInputsDirty:      true,
			workflowInputsLoaded:     true,
		}
		if err := state.persistWorkflowInputs(ctx); err != nil {
			return committed, err
		}
		if !state.workflowInputsLoaded {
			// An idempotent conflict was reconciled by rereading the table. Do
			// not adopt those rows as this writer's deletion generations.
			continue
		}
		committed[id] = state.workflowInputGenerations[id]
	}
	return committed, nil
}

func saveDynamoWorkflowInputs(ctx context.Context, tbl dynamoTable, ns string, inputs map[string]workflowDefinitionSnapshot) error {
	_, err := saveDynamoWorkflowInputsWithGenerations(ctx, tbl, ns, inputs)
	return err
}

// deleteDynamoWorkflowInput deletes only the generation supplied by the
// caller. Omitting that generation is an error rather than a fresh read:
// reading at deletion time could bless a newer row installed after the
// snapshot was originally observed.
func deleteDynamoWorkflowInput(ctx context.Context, tbl dynamoTable, ns, id string, expected ...dynamoWorkflowSnapshotGeneration) error {
	if tbl == nil {
		return fmt.Errorf("the durable workflow definition state has no table")
	}
	if len(expected) != 1 || !expected[0].observed {
		return fmt.Errorf("deleting workflow definition snapshot for item %q requires its observed generation", id)
	}
	write, err := dynamoWorkflowSnapshotDeleteWrite(id, expected[0])
	if err != nil {
		return err
	}
	if writer, ok := tbl.(dynamoConditionalWriter); ok {
		if err := writer.deleteIfMatches(ctx, ns, write); err != nil {
			return durableConditionalConflict(err)
		}
		return nil
	}
	if tx, ok := tbl.(dynamoTransactor); ok {
		if err := transactDurableWrites(ctx, tx, ns, []durableWrite{write}); err != nil {
			return durableConditionalConflict(err)
		}
		return nil
	}
	return fmt.Errorf("the durable workflow definition table cannot provide conditional snapshot deletes")
}

func (s *dynamoStore) loadWorkflowInputs(ids ...string) (map[string]workflowDefinitionSnapshot, error) {
	inputs, generations, err := loadDynamoWorkflowInputState(context.Background(), s.w.tbl, s.w.ns, ids...)
	if err != nil {
		return nil, err
	}
	s.workflowInputMu.Lock()
	if s.workflowInputGenerations == nil {
		s.workflowInputGenerations = map[string]dynamoWorkflowSnapshotGeneration{}
	}
	for id, generation := range generations {
		s.workflowInputGenerations[id] = generation
	}
	s.workflowInputMu.Unlock()
	return inputs, nil
}

func (s *dynamoStore) saveWorkflowInputs(inputs map[string]workflowDefinitionSnapshot) error {
	s.workflowInputMu.Lock()
	observed := make(map[string]dynamoWorkflowSnapshotGeneration, len(s.workflowInputGenerations))
	for id, generation := range s.workflowInputGenerations {
		observed[id] = generation
	}
	s.workflowInputMu.Unlock()
	generations, err := saveDynamoWorkflowInputsWithGenerations(context.Background(), s.w.tbl, s.w.ns, inputs, observed)
	s.workflowInputMu.Lock()
	if s.workflowInputGenerations == nil {
		s.workflowInputGenerations = map[string]dynamoWorkflowSnapshotGeneration{}
	}
	for id, generation := range generations {
		s.workflowInputGenerations[id] = generation
	}
	s.workflowInputMu.Unlock()
	return err
}

func (s *dynamoStore) workflowInputGeneration(id string) (dynamoWorkflowSnapshotGeneration, bool) {
	s.workflowInputMu.Lock()
	defer s.workflowInputMu.Unlock()
	generation, observed := s.workflowInputGenerations[id]
	return generation, observed
}

// observeWorkflowInput captures a generation for an item added after startup.
// It never replaces an existing observation; in particular, Add must not bless
// a row installed by another writer after this store last loaded the item.
func (s *dynamoStore) observeWorkflowInput(id string) error {
	s.workflowInputMu.Lock()
	_, observed := s.workflowInputGenerations[id]
	s.workflowInputMu.Unlock()
	if observed {
		return nil
	}
	row, found, err := s.w.tbl.get(context.Background(), s.w.ns, dynamoRowWorkflow+id)
	if err != nil {
		return err
	}
	generation := dynamoWorkflowSnapshotGeneration{row: cloneDynamoWorkflowRow(row), found: found, observed: true}
	s.workflowInputMu.Lock()
	defer s.workflowInputMu.Unlock()
	if s.workflowInputGenerations == nil {
		s.workflowInputGenerations = map[string]dynamoWorkflowSnapshotGeneration{}
	}
	if _, alreadyObserved := s.workflowInputGenerations[id]; !alreadyObserved {
		s.workflowInputGenerations[id] = generation
	}
	return nil
}

func (s *dynamoStore) markWorkflowInputRemoved(id string) {
	s.workflowInputMu.Lock()
	defer s.workflowInputMu.Unlock()
	if s.workflowInputGenerations == nil {
		s.workflowInputGenerations = map[string]dynamoWorkflowSnapshotGeneration{}
	}
	s.workflowInputGenerations[id] = dynamoWorkflowSnapshotGeneration{observed: true}
}

func (s *dynamoStore) deleteWorkflowInput(id string) error {
	s.workflowInputMu.Lock()
	generation, observed := s.workflowInputGenerations[id]
	s.workflowInputMu.Unlock()
	if !observed {
		return fmt.Errorf("deleting workflow definition snapshot for item %q requires its observed generation", id)
	}
	if err := deleteDynamoWorkflowInput(context.Background(), s.w.tbl, s.w.ns, id, generation); err != nil {
		return err
	}
	s.workflowInputMu.Lock()
	if s.workflowInputGenerations == nil {
		s.workflowInputGenerations = map[string]dynamoWorkflowSnapshotGeneration{}
	}
	s.workflowInputGenerations[id] = dynamoWorkflowSnapshotGeneration{observed: true}
	s.workflowInputMu.Unlock()
	return nil
}

// pruneRecordAndWorkflowInput removes an externally pruned item's record and
// snapshot as one conditional transition. The item-absence check prevents a
// concurrent re-add from having its new record or snapshot deleted. No fresh
// read replaces an already observed snapshot generation.
func (s *dynamoStore) pruneRecordAndWorkflowInput(id string) error {
	ctx := context.Background()
	tx, transactional := s.w.tbl.(dynamoTransactor)
	if !transactional {
		return fmt.Errorf("pruning item %q and its workflow snapshot requires a conditional DynamoDB transaction", id)
	}
	_, itemFound, err := s.w.tbl.get(ctx, s.w.ns, dynamoRowItem+id)
	if err != nil {
		return err
	}
	if itemFound {
		return &errConflict{msg: fmt.Sprintf("item %q was re-added before its old record could be pruned", id)}
	}
	stateRow, stateFound, err := s.w.tbl.get(ctx, s.w.ns, dynamoRowState+id)
	if err != nil {
		return err
	}
	if stateFound {
		_, owner, _, err := decodeStateRow(stateRow, id)
		if err != nil {
			return err
		}
		if owner != "" && s.attempts != nil {
			info, err := s.stateAttemptInfo(ctx, id, owner)
			if err != nil {
				return err
			}
			if !info.terminal && !info.legacy {
				return &errConflict{msg: fmt.Sprintf("item %q has an active attempt; refusing to prune its record", id)}
			}
		}
	}

	s.workflowInputMu.Lock()
	generation, observed := s.workflowInputGenerations[id]
	s.workflowInputMu.Unlock()
	if !observed {
		// With no prior observation, only an observed absence is safe to use.
		// An existing row must be loaded and its generation explicitly adopted
		// by the caller rather than silently blessed here.
		_, found, err := s.w.tbl.get(ctx, s.w.ns, dynamoRowWorkflow+id)
		if err != nil {
			return err
		}
		if found {
			return fmt.Errorf("pruning item %q requires its observed workflow snapshot generation", id)
		}
		generation = dynamoWorkflowSnapshotGeneration{observed: true}
	}
	writes := make([]durableWrite, 0, 4)
	if stateFound {
		condition, names, values := stateRowExactCondition(stateRow, "", "")
		writes = append(writes, durableWrite{delete: true, kind: dynamoRowState + id, condition: condition, names: names, values: values})
	} else {
		condition, names, _ := durablePutIfAbsent()
		writes = append(writes, durableWrite{check: true, kind: dynamoRowState + id, condition: condition, names: names})
	}
	snapshotDelete, err := dynamoWorkflowSnapshotDeleteWrite(id, generation)
	if err != nil {
		return err
	}
	writes = append(writes, snapshotDelete)
	condition, names, _ := durablePutIfAbsent()
	writes = append(writes, durableWrite{check: true, kind: dynamoRowItem + id, condition: condition, names: names})
	if err := transactDurableWrites(ctx, tx, s.w.ns, writes); err != nil {
		return durableConditionalConflict(err)
	}
	s.workflowInputMu.Lock()
	if s.workflowInputGenerations == nil {
		s.workflowInputGenerations = map[string]dynamoWorkflowSnapshotGeneration{}
	}
	s.workflowInputGenerations[id] = dynamoWorkflowSnapshotGeneration{observed: true}
	s.workflowInputMu.Unlock()
	return nil
}

func attrNum(row map[string]types.AttributeValue, name string) int64 {
	if n, ok := row[name].(*types.AttributeValueMemberN); ok {
		v, _ := strconv.ParseInt(n.Value, 10, 64)
		return v
	}
	return 0
}

func attrList(row map[string]types.AttributeValue, name string) []string {
	if l, ok := row[name].(*types.AttributeValueMemberSS); ok {
		return l.Value
	}
	return nil
}

func sAttr(v string) types.AttributeValue { return &types.AttributeValueMemberS{Value: v} }
func nAttr(v int64) types.AttributeValue {
	return &types.AttributeValueMemberN{Value: strconv.FormatInt(v, 10)}
}

// stampClock is the stamp a row rewrite carries; a variable so tests can
// tell one write from the next without racing the clock's second.
var stampClock = func() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// dynamoState is one namespace of one table, shared by the backlog and
// the store that work it.
type dynamoState struct {
	tbl dynamoTable
	ns  string
}

func (w *dynamoState) now() int64 { return time.Now().UTC().Unix() }

// --- backlog ---

// dynamoBacklog is the backlog as the namespace's item rows: Load reads
// them in position order, PutAll rewrites the set whole the way the run's
// file rewrite always did.
type dynamoBacklog struct {
	w *dynamoState

	defaultWorkflow string
	fp              string // the fingerprint of the rows the last Load saw
}

// dynamoWorkflowSnapshotRemoval binds a snapshot deletion to the same
// transaction as the backlog removal that owns it.
type dynamoWorkflowSnapshotRemoval struct {
	id         string
	generation dynamoWorkflowSnapshotGeneration
}

func (b *dynamoBacklog) fingerprint(rows []map[string]types.AttributeValue) string {
	var sb strings.Builder
	for _, r := range rows {
		sb.WriteString(attrStr(r, "id"))
		sb.WriteString("\x00")
		sb.WriteString(attrStr(r, "updatedAt"))
		sb.WriteString("\x00")
	}
	return sb.String()
}

// rows reads the item rows in position order.
func (b *dynamoBacklog) rows(ctx context.Context) ([]map[string]types.AttributeValue, error) {
	rows, err := b.w.tbl.queryPrefix(ctx, b.w.ns, dynamoRowItem)
	if err != nil {
		return nil, err
	}
	sortItemsByPos(rows,
		func(r map[string]types.AttributeValue) int64 { return attrNum(r, "pos") },
		func(r map[string]types.AttributeValue) string { return attrStr(r, "id") })
	return rows, nil
}

func (b *dynamoBacklog) Changed() (bool, error) {
	rows, err := b.rows(context.Background())
	if err != nil {
		return false, err
	}
	return b.fingerprint(rows) != b.fp, nil
}

func (b *dynamoBacklog) DefaultWorkflow() string { return b.defaultWorkflow }

func (b *dynamoBacklog) Load() ([]Item, error) {
	ctx := context.Background()
	rows, err := b.rows(ctx)
	if err != nil {
		return nil, err
	}
	files := make([]fileItem, 0, len(rows))
	for _, r := range rows {
		if err := rejectLegacyItemRow(r); err != nil {
			return nil, err
		}
		priority := int(attrNum(r, "priority"))
		files = append(files, fileItem{
			ID:       attrStr(r, "id"),
			Prompt:   attrStr(r, "prompt"),
			Workflow: attrStr(r, "workflow"),
			Dir:      attrStr(r, "dir"),
			Model:    attrStr(r, "model"),
			Tags:     attrList(r, "tags"),
			Priority: &priority,
		})
	}
	items, err := parseItems(marshalFiles(files), b.defaultWorkflow)
	if err != nil {
		return nil, fmt.Errorf("the backlog of namespace %q: %v", b.w.ns, err)
	}
	inputs, err := loadDynamoWorkflowInputs(ctx, b.w.tbl, b.w.ns)
	if err != nil {
		return nil, err
	}
	attachWorkflowInputsToItems(items, inputs)
	b.fp = b.fingerprint(rows)
	return items, nil
}

func (b *dynamoBacklog) PutAll(items []fileItem) error {
	return b.putAll(items, nil)
}

// PutAllWithReadds is PutAll with an explicit set of ids being added again.
// Only those ids may clear a removal tombstone; an ordinary stale write must
// never resurrect an item removed through the hosted API.
func (b *dynamoBacklog) PutAllWithReadds(items []fileItem, readds map[string]bool) error {
	return b.putAll(items, readds)
}

// PutAllWithWorkflowSnapshotRemoval removes an item and its workflow snapshot
// in one conditional transaction. The caller supplies the generation observed
// immediately before the transaction; no fresh read can bless a newer row.
func (b *dynamoBacklog) PutAllWithWorkflowSnapshotRemoval(items []fileItem, id string, generation dynamoWorkflowSnapshotGeneration) error {
	return b.putAll(items, nil, dynamoWorkflowSnapshotRemoval{id: id, generation: generation})
}

func (b *dynamoBacklog) putAll(items []fileItem, readds map[string]bool, snapshotRemovals ...dynamoWorkflowSnapshotRemoval) error {
	ctx := context.Background()
	have, err := b.rows(ctx)
	if err != nil {
		return err
	}
	current := make(map[string]map[string]types.AttributeValue, len(have))
	for _, row := range have {
		current[attrStr(row, "id")] = row
	}
	keep := map[string]bool{}
	now := stampClock()
	attrsFor := func(i int, f fileItem) map[string]types.AttributeValue {
		return durableItemAttrs(f, i, now)
	}
	tx, transactional := b.w.tbl.(dynamoTransactor)
	if len(snapshotRemovals) > 0 && !transactional {
		return fmt.Errorf("removing an item with its workflow snapshot requires a conditional DynamoDB transaction")
	}
	if transactional {
		removalRows, err := b.w.tbl.queryPrefix(ctx, b.w.ns, dynamoRowRemoval)
		if err != nil {
			return err
		}
		removals := make(map[string]map[string]types.AttributeValue, len(removalRows))
		for _, row := range removalRows {
			removals[attrStr(row, "id")] = row
		}
		writes := make([]durableWrite, 0, len(items)+len(have)*2)
		for i, f := range items {
			keep[f.ID] = true
			row := current[f.ID]
			var write durableWrite
			if row != nil {
				write = durablePutWrite(dynamoRowItem+f.ID, attrsFor(i, f), row, true)
			} else {
				condition, names, values := durablePutIfAbsent()
				write = durableWrite{kind: dynamoRowItem + f.ID, attrs: attrsFor(i, f), condition: condition, names: names, values: values}
			}
			writes = append(writes, write)
			if readds[f.ID] {
				removal := removals[f.ID]
				if removal != nil {
					writes = append(writes, durableDeleteWrite(dynamoRowRemoval+f.ID, removal, true))
				} else {
					condition, names, _ := durablePutIfAbsent()
					writes = append(writes, durableWrite{delete: true, kind: dynamoRowRemoval + f.ID, condition: condition, names: names})
				}
			} else {
				writes = append(writes, durableRemovalGuard(f.ID))
			}
		}
		for _, row := range have {
			id := attrStr(row, "id")
			if keep[id] {
				continue
			}
			writes = append(writes, durableDeleteWrite(dynamoRowItem+id, row, true))
			condition, names, values := durablePutIfAbsent()
			writes = append(writes, durableWrite{
				kind: dynamoRowRemoval + id,
				attrs: map[string]types.AttributeValue{
					"id": sAttr(id), "removedAt": sAttr(now), "updatedAt": sAttr(now),
					"itemUpdatedAt": sAttr(attrStr(row, "updatedAt")),
				},
				condition: condition, names: names, values: values,
			})
		}
		for _, removal := range snapshotRemovals {
			if removal.id == "" {
				return fmt.Errorf("a workflow snapshot removal needs an item id")
			}
			if !durableRemovalWritePresent(writes, removal.id) {
				writes = append(writes, durableRemovalGuard(removal.id))
			}
			write, err := dynamoWorkflowSnapshotDeleteWrite(removal.id, removal.generation)
			if err != nil {
				return err
			}
			writes = append(writes, write)
		}
		if err := transactDurableWrites(ctx, tx, b.w.ns, writes); err != nil {
			return durableConditionalConflict(err)
		}
	} else {
		// Lightweight table fakes may not implement transactions. Production
		// DynamoDB always takes the transactional path above.
		for i, f := range items {
			keep[f.ID] = true
			if err := b.w.tbl.put(ctx, b.w.ns, dynamoRowItem+f.ID, attrsFor(i, f)); err != nil {
				return err
			}
		}
		for _, row := range have {
			if id := attrStr(row, "id"); !keep[id] {
				if err := b.w.tbl.del(ctx, b.w.ns, dynamoRowItem+id); err != nil {
					return err
				}
				if err := b.w.tbl.put(ctx, b.w.ns, dynamoRowRemoval+id, map[string]types.AttributeValue{
					"id": sAttr(id), "removedAt": sAttr(now), "updatedAt": sAttr(now),
					"itemUpdatedAt": sAttr(attrStr(row, "updatedAt")),
				}); err != nil {
					return err
				}
			}
		}
		for id := range readds {
			if readds[id] {
				if err := b.w.tbl.del(ctx, b.w.ns, dynamoRowRemoval+id); err != nil {
					return err
				}
			}
		}
	}
	fresh, err := b.rows(ctx)
	if err != nil {
		return err
	}
	b.fp = b.fingerprint(fresh)
	return nil
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func (b *dynamoBacklog) PendingAborts() ([]string, error) {
	rows, err := b.w.tbl.queryPrefix(context.Background(), b.w.ns, dynamoRowAbort)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, attrStr(r, "id"))
	}
	sort.Strings(ids)
	return ids, nil
}

func attemptAbortMarkerFromRowChecked(row map[string]types.AttributeValue) (AttemptAbortMarker, error) {
	var marker AttemptAbortMarker
	for _, field := range []struct {
		name   string
		target *string
	}{
		{"id", &marker.ItemID},
		{"attemptId", &marker.ControlAttemptID},
		{"targetAttemptId", &marker.TargetAttemptID},
		{"claimId", &marker.ClaimID},
		{"requestedAt", &marker.RequestedAt},
	} {
		value, _, err := stateStringAttribute(row, field.name, field.name == "id")
		if err != nil {
			return marker, err
		}
		*field.target = value
	}
	if marker.ItemID == "" {
		return marker, fmt.Errorf("the abort marker has no item identity")
	}
	return marker, nil
}

func attemptAbortMarkerFromRow(row map[string]types.AttributeValue) AttemptAbortMarker {
	marker, _ := attemptAbortMarkerFromRowChecked(row)
	return marker
}

// attemptAbortMarkerMatches is an exact generation comparison. Empty control
// and timestamp fields are values to match, not wildcards.
func attemptAbortMarkerMatches(row map[string]types.AttributeValue, marker AttemptAbortMarker) bool {
	current, err := attemptAbortMarkerFromRowChecked(row)
	if err != nil {
		return false
	}
	return current == marker
}

// attemptAbortMarkerAdoptionMatches permits only a targetless legacy row with
// an unchanged, nonempty generation identity. The caller supplies the current
// attempt/claim identity; a replacement marker cannot be adopted by accident.
func attemptAbortMarkerAdoptionMatches(row map[string]types.AttributeValue, marker AttemptAbortMarker) bool {
	current, err := attemptAbortMarkerFromRowChecked(row)
	if err != nil || current.TargetAttemptID != "" || current.ClaimID != "" || marker.TargetAttemptID == "" || marker.ClaimID == "" {
		return false
	}
	if current.RequestedAt == "" && current.ControlAttemptID == "" {
		return false
	}
	return current.RequestedAt == marker.RequestedAt && current.ControlAttemptID == marker.ControlAttemptID
}

func (b *dynamoBacklog) PendingAbortMarkers() ([]AttemptAbortMarker, error) {
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	rows, err := b.w.tbl.queryPrefix(ctx, b.w.ns, dynamoRowAbort)
	if err != nil {
		return nil, err
	}
	markers := make([]AttemptAbortMarker, 0, len(rows))
	for _, row := range rows {
		marker, err := attemptAbortMarkerFromRowChecked(row)
		if err != nil {
			return nil, err
		}
		markers = append(markers, marker)
	}
	return markers, nil
}

// putAbortMarkerIfAbsent writes a marker without replacing an existing request.
// A conditional insert that loses must produce either the committed winner or
// an error; an absent reread is never an acknowledgement.
func (b *dynamoBacklog) putAbortMarkerIfAbsent(attrs map[string]types.AttributeValue, requireConditional bool) (map[string]types.AttributeValue, bool, error) {
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	id := attrStr(attrs, "id")
	row, found, err := b.w.tbl.get(ctx, b.w.ns, dynamoRowAbort+id)
	if err != nil {
		return nil, false, err
	}
	if found {
		return row, true, nil
	}
	condition, names, values := durablePutIfAbsent()
	write := durableWrite{kind: dynamoRowAbort + id, attrs: attrs, condition: condition, names: names, values: values}
	if tx, ok := b.w.tbl.(dynamoTransactor); ok {
		if err := transactDurableWrites(ctx, tx, b.w.ns, []durableWrite{write}); err != nil {
			if isConditionalTransactionError(err) {
				row, found, getErr := b.w.tbl.get(ctx, b.w.ns, dynamoRowAbort+id)
				if getErr != nil {
					return nil, false, getErr
				}
				if !found {
					return nil, false, fmt.Errorf("the abort marker insert for item %q was not committed", id)
				}
				return row, true, nil
			}
			return nil, false, err
		}
		row, found, getErr := b.w.tbl.get(ctx, b.w.ns, dynamoRowAbort+id)
		if getErr != nil {
			return nil, false, getErr
		}
		if !found {
			return nil, false, fmt.Errorf("the abort marker insert for item %q was not committed", id)
		}
		return row, true, nil
	}
	if requireConditional {
		return nil, false, fmt.Errorf("attempt abort markers require conditional DynamoDB transactions")
	}
	// The legacy item-only API retains its nontransactional compatibility
	// path, but verifies the marker before acknowledging it. Targeted markers
	// always take the conditional branch above.
	if err := b.w.tbl.put(ctx, b.w.ns, dynamoRowAbort+id, attrs); err != nil {
		return nil, false, err
	}
	row, found, err = b.w.tbl.get(ctx, b.w.ns, dynamoRowAbort+id)
	if err != nil {
		return nil, false, err
	}
	if !found {
		return nil, false, fmt.Errorf("the abort marker insert for item %q was not committed", id)
	}
	return row, true, nil
}

func (b *dynamoBacklog) AskAbort(id string) error {
	_, _, err := b.putAbortMarkerIfAbsent(map[string]types.AttributeValue{
		"id": sAttr(id), "requestedAt": sAttr(stampClock()),
	}, false)
	return err
}

func (b *dynamoBacklog) AskAbortMarker(marker AttemptAbortMarker) error {
	if marker.ItemID == "" || marker.TargetAttemptID == "" || marker.ClaimID == "" {
		return &errInvalid{msg: "an attempt abort marker requires item, target attempt and claim identity"}
	}
	if marker.RequestedAt == "" {
		marker.RequestedAt = stampClock()
	}
	attrs := map[string]types.AttributeValue{
		"id": sAttr(marker.ItemID), "requestedAt": sAttr(marker.RequestedAt),
		"targetAttemptId": sAttr(marker.TargetAttemptID), "claimId": sAttr(marker.ClaimID),
	}
	if marker.ControlAttemptID != "" {
		attrs["attemptId"] = sAttr(marker.ControlAttemptID)
	}
	row, found, err := b.putAbortMarkerIfAbsent(attrs, true)
	if err != nil {
		return err
	}
	if found && !attemptAbortMarkerMatches(row, marker) {
		return &errConflict{msg: fmt.Sprintf("item %q already has a different abort marker", marker.ItemID)}
	}
	return nil
}

// exactAbortMarkerCondition pins every identity field in the observed marker
// generation. Absent fields are guarded with attribute_not_exists rather than
// wildcards, so a replacement between read and write or delete is fenced.
func exactAbortMarkerCondition(row map[string]types.AttributeValue) (string, map[string]string, map[string]types.AttributeValue) {
	condition := "attribute_exists(#id)"
	names := map[string]string{"#id": "id"}
	values := map[string]types.AttributeValue{}
	for i, field := range []string{"attemptId", "targetAttemptId", "claimId", "requestedAt"} {
		name := fmt.Sprintf("#identity%d", i)
		valueName := fmt.Sprintf(":identity%d", i)
		names[name] = field
		if value, present := row[field]; present {
			condition += " AND " + name + " = " + valueName
			values[valueName] = value
		} else {
			condition += " AND attribute_not_exists(" + name + ")"
		}
	}
	return condition, names, values
}

// exactAbortMarkerGuard deletes only the observed marker generation.
func exactAbortMarkerGuard(row map[string]types.AttributeValue) durableWrite {
	condition, names, values := exactAbortMarkerCondition(row)
	return durableWrite{delete: true, kind: dynamoRowAbort + attrStr(row, "id"), condition: condition, names: names, values: values}
}

func (b *dynamoBacklog) validateAttemptMarkerOwnership(marker AttemptAbortMarker) error {
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	row, found, err := b.w.tbl.get(ctx, b.w.ns, dynamoRowAttempt+marker.TargetAttemptID)
	if err != nil {
		return err
	}
	if !found {
		return &errConflict{msg: fmt.Sprintf("item %q marker names missing attempt %s", marker.ItemID, marker.TargetAttemptID)}
	}
	record, err := attemptRecordFromRowKey(row, dynamoRowAttempt+marker.TargetAttemptID)
	if err != nil {
		return err
	}
	if record.ItemID != marker.ItemID || record.ClaimID == "" || record.ClaimID != marker.ClaimID {
		return &errConflict{msg: fmt.Sprintf("item %q marker claim does not match attempt %s", marker.ItemID, marker.TargetAttemptID)}
	}
	return nil
}

// AdoptAbortMarker conditionally adds the current attempt/claim identity to a
// targetless legacy marker. The exact generation guard makes this safe only if
// the row has not been replaced since it was read.
func (b *dynamoBacklog) AdoptAbortMarker(marker AttemptAbortMarker) error {
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	row, found, err := b.w.tbl.get(ctx, b.w.ns, dynamoRowAbort+marker.ItemID)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	if !attemptAbortMarkerAdoptionMatches(row, marker) {
		return &errConflict{msg: fmt.Sprintf("item %q has a different or unsafe legacy abort marker", marker.ItemID)}
	}
	if err := b.validateAttemptMarkerOwnership(marker); err != nil {
		return err
	}
	updated := make(map[string]types.AttributeValue, len(row)+2)
	for name, value := range row {
		updated[name] = value
	}
	updated["targetAttemptId"] = sAttr(marker.TargetAttemptID)
	updated["claimId"] = sAttr(marker.ClaimID)
	write := exactAbortMarkerGuard(row)
	write.delete = false
	write.attrs = updated
	tx, ok := b.w.tbl.(dynamoTransactor)
	if !ok {
		return fmt.Errorf("legacy abort marker adoption requires conditional DynamoDB transactions")
	}
	return transactDurableWrites(ctx, tx, b.w.ns, []durableWrite{write})
}

func (b *dynamoBacklog) TakeAbortMarker(marker AttemptAbortMarker) error {
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	row, found, err := b.w.tbl.get(ctx, b.w.ns, dynamoRowAbort+marker.ItemID)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	current, err := attemptAbortMarkerFromRowChecked(row)
	if err != nil {
		return err
	}
	adopting := current.TargetAttemptID == "" && marker.TargetAttemptID != ""
	if adopting {
		if !attemptAbortMarkerAdoptionMatches(row, marker) {
			return &errConflict{msg: fmt.Sprintf("item %q has a legacy abort marker without a safe generation identity", marker.ItemID)}
		}
		if err := b.validateAttemptMarkerOwnership(marker); err != nil {
			return err
		}
	} else if !attemptAbortMarkerMatches(row, marker) {
		return &errConflict{msg: fmt.Sprintf("item %q has a newer or different abort marker", marker.ItemID)}
	}
	tx, ok := b.w.tbl.(dynamoTransactor)
	if !ok {
		return fmt.Errorf("abort marker consumption requires conditional DynamoDB transactions")
	}
	return transactDurableWrites(ctx, tx, b.w.ns, []durableWrite{exactAbortMarkerGuard(row)})
}

func (b *dynamoBacklog) TakeAbort(id string) error {
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	row, found, err := b.w.tbl.get(ctx, b.w.ns, dynamoRowAbort+id)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	current, err := attemptAbortMarkerFromRowChecked(row)
	if err != nil {
		return err
	}
	if current.TargetAttemptID != "" || current.ClaimID != "" || current.ControlAttemptID != "" {
		return &errConflict{msg: fmt.Sprintf("item %q has an attempt-targeted abort marker; use identity-checked consumption", id)}
	}
	if tx, ok := b.w.tbl.(dynamoTransactor); ok {
		return transactDurableWrites(ctx, tx, b.w.ns, []durableWrite{exactAbortMarkerGuard(row)})
	}
	// Nontransactional legacy tables cannot express an atomic condition.
	// Re-read the complete generation immediately before deletion and refuse
	// if it changed; targeted rows were refused above. Production DynamoDB
	// always takes the transactional branch.
	latestRow, latestFound, err := b.w.tbl.get(ctx, b.w.ns, dynamoRowAbort+id)
	if err != nil {
		return err
	}
	if !latestFound {
		return nil
	}
	latest, err := attemptAbortMarkerFromRowChecked(latestRow)
	if err != nil || latest != current {
		return &errConflict{msg: fmt.Sprintf("item %q changed its abort marker during consumption", id)}
	}
	return b.w.tbl.del(ctx, b.w.ns, dynamoRowAbort+id)
}

// --- store ---

// dynamoStore is the shared state's store: the records as state rows,
// the kept logs as scratch files the launchers open, mirrored to the log
// objects store where the section names a bucket, and the lease the run
// heartbeats every pass.
type dynamoStore struct {
	w       *dynamoState
	scratch string
	mirror  logObjectStore // nil where the logs stand only in scratch

	holder   string
	attempts *DynamoAttemptStore

	mu     sync.Mutex
	synced map[string]string // scratch path -> size@modtime the last Sync pushed

	workflowInputMu          sync.Mutex
	workflowInputGenerations map[string]dynamoWorkflowSnapshotGeneration
}

// newHolder names this factory on the lease: host, pid and a random tail,
// so two processes on one machine and one on two machines all read
// distinctly in the refusal.
func newHolder() string {
	host, _ := os.Hostname()
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s:%d:%x", host, os.Getpid(), b)
}

func (s *dynamoStore) LogPath(id string) string {
	return filepath.Join(s.scratch, id+".log")
}

func (s *dynamoStore) StepLogPath(id, step string) string {
	return filepath.Join(s.scratch, id, step+".log")
}

// AttemptStore returns the durable asynchronous attempt boundary. The store
// owns no separate in-memory attempt view: every call goes to the table.
func (s *dynamoStore) AttemptStore() AttemptStore { return s.attempts }

// stateStringAttribute validates an indexed state attribute without treating a
// missing or wrongly typed value as an empty legacy value.
func stateStringAttribute(row map[string]types.AttributeValue, name string, required bool) (string, bool, error) {
	value, present := row[name]
	if !present {
		if required {
			return "", false, fmt.Errorf("the item state row is missing the %s index", name)
		}
		return "", false, nil
	}
	text, ok := value.(*types.AttributeValueMemberS)
	if !ok {
		return "", true, fmt.Errorf("the item state row %s index has the wrong type", name)
	}
	return text.Value, true, nil
}

// decodeStateRow validates the row key and both ownership representations
// before returning the document. Legacy document-only ownership is accepted;
// a present index that disagrees with the document is never preferred.
func decodeStateRow(row map[string]types.AttributeValue, expectedID string) (ItemState, string, string, error) {
	var current ItemState
	id, _, err := stateStringAttribute(row, "id", expectedID != "")
	if err != nil {
		return current, "", "", err
	}
	if expectedID != "" && id != expectedID {
		return current, "", "", fmt.Errorf("the item state row key and id index do not match")
	}
	if keyValue, present := row["k"]; present {
		key, ok := keyValue.(*types.AttributeValueMemberS)
		if !ok {
			return current, "", "", fmt.Errorf("the item state row key has the wrong type")
		}
		if expectedID != "" && key.Value != dynamoRowState+expectedID {
			return current, "", "", fmt.Errorf("the item state row key does not match its item id")
		}
	}
	doc, _, err := stateStringAttribute(row, "doc", true)
	if err != nil || doc == "" {
		if err == nil {
			err = fmt.Errorf("the item state row has no record document")
		}
		return current, "", "", err
	}
	if err := rejectLegacyJSONInstructions([]byte(doc), fmt.Sprintf("durable record for item %q", expectedID), true); err != nil {
		return current, "", "", err
	}
	if err := json.Unmarshal([]byte(doc), &current); err != nil {
		return current, "", "", err
	}
	for _, field := range []struct {
		name     string
		document string
	}{
		{"attemptId", current.AttemptID},
		{"claimId", current.ClaimID},
	} {
		indexed, present, err := stateStringAttribute(row, field.name, false)
		if err != nil {
			return current, "", "", err
		}
		if present && indexed != "" && field.document != "" && indexed != field.document {
			return current, "", "", fmt.Errorf("the item state row %s index does not match its document", field.name)
		}
	}
	owner, err := stateAttemptOwner(row, current)
	if err != nil {
		return current, "", "", err
	}
	claim, err := stateAttemptClaim(row, current)
	if err != nil {
		return current, "", "", err
	}
	// Keep the decoded document consistent with the indexed fallback as well
	// as the returned ownership values. A later Load/Save therefore backfills
	// both representations instead of preserving a sparse legacy document.
	current.AttemptID = owner
	current.ClaimID = claim
	return current, owner, claim, nil
}

func stateAttemptClaim(row map[string]types.AttributeValue, current ItemState) (string, error) {
	indexed := attrStr(row, "claimId")
	documented := current.ClaimID
	if indexed != "" && documented != "" && indexed != documented {
		return "", fmt.Errorf("the item state row and its document name different claims %q and %q", indexed, documented)
	}
	if indexed != "" {
		return indexed, nil
	}
	return documented, nil
}

// stateRowExactCondition guards the complete observed ownership/version
// shape. Absent identity fields are explicit attribute_not_exists conditions,
// never wildcards that could delete or overwrite a replacement row.
func stateRowExactCondition(row map[string]types.AttributeValue, _ string, _ string) (string, map[string]string, map[string]types.AttributeValue) {
	condition := "attribute_exists(#id)"
	names := map[string]string{"#id": "id"}
	values := map[string]types.AttributeValue{}
	if updated, present := row["updatedAt"]; present {
		condition += " AND #updated = :updated"
		names["#updated"] = "updatedAt"
		values[":updated"] = updated
	} else {
		condition += " AND attribute_not_exists(#updatedAt)"
		names["#updatedAt"] = "updatedAt"
	}
	if _, present := row["attemptId"]; present {
		condition += " AND #attempt = :attempt"
		names["#attempt"] = "attemptId"
		// Pin the exact indexed value, including an explicitly empty legacy
		// value. The resolved owner may come from the document and is written
		// by the subsequent put, not used as the condition's expected value.
		values[":attempt"] = sAttr(attrStr(row, "attemptId"))
	} else {
		condition += " AND attribute_not_exists(#attempt)"
		names["#attempt"] = "attemptId"
	}
	if _, present := row["claimId"]; present {
		condition += " AND #claim = :claim"
		names["#claim"] = "claimId"
		values[":claim"] = sAttr(attrStr(row, "claimId"))
	} else {
		condition += " AND attribute_not_exists(#claimId)"
		names["#claimId"] = "claimId"
	}
	return condition, names, values
}

type stateAttemptInfo struct {
	found    bool
	custom   bool
	legacy   bool
	terminal bool
	record   AttemptRecord
}

// stateAttemptInfo distinguishes custom asynchronous attempt rows from
// Fargate/legacy ownership. A missing custom row is an error, not permission
// to delete or recreate the item's attempt-owned state. A missing Fargate row
// with its non-async outbox intent is safe to recover.
func (s *dynamoStore) stateAttemptInfo(ctx context.Context, itemID, owner string) (stateAttemptInfo, error) {
	var info stateAttemptInfo
	if s.attempts == nil || owner == "" {
		return info, nil
	}
	attemptRow, found, err := s.w.tbl.get(ctx, s.w.ns, dynamoRowAttempt+owner)
	if err != nil {
		return info, err
	}
	if found {
		record, err := s.attempts.decodeAttemptRow(attemptRow, dynamoRowAttempt+owner)
		if err != nil {
			return info, fmt.Errorf("reading attempt %s for item %s: %v", owner, itemID, err)
		}
		if record.ItemID != itemID {
			return info, fmt.Errorf("attempt %s belongs to item %s, not %s", owner, record.ItemID, itemID)
		}
		info.found = true
		info.custom = record.Dispatch.Async
		info.terminal = IsAttemptTerminal(record.Status) && !attemptRemoteStopPending(record)
		info.record = record
		return info, nil
	}
	// Fargate/legacy rows predate AttemptRecord and may legitimately have no
	// attempt row. Their outbox intent is the evidence that recovery is safe.
	intentRow, intentFound, err := s.w.tbl.get(ctx, s.w.ns, dynamoRowOutbox+owner)
	if err != nil {
		return info, err
	}
	if intentFound {
		intent, err := durableIntentFromRow(intentRow)
		if err != nil {
			return info, fmt.Errorf("reading the legacy dispatch for attempt %s: %v", owner, err)
		}
		if intent.AttemptID == owner && intent.ItemID == itemID && !intent.Async {
			info.legacy = true
			return info, nil
		}
	}
	return info, fmt.Errorf("custom attempt %s for item %s is missing; refusing to hide or delete its state", owner, itemID)
}

func (s *dynamoStore) Load() (map[string]ItemState, error) {
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	rows, err := s.w.tbl.queryPrefix(ctx, s.w.ns, dynamoRowState)
	if err != nil {
		return nil, err
	}
	out := map[string]ItemState{}
	for _, r := range rows {
		id, _, err := stateStringAttribute(r, "id", true)
		if err != nil {
			return nil, err
		}
		st, owner, claim, err := decodeStateRow(r, id)
		if err != nil {
			return nil, fmt.Errorf("the record for item %q in namespace %q is invalid: %v", id, s.w.ns, err)
		}
		if owner != "" {
			st.AttemptID = owner
		}
		if claim != "" {
			st.ClaimID = claim
		}
		if _, err := s.stateAttemptInfo(ctx, id, owner); err != nil {
			return nil, err
		}
		out[id] = st
	}
	return out, nil
}

func (s *dynamoStore) Save(items map[string]ItemState) error {
	if items == nil {
		items = map[string]ItemState{}
	}
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	have, err := s.w.tbl.queryPrefix(ctx, s.w.ns, dynamoRowState)
	if err != nil {
		return err
	}
	current := make(map[string]map[string]types.AttributeValue, len(have))
	owners := make(map[string]string, len(have))
	claims := make(map[string]string, len(have))
	attemptInfo := make(map[string]stateAttemptInfo, len(have))
	for _, row := range have {
		id, _, err := stateStringAttribute(row, "id", true)
		if err != nil {
			return err
		}
		_, owner, claim, err := decodeStateRow(row, id)
		if err != nil {
			return fmt.Errorf("the record for item %q is invalid: %v", id, err)
		}
		current[id] = row
		owners[id] = owner
		claims[id] = claim
		info, err := s.stateAttemptInfo(ctx, id, owner)
		if err != nil {
			return err
		}
		attemptInfo[id] = info
	}
	now := stampClock()
	attrsFor := func(id string, st ItemState) (map[string]types.AttributeValue, error) {
		attrs, err := durableStateAttrsForAttempt(id, st, now, st.AttemptID)
		if err == nil && st.ClaimID != "" {
			attrs["claimId"] = sAttr(st.ClaimID)
		}
		return attrs, err
	}
	canWrite := func(id string, st ItemState, row map[string]types.AttributeValue) (bool, error) {
		if row == nil {
			return st.AttemptID == "", nil
		}
		_, owner, _, err := decodeStateRow(row, id)
		if err != nil {
			return false, err
		}
		if owner == "" {
			return st.AttemptID == "", nil
		}
		if st.AttemptID != owner {
			return false, nil
		}
		info := attemptInfo[id]
		// Only an explicit terminal/backlog transition may be written by the
		// foreground store. Active custom and Fargate claims remain owned by
		// their attempt/supervisor path.
		if st.State == StateBacklog && (info.terminal || info.legacy) {
			return true, nil
		}
		return false, nil
	}
	canDelete := func(id string, row map[string]types.AttributeValue) (bool, error) {
		_, owner, _, err := decodeStateRow(row, id)
		if err != nil {
			return false, err
		}
		if owner == "" || s.attempts == nil {
			return true, nil
		}
		info := attemptInfo[id]
		if info.found {
			// A valid terminal custom row may be removed by an explicit
			// foreground transition. Active/pending custom state is never
			// deleted behind the attempt API's back.
			return info.terminal, nil
		}
		// A missing custom row was rejected while building attemptInfo. The
		// remaining missing-row case is safe Fargate/legacy recovery.
		return info.legacy, nil
	}
	tx, transactional := s.w.tbl.(dynamoTransactor)
	if !transactional {
		for id, st := range items {
			allowed, err := canWrite(id, st, current[id])
			if err != nil {
				return err
			}
			if !allowed {
				continue
			}
			attrs, err := attrsFor(id, st)
			if err != nil {
				return err
			}
			if err := s.w.tbl.put(ctx, s.w.ns, dynamoRowState+id, attrs); err != nil {
				return err
			}
		}
		for id, row := range current {
			if _, ok := items[id]; ok {
				continue
			}
			allowed, err := canDelete(id, row)
			if err != nil {
				return err
			}
			if !allowed {
				continue
			}
			if err := s.w.tbl.del(ctx, s.w.ns, dynamoRowState+id); err != nil {
				return err
			}
		}
		return nil
	}

	writes := make([]durableWrite, 0, len(items)+len(have))
	for id, st := range items {
		row := current[id]
		allowed, err := canWrite(id, st, row)
		if err != nil {
			return err
		}
		if !allowed {
			continue
		}
		attrs, err := attrsFor(id, st)
		if err != nil {
			return err
		}
		var write durableWrite
		if row != nil {
			condition, names, values := stateRowExactCondition(row, owners[id], claims[id])
			write = durableWrite{kind: dynamoRowState + id, attrs: attrs, condition: condition, names: names, values: values}
		} else {
			condition, names, values := durablePutIfAbsent()
			write = durableWrite{kind: dynamoRowState + id, attrs: attrs, condition: condition, names: names, values: values}
			durableAttemptCondition(&write, "")
		}
		writes = append(writes, write, durableRemovalGuard(id))
	}
	for id, row := range current {
		if _, ok := items[id]; ok {
			continue
		}
		allowed, err := canDelete(id, row)
		if err != nil {
			return err
		}
		if !allowed {
			continue
		}
		condition, names, values := stateRowExactCondition(row, owners[id], claims[id])
		writes = append(writes, durableWrite{delete: true, kind: dynamoRowState + id, condition: condition, names: names, values: values})
	}
	if len(writes) > 0 {
		if err := transactDurableWrites(ctx, tx, s.w.ns, writes); err != nil {
			return durableConditionalConflict(err)
		}
	}
	return nil
}

// ReadLog is the kept output: the scratch where the launcher wrote it,
// the durable mirror where this machine has never seen it — so a
// state opened on a new host still answers the log.
func (s *dynamoStore) ReadLog(id string) (string, bool, error) {
	if data, err := os.ReadFile(s.LogPath(id)); err == nil {
		return string(data), true, nil
	} else if !os.IsNotExist(err) {
		return "", false, fmt.Errorf("reading the output kept for item %q: %v", id, err)
	}
	if s.mirror == nil {
		return "", false, nil
	}
	return s.mirror.fetch(context.Background(), id+".log")
}

func (s *dynamoStore) ReadStepLog(id, step string) (string, bool, error) {
	if data, err := os.ReadFile(s.StepLogPath(id, step)); err == nil {
		return string(data), true, nil
	} else if !os.IsNotExist(err) {
		return "", false, fmt.Errorf("reading the output kept for item %q's step %q: %v", id, step, err)
	}
	if s.mirror == nil {
		return "", false, nil
	}
	return s.mirror.fetch(context.Background(), id+"/"+step+".log")
}

// AppendLog moves bytes to the end of the item's kept scratch log,
// materialising it from the durable mirror first where this host has
// never held it.
func (s *dynamoStore) AppendLog(id string, data []byte) error {
	path := s.LogPath(id)
	if _, err := os.Stat(path); os.IsNotExist(err) && s.mirror != nil {
		if kept, ok, ferr := s.mirror.fetch(context.Background(), id+".log"); ferr == nil && ok {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
				_ = os.WriteFile(path, []byte(kept), 0o600)
			}
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(data)
	return err
}

func (s *dynamoStore) DeleteLogs(id string) error {
	if err := os.Remove(s.LogPath(id)); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.RemoveAll(filepath.Join(s.scratch, id)); err != nil {
		return err
	}
	if s.mirror != nil {
		if err := s.mirror.deletePrefix(context.Background(), id+".log"); err != nil {
			return err
		}
		if err := s.mirror.deletePrefix(context.Background(), id+"/"); err != nil {
			return err
		}
	}
	return nil
}

// Sync pushes the scratch logs that changed to the durable mirror. The
// comparison is size against modtime, so an unchanged log costs a stat
// and no PUT; a launch that wrote nothing mirrors nothing.
func (s *dynamoStore) Sync() error {
	if s.mirror == nil {
		return nil
	}
	ctx := context.Background()
	var walkErr error
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = filepath.Walk(s.scratch, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // a scratch we cannot walk today is not the run's to fail on
		}
		if info.IsDir() || !strings.HasSuffix(path, ".log") {
			return nil
		}
		key := info.Name()
		if rel, rerr := filepath.Rel(s.scratch, path); rerr == nil {
			key = filepath.ToSlash(rel)
		}
		mark := fmt.Sprintf("%d@%d", info.Size(), info.ModTime().UnixNano())
		if s.synced[path] == mark {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		if perr := s.mirror.put(ctx, key, string(data)); perr != nil {
			walkErr = perr
			return filepath.SkipAll
		}
		s.synced[path] = mark
		return nil
	})
	return walkErr
}

func (s *dynamoStore) Renew() error {
	ok, who, err := s.w.tbl.renewLease(context.Background(), s.w.ns, s.holder, s.w.now()+LeaseSeconds)
	if err != nil {
		return err
	}
	if !ok {
		if who == "" {
			return fmt.Errorf("the lease on backlog %s is gone — it lapsed or was taken up: this run will stop admitting work", s.w.ns)
		}
		return fmt.Errorf("the lease on backlog %s is lost: another factory (%s) holds it now — this run will stop admitting work", s.w.ns, who)
	}
	return nil
}

func (s *dynamoStore) Close() {
	// Best-effort: give the lease back so a waiting factory needs no
	// lapse to start. A lost lease was already someone else's to take.
	s.w.tbl.releaseLease(context.Background(), s.w.ns, s.holder)
}

// openDynamoState opens the shared state: the table and its
// lease — the lease is the verify of the table and the claim at once —
// then the scratch the launchers write to and the durable log mirror
// where the section names a bucket. A backlog another factory holds is a
// refusal naming its holder; a table or bucket that cannot be reached is
// a refusal naming the fix; nothing is created.
func openDynamoState(ctx context.Context, itemsPath string, cfg *StateConfig, defaultWorkflow string) (*OpenedState, error) {
	tbl, err := newDynamoTable(ctx, cfg.Table)
	if err != nil {
		return nil, err
	}
	w := &dynamoState{tbl: tbl, ns: cfg.Namespace}

	// The lease first: it is the open's verify of the table itself, and
	// the claim is the thing a second factory collides with — the
	// scratch and the mirror are this host's own affairs, and a mirror
	// that cannot be worked must not let the claim stand.
	holder := newHolder()
	ok, who, err := tbl.acquireLease(ctx, cfg.Namespace, holder, time.Now().UTC().Unix()+LeaseSeconds)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("another factory (%s) is working backlog %s — stop it, or wait for its lease to lapse", who, cfg.Namespace)
	}

	scratch := cfg.Scratch
	if scratch == "" {
		scratch = filepath.Join(os.TempDir(), "spinloop-factory", sanitizeNamespace(cfg.Namespace))
	}
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		tbl.releaseLease(ctx, cfg.Namespace, holder)
		return nil, fmt.Errorf("opening the scratch for backlog %s: %v", cfg.Namespace, err)
	}

	var mirror logObjectStore
	if cfg.LogsBucket != "" {
		mirror, err = newLogObjects(ctx, cfg.LogsBucket, cfg.LogPrefix())
		if err != nil {
			tbl.releaseLease(ctx, cfg.Namespace, holder)
			return nil, err
		}
	}

	attempts := NewDynamoAttemptStore(tbl, cfg.Namespace, mirror, nil)
	if cfg.LogsBucket != "" {
		attempts.WithLogConfig(cfg.LogsBucket, cfg.LogPrefix())
	}
	store := &dynamoStore{w: w, scratch: scratch, mirror: mirror, holder: holder, attempts: attempts, synced: map[string]string{}}
	if err := recoverStore(store); err != nil {
		store.Close()
		return nil, err
	}

	backlog := &dynamoBacklog{w: w, defaultWorkflow: defaultWorkflow}
	if _, err := backlog.Load(); err != nil {
		store.Close()
		return nil, err
	}

	opened := &OpenedState{
		Backlog: backlog,
		Store:   store,
		Addr:    fmt.Sprintf("dynamodb://%s/%s", cfg.Table, cfg.Namespace),
	}
	if mirror != nil {
		opened.LogsMirror = fmt.Sprintf("s3://%s/%s", cfg.LogsBucket, cfg.LogPrefix())
	}
	return opened, nil
}

// sanitizeNamespace makes a namespace into one safe scratch directory
// name: letters, digits, dots and dashes survive, the rest become dashes.
func sanitizeNamespace(ns string) string {
	var b strings.Builder
	for _, r := range ns {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	if b.Len() == 0 {
		return "state"
	}
	return b.String()
}
