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

func TestGeneratedTypeScriptPinsSecretVersion(t *testing.T) {
	script := `import assert from 'node:assert/strict';
import { factoryApiCredential } from './completion.ts';
const arn = 'arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123';
const input = {
  attemptId: 'attempt-version', claim: 'claim-1', prompt: 'p',
  factoryApiSecretArn: arn, factoryApiSecretVersion: 'version-1',
};
const versions = [];
globalThis.__secretSend = async (command) => {
  versions.push(command.input.VersionId);
  return { SecretString: 'secret', VersionId: command.input.VersionId };
};
const first = await factoryApiCredential(input);
assert.equal(await factoryApiCredential(input), first);
assert.deepEqual(versions, ['version-1']);
await factoryApiCredential({ ...input, factoryApiSecretVersion: 'version-2' });
assert.deepEqual(versions, ['version-1', 'version-2']);
await factoryApiCredential(input);
assert.deepEqual(versions, ['version-1', 'version-2'], 'the original version must remain cached independently');
`
	runGeneratedNodeTest(t, script)
}
