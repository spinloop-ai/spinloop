package factory

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestHostedFargateLateDispatchHonoursRemovalFence(t *testing.T) {
	clearHostedEnvironment(t)
	dir := writeHostedEnvironmentFiles(t, DispatchFargate)
	t.Setenv(HostedConfigDirEnv, dir)
	t.Setenv(HostedTableEnv, "env-table")
	t.Setenv(HostedNamespaceEnv, "ns")
	t.Setenv(HostedLogBucketEnv, "env-logs")
	t.Setenv(HostedWorkspaceEnv, "env-workspaces")
	t.Setenv("SPINLOOP_HARNESS", "opencode")
	t.Setenv("SPINLOOP_FACTORY_GATEWAY_URL", "http://gateway:4000")
	t.Setenv("SPINLOOP_FACTORY_GATEWAY_TOKEN", "gateway-token")
	t.Setenv(FargateItemRootEnv, filepath.Join(dir, "item-root"))

	tbl := newHostedMemTable()
	oldTable, oldTaskARN := newDynamoTable, fargateTaskARN
	t.Cleanup(func() {
		newDynamoTable, fargateTaskARN = oldTable, oldTaskARN
	})
	newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
	fargateTaskARN = func(context.Context) (string, error) {
		t.Fatal("a removed dispatch read ECS task metadata")
		return "", nil
	}

	intent := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_late",
		Operation: OutboxOperationDispatch, Dispatch: true,
		Item: DispatchItem{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"},
	}
	attrs, err := durableIntentRow(intent, OutboxStatusPending)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowRemoval+"a", map[string]types.AttributeValue{
		"id": sAttr("a"), "removedAt": sAttr("2026-01-01T00:00:00Z"),
	}); err != nil {
		t.Fatal(err)
	}

	if err := runHostedFargateIntent(context.Background(), intent); err != nil {
		t.Fatalf("a late removed dispatch was not acknowledged: %v", err)
	}
	if len(tbl.transactions) != 0 {
		t.Fatal("a removed dispatch claimed or changed durable state")
	}
	if _, found := tbl.rows[tkey("ns", dynamoRowRemoval+"a")]; !found {
		t.Fatal("the removal fence did not remain authoritative")
	}
}

type removalRaceTable struct {
	*hostedMemTable
}

func (t *removalRaceTable) transact(ctx context.Context, ns string, writes []durableWrite) error {
	// Simulate Remove committing after the supervisor's reads but before its
	// claim transaction reaches DynamoDB.
	if err := t.put(ctx, ns, dynamoRowRemoval+"a", map[string]types.AttributeValue{
		"id": sAttr("a"), "removedAt": sAttr("2026-01-01T00:00:00Z"),
	}); err != nil {
		return err
	}
	return t.hostedMemTable.transact(ctx, ns, writes)
}

func TestHostedFargateClaimCannotRaceRemoval(t *testing.T) {
	base := newHostedMemTable()
	tbl := &removalRaceTable{hostedMemTable: base}
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	seedHostedItem(base, item, 0)
	intent := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_race",
		Operation: OutboxOperationDispatch, Dispatch: true,
		Item: dispatchItemFromItem(item), CreatedAt: "2026-01-01T00:00:00Z",
	}
	attrs, err := durableIntentRow(intent, OutboxStatusPending)
	if err != nil {
		t.Fatal(err)
	}
	if err := base.put(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}

	_, err = beginHostedFargateRun(context.Background(), tbl, tbl, "ns", intent, fargateLaunchSpec{
		ItemID: "a", AttemptID: intent.AttemptID, SessionID: "ses_race",
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("claim racing removal error = %v", err)
	}
	if _, found := base.rows[tkey("ns", dynamoRowState+"a")]; found {
		t.Fatal("the racing claim wrote a running record")
	}
	row, found := base.rows[tkey("ns", dynamoRowOutbox+intent.AttemptID)]
	if !found || attrStr(row, "status") != OutboxStatusPending {
		t.Fatalf("the racing claim changed the outbox row: %+v", row)
	}
	if _, found := base.rows[tkey("ns", dynamoRowRemoval+"a")]; !found {
		t.Fatal("the removal fence was lost")
	}
}
