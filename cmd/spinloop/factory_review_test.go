package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/runtime"
	"github.com/spinloop-ai/spinloop/internal/workspace"
)

func writeReviewFactoryProject(t *testing.T, metadata string) {
	t.Helper()
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "gateway-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	if err := os.MkdirAll("agentcore", 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, "agentcore/agentcore.json", `{"name":"p"}`)
	mustWrite(t, "agentcore/spinloop-runtime.json", metadata)
}

func reviewFactoryDeploymentMetadata(contract int, withIdentity bool) string {
	identity := `,"region":"us-east-1","account":"123456789012"`
	if !withIdentity {
		identity = ""
	}
	return fmt.Sprintf(`{"scaffoldContractVersion":%d,"runtime":"strands","runtimeArn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc","state":"deployed","factoryApiUrl":"https://factory.example","factoryApiSecretArn":"arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123"%s,"workspace":{"bucket":"recorded-workspace","prefix":"workspaces","logsBucket":"recorded-logs","logsPrefix":"logs"}}`, contract, identity)
}

func TestCmdFactoryRejectsConflictingDestinationsBeforeResourceAccess(t *testing.T) {
	writeReviewFactoryProject(t, reviewFactoryDeploymentMetadata(runtime.ScaffoldContractVersion, true))
	mustWrite(t, "factory.yaml", "dispatch: agentcore\n"+
		"dispatch-agentcore-project: .\n"+
		"dispatch-agentcore-runtime: strands\n"+
		"model: m\n"+
		"workspace:\n  store: s3\n  bucket: other-workspace\n  prefix: workspaces\n"+
		"state:\n  store: dynamodb\n  table: state\n  namespace: ns\n  logs-bucket: recorded-logs\n  logs-prefix: logs\n")
	originalAccountCheck := verifyAgentcoreDeploymentAccount
	originalWorkspaceProbe := verifyWorkspaceStore
	t.Cleanup(func() {
		verifyAgentcoreDeploymentAccount = originalAccountCheck
		verifyWorkspaceStore = originalWorkspaceProbe
	})
	verifyAgentcoreDeploymentAccount = func(context.Context, string, string) error {
		t.Fatal("STS was called for a conflicting deployment destination")
		return nil
	}
	verifyWorkspaceStore = func(_ workspace.Store) error {
		t.Fatal("workspace access occurred for a conflicting deployment destination")
		return nil
	}
	err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l", "--dispatch", "agentcore", "--dispatch-agentcore-project", ".", "--dispatch-agentcore-runtime", "strands"})
	if err == nil || !strings.Contains(err.Error(), "does not match the recorded deployment") || !strings.Contains(err.Error(), "new runtime/project") {
		t.Fatalf("destination mismatch error = %v", err)
	}
	if _, statErr := os.Stat("work.yaml.state.json"); !os.IsNotExist(statErr) {
		t.Fatalf("a refused startup created state: %v", statErr)
	}
}

func TestCmdFactoryRejectsConflictingLogDestinationsBeforeResourceAccess(t *testing.T) {
	for _, test := range []struct {
		name       string
		logsBucket string
		logsPrefix string
	}{
		{name: "bucket", logsBucket: "other-logs", logsPrefix: "logs"},
		{name: "prefix", logsBucket: "recorded-logs", logsPrefix: "other-logs"},
	} {
		t.Run(test.name, func(t *testing.T) {
			writeReviewFactoryProject(t, reviewFactoryDeploymentMetadata(runtime.ScaffoldContractVersion, true))
			mustWrite(t, "factory.yaml", "dispatch: agentcore\n"+
				"dispatch-agentcore-project: .\n"+
				"dispatch-agentcore-runtime: strands\n"+
				"model: m\n"+
				"workspace:\n  store: s3\n  bucket: recorded-workspace\n  prefix: workspaces\n"+
				"state:\n  store: dynamodb\n  table: state\n  namespace: ns\n"+
				"  logs-bucket: "+test.logsBucket+"\n  logs-prefix: "+test.logsPrefix+"\n")
			originalAccountCheck := verifyAgentcoreDeploymentAccount
			originalWorkspaceProbe := verifyWorkspaceStore
			t.Cleanup(func() {
				verifyAgentcoreDeploymentAccount = originalAccountCheck
				verifyWorkspaceStore = originalWorkspaceProbe
			})
			verifyAgentcoreDeploymentAccount = func(context.Context, string, string) error {
				t.Fatal("STS was called for a conflicting logs destination")
				return nil
			}
			verifyWorkspaceStore = func(_ workspace.Store) error {
				t.Fatal("workspace access occurred for a conflicting logs destination")
				return nil
			}
			err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l", "--dispatch", "agentcore", "--dispatch-agentcore-project", ".", "--dispatch-agentcore-runtime", "strands"})
			if err == nil || !strings.Contains(err.Error(), "explicit logs destination") || !strings.Contains(err.Error(), "new runtime/project") {
				t.Fatalf("logs destination mismatch error = %v", err)
			}
		})
	}
}

