package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestScaffoldContractVersionAndLegacyIdentityNormalization(t *testing.T) {
	dir := writeReviewScaffold(t)
	data, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pkg map[string]any
	if err := json.Unmarshal(data, &pkg); err != nil {
		t.Fatal(err)
	}
	if got := pkg["scaffoldContractVersion"]; got != float64(ScaffoldContractVersion) {
		t.Fatalf("generated scaffold contract = %v, want %d", got, ScaffoldContractVersion)
	}
	deployment := NewDeployment(testRuntimeOptions(t.TempDir()), DeployedState)
	if deployment.ScaffoldContractVersion != ScaffoldContractVersion {
		t.Fatalf("deployment metadata contract = %d", deployment.ScaffoldContractVersion)
	}
	if err := ValidateScaffoldContractVersion(LegacyScaffoldContractVersion); err != nil {
		t.Fatalf("the immediately preceding contract should remain compatible for no-context invocations: %v", err)
	}
	if err := ValidateScaffoldContractVersion(0); err == nil {
		t.Fatal("a missing scaffold contract was accepted")
	}
	if err := ValidateScaffoldContractVersion(ScaffoldContractVersion + 1); err == nil {
		t.Fatal("an unknown scaffold contract was accepted")
	}
	normalized := NormalizeDeploymentIdentity(Deployment{RuntimeArn: "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc"})
	if normalized.Region != "us-east-1" || normalized.Account != "123456789012" || normalized.Target != "default" {
		t.Fatalf("legacy identity normalization = %+v", normalized)
	}
}
