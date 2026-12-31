package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// AgentcoreDrainRowKey is the namespace-scoped durable quiescence fence. It is
// deliberately separate from item abort markers: it prevents new hosted work,
// while the item markers continue to own exact-session abort transitions.
const AgentcoreDrainRowKey = "drain#agentcore"

type agentcoreDrainContextKey struct{}

func withAgentcoreDrainContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, agentcoreDrainContextKey{}, true)
}

func agentcoreDrainContextEnabled(ctx context.Context) bool {
	enabled, _ := ctx.Value(agentcoreDrainContextKey{}).(bool)
	return enabled
}

func agentcoreDrainMarkerPresent(ctx context.Context, tbl dynamoTable, namespace string) (bool, error) {
	if tbl == nil {
		return false, fmt.Errorf("the durable factory state has no table")
	}
	_, found, err := tbl.get(ctx, namespace, AgentcoreDrainRowKey)
	return found, err
}

func (s *DynamoAttemptStore) checkAgentcoreDrainAdmission(ctx context.Context) error {
	found, err := agentcoreDrainMarkerPresent(ctx, s.tbl, s.ns)
	if err != nil {
		return err
	}
	if found {
		return &errConflict{msg: "hosted AgentCore admission is quiesced for factory destroy; retry after a successful deploy"}
	}
	return nil
}

func durableAgentcoreDrainAbsentGuard() durableWrite {
	condition, names, _ := durablePutIfAbsent()
	return durableWrite{check: true, kind: AgentcoreDrainRowKey, condition: condition, names: names}
}

func (d *AgentcoreDispatcher) writeAgentcoreDrainMarker(ctx context.Context) error {
	return d.table.put(ctx, d.config.State.Namespace, AgentcoreDrainRowKey, map[string]types.AttributeValue{
		"id":        sAttr("agentcore"),
		"drainedAt": sAttr(d.nowTime().UTC().Format(time.RFC3339Nano)),
	})
}

