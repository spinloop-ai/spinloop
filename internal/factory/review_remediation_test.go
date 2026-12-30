package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	runtimecontract "github.com/spinloop-ai/spinloop/internal/runtime"
	"github.com/spinloop-ai/spinloop/internal/workspace"
)

func TestAttemptLogEvidenceRejectsLocalAndConfinesS3(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(t.TempDir(), "factory-secret.log")
	if err := os.WriteFile(local, []byte("do not read"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
		ClaimID: attempt.ClaimID, Status: "done", Result: "done", LogLocation: local,
	}); err == nil || !strings.Contains(err.Error(), "not an S3 URI") {
		t.Fatalf("local completion evidence was accepted: %v", err)
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || record.Status != AttemptStatusActive {
		t.Fatalf("unsafe completion changed the attempt: %+v, %v", record, err)
	}

	body := fmt.Sprintf(`{"attemptId":%q,"claim":%q,"status":"succeeded","result":"done","logLocation":%q}`, attempt.AttemptID, attempt.ClaimID, local)
	if err := store.objects.put(context.Background(), attempt.LogKey, body); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.RecoverAttempt(context.Background(), attempt.AttemptRecord); err == nil || ok {
		t.Fatalf("local recovery evidence was accepted: ok=%v err=%v", ok, err)
	}

	root := t.TempDir()
	trusted := filepath.Join(root, "legacy.log")
	if err := os.WriteFile(trusted, []byte("legacy trusted"), 0o600); err != nil {
		t.Fatal(err)
	}
	store.WithTrustedLocalAttemptLogRoot(root)
	legacy := attempt.AttemptRecord
	legacy.LogLocation = trusted
	got, ok, err := store.ReadAttemptLog(context.Background(), legacy)
	if err != nil || !ok || got != "legacy trusted" {
		t.Fatalf("explicitly trusted legacy read = %q, %v, %v", got, ok, err)
	}
	if _, _, err := store.readAttemptLogLocation(context.Background(), trusted); err == nil {
		t.Fatal("the runtime evidence path accepted a trusted local path")
	}
	legacy.LogLocation = filepath.Join(t.TempDir(), "outside.log")
	if _, _, err := store.ReadAttemptLog(context.Background(), legacy); err == nil {
		t.Fatal("a local path outside the trusted root was read")
	}

	store.WithLogConfig("logs", "logs")
	if err := store.objects.put(context.Background(), "logs/final.json", "final"); err != nil {
		t.Fatal(err)
	}
	remote := attempt.AttemptRecord
	remote.LogLocation = "s3://logs/logs/final.json"
	got, ok, err = store.ReadAttemptLog(context.Background(), remote)
	if err != nil || !ok || got != "final" {
		t.Fatalf("valid exact S3 read = %q, %v, %v", got, ok, err)
	}
	for _, location := range []string{"s3://other/logs/final.json", "s3://logs/other/final.json"} {
		remote.LogLocation = location
		if _, _, err := store.ReadAttemptLog(context.Background(), remote); err == nil {
			t.Errorf("location outside the configured destination was read: %s", location)
		}
	}
	_ = tbl
}

func TestDynamoRecoveryNeverUsesTrustedLocalEvidence(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	local := filepath.Join(root, "legacy-staged.json")
	body := fmt.Sprintf(`{"attemptId":%q,"claim":%q,"status":"staged","result":"finished","logLocation":%q}`, attempt.AttemptID, attempt.ClaimID, local)
	if err := os.WriteFile(local, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	store.WithTrustedLocalAttemptLogRoot(root)
	store.WithWorkspaceConfig("workspace-bucket", "workspaces")
	record := attempt.AttemptRecord
	record.LogLocation = local
	record.ClaimExpiresAt = store.now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	// Claimed/unclaimed is deliberately non-ambiguous: the old code would read
	// this trusted file and fail the expired attempt instead of refusing local
	// recovery evidence.
	record.InvocationState = AttemptInvocationClaimed
	record.ExecutionState = AttemptExecutionUnclaimed
	attrs, err := attemptRecordRow(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+record.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.RecoverAttempt(context.Background(), record); err == nil || ok || !strings.Contains(err.Error(), "not an S3 URI") {
		t.Fatalf("local recovery evidence was accepted: ok=%v err=%v", ok, err)
	}
	latest, err := store.GetAttempt(context.Background(), record.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.Status != AttemptStatusActive {
		t.Fatalf("local evidence changed the durable outcome: %+v", latest)
	}
	// The explicitly trusted read API remains available for legacy log display.
	if got, ok, err := store.ReadAttemptLog(context.Background(), record); err != nil || !ok || got != body {
		t.Fatalf("trusted legacy display read = %q, %v, %v", got, ok, err)
	}
}

func TestMemoryAttemptLogEvidenceAlsoRejectsLocalCompletion(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	store := NewMemoryAttemptStore()
	local := filepath.Join(t.TempDir(), "secret.log")
	if err := os.WriteFile(local, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, LogLocation: local}); err == nil {
		t.Fatal("an untrusted local admission path was accepted")
	}
	root := t.TempDir()
	trusted := filepath.Join(root, "legacy.log")
	if err := os.WriteFile(trusted, []byte("legacy"), 0o600); err != nil {
		t.Fatal(err)
	}
	store.WithTrustedLocalAttemptLogRoot(root)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, LogLocation: trusted})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok, err := store.ReadAttemptLog(context.Background(), attempt.AttemptRecord); err != nil || !ok || got != "legacy" {
		t.Fatalf("trusted memory legacy read = %q, %v, %v", got, ok, err)
	}
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
		ClaimID: attempt.ClaimID, Status: "done", LogLocation: local,
	}); err == nil {
		t.Fatal("memory completion accepted local evidence")
	}
}