func TestCmdFactoryInheritsOmittedPrefixesAndCanonicalizesLegacyRecord(t *testing.T) {
	writeReviewFactoryProject(t, `{"scaffoldContractVersion":1,"runtime":"strands","runtimeArn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc","region":"us-east-1","account":"123456789012","state":"deployed","factoryApiUrl":"https://factory.example","factoryApiSecretArn":"arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123","workspace":{"bucket":"recorded-workspace","prefix":"/team/workspaces/","logsBucket":"recorded-logs","logsPrefix":"/team/logs/"}}`)
	mustWrite(t, "factory.yaml", "dispatch: agentcore\n"+
		"dispatch-agentcore-project: .\n"+
		"dispatch-agentcore-runtime: strands\n"+
		"model: m\n"+
		"workspace:\n  store: s3\n  bucket: recorded-workspace\n"+
		"state:\n  store: dynamodb\n  table: state\n  namespace: ns\n  logs-bucket: recorded-logs\n")
	originalAccountCheck := verifyAgentcoreDeploymentAccount
	originalWorkspaceProbe := verifyWorkspaceStore
	originalLauncherConfig := agentcoreLauncherFactoryConfig
	launcherConfigCaptured := false
	t.Cleanup(func() {
		verifyAgentcoreDeploymentAccount = originalAccountCheck
		verifyWorkspaceStore = originalWorkspaceProbe
		agentcoreLauncherFactoryConfig = originalLauncherConfig
	})
	verifyAgentcoreDeploymentAccount = func(context.Context, string, string) error {
		return nil
	}
	agentcoreLauncherFactoryConfig = func(hc factory.FactoryConfig) factory.FactoryConfig {
		launcherConfigCaptured = true
		if hc.Workspace == nil || hc.Workspace.Bucket != "recorded-workspace" || hc.Workspace.Prefix != "team/workspaces" || hc.Workspace.Region != "us-east-1" {
			t.Errorf("launcher workspace config = %+v", hc.Workspace)
		}
		if hc.State == nil || hc.State.LogsBucket != "recorded-logs" || hc.State.LogPrefix() != "team/logs" || hc.State.Region != "us-east-1" {
			t.Errorf("launcher logs config = %+v", hc.State)
		}
		return hc
	}
	verifyWorkspaceStore = func(store workspace.Store) error {
		s3Store, ok := store.(*workspace.S3Store)
		if !ok {
			t.Fatalf("workspace store has type %T, want *workspace.S3Store", store)
		}
		if s3Store.Bucket != "recorded-workspace" || s3Store.Prefix != "team/workspaces" {
			t.Errorf("fallback workspace destination = %s/%s", s3Store.Bucket, s3Store.Prefix)
		}
		return errors.New("stop after destination fallback")
	}
	err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l", "--dispatch", "agentcore", "--dispatch-agentcore-project", ".", "--dispatch-agentcore-runtime", "strands"})
	if err == nil || !strings.Contains(err.Error(), "stop after destination fallback") {
		t.Fatalf("omitted prefixes were rejected or canonicalization failed: %v", err)
	}
	if !launcherConfigCaptured {
		t.Fatal("launcher construction was not reached with the fallback config")
	}
}

func TestCmdFactoryNormalizesLegacyIdentityBeforeAccountCheck(t *testing.T) {
	writeReviewFactoryProject(t, reviewFactoryDeploymentMetadata(runtime.ScaffoldContractVersion, false))
	mustWrite(t, "factory.yaml", "dispatch: agentcore\n"+
		"dispatch-agentcore-project: .\n"+
		"dispatch-agentcore-runtime: strands\n"+
		"model: m\n"+
		"workspace:\n  store: s3\n  bucket: recorded-workspace\n  prefix: workspaces\n")
	originalAccountCheck := verifyAgentcoreDeploymentAccount
	originalWorkspaceProbe := verifyWorkspaceStore
	t.Cleanup(func() {
		verifyAgentcoreDeploymentAccount = originalAccountCheck
		verifyWorkspaceStore = originalWorkspaceProbe
	})
	verifyAgentcoreDeploymentAccount = func(_ context.Context, region, account string) error {
		if region != "us-east-1" || account != "123456789012" {
			t.Errorf("account check received region/account %q/%q", region, account)
		}
		return errors.New("stop after normalized identity")
	}
	verifyWorkspaceStore = func(_ workspace.Store) error {
		t.Fatal("workspace access occurred before the normalized identity check")
		return nil
	}
	err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l", "--dispatch", "agentcore", "--dispatch-agentcore-project", ".", "--dispatch-agentcore-runtime", "strands"})
	if err == nil || !strings.Contains(err.Error(), "stop after normalized identity") {
		t.Fatalf("normalized identity was not checked at startup: %v", err)
	}
}