// ClearAgentcoreDrainMarker releases the durable quiescence fence after a
// successful AgentCore redeploy. It is intentionally not called by bootstrap or
// by a failed deployment, so a partial stack cannot resume admissions silently.
func ClearAgentcoreDrainMarker(ctx context.Context, cfg aws.Config, table, namespace string) error {
	if table == "" || namespace == "" {
		return fmt.Errorf("clearing the AgentCore drain marker needs the factory table and namespace")
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	tbl := &awsTable{table: table, client: dynamodb.NewFromConfig(cfg)}
	if err := tbl.del(ctx, namespace, AgentcoreDrainRowKey); err != nil {
		return fmt.Errorf("clearing the AgentCore drain marker: %w", err)
	}
	return nil
}

// agentcoreDrainRequested recognizes the private destroy drain event. Pipe
// events continue through the ordinary attempt-identity parser.
func agentcoreDrainRequested(event json.RawMessage) (bool, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(event, &object); err != nil {
		// Let the ordinary event parser produce the public pipe error.
		return false, nil
	}
	raw, found := object["drain"]
	if !found {
		return false, nil
	}
	var enabled bool
	if err := json.Unmarshal(raw, &enabled); err != nil {
		return false, fmt.Errorf("the AgentCore drain event has an invalid drain flag")
	}
	if !enabled {
		return false, nil
	}
	if len(object) != 1 {
		return false, fmt.Errorf("the AgentCore drain event must contain only the drain flag")
	}
	return true, nil
}

// agentcoreDrainRecords takes a consistent snapshot of work which can still
// own a runtime session or an admission fence.
func (d *AgentcoreDispatcher) agentcoreDrainRecords(ctx context.Context) ([]AttemptRecord, error) {
	if d == nil || d.attempts == nil || d.table == nil || d.config.State == nil {
		return nil, fmt.Errorf("the AgentCore dispatcher is not configured")
	}
	rows, err := d.table.queryPrefix(ctx, d.config.State.Namespace, dynamoRowAttempt)
	if err != nil {
		return nil, err
	}
	records := make([]AttemptRecord, 0, len(rows))
	for _, row := range rows {
		record, err := d.attempts.decodeAttemptRow(row, attemptRowKey(row))
		if err != nil {
			return nil, err
		}
		if !IsAttemptTerminal(record.Status) || attemptRemoteStopPending(record) {
			records = append(records, record)
		}
	}
	// Pending stops own their item fence first. The remaining order is stable
	// so a failed drain can be retried without depending on map iteration.
	sort.Slice(records, func(i, j int) bool {
		leftPending := attemptRemoteStopPending(records[i])
		rightPending := attemptRemoteStopPending(records[j])
		if leftPending != rightPending {
			return leftPending
		}
		if records[i].ItemID != records[j].ItemID {
			return records[i].ItemID < records[j].ItemID
		}
		return records[i].AttemptID < records[j].AttemptID
	})
	return records, nil
}

type agentcoreDrainControl struct {
	intent      DispatchIntent
	row         map[string]types.AttributeValue
	marker      map[string]types.AttributeValue
	markerFound bool
}

// agentcoreDrainControls includes both sides of the abort fence: item markers
// and non-done control rows. The marker side also catches a control already
// marked done whose marker cleanup response was lost.
func (d *AgentcoreDispatcher) agentcoreDrainControls(ctx context.Context) ([]agentcoreDrainControl, error) {
	if d == nil || d.table == nil || d.config.State == nil {
		return nil, fmt.Errorf("the AgentCore dispatcher is not configured")
	}
	byID := make(map[string]agentcoreDrainControl)
	markerRows, err := d.table.queryPrefix(ctx, d.config.State.Namespace, dynamoRowAbort)
	if err != nil {
		return nil, err
	}
	for _, markerRow := range markerRows {
		itemID := attrStr(markerRow, "id")
		if itemID == "" {
			itemID = strings.TrimPrefix(attrStr(markerRow, "k"), dynamoRowAbort)
		}
		controlID := attrStr(markerRow, "attemptId")
		if itemID == "" || controlID == "" {
			return nil, fmt.Errorf("the AgentCore abort marker has no item or control identity")
		}
		controlRow, found, err := d.table.get(ctx, d.config.State.Namespace, dynamoRowOutbox+controlID)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("the AgentCore abort control %s is missing during drain", controlID)
		}
		intent, err := durableIntentFromRow(controlRow)
		if err != nil {
			return nil, err
		}
		if intent.AttemptID != controlID || intent.ItemID != itemID || intent.TargetAttemptID == "" {
			return nil, fmt.Errorf("the AgentCore abort marker and control identities do not match")
		}
		if !intent.Async || !intent.Dispatch {
			// A retained table can contain older Fargate abort markers. They
			// belong to the Fargate drain path, not this AgentCore snapshot.
			continue
		}
		byID[controlID] = agentcoreDrainControl{intent: intent, row: controlRow, marker: markerRow, markerFound: true}
	}
	outboxRows, err := d.table.queryPrefix(ctx, d.config.State.Namespace, dynamoRowOutbox)
	if err != nil {
		return nil, err
	}
	for _, row := range outboxRows {
		intent, err := durableIntentFromRow(row)
		if err != nil {
			return nil, err
		}
		if intent.Operation != OutboxOperationAbort || attrStr(row, "status") == OutboxStatusDone || !intent.Async || !intent.Dispatch {
			continue
		}
		if _, exists := byID[intent.AttemptID]; exists {
			continue
		}
		markerRow, markerFound, err := d.table.get(ctx, d.config.State.Namespace, dynamoRowAbort+intent.ItemID)
		if err != nil {
			return nil, err
		}
		byID[intent.AttemptID] = agentcoreDrainControl{intent: intent, row: row, marker: markerRow, markerFound: markerFound}
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	controls := make([]agentcoreDrainControl, 0, len(ids))
	for _, id := range ids {
		controls = append(controls, byID[id])
	}
	return controls, nil
}

func (d *AgentcoreDispatcher) drainAgentcoreControls(ctx context.Context) error {
	controls, err := d.agentcoreDrainControls(ctx)
	if err != nil {
		return err
	}
	for _, control := range controls {
		target, err := d.attempts.GetAttempt(ctx, control.intent.TargetAttemptID)
		if err != nil {
			return err
		}
		if attemptTerminal(target) {
			if err := d.finishAgentcoreAbort(ctx, control.intent, control.row); err != nil {
				return err
			}
			continue
		}
		if attrStr(control.row, "status") == OutboxStatusDone || !control.markerFound {
			return fmt.Errorf("the AgentCore abort control %s cannot be drained without a matching live fence", control.intent.AttemptID)
		}
		if err := d.drainPendingAgentcoreStop(ctx, target); err != nil {
			return err
		}
	}
	return nil
}

// DrainAgentcoreAttempts quiesces durable AgentCore work before stack destroy.
// It uses the same abort/control transitions as an operator abort: no runtime
// invocation, no S3 evidence read, no credential read, and no workflow chaining.
// A final scan is mandatory: a completion racing with the first snapshot may
// have admitted a child, which must be retried rather than silently ignored.
func (d *AgentcoreDispatcher) DrainAgentcoreAttempts(ctx context.Context) error {
	if d == nil || d.attempts == nil || d.table == nil || d.config.State == nil {
		return fmt.Errorf("the AgentCore dispatcher is not configured")
	}
	ctx = withAgentcoreDrainContext(ctx)
	if err := d.writeAgentcoreDrainMarker(ctx); err != nil {
		return fmt.Errorf("writing the AgentCore drain fence: %w", err)
	}
	records, err := d.agentcoreDrainRecords(ctx)
	if err != nil {
		return err
	}
	for _, record := range records {
		if err := d.drainAgentcoreRecord(ctx, record); err != nil {
			return err
		}
	}
	if err := d.drainAgentcoreControls(ctx); err != nil {
		return err
	}
	remaining, err := d.agentcoreDrainRecords(ctx)
	if err != nil {
		return err
	}
	if len(remaining) != 0 {
		return fmt.Errorf("AgentCore work remains or appeared during drain; retry the drain")
	}
	remainingControls, err := d.agentcoreDrainControls(ctx)
	if err != nil {
		return err
	}
	if len(remainingControls) != 0 {
		return fmt.Errorf("AgentCore abort controls remain or appeared during drain; retry the drain")
	}
	return nil
}

func (d *AgentcoreDispatcher) drainAgentcoreRecord(ctx context.Context, record AttemptRecord) error {
	if d.launcher != nil && d.launcher.invocationOutstanding(record) {
		return fmt.Errorf("the AgentCore invocation for %s is still in flight; retry the drain", record.AttemptID)
	}
	if attemptRemoteStopPending(record) {
		return d.drainPendingAgentcoreStop(ctx, record)
	}
	if record.Status != AttemptStatusActive {
		return nil
	}
	if err := d.attempts.AbortAttempt(ctx, record.ItemID, record.AttemptID, record.ClaimID); err != nil {
		latest, getErr := d.attempts.GetAttempt(ctx, record.AttemptID)
		if getErr != nil {
			return errors.Join(err, fmt.Errorf("reading the fresh AgentCore attempt after abort: %w", getErr))
		}
		if attemptRemoteStopPending(latest) {
			if stopErr := d.drainPendingAgentcoreStop(ctx, latest); stopErr != nil {
				return errors.Join(err, stopErr)
			}
			return nil
		}
		if !IsAttemptTerminal(latest.Status) {
			return err
		}
		// A clean terminal row proves the abort/completion fence won. A
		// pending stop is handled above and is never skipped.
		return nil
	}
	latest, err := d.attempts.GetAttempt(ctx, record.AttemptID)
	if err != nil {
		return err
	}
	if attemptRemoteStopPending(latest) {
		return d.drainPendingAgentcoreStop(ctx, latest)
	}
	if !IsAttemptTerminal(latest.Status) {
		return fmt.Errorf("the AgentCore attempt %s is still active after abort; retry the drain", record.AttemptID)
	}
	return nil
}

func (d *AgentcoreDispatcher) drainPendingAgentcoreStop(ctx context.Context, record AttemptRecord) error {
	markerRow, found, err := d.table.get(ctx, d.config.State.Namespace, dynamoRowAbort+record.ItemID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the AgentCore abort marker for %s is missing during drain", record.ItemID)
	}
	controlID := attrStr(markerRow, "attemptId")
	if controlID == "" {
		return fmt.Errorf("the AgentCore abort marker for %s has no control identity", record.ItemID)
	}
	controlRow, found, err := d.table.get(ctx, d.config.State.Namespace, dynamoRowOutbox+controlID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the AgentCore abort control %s is missing during drain", controlID)
	}
	intent, err := durableIntentFromRow(controlRow)
	if err != nil {
		return err
	}
	if intent.TargetAttemptID != record.AttemptID {
		return fmt.Errorf("the AgentCore abort control %s names a different attempt", controlID)
	}
	return d.abortAgentcoreAttempt(ctx, intent, controlRow)
}
