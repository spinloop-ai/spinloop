package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

const harnessConfigManaged = "spinloop runtime deploy"

type harnessWorkspaceConfig struct {
	Bucket     string    `json:"bucket"`
	Prefix     string    `json:"prefix"`
	LogsBucket string    `json:"logsBucket,omitempty"`
	LogsPrefix string    `json:"logsPrefix,omitempty"`
	Excludes   *[]string `json:"excludes,omitempty"`
}

// harnessConfig is the non-secret, deploy-time configuration consumed by the
// generated Node.js application. Secret ARNs are references, never values.
type harnessConfig struct {
	Managed                 string                 `json:"x-spinloop-managed"`
	ScaffoldContractVersion int                    `json:"scaffoldContractVersion"`
	RuntimeName             string                 `json:"runtimeName"`
	PackageName             string                 `json:"packageName"`
	SystemPrompt            string                 `json:"systemPrompt"`
	Model                   string                 `json:"model"`
	GatewayURL              string                 `json:"gatewayUrl"`
	GatewaySecretArn        string                 `json:"gatewaySecretArn"`
	FactoryAPIURL           string                 `json:"factoryApiUrl,omitempty"`
	FactoryAPISecretArn     string                 `json:"factoryApiSecretArn,omitempty"`
	Region                  string                 `json:"region,omitempty"`
	Account                 string                 `json:"account,omitempty"`
	Workspace               harnessWorkspaceConfig `json:"workspace"`
	MaxIterations           int                    `json:"maxIterations,omitempty"`
	MaxTokens               int                    `json:"maxTokens,omitempty"`
	TimeoutSeconds          int                    `json:"timeoutSeconds,omitempty"`
	ConfigSHA256            string                 `json:"configSha256,omitempty"`
}

func harnessPackageName(name string) string {
	packageName := strings.ToLower(name)
	packageName = strings.NewReplacer("_", "-", ".", "-").Replace(packageName)
	if packageName == "" {
		return "agent"
	}
	return packageName
}

func marshalHarnessConfig(opts DeployOptions, packageName, systemPrompt string) ([]byte, error) {
	workspace, err := NormalizeWorkspaceConfig(opts.Workspace)
	if err != nil {
		return nil, err
	}
	var excludes *[]string
	if workspace.Excludes != nil {
		values := append([]string{}, workspace.Excludes...)
		excludes = &values
	}
	cfg := harnessConfig{
		Managed:                 harnessConfigManaged,
		ScaffoldContractVersion: ScaffoldContractVersion,
		RuntimeName:             opts.Name,
		PackageName:             packageName,
		SystemPrompt:            systemPrompt,
		Model:                   opts.Model,
		GatewayURL:              opts.GatewayURL,
		GatewaySecretArn:        opts.GatewaySecretArn,
		FactoryAPIURL:           opts.FactoryAPIURL,
		FactoryAPISecretArn:     opts.FactoryAPISecretArn,
		Region:                  opts.Region,
		Account:                 opts.Account,
		Workspace: harnessWorkspaceConfig{
			Bucket:     workspace.Bucket,
			Prefix:     workspace.Prefix,
			LogsBucket: workspace.LogsBucket,
			LogsPrefix: workspace.LogsPrefix,
			Excludes:   excludes,
		},
		MaxIterations:  opts.MaxIterations,
		MaxTokens:      opts.MaxTokens,
		TimeoutSeconds: opts.TimeoutSeconds,
	}
	cfg.ConfigSHA256 = ""
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("encoding harness configuration: %w", err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, fmt.Errorf("encoding harness configuration: %w", err)
	}
	canonical, err := json.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("encoding harness configuration digest: %w", err)
	}
	digest := sha256.Sum256(canonical)
	cfg.ConfigSHA256 = hex.EncodeToString(digest[:])
	encoded, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encoding harness configuration: %w", err)
	}
	return append(encoded, '\n'), nil
}

// validHarnessConfig recognizes a pristine generated configuration even when
// deployment options have changed since it was written. A local edit changes
// the digest and is therefore refused by the scaffold preflight.
func validHarnessConfig(actual string) bool {
	var document map[string]json.RawMessage
	if err := json.Unmarshal([]byte(actual), &document); err != nil {
		return false
	}
	var managed string
	if err := json.Unmarshal(document["x-spinloop-managed"], &managed); err != nil || managed != harnessConfigManaged {
		return false
	}
	var contract int
	if err := json.Unmarshal(document["scaffoldContractVersion"], &contract); err != nil || contract != ScaffoldContractVersion {
		return false
	}
	var digest string
	if err := json.Unmarshal(document["configSha256"], &digest); err != nil || digest == "" {
		return false
	}
	delete(document, "configSha256")
	canonical, err := json.Marshal(document)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(canonical)
	return digest == hex.EncodeToString(sum[:])
}
