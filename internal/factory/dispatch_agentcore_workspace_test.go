package factory

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestAgentcoreRuntimePayloadCarriesWorkspaceAndLogDestinations(t *testing.T) {
	launcher, _ := testCustomAgentcoreLauncher(t)
	launcher.WithFactoryConfig(FactoryConfig{
		Workspace:     &WorkspaceConfig{Store: "s3", Bucket: "workspace-bucket", Prefix: "workspace-prefix"},
		State:         &StateConfig{Store: StateDynamoDB, LogsBucket: "log-bucket", LogsPrefix: "log-prefix"},
		MaxIterations: 12, MaxTokens: 3456, TimeoutSeconds: 90,
	})
	attempt := Attempt{AttemptRecord: AttemptRecord{AttemptID: "att_a", ClaimID: "claim_a", SessionID: "ses_a", CredentialRef: "arn:aws:secretsmanager:us-east-1:123456789012:secret:factory-api"}, Credential: "secret"}
	data, err := launcher.runtimePayload(Item{ID: "a", Instructions: "do"}, attempt)
	if err != nil {
		t.Fatal(err)
	}
	var input agentcoreRuntimeInput
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatal(err)
	}
	if input.WorkspaceBucket != "workspace-bucket" || input.WorkspacePrefix != "workspace-prefix" || input.LogBucket != "log-bucket" || input.LogPrefix != "log-prefix" {
		t.Fatalf("payload destinations = %+v", input)
	}
	if input.MaxIterations != 12 || input.MaxTokens != 3456 || input.TimeoutSeconds != 90 {
		t.Fatalf("payload limits = %+v", input)
	}
	if input.FactoryAPISecretArn != attempt.CredentialRef || input.Claim != "claim_a" || input.AttemptID != "att_a" {
		t.Fatalf("payload identity = %+v", input)
	}
	if strings.Contains(string(data), "factoryApiToken") {
		t.Fatalf("raw credential field appeared in payload: %s", data)
	}
}

func TestAgentcoreRuntimePayloadFallsBackToWorkspaceLogBucket(t *testing.T) {
	launcher, _ := testCustomAgentcoreLauncher(t)
	launcher.WithFactoryConfig(FactoryConfig{Workspace: &WorkspaceConfig{Store: "s3", Bucket: "workspace-bucket"}})
	data, err := launcher.runtimePayload(Item{ID: "a", Instructions: "do"}, Attempt{
		AttemptRecord: AttemptRecord{AttemptID: "att_a", ClaimID: "claim_a", CredentialRef: "memory://factory-api"}, Credential: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	var input agentcoreRuntimeInput
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatal(err)
	}
	if input.LogBucket != "workspace-bucket" || input.LogPrefix != DefaultLogPrefix {
		t.Fatalf("payload log destination = %+v", input)
	}
}

func TestAgentcoreRuntimePayloadPreservesWorkspaceExcludesPresence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		excludes []string
		present  bool
	}{
		{name: "omitted", excludes: nil, present: false},
		{name: "explicit empty", excludes: []string{}, present: true},
		{name: "configured", excludes: []string{"secrets"}, present: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launcher, _ := testCustomAgentcoreLauncher(t)
			launcher.WithFactoryConfig(FactoryConfig{Workspace: &WorkspaceConfig{
				Store: "s3", Bucket: "workspace-bucket", Excludes: tc.excludes,
			}})
			data, err := launcher.runtimePayload(Item{ID: "a", Instructions: "do"}, Attempt{
				AttemptRecord: AttemptRecord{AttemptID: "att_a", ClaimID: "claim_a", CredentialRef: "memory://factory-api"}, Credential: "secret",
			})
			if err != nil {
				t.Fatal(err)
			}
			var document map[string]json.RawMessage
			if err := json.Unmarshal(data, &document); err != nil {
				t.Fatal(err)
			}
			raw, present := document["workspaceExcludes"]
			if present != tc.present {
				t.Fatalf("workspaceExcludes presence = %v, want %v; payload %s", present, tc.present, data)
			}
			if !present {
				return
			}
			var got []string
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.excludes) {
				t.Fatalf("workspaceExcludes = %#v, want %#v", got, tc.excludes)
			}
		})
	}
}

func TestSessionWorkspaceNoteNamesItemDirectory(t *testing.T) {
	if got := sessionWorkspaceDir("a"); got != "/workspace/a" {
		t.Fatalf("workspace dir = %q", got)
	}
	if got := sessionWorkspaceNote("/workspace/a"); got == "" {
		t.Fatal("workspace note is empty")
	}
}
