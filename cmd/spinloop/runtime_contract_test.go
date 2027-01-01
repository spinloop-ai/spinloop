package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/runtime"
)

func TestRuntimeDeployContractChangeRequiresDrainedAttempts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		active bool
	}{
		{name: "active attempt blocks before provisioning", active: true},
		{name: "drained attempts permit redeployment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := stubRuntimeSeams(t)
			project := runtimeProject(t)
			fleetPath := runtimeFleet(t)
			t.Chdir(t.TempDir())
			writeRuntimeFactory(t, project, "state:\n  store: dynamodb\n  table: state\n  namespace: ns\n")
			captureStdout(t, func() {
				if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
					t.Fatalf("first deploy: %v", err)
				}
			})

			deployment, err := runtime.ReadDeployment(project)
			if err != nil {
				t.Fatal(err)
			}
			deployment.ScaffoldContractVersion = runtime.LegacyScaffoldContractVersion
			if err := runtime.WriteDeployment(project, deployment); err != nil {
				t.Fatal(err)
			}
			// A legacy deployment remains usable for an invocation with no
			// context selection; only the context-enabled payload requires v2.
			packagePath := filepath.Join(project, "app", "strands", "package.json")
			packageData, err := os.ReadFile(packagePath)
			if err != nil {
				t.Fatal(err)
			}
			currentMarker := fmt.Sprintf(`"scaffoldContractVersion": %d`, runtime.ScaffoldContractVersion)
			legacyMarker := fmt.Sprintf(`"scaffoldContractVersion": %d`, runtime.LegacyScaffoldContractVersion)
			updatedPackage := strings.Replace(string(packageData), currentMarker, legacyMarker, 1)
			if updatedPackage == string(packageData) {
				t.Fatal("could not construct the legacy package manifest")
			}
			packageData = []byte(updatedPackage)
			if err := os.WriteFile(packagePath, packageData, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := factory.CheckAgentcoreDeployment(project, "strands"); err != nil {
				t.Fatalf("legacy no-context deployment was refused: %v", err)
			}
			metadataBefore, err := os.ReadFile(runtime.MetadataPath(project))
			if err != nil {
				t.Fatal(err)
			}
			policyPath := filepath.Join(project, "agentcore", "spinloop-strands-policy.json")
			policyBefore, err := os.ReadFile(policyPath)
			if err != nil {
				t.Fatal(err)
			}
			scaffoldPath := filepath.Join(project, "app", "strands", "src", "main.ts")
			scaffoldBefore, err := os.ReadFile(scaffoldPath)
			if err != nil {
				t.Fatal(err)
			}

			oldActiveAttempts := runtimeActiveAttemptIDsFn
			runtimeActiveAttemptIDsFn = func(context.Context, string, string, string) ([]string, error) {
				if tc.active {
					return []string{"att_old"}, nil
				}
				return nil, nil
			}
			t.Cleanup(func() { runtimeActiveAttemptIDsFn = oldActiveAttempts })
			if tc.active {
				runtimeCallerAccountFn = func(context.Context, string) (string, error) {
					t.Fatal("STS was called before the active-attempt gate")
					return "", nil
				}
			}
			*calls = nil

			err = runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
			if tc.active {
				if err == nil || !strings.Contains(err.Error(), "att_old") || !strings.Contains(err.Error(), "drain active attempts") {
					t.Fatalf("active-attempt gate error = %v", err)
				}
				if len(*calls) != 0 {
					t.Fatalf("bucket, secret or runtime provisioning occurred before the contract gate: %+v", *calls)
				}
				metadataAfter, readErr := os.ReadFile(runtime.MetadataPath(project))
				if readErr != nil {
					t.Fatal(readErr)
				}
				if !bytes.Equal(metadataBefore, metadataAfter) {
					t.Fatal("contract refusal changed deployment metadata")
				}
				policyAfter, readErr := os.ReadFile(policyPath)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if !bytes.Equal(policyBefore, policyAfter) {
					t.Fatal("contract refusal rewrote the policy")
				}
				scaffoldAfter, readErr := os.ReadFile(scaffoldPath)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if !bytes.Equal(scaffoldBefore, scaffoldAfter) {
					t.Fatal("contract refusal rewrote the scaffold")
				}
				return
			}
			if err != nil {
				t.Fatalf("redeploy after drain: %v", err)
			}
			after, readErr := runtime.ReadDeployment(project)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if after.ScaffoldContractVersion != runtime.ScaffoldContractVersion {
				t.Fatalf("redeployed contract = %d, want %d", after.ScaffoldContractVersion, runtime.ScaffoldContractVersion)
			}
		})
	}
}

func TestValidateRuntimeRedeployRejectsUnknownScaffoldContract(t *testing.T) {
	opts := runtime.DeployOptions{
		Name: "strands", Region: "us-east-1", Target: "default", Account: "123456789012",
		GatewayURL: "https://gateway.example/v1",
		Workspace:  runtime.WorkspaceConfig{Bucket: "ws", Prefix: "workspaces", LogsBucket: "ws", LogsPrefix: "logs"},
	}
	previous := runtime.NewDeployment(opts, runtime.DeployedState)
	previous.RuntimeArn = "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc"
	previous.ScaffoldContractVersion = 0
	if err := validateRuntimeRedeploy(&previous, opts); err == nil || !strings.Contains(err.Error(), "missing or unsupported") {
		t.Fatalf("unknown contract error = %v", err)
	}
}

func TestRuntimeAttemptRowActiveValidatesIdentityAndStatus(t *testing.T) {
	row := func(status string) map[string]types.AttributeValue {
		return map[string]types.AttributeValue{
			"k":         &types.AttributeValueMemberS{Value: "attempt#att_old"},
			"attemptId": &types.AttributeValueMemberS{Value: "att_old"},
			"status":    &types.AttributeValueMemberS{Value: status},
			"doc":       &types.AttributeValueMemberS{Value: `{"attemptId":"att_old","status":"` + status + `"}`},
		}
	}
	id, active, err := runtimeAttemptRowActive(row("active"))
	if err != nil || !active || id != "att_old" {
		t.Fatalf("active row = %q, %v, %v", id, active, err)
	}
	if _, active, err := runtimeAttemptRowActive(row("done")); err != nil || active {
		t.Fatalf("terminal row = active %v, err %v", active, err)
	}
	mismatched := row("active")
	mismatched["doc"] = &types.AttributeValueMemberS{Value: `{"attemptId":"att_old","status":"done"}`}
	if _, _, err := runtimeAttemptRowActive(mismatched); err == nil {
		t.Fatal("a status index/document mismatch was accepted as drained")
	}
}
