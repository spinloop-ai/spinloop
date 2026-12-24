package factory

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/workspace"
)

func TestHostedFargatePreflightFailureLeavesIntentPending(t *testing.T) {
	clearHostedEnvironment(t)
	dir := writeHostedEnvironmentFiles(t, DispatchFargate)
	t.Setenv(HostedConfigDirEnv, dir)
	t.Setenv(HostedTableEnv, "env-table")
	t.Setenv(HostedNamespaceEnv, "env-namespace")
	t.Setenv(HostedLogBucketEnv, "env-logs")
	t.Setenv(HostedWorkspaceEnv, "env-workspaces")
	t.Setenv("SPINLOOP_HARNESS", "opencode")
	t.Setenv("SPINLOOP_FACTORY_GATEWAY_URL", "http://gateway:4000")
	t.Setenv("SPINLOOP_FACTORY_GATEWAY_TOKEN", "gateway-token")
	t.Setenv(FargateItemRootEnv, filepath.Join(dir, "item-root"))

	tbl := newHostedMemTable()
	intent := DispatchIntent{
		Version: 1, Namespace: "env-namespace", ItemID: "staged", AttemptID: "att_preflight",
		Operation: OutboxOperationDispatch, Dispatch: true,
		Item: DispatchItem{ID: "staged", Instructions: "do staged work", Dir: "./staged", Model: "org/staged"},
	}
	attrs, err := durableIntentRow(intent, OutboxStatusPending)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), intent.Namespace, dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}

	oldTable, oldWorkspace, oldObjects, oldTaskARN := newDynamoTable, newFargateWorkspace, newLogObjects, fargateTaskARN
	t.Cleanup(func() {
		newDynamoTable, newFargateWorkspace, newLogObjects, fargateTaskARN = oldTable, oldWorkspace, oldObjects, oldTaskARN
	})
	newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
	store := &preflightFargateWorkspace{
		fakeFargateWorkspace: &fakeFargateWorkspace{},
		verifyErr:            errors.New("workspace unavailable"),
	}
	newFargateWorkspace = func(fargateLaunchSpec) (workspace.Store, error) { return store, nil }
	newLogObjects = func(context.Context, string, string) (logObjectStore, error) {
		t.Fatal("the log store was opened after the workspace preflight failed")
		return nil, nil
	}
	fargateTaskARN = func(context.Context) (string, error) {
		t.Fatal("task metadata was read before the access preflight succeeded")
		return "", nil
	}

	err = runHostedFargateIntent(context.Background(), intent)
	if err == nil || !strings.Contains(err.Error(), "preflight") || !strings.Contains(err.Error(), "workspace unavailable") {
		t.Fatalf("preflight error = %v", err)
	}
	if len(tbl.transactions) != 0 {
		t.Fatal("a failed access preflight claimed or changed durable state")
	}
	row, found, err := tbl.get(context.Background(), intent.Namespace, dynamoRowOutbox+intent.AttemptID)
	if err != nil || !found {
		t.Fatalf("reading the pending intent: found=%v err=%v", found, err)
	}
	if got := attrStr(row, "status"); got != OutboxStatusPending {
		t.Fatalf("outbox status = %q, want pending", got)
	}
	if store.verifyCalls != 1 {
		t.Fatalf("workspace access checks = %d, want one", store.verifyCalls)
	}
}
