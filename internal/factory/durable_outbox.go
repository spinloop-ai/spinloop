// The durable dispatch outbox. The hosted API writes an outbox row in the
// same DynamoDB transaction as the item or record it changes. DynamoDB
// Streams is only the fast delivery path: this row is the durable intent a
// later reconciler (or an operator inspecting the table) can still use.
package factory

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/smithy-go"
)

// dynamoRowOutbox is the sort-key prefix for durable dispatch intents. The
// attempt id, rather than the item id, is the row identity: an item can have
// several attempts and an abort can name the attempt it targets.
const dynamoRowOutbox = "outbox#"

// dynamoRowRemoval is the durable tombstone for an item removed through the
// hosted API. It deliberately outlives the item and outbox rows: a late stream
// delivery must not mistake an old attempt for a new backlog item.
const dynamoRowRemoval = "removal#"

const (
	// OutboxOperationDispatch asks a supervisor to run the item or its
	// current workflow step.
	OutboxOperationDispatch = "dispatch"
	// OutboxOperationAbort asks the supervisor for the named attempt to stop.
	OutboxOperationAbort = "abort"
	// OutboxOperationPriority records a backlog-only change. It is durable
	// audit intent, but is not a dispatch request for the stream pipe.
	OutboxOperationPriority = "priority"

	// OutboxStatusPending is the initial state of every outbox row.
	OutboxStatusPending = "pending"
	// The remaining states are written by the supervised claim/finalisation
	// paths. Keeping them here avoids accidental string drift between the API,
	// supervisor and tests.
	OutboxStatusRunning  = "running"
	OutboxStatusClaiming = "claiming"
	OutboxStatusAborting = "aborting"
	OutboxStatusDone     = "done"
	OutboxStatusFailed   = "failed"
	OutboxStatusAborted  = "aborted"
	// OutboxStatusRemoved is a pending dispatch or control row fenced by a
	// durable item removal. It remains available for inspection and recovery,
	// but is no longer eligible for a supervisor.
	OutboxStatusRemoved = "removed"
)

// DispatchItem is the JSON form of an item carried by an outbox intent. Item
// deliberately has no JSON tags because it is also the foreground domain
// type; this wire shape keeps the outbox contract explicit and stable.
type DispatchItem struct {
	ID           string   `json:"id"`
	Instructions string   `json:"instructions"`
	Workflow     string   `json:"workflow,omitempty"`
	Dir          string   `json:"dir"`
	Model        string   `json:"model"`
	Tags         []string `json:"tags,omitempty"`
	Priority     int      `json:"priority,omitempty"`
}

func dispatchItemFromItem(item Item) DispatchItem {
	return DispatchItem{
		ID: item.ID, Instructions: item.Instructions, Workflow: item.Workflow,
		Dir: item.Dir, Model: item.Model, Tags: append([]string(nil), item.Tags...),
		Priority: item.Priority,
	}
}

func (item DispatchItem) item() Item {
	return Item{
		ID: item.ID, Instructions: item.Instructions, Workflow: item.Workflow,
		Dir: item.Dir, Model: item.Model, Tags: append([]string(nil), item.Tags...),
		Priority: item.Priority,
	}
}

// workflowItemWithDefault returns the item a supervisor executes. For an
// inherited workflow the authored item stays workflow-less in Item; the
// effective workflow is carried by the step Launch, with the configured
// default as a fallback for older intents.
func (intent DispatchIntent) workflowItemWithDefault(defaultWorkflow string) Item {
	item := intent.Item.item()
	if item.Workflow == "" {
		if intent.Launch != nil && intent.Launch.Workflow != "" {
			item.Workflow = intent.Launch.Workflow
		} else {
			item.Workflow = defaultWorkflow
		}
	}
	return item
}

// workflowOrDefault returns the effective workflow, including for control
// intents that have no step Launch.
func (intent DispatchIntent) workflowOrDefault(defaultWorkflow string) string {
	return intent.workflowItemWithDefault(defaultWorkflow).Workflow
}