func TestDynamoAttemptLegacyInvocationIndexBackfillsOnWrite(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	row, found, err := tbl.get(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID)
	if err != nil || !found {
		t.Fatalf("attempt row = %v, %v", found, err)
	}
	delete(row, "invocationState")
	if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID, row); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetAttempt(context.Background(), attempt.AttemptID); err != nil {
		t.Fatalf("document-only invocation state was rejected: %v", err)
	}
	if err := store.MarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatalf("writing the legacy row: %v", err)
	}
	row, _, err = tbl.get(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID)
	if err != nil || attrStr(row, "invocationState") != AttemptInvocationInvoking {
		t.Fatalf("next write did not backfill invocationState: %+v, %v", row, err)
	}

	for _, test := range []struct {
		name  string
		value types.AttributeValue
	}{
		{name: "mismatch", value: sAttr(AttemptInvocationAccepted)},
		{name: "wrong type", value: nAttr(1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			row[test.name] = test.value
			row["invocationState"] = test.value
			if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID, row); err != nil {
				t.Fatal(err)
			}
			if _, err := store.GetAttempt(context.Background(), attempt.AttemptID); err == nil {
				t.Fatal("a mismatched or wrongly typed invocation index was accepted")
			}
		})
	}
}

func TestDynamoAttemptLegacyCredentialVersionIndexBackfillsOnWrite(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	row, found, err := tbl.get(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID)
	if err != nil || !found {
		t.Fatalf("attempt row = %v, %v", found, err)
	}
	var record AttemptRecord
	if err := json.Unmarshal([]byte(attrStr(row, "doc")), &record); err != nil {
		t.Fatal(err)
	}
	record.CredentialVersion = "legacy-version"
	doc, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	row["doc"] = sAttr(string(doc))
	delete(row, "credentialVersion")
	if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID, row); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || loaded.CredentialVersion != "legacy-version" {
		t.Fatalf("document-only credential version was rejected: %+v, %v", loaded, err)
	}
	if err := store.MarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatalf("writing the legacy row: %v", err)
	}
	row, _, err = tbl.get(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID)
	if err != nil || attrStr(row, "credentialVersion") != "legacy-version" {
		t.Fatalf("next write did not backfill credentialVersion: %+v, %v", row, err)
	}
	for _, test := range []struct {
		name  string
		value types.AttributeValue
	}{
		{name: "mismatch", value: sAttr("different-version")},
		{name: "wrong type", value: nAttr(1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			row["credentialVersion"] = test.value
			if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID, row); err != nil {
				t.Fatal(err)
			}
			if _, err := store.GetAttempt(context.Background(), attempt.AttemptID); err == nil {
				t.Fatal("a mismatched or wrongly typed credentialVersion index was accepted")
			}
		})
	}
}

