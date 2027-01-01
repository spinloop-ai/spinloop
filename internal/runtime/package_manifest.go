package runtime

import (
	"encoding/json"
	"fmt"
)

// renderPackageManifest changes only deployment-owned fields and preserves all
// other npm metadata, including fields unknown to this version of spinloop.
func renderPackageManifest(body []byte, packageName string) (string, error) {
	var manifest map[string]json.RawMessage
	if err := json.Unmarshal(body, &manifest); err != nil {
		return "", fmt.Errorf("parsing harness package manifest: %w", err)
	}
	if manifest == nil {
		return "", fmt.Errorf("parsing harness package manifest: expected a JSON object")
	}
	var sourceName string
	if err := json.Unmarshal(manifest["name"], &sourceName); err != nil || sourceName == "" {
		return "", fmt.Errorf("parsing harness package manifest: expected a non-empty name")
	}
	var sourceContract int
	if err := json.Unmarshal(manifest["scaffoldContractVersion"], &sourceContract); err != nil || sourceContract <= 0 {
		return "", fmt.Errorf("parsing harness package manifest: expected a positive scaffoldContractVersion")
	}
	if sourceContract != ScaffoldContractVersion {
		return "", fmt.Errorf("harness package manifest scaffold contract %d does not match required contract %d", sourceContract, ScaffoldContractVersion)
	}
	name, err := json.Marshal(packageName)
	if err != nil {
		return "", fmt.Errorf("encoding harness package name: %w", err)
	}
	contract, err := json.Marshal(ScaffoldContractVersion)
	if err != nil {
		return "", fmt.Errorf("encoding harness scaffold contract: %w", err)
	}
	manifest["name"] = name
	manifest["scaffoldContractVersion"] = contract
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encoding harness package manifest: %w", err)
	}
	return string(append(encoded, '\n')), nil
}