// DispatchIntent is the durable instruction consumed by the hosted dispatch
// path. Namespace and Item identify the durable state; AttemptID identifies
// this intent, and TargetAttemptID identifies the attempt an abort is acting
// on. Launch is populated for a workflow step: it carries the
// step's effective instructions and tags while Item retains the item's own
// fields. State is the record at the time of the mutation, where one stands.
// No credentials, tokens, or harness-specific AgentCore fields belong here.
type DispatchIntent struct {
	Version         int    `json:"version"`
	Namespace       string `json:"namespace"`
	ItemID          string `json:"itemId"`
	AttemptID       string `json:"attemptId"`
	TargetAttemptID string `json:"targetAttemptId,omitempty"`
	// TaskARN is recorded by a supervisor before it starts the harness. An
	// abort intent carries the same identity as TargetTaskARN so it can stop
	// exactly that ECS task rather than guessing from an item id.
	TaskARN       string `json:"taskArn,omitempty"`
	TargetTaskARN string `json:"targetTaskArn,omitempty"`
	Operation     string `json:"operation"`
	// Dispatch is false for the priority audit intent. Dispatch and control
	// intents are true; the pipe can filter without interpreting ItemState.
	Dispatch bool `json:"dispatch"`
	// Async marks an intent owned by the custom asynchronous runtime path.
	// Hosted Fargate intents leave it false and retain their supervisor contract.
	Async     bool          `json:"async,omitempty"`
	Item      DispatchItem  `json:"item"`
	Launch    *DispatchItem `json:"launch,omitempty"`
	Step      string        `json:"step,omitempty"`
	StepIndex *int          `json:"stepIndex,omitempty"`
	State     *ItemState    `json:"state,omitempty"`
	CreatedAt string        `json:"createdAt"`
}

// OutboxRecord is the table-facing view of an intent. Status is deliberately
// separate from the intent: a stream consumer may observe a row before a
// reconciler ever changes its status.
type OutboxRecord struct {
	Intent DispatchIntent `json:"intent"`
	Status string         `json:"status"`
}

// durableWrite is one write in a DynamoDB transaction. kind is the full sort
// key (for example item#a or outbox#att_...). attrs excludes ns and k; the AWS
// adapter adds them. condition, names and values are attached only to the
// corresponding Put or Delete, avoiding unused expression entries.
type durableWrite struct {
	// check is a ConditionCheck rather than a Put or Delete. It lets a claim
	// prove that a removal tombstone is still absent in the same transaction.
	check     bool
	delete    bool
	kind      string
	attrs     map[string]types.AttributeValue
	condition string
	names     map[string]string
	values    map[string]types.AttributeValue
}

// dynamoTransactor is the optional transaction capability of a table. The
// existing dynamoTable seam remains small for foreground state; the hosted
// implementation requires this capability rather than pretending two writes
// are atomic.
type dynamoTransactor interface {
	transact(ctx context.Context, ns string, writes []durableWrite) error
}

// transact sends all writes as one TransactWriteItems call. Conditional
// failures are returned unwrapped so the durable state can turn them into an
// API conflict; other table faults retain the usual table diagnostic.
const maxDynamoTransactionWrites = 100

func validateDynamoTransactionWrites(writes []durableWrite) error {
	if len(writes) > maxDynamoTransactionWrites {
		return fmt.Errorf("durable transaction has %d actions; DynamoDB allows %d, and no writes were applied", len(writes), maxDynamoTransactionWrites)
	}
	return nil
}

// transactDurableWrites preserves the all-or-nothing contract of a logical
// durable transition. Oversized transitions are refused before the first write
// rather than being split into independently committed batches.
func transactDurableWrites(ctx context.Context, tx dynamoTransactor, ns string, writes []durableWrite) error {
	if err := validateDynamoTransactionWrites(writes); err != nil {
		return err
	}
	return tx.transact(ctx, ns, writes)
}

func (t *awsTable) transact(ctx context.Context, ns string, writes []durableWrite) error {
	if err := validateDynamoTransactionWrites(writes); err != nil {
		return err
	}
	if len(writes) == 0 {
		return nil
	}
	items := make([]types.TransactWriteItem, 0, len(writes))
	for _, write := range writes {
		key := t.key(ns, write.kind)
		if write.check {
			check := &types.ConditionCheck{TableName: aws.String(t.table), Key: key}
			if write.condition != "" {
				check.ConditionExpression = aws.String(write.condition)
				if len(write.names) > 0 {
					check.ExpressionAttributeNames = write.names
				}
				if len(write.values) > 0 {
					check.ExpressionAttributeValues = write.values
				}
			}
			items = append(items, types.TransactWriteItem{ConditionCheck: check})
			continue
		}
		if write.delete {
			del := &types.Delete{TableName: aws.String(t.table), Key: key}
			if write.condition != "" {
				del.ConditionExpression = aws.String(write.condition)
				if len(write.names) > 0 {
					del.ExpressionAttributeNames = write.names
				}
				if len(write.values) > 0 {
					del.ExpressionAttributeValues = write.values
				}
			}
			items = append(items, types.TransactWriteItem{Delete: del})
			continue
		}
		item := t.key(ns, write.kind)
		for name, value := range write.attrs {
			item[name] = value
		}
		put := &types.Put{TableName: aws.String(t.table), Item: item}
		if write.condition != "" {
			put.ConditionExpression = aws.String(write.condition)
			if len(write.names) > 0 {
				put.ExpressionAttributeNames = write.names
			}
			if len(write.values) > 0 {
				put.ExpressionAttributeValues = write.values
			}
		}
		items = append(items, types.TransactWriteItem{Put: put})
	}
	_, err := t.client.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{
		TransactItems: items,
	})
	if err != nil {
		if isConditionalTransactionError(err) {
			return err
		}
		return errUnreachable(t.table, err)
	}
	return nil
}