func TestDynamoAttemptCredentialVersionBackfillAcceptsEmptyLegacyIndexes(t *testing.T) {
	for _, test := range []struct {
		name         string
		presentEmpty bool
	}{
		{name: "absent"},
		{name: "present empty", presentEmpty: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := Item{ID: "a", Instructions: "do", Dir: "./a"}
			tbl, store := newAttemptTestStore(t, item, nil)
			attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
			if err != nil {
				t.Fatal(err)
			}
			record := attempt.AttemptRecord
			record.CredentialVersion = ""
			record.UpdatedAt = ""
			attrs, err := attemptRecordRow(record)
			if err != nil {
				t.Fatal(err)
			}
			if test.presentEmpty {
				attrs["updatedAt"] = sAttr("")
				attrs["credentialVersion"] = sAttr("")
			} else {
				delete(attrs, "updatedAt")
				delete(attrs, "credentialVersion")
			}
			if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID, attrs); err != nil {
				t.Fatal(err)
			}
			if err := store.backfillAttemptCredentialVersion(context.Background(), record, "legacy-version"); err != nil {
				t.Fatalf("backfilling empty legacy indexes: %v", err)
			}
			row, _, err := tbl.get(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID)
			if err != nil || attrStr(row, "credentialVersion") != "legacy-version" {
				t.Fatalf("credential version was not backfilled: %+v, %v", row, err)
			}
		})
	}
}

