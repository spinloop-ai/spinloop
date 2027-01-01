package factory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	runtimecontract "github.com/spinloop-ai/spinloop/internal/runtime"
)

func TestHostedAgentcoreMetadataValidationNormalizesNamesAndChecksARNs(t *testing.T) {
	valid := `{"maxTokens":4096,"runtimeArn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc","nested":[{"api-key-arn":"arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123"}]}`
	if err := ValidateAgentcoreMetadataFields([]byte(valid)); err != nil {
		t.Fatalf("valid normalized metadata was refused: %v", err)
	}
	for _, invalid := range []string{
		`{"workspace":{"access_key":"raw-secret"}}`,
		`{"workspace":{"api-key":"raw-secret"}}`,
		`{"workspace":{"api-key-arn":"raw-secret"}}`,
		`{"nested":[{"private_key":"raw-secret"}]}`,
		`{"runtimeArn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-?"}`,
	} {
		if err := ValidateAgentcoreMetadataFields([]byte(invalid)); err == nil {
			t.Errorf("unsafe metadata was accepted: %s", invalid)
		}
	}
}

func TestHostedAgentcoreMetadataRejectsDuplicateAndSpacedCredentialFields(t *testing.T) {
	for _, body := range []string{
		`{"instructions":"abc\\u0026def","instructions":"safe"}`,
		`{"workspace":{"access key":"raw-secret"}}`,
		`{"workspace":{"access_key":"safe","access key":"raw-secret"}}`,
		`{"factory_api_url":"https://factory.example"}`,
		`{"runtimeArn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc","RUNTIMEARN":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc"}`,
	} {
		if err := ValidateAgentcoreMetadataFields([]byte(body)); err == nil {
			t.Errorf("unsafe or ambiguous metadata was accepted: %s", body)
		}
	}
}

func TestHostedAgentcoreMetadataRejectsNonDeployedState(t *testing.T) {
	for _, state := range []string{"failed", "local-only"} {
		t.Run(state, func(t *testing.T) {
			clearHostedEnvironment(t)
			path := filepath.Join(t.TempDir(), "runtime.json")
			body := fmt.Sprintf(`{"scaffoldContractVersion":%d,"runtime":"strands","runtimeArn":%q,"region":"us-east-1","account":"123456789012","target":"default","state":%q,"factoryApiUrl":"http://factory.test","factoryApiSecretArn":%q,"workspace":{"bucket":"factory-workspaces","prefix":"workspaces","logsBucket":"factory-logs","logsPrefix":"logs"}}`, runtimecontract.ScaffoldContractVersion, hostedTestRuntimeARN, state, hostedTestSecretARN)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv(AgentcoreRuntimeMetadataEnv, path)
			if _, _, err := hostedAgentcoreDeploymentFromEnvironment(); err == nil || !strings.Contains(err.Error(), "not deployed") {
				t.Fatalf("non-deployed staged state was accepted: %v", err)
			}
		})
	}
}

func TestHostedAgentcoreMetadataAllowsInvocationLimitsAndRejectsNestedCredentials(t *testing.T) {
	dir := t.TempDir()
	validPath := filepath.Join(dir, "valid.json")
	if err := os.WriteFile(validPath, []byte(`{"maxTokens":4096,"workspace":{"bucket":"workspaces"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	deployment, found, err := readHostedAgentcoreDeploymentFile(validPath)
	if err != nil || !found || deployment.MaxTokens != 4096 {
		t.Fatalf("valid invocation metadata = %+v, found %v, err %v", deployment, found, err)
	}

	nestedPath := filepath.Join(dir, "nested.json")
	if err := os.WriteFile(nestedPath, []byte(`{"workspace":{"token":"raw-secret"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readHostedAgentcoreDeploymentFile(nestedPath); err == nil || !strings.Contains(err.Error(), "workspace.token") {
		t.Fatalf("nested credential metadata error = %v", err)
	}
}