// newDurableAttemptID mints an opaque, table-key-safe attempt identity. The
// random tail makes retries and repeated stream delivery distinguishable
// without relying on a process-local counter.
func newDurableAttemptID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("minting the dispatch attempt id: %v", err)
	}
	return "att_" + hex.EncodeToString(raw[:]), nil
}

func durableIntentRow(intent DispatchIntent, status string) (map[string]types.AttributeValue, error) {
	doc, err := json.Marshal(intent)
	if err != nil {
		return nil, fmt.Errorf("encoding the dispatch intent for item %q: %v", intent.ItemID, err)
	}
	if status == "" {
		status = OutboxStatusPending
	}
	return map[string]types.AttributeValue{
		"id":              sAttr(intent.ItemID),
		"itemId":          sAttr(intent.ItemID),
		"attemptId":       sAttr(intent.AttemptID),
		"namespace":       sAttr(intent.Namespace),
		"operation":       sAttr(intent.Operation),
		"targetAttemptId": sAttr(intent.TargetAttemptID),
		"taskArn":         sAttr(intent.TaskARN),
		"targetTaskArn":   sAttr(intent.TargetTaskARN),
		"dispatch":        &types.AttributeValueMemberBOOL{Value: intent.Dispatch},
		// The stream pipe filters on this indexed attribute, not just the
		// intent document. Keep false explicit for old Fargate rows and true
		// for custom asynchronous attempts so they cannot start a supervisor.
		"async":     &types.AttributeValueMemberBOOL{Value: intent.Async},
		"status":    sAttr(status),
		"doc":       sAttr(string(doc)),
		"createdAt": sAttr(intent.CreatedAt),
		"updatedAt": sAttr(intent.CreatedAt),
	}, nil
}

func durableIntentFromRow(row map[string]types.AttributeValue) (DispatchIntent, error) {
	var intent DispatchIntent
	doc := attrStr(row, "doc")
	if doc == "" {
		return intent, fmt.Errorf("the outbox row for attempt %q has no intent document", attrStr(row, "attemptId"))
	}
	if err := json.Unmarshal([]byte(doc), &intent); err != nil {
		return intent, fmt.Errorf("the outbox row for attempt %q is not a dispatch intent: %v", attrStr(row, "attemptId"), err)
	}
	// The row attributes are an index of the document, not a second source of
	// truth. A mismatch means a row was corrupted or an attempt was reused;
	// executing either version could target the wrong item or ECS task.
	for _, check := range []struct {
		name string
		row  string
		doc  string
	}{
		{name: "row item", row: attrStr(row, "id"), doc: intent.ItemID},
		{name: "item", row: attrStr(row, "itemId"), doc: intent.ItemID},
		{name: "attempt", row: attrStr(row, "attemptId"), doc: intent.AttemptID},
		{name: "operation", row: attrStr(row, "operation"), doc: intent.Operation},
		{name: "namespace", row: attrStr(row, "namespace"), doc: intent.Namespace},
		{name: "target attempt", row: attrStr(row, "targetAttemptId"), doc: intent.TargetAttemptID},
		{name: "task ARN", row: attrStr(row, "taskArn"), doc: intent.TaskARN},
		{name: "target task ARN", row: attrStr(row, "targetTaskArn"), doc: intent.TargetTaskARN},
	} {
		if check.row != "" && check.doc != "" && check.row != check.doc {
			return intent, fmt.Errorf("the outbox row's %s identity %q does not match its intent document %q", check.name, check.row, check.doc)
		}
	}
	if intent.ItemID == "" {
		intent.ItemID = attrStr(row, "itemId")
	}
	if intent.AttemptID == "" {
		intent.AttemptID = attrStr(row, "attemptId")
	}
	if intent.Operation == "" {
		intent.Operation = attrStr(row, "operation")
	}
	if intent.Namespace == "" {
		intent.Namespace = attrStr(row, "namespace")
	}
	if intent.TargetAttemptID == "" {
		intent.TargetAttemptID = attrStr(row, "targetAttemptId")
	}
	if intent.TaskARN == "" {
		intent.TaskARN = attrStr(row, "taskArn")
	}
	if intent.TargetTaskARN == "" {
		intent.TargetTaskARN = attrStr(row, "targetTaskArn")
	}
	if intent.ItemID == "" || intent.AttemptID == "" {
		return intent, fmt.Errorf("the outbox row has no complete item/attempt identity")
	}
	if intent.Item.ID != "" && intent.Item.ID != intent.ItemID {
		return intent, fmt.Errorf("the outbox intent for item %q carries item %q", intent.ItemID, intent.Item.ID)
	}
	if intent.Launch != nil && intent.Launch.ID != "" && intent.Launch.ID != intent.ItemID {
		return intent, fmt.Errorf("the outbox intent for item %q launches item %q", intent.ItemID, intent.Launch.ID)
	}
	if intent.Launch != nil && intent.Item.Workflow != "" && intent.Launch.Workflow != "" && intent.Launch.Workflow != intent.Item.Workflow {
		return intent, fmt.Errorf("the outbox intent for item %q mixes workflows %q and %q", intent.ItemID, intent.Item.Workflow, intent.Launch.Workflow)
	}
	return intent, nil
}