func TestAgentcoreDeploymentOmittedPrefixesInheritRecordedDestinations(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	if err := os.WriteFile(itemsPath, []byte("- id: a\n  instructions: do\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "factory.yaml")
	if err := os.WriteFile(configPath, []byte("workspace:\n  store: s3\n  bucket: recorded-workspace\nstate:\n  store: dynamodb\n  table: state\n  namespace: ns\n  logs-bucket: recorded-logs\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig(configPath, itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	deployment := runtimecontract.Deployment{Workspace: runtimecontract.WorkspaceConfig{
		Bucket: "recorded-workspace", Prefix: "/team/workspaces/",
		LogsBucket: "recorded-logs", LogsPrefix: "/team/logs/",
	}}
	if err := ValidateAgentcoreDeploymentConfig(hc, deployment); err != nil {
		t.Fatalf("omitted prefixes were treated as explicit changes: %v", err)
	}
	if hc.workspacePrefixExplicit() || hc.logsPrefixExplicit() {
		// The loaded config must record that both prefixes were omitted, not
		// that the defaults were authored.
		t.Fatalf("explicitness metadata = workspace %v logs %v", hc.workspacePrefixExplicit(), hc.logsPrefixExplicit())
	}
	if err := ApplyAgentcoreDeploymentFallback(&hc, &deployment); err != nil {
		t.Fatal(err)
	}
	if hc.Workspace.Bucket != "recorded-workspace" || hc.Workspace.Prefix != "team/workspaces" {
		t.Fatalf("factory workspace fallback = %+v", hc.Workspace)
	}
	if hc.State.LogsBucket != "recorded-logs" || hc.State.LogsPrefix != "team/logs" {
		t.Fatalf("factory logs fallback = %+v", hc.State)
	}
	if deployment.Workspace.Prefix != "team/workspaces" || deployment.Workspace.LogsPrefix != "team/logs" {
		t.Fatalf("recorded deployment was not canonicalized: %+v", deployment.Workspace)
	}
}

func TestAgentcoreLauncherFallbackReachesRuntimePayload(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	if err := os.WriteFile(itemsPath, []byte("- id: a\n  instructions: do\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "factory.yaml")
	if err := os.WriteFile(configPath, []byte("workspace:\n  store: s3\n  bucket: recorded-workspace\nstate:\n  store: dynamodb\n  table: state\n  namespace: ns\n  logs-bucket: recorded-logs\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig(configPath, itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	launcher, _ := testCustomAgentcoreLauncher(t)
	launcher.WithFactoryConfig(hc)
	launcher.factoryAPIURL = ""
	launcher.resolve = launcher.resolveDeployment
	if err := os.MkdirAll(filepath.Join(launcher.project, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	metadata := `{"scaffoldContractVersion":1,"runtime":"strands","runtimeArn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc","region":"us-east-1","account":"123456789012","state":"deployed","factoryApiUrl":"https://factory.test","factoryApiSecretArn":"arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123","workspace":{"bucket":"recorded-workspace","prefix":"/team/workspaces/","logsBucket":"recorded-logs","logsPrefix":"/team/logs/"}}`
	if err := os.WriteFile(filepath.Join(launcher.project, "agentcore", "spinloop-runtime.json"), []byte(metadata), 0o600); err != nil {
		t.Fatal(err)
	}
	originalAccountCheck := agentcoreCallerAccountFn
	t.Cleanup(func() { agentcoreCallerAccountFn = originalAccountCheck })
	agentcoreCallerAccountFn = func(context.Context, aws.Config) (string, error) {
		return "123456789012", nil
	}
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	if _, _, err := launcher.resolveDeployment(context.Background()); err != nil {
		t.Fatalf("resolving deployment with omitted prefixes: %v", err)
	}
	attempt := Attempt{AttemptRecord: AttemptRecord{
		AttemptID: "att_a", ClaimID: "claim_a", SessionID: "ses_a",
		FactoryAPIURL:  "https://factory.test",
		CredentialRef:  "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123",
		CredentialHash: "stored-hash", CredentialVersion: "version-1",
	}}
	data, err := launcher.runtimePayload(Item{ID: "a", Instructions: "do"}, attempt)
	if err != nil {
		t.Fatal(err)
	}
	var input agentcoreRuntimeInput
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatal(err)
	}
	if input.WorkspaceBucket != "recorded-workspace" || input.WorkspacePrefix != "team/workspaces" ||
		input.LogBucket != "recorded-logs" || input.LogPrefix != "team/logs" {
		t.Fatalf("runtime payload did not inherit canonical destinations: %+v", input)
	}
}

func TestAgentcorePayloadCachedDeploymentInheritsDestinations(t *testing.T) {
	deployment := testRecordedAgentcoreDeployment()
	deployment.Workspace.Bucket = "recorded-workspace"
	deployment.Workspace.Prefix = "/team/workspaces/"
	deployment.Workspace.LogsBucket = "recorded-logs"
	deployment.Workspace.LogsPrefix = "/team/logs/"
	for _, test := range []struct {
		name   string
		config FactoryConfig
	}{
		{name: "omitted sections"},
		{name: "omitted prefixes", config: FactoryConfig{
			Workspace: &WorkspaceConfig{Store: "s3", Bucket: "recorded-workspace"},
			State:     &StateConfig{Store: StateDynamoDB, LogsBucket: "recorded-logs"},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			launcher, _ := testCustomAgentcoreLauncher(t)
			launcher.deployment = &deployment
			launcher.factoryAPIURL = deployment.FactoryAPIURL
			launcher.WithFactoryConfig(test.config)
			attempt := Attempt{AttemptRecord: AttemptRecord{
				AttemptID: "att_a", ClaimID: "claim_a", SessionID: "ses_a",
				FactoryAPIURL: deployment.FactoryAPIURL, CredentialRef: deployment.FactoryAPISecretArn,
				CredentialHash: "stored-hash", CredentialVersion: "version-1",
			}}
			data, err := launcher.runtimePayload(Item{ID: "a", Instructions: "do"}, attempt)
			if err != nil {
				t.Fatal(err)
			}
			var input agentcoreRuntimeInput
			if err := json.Unmarshal(data, &input); err != nil {
				t.Fatal(err)
			}
			if input.WorkspaceBucket != "recorded-workspace" || input.WorkspacePrefix != "team/workspaces" ||
				input.LogBucket != "recorded-logs" || input.LogPrefix != "team/logs" {
				t.Fatalf("cached deployment payload destinations = %+v", input)
			}
			if test.config.Workspace != nil && test.config.Workspace.Prefix != "" ||
				test.config.State != nil && test.config.State.LogsPrefix != "" {
				t.Fatalf("payload fallback mutated the launcher config: %+v", test.config)
			}
		})
	}
}

func TestAgentcoreFallbackCanonicalizesProgrammaticExplicitPrefixes(t *testing.T) {
	hc := FactoryConfig{
		Workspace: &WorkspaceConfig{Store: "s3", Bucket: "recorded-workspace", Prefix: "/team/workspaces/"},
		State:     &StateConfig{Store: StateDynamoDB, LogsBucket: "recorded-logs", LogsPrefix: "/team/logs/"},
	}
	deployment := runtimecontract.Deployment{Region: "us-east-1", Workspace: runtimecontract.WorkspaceConfig{
		Bucket: "recorded-workspace", Prefix: "/team/workspaces/",
		LogsBucket: "recorded-logs", LogsPrefix: "/team/logs/",
	}}
	if err := ValidateAgentcoreDeploymentConfig(hc, deployment); err != nil {
		t.Fatal(err)
	}
	if err := ApplyAgentcoreDeploymentFallback(&hc, &deployment); err != nil {
		t.Fatal(err)
	}
	if hc.Workspace.Prefix != "team/workspaces" || hc.State.LogPrefix() != "team/logs" {
		t.Fatalf("programmatic prefixes were not canonicalized: workspace=%q logs=%q", hc.Workspace.Prefix, hc.State.LogPrefix())
	}
	store, err := workspace.New(hc.WorkspaceParams())
	if err != nil {
		t.Fatal(err)
	}
	s3Store, ok := store.(*workspace.S3Store)
	if !ok || s3Store.Key("a") != "team/workspaces/items/a.tar.gz" {
		t.Fatalf("store key does not use the canonical prefix: %+v", store)
	}
	metadata := testRecordedAgentcoreDeployment()
	metadata.Workspace.Bucket = "recorded-workspace"
	metadata.Workspace.Prefix = "/team/workspaces/"
	metadata.Workspace.LogsBucket = "recorded-logs"
	metadata.Workspace.LogsPrefix = "/team/logs/"
	launcher, _ := testCustomAgentcoreLauncher(t)
	launcher.deployment = &metadata
	launcher.factoryAPIURL = metadata.FactoryAPIURL
	launcher.WithFactoryConfig(hc)
	attempt := Attempt{AttemptRecord: AttemptRecord{
		AttemptID: "att_a", ClaimID: "claim_a", SessionID: "ses_a",
		FactoryAPIURL: metadata.FactoryAPIURL, CredentialRef: metadata.FactoryAPISecretArn,
		CredentialHash: "stored-hash", CredentialVersion: "version-1",
	}}
	data, err := launcher.runtimePayload(Item{ID: "a", Instructions: "do"}, attempt)
	if err != nil {
		t.Fatal(err)
	}
	var input agentcoreRuntimeInput
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatal(err)
	}
	if input.WorkspaceBucket != "recorded-workspace" || input.WorkspacePrefix != "team/workspaces" ||
		input.LogBucket != "recorded-logs" || input.LogPrefix != "team/logs" {
		t.Fatalf("programmatic payload destinations = %+v", input)
	}
}

func TestAgentcoreDeploymentExplicitDefaultPrefixStillChecksDestination(t *testing.T) {
	hc := FactoryConfig{
		Workspace: &WorkspaceConfig{Store: "s3", Bucket: "recorded-workspace", Prefix: "workspaces"},
	}
	deployment := runtimecontract.Deployment{Workspace: runtimecontract.WorkspaceConfig{
		Bucket: "recorded-workspace", Prefix: "team/workspaces", LogsBucket: "recorded-workspace", LogsPrefix: "logs",
	}}
	if err := ValidateAgentcoreDeploymentConfig(hc, deployment); err == nil {
		t.Fatal("an explicitly authored default prefix was allowed to hide a destination mismatch")
	}
}

func TestAgentcoreDeploymentContractAndLegacyIdentity(t *testing.T) {
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(project, "agentcore", "spinloop-runtime.json")
	base := `{"scaffoldContractVersion":1,"runtime":"strands","runtimeArn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc","state":"deployed","factoryApiSecretArn":"arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123"}`
	if err := os.WriteFile(path, []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	deployment, err := readAgentcoreDeployment(project, "strands")
	if err != nil {
		t.Fatal(err)
	}
	if deployment.Region != "us-east-1" || deployment.Account != "123456789012" || deployment.Target != "default" {
		t.Fatalf("legacy identity was not normalized: %+v", deployment)
	}
	for _, test := range []struct {
		name string
		body string
	}{
		{name: "missing", body: strings.Replace(base, `"scaffoldContractVersion":1,`, "", 1)},
		{name: "old", body: strings.Replace(base, `"scaffoldContractVersion":1`, `"scaffoldContractVersion":0`, 1)},
		{name: "unknown", body: strings.Replace(base, `"scaffoldContractVersion":1`, `"scaffoldContractVersion":2`, 1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(test.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := readAgentcoreDeployment(project, "strands"); err == nil || !strings.Contains(err.Error(), "scaffold contract version") || !strings.Contains(err.Error(), "runtime deploy") {
				t.Fatalf("old scaffold was not refused with redeploy guidance: %v", err)
			}
		})
	}
}

type reviewSecretsClient struct {
	current string
	values  map[string]*secretsmanager.GetSecretValueOutput
	inputs  []string
}

func (c *reviewSecretsClient) GetSecretValue(_ context.Context, input *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	version := aws.ToString(input.VersionId)
	if version == "" {
		version = c.current
	}
	c.inputs = append(c.inputs, version)
	output, ok := c.values[version]
	if !ok {
		return nil, errors.New("secret version revoked")
	}
	copy := *output
	copy.VersionId = aws.String(version)
	return &copy, nil
}

func (c *reviewSecretsClient) DescribeSecret(_ context.Context, _ *secretsmanager.DescribeSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error) {
	return &secretsmanager.DescribeSecretOutput{VersionIdsToStages: map[string][]string{c.current: {"AWSCURRENT"}}}, nil
}

func TestAttemptCredentialsStayPinnedAcrossRotationAndRevocation(t *testing.T) {
	client := &reviewSecretsClient{current: "v1", values: map[string]*secretsmanager.GetSecretValueOutput{
		"v1": {SecretString: aws.String("before"), VersionId: aws.String("v1")},
		"v2": {SecretString: aws.String("after"), VersionId: aws.String("v2")},
	}}
	provider := &SecretsManagerAttemptCredentialProvider{client: client, secretRef: "factory-api-secret"}
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	tbl, store := newAttemptTestStore(t, item, nil)
	store.WithAttemptCredentialProvider(provider)
	req := AttemptRequest{Item: item, Launch: item, SessionID: "ses_rotation"}
	attempt, err := store.BeginAttempt(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if attempt.CredentialVersion != "v1" {
		t.Fatalf("admission did not pin version: %+v", attempt.AttemptRecord)
	}
	// A legacy row whose current value still matches is safely backfilled
	// before it is used for another invocation.
	legacy := attempt.AttemptRecord
	legacy.CredentialVersion = ""
	attrs, err := attemptRecordRow(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginAttempt(context.Background(), req); err != nil {
		t.Fatalf("matching legacy credential could not be backfilled: %v", err)
	}
	row, _, err := tbl.get(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID)
	if err != nil || attrStr(row, "credentialVersion") != "v1" {
		t.Fatalf("credential version was not backfilled: %+v, %v", row, err)
	}
	client.current = "v2"
	replayed, err := store.BeginAttempt(context.Background(), req)
	if err != nil {
		t.Fatalf("pinned replay after rotation: %v", err)
	}
	if replayed.Credential != attempt.Credential || replayed.CredentialVersion != "v1" {
		t.Fatalf("rotation changed the attempt credential: first=%+v replay=%+v", attempt.AttemptRecord, replayed.AttemptRecord)
	}
	if got := client.inputs[len(client.inputs)-1]; got != "v1" {
		t.Fatalf("replay read secret version %q, want v1", got)
	}

	legacy = attempt.AttemptRecord
	legacy.CredentialVersion = ""
	attrs, err = attemptRecordRow(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginAttempt(context.Background(), req); err == nil || !strings.Contains(err.Error(), "stored hash") {
		t.Fatalf("unversioned legacy row paired a rotated credential with its old hash: %v", err)
	}

	delete(client.values, "v1")
	if _, err := store.BeginAttempt(context.Background(), req); err == nil {
		t.Fatal("a revoked pinned secret version was accepted")
	}
}

func TestDynamoAttemptLegacyPendingStopConfirmation(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if err := store.AbortAttempt(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	row, found, err := tbl.get(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID)
	if err != nil || !found {
		t.Fatalf("attempt row = %v, %v", found, err)
	}
	delete(row, "remoteStopState")
	if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID, row); err != nil {
		t.Fatal(err)
	}
	confirmed, err := store.ConfirmAttemptStop(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID)
	if err != nil || confirmed.RemoteStopState != AttemptRemoteStopConfirmed {
		t.Fatalf("legacy pending stop was not confirmed: %+v, %v", confirmed, err)
	}
}

func TestDynamoAttemptLegacyEmptyPendingStopIndexConfirmation(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if err := store.AbortAttempt(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	row, found, err := tbl.get(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID)
	if err != nil || !found {
		t.Fatalf("attempt row = %v, %v", found, err)
	}
	var record AttemptRecord
	if err := json.Unmarshal([]byte(attrStr(row, "doc")), &record); err != nil {
		t.Fatal(err)
	}
	record.RemoteStopState = ""
	doc, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	row["doc"] = sAttr(string(doc))
	row["remoteStopState"] = sAttr("")
	if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID, row); err != nil {
		t.Fatal(err)
	}
	confirmed, err := store.ConfirmAttemptStop(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID)
	if err != nil || confirmed.RemoteStopState != AttemptRemoteStopConfirmed {
		t.Fatalf("legacy empty pending stop was not confirmed: %+v, %v", confirmed, err)
	}
}

func TestDynamoStateLegacyOwnershipLoadAndSave(t *testing.T) {
	tbl := newHostedMemTable()
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	now := "2026-01-02T03:04:05Z"
	record := AttemptRecord{
		Version: 1, Namespace: "ns", ItemID: item.ID, AttemptID: "att_legacy", ClaimID: "claim_legacy",
		SessionID: "ses_legacy", Status: AttemptStatusDone, Revision: 1,
		InvocationState: AttemptInvocationClaimed, ExecutionState: AttemptExecutionUnclaimed,
		Dispatch:  DispatchIntent{Version: 1, Namespace: "ns", ItemID: item.ID, AttemptID: "att_legacy", Operation: OutboxOperationDispatch, Dispatch: true, Async: true, Item: dispatchItemFromItem(item), CreatedAt: now},
		State:     ItemState{State: StateDone, AttemptID: "att_legacy", ClaimID: "claim_legacy"},
		CreatedAt: now, UpdatedAt: now,
	}
	attrs, err := attemptRecordRow(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+record.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	stateRow := map[string]types.AttributeValue{
		"id": sAttr(item.ID), "doc": sAttr(`{"state":"running"}`),
		"attemptId": sAttr(record.AttemptID), "claimId": sAttr(record.ClaimID), "updatedAt": sAttr(now),
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowState+item.ID, stateRow); err != nil {
		t.Fatal(err)
	}
	store := &dynamoStore{w: &dynamoState{tbl: tbl, ns: "ns"}, attempts: NewDynamoAttemptStore(tbl, "ns", nil, nil), scratch: t.TempDir()}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	state := loaded[item.ID]
	if state.AttemptID != record.AttemptID || state.ClaimID != record.ClaimID {
		t.Fatalf("legacy ownership was not restored: %+v", state)
	}
	state.State = StateBacklog
	loaded[item.ID] = state
	if err := store.Save(loaded); err != nil {
		t.Fatal(err)
	}
	row, found, err := tbl.get(context.Background(), "ns", dynamoRowState+item.ID)
	if err != nil || !found {
		t.Fatalf("saved state row = %v, %v", found, err)
	}
	var document ItemState
	if err := json.Unmarshal([]byte(attrStr(row, "doc")), &document); err != nil {
		t.Fatal(err)
	}
	if document.AttemptID != record.AttemptID || document.ClaimID != record.ClaimID || attrStr(row, "attemptId") != record.AttemptID || attrStr(row, "claimId") != record.ClaimID {
		t.Fatalf("save did not backfill both ownership representations: doc=%+v row=%+v", document, row)
	}

	// The inverse legacy shape has empty indexes and ownership only in the
	// document. The exact condition must pin those empty values while the put
	// backfills the resolved ownership.
	row["doc"] = sAttr(`{"state":"running","attemptId":"att_legacy","claimId":"claim_legacy"}`)
	row["attemptId"] = sAttr("")
	row["claimId"] = sAttr("")
	row["updatedAt"] = sAttr("2026-01-02T03:04:06Z")
	if err := tbl.put(context.Background(), "ns", dynamoRowState+item.ID, row); err != nil {
		t.Fatal(err)
	}
	loaded, err = store.Load()
	if err != nil {
		t.Fatal(err)
	}
	state = loaded[item.ID]
	if state.AttemptID != record.AttemptID || state.ClaimID != record.ClaimID {
		t.Fatalf("document ownership fallback was not restored: %+v", state)
	}
	state.State = StateBacklog
	loaded[item.ID] = state
	if err := store.Save(loaded); err != nil {
		t.Fatalf("saving empty legacy indexes: %v", err)
	}
	row, _, err = tbl.get(context.Background(), "ns", dynamoRowState+item.ID)
	if err != nil || attrStr(row, "attemptId") != record.AttemptID || attrStr(row, "claimId") != record.ClaimID {
		t.Fatalf("empty indexes were not backfilled: %+v, %v", row, err)
	}
}

func TestWorkListRecoversPendingStopAfterBacklogDeletion(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: t.TempDir()}
	tbl, attempts := newAttemptTestStore(t, item, nil)
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_deleted_backlog"})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := attempts.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if err := attempts.AbortAttempt(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	if err := tbl.del(context.Background(), "ns", dynamoRowItem+item.ID); err != nil {
		t.Fatal(err)
	}
	state := &dynamoState{tbl: tbl, ns: "ns"}
	store := &dynamoStore{w: state, attempts: attempts, scratch: t.TempDir()}
	backlog := &dynamoBacklog{w: state}
	launcher, _ := testCustomAgentcoreLauncher(t)
	launcher.WithAttemptStore(attempts)
	launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error { return nil }
	wl, err := NewWorkList(backlog, store, launcher, "http://gateway", nil, nil)
	if err != nil {
		t.Fatalf("restart with deleted backlog item: %v", err)
	}
	defer wl.Close()
	wl.mu.Lock()
	fl := wl.stopping[item.ID]
	wl.mu.Unlock()
	if fl == nil || fl.item.ID != item.ID || fl.item.Dir != item.Dir {
		t.Fatalf("durable recovery item was not reconstructed: %+v", fl)
	}
	waiter, ok := findStopConfirmingChild(fl.child)
	if !ok {
		t.Fatal("deleted-backlog recovery did not return a remote stop watcher")
	}
	if err := waiter.WaitForStop(); err != nil {
		t.Fatalf("recovered remote stop: %v", err)
	}
	wl.consumeAborts()
	record, err := attempts.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || record.RemoteStopState != AttemptRemoteStopConfirmed {
		t.Fatalf("deleted-backlog stop was not confirmed: %+v, %v", record, err)
	}
	wl.mu.Lock()
	_, stillStopping := wl.stopping[item.ID]
	wl.mu.Unlock()
	if stillStopping {
		t.Fatal("confirmed stop retained its admission fence")
	}
}

type reviewHardKillStore struct {
	*MemoryAttemptStore
	abortResult chan error
	abortErr    error
}

func (s *reviewHardKillStore) AbortAttempt(ctx context.Context, itemID, attemptID, claimID string) error {
	if err := ctx.Err(); err != nil {
		s.abortResult <- err
		return err
	}
	s.abortResult <- nil
	return s.abortErr
}

func TestRemoteAttemptHardKillKeepsConfirmationAndAbortContextsLive(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	base := NewMemoryAttemptStore()
	attempt, err := base.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	store := &reviewHardKillStore{MemoryAttemptStore: base, abortResult: make(chan error, 1), abortErr: errors.New("injected abort fence failure")}
	remote := &remoteAttemptChild{agentcoreAttemptChild: newAgentcoreAttemptChild(attempt.AttemptRecord, store)}
	remote.stopRemote = func(ctx context.Context, _ AttemptRecord) error { return ctx.Err() }
	remote.Kill()
	if err := remote.WaitForStop(); err != nil {
		t.Fatalf("hard kill cancelled remote confirmation: %v", err)
	}
	select {
	case err := <-store.abortResult:
		if err != nil {
			t.Fatalf("hard kill cancelled the watcher abort context: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not attempt its durable abort")
	}
	waitResult := make(chan error, 1)
	go func() { waitResult <- remote.Wait() }()
	select {
	case err := <-waitResult:
		if err == nil || !strings.Contains(err.Error(), "injected abort fence failure") || strings.Contains(err.Error(), "context canceled") {
			t.Fatalf("watcher abort error was not surfaced accurately: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not finish after hard kill")
	}
}