// validateDurableIntentNamespace prevents a row or stream payload from being
// consumed against a different table namespace. Hosted writers always populate
// the namespace; an empty one is not a valid hosted identity.
func validECSTaskARN(value string) bool {
	parsed, err := arn.Parse(value)
	return err == nil && parsed.Service == "ecs" && strings.HasPrefix(parsed.Resource, "task/")
}

func validateDurableIntentNamespace(intent DispatchIntent, namespace string) error {
	if namespace == "" {
		return fmt.Errorf("the durable intent has no namespace")
	}
	if intent.Namespace != namespace {
		return fmt.Errorf("the durable intent namespace %q does not match the configured namespace %q", intent.Namespace, namespace)
	}
	return nil
}

// durablePutIfAbsent is the condition used for a new item or outbox row.
func durablePutIfAbsent() (string, map[string]string, map[string]types.AttributeValue) {
	return "attribute_not_exists(#k)", map[string]string{"#k": "k"}, nil
}

// durableRemovalGuard is a transaction ConditionCheck on the item's removal
// tombstone. A removal and a supervisor claim therefore cannot both commit:
// whichever commits second observes the other's row and fails its condition.
func durableRemovalGuard(id string) durableWrite {
	condition, names, _ := durablePutIfAbsent()
	return durableWrite{check: true, kind: dynamoRowRemoval + id, condition: condition, names: names}
}

// durableRemovalAbsentDelete guards an explicit re-add against a concurrent
// removal. The delete is a no-op when no tombstone exists, but still proves
// that none appeared between the read and the transaction.
func durableRemovalAbsentDelete(id string) durableWrite {
	condition, names, _ := durablePutIfAbsent()
	return durableWrite{delete: true, kind: dynamoRowRemoval + id, condition: condition, names: names}
}

// durableAbortAbsentGuard keeps a replacement attempt or a late completion
// from crossing an item-level abort fence. The marker is consumed only after
// the stop path has finished, so while it stands no new claim is safe.
func durableAbortAbsentGuard(id string) durableWrite {
	condition, names, _ := durablePutIfAbsent()
	return durableWrite{check: true, kind: dynamoRowAbort + id, condition: condition, names: names}
}

// durableUpdatedAtCondition makes a read-modify-write fail rather than
// overwrite a row another request changed after the read.
func durableUpdatedAtCondition(updatedAt string) (string, map[string]string, map[string]types.AttributeValue) {
	return "#u = :u", map[string]string{"#u": "updatedAt"}, map[string]types.AttributeValue{
		":u": sAttr(updatedAt),
	}
}

func isConditionalTransactionError(err error) bool {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.ErrorCode() == "ConditionalCheckFailedException" {
		return true
	}
	if apiErr.ErrorCode() != "TransactionCanceledException" {
		return false
	}
	var canceled *types.TransactionCanceledException
	if !errors.As(err, &canceled) {
		return false
	}
	for _, reason := range canceled.CancellationReasons {
		if aws.ToString(reason.Code) == "ConditionalCheckFailed" {
			return true
		}
	}
	return false
}

func durableConditionalConflict(err error) error {
	if isConditionalTransactionError(err) {
		return &errConflict{msg: "the durable factory state changed while the request was being applied; retry the request"}
	}
	return err
}

// durableClock is a seam for tests that need a stable outbox timestamp.
var durableClock = func() time.Time { return time.Now().UTC() }
