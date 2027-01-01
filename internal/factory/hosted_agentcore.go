package factory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	awsarn "github.com/aws/aws-sdk-go-v2/aws/arn"
	runtimecontract "github.com/spinloop-ai/spinloop/internal/runtime"
)

const (
	// AgentcoreDispatcherEnvVar selects the EventBridge Pipe Lambda entrypoint.
	// It is deliberately separate from HostedDispatchEnv: the latter selects
	// the durable admission backend, while this variable selects the compute
	// which consumes pipe records.
	AgentcoreDispatcherEnvVar = "SPINLOOP_FACTORY_AGENTCORE_DISPATCHER"
	// AgentcoreDispatcherEnv is retained as a short spelling for deployers.
	AgentcoreDispatcherEnv = AgentcoreDispatcherEnvVar

	// AgentcoreRuntimeMetadataEnv optionally names a staged, non-secret runtime
	// deployment record. The default is /var/task/config/agentcore-runtime.json;
	// agentcore/spinloop-runtime.json is also accepted for deployments which
	// stage the runtime project's original metadata layout.
	AgentcoreRuntimeMetadataEnv = "SPINLOOP_FACTORY_AGENTCORE_RUNTIME_METADATA"

	// The CDK dispatcher supplies identity as non-secret environment values.
	// These are references and addresses, never credential values.
	AgentcoreFactoryAPIURLEnv       = "SPINLOOP_FACTORY_API_URL"
	AgentcoreFactoryAPISecretARNEnv = "SPINLOOP_FACTORY_API_SECRET_ARN"
	AgentcoreRuntimeARNEnv          = "SPINLOOP_FACTORY_RUNTIME_ARN"
	AgentcoreRuntimeQualifierEnv    = "SPINLOOP_FACTORY_RUNTIME_QUALIFIER"
	AgentcoreRuntimeRegionEnv       = "SPINLOOP_FACTORY_RUNTIME_REGION"
	AgentcoreRuntimeTargetEnv       = "SPINLOOP_FACTORY_RUNTIME_TARGET"

	defaultAgentcoreRuntimeMetadataName = "agentcore-runtime.json"
)

// NewSecretsManagerAttemptCredentialProvider is kept behind a small seam so
// hermetic hosted-environment tests do not need an AWS credential chain. The
// production provider still derives credentials in memory and returns only the
// secret reference to durable state and invocation payloads.
var newHostedAttemptCredentialProvider = func(ctx context.Context, region, account, secretRef string) (AttemptCredentialProvider, error) {
	return &lazyHostedAttemptCredentialProvider{region: region, account: account, secretRef: secretRef}, nil
}

// lazyHostedAttemptCredentialProvider keeps Lambda construction side-effect
// free. The AWS config and Secrets Manager client are resolved only on the
// first authenticated admission, using that request's bounded context.
type lazyHostedAttemptCredentialProvider struct {
	region    string
	account   string
	secretRef string

	mu       sync.Mutex
	provider AttemptCredentialProvider
}

func (p *lazyHostedAttemptCredentialProvider) get(ctx context.Context) (AttemptCredentialProvider, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.provider != nil {
		return p.provider, nil
	}
	provider, err := NewSecretsManagerAttemptCredentialProviderForDeployment(ctx, p.region, p.account, p.secretRef)
	if err != nil {
		return nil, err
	}
	p.provider = provider
	return provider, nil
}

func (p *lazyHostedAttemptCredentialProvider) Credential(ctx context.Context, attemptID string) (string, string, error) {
	provider, err := p.get(ctx)
	if err != nil {
		return "", "", err
	}
	return provider.Credential(ctx, attemptID)
}

func (p *lazyHostedAttemptCredentialProvider) CredentialForVersion(ctx context.Context, attemptID, version string) (string, string, string, error) {
	provider, err := p.get(ctx)
	if err != nil {
		return "", "", "", err
	}
	versioned, ok := provider.(AttemptVersionedCredentialProvider)
	if !ok {
		return "", "", "", fmt.Errorf("the hosted attempt credential provider cannot read pinned secret versions")
	}
	return versioned.CredentialForVersion(ctx, attemptID, version)
}

// agentcoreRuntimeMetadataPaths returns the explicit override or the two
// supported staged layouts, in precedence order.
func agentcoreRuntimeMetadataPaths() []string {
	if path := firstHostedEnv(AgentcoreRuntimeMetadataEnv, "SPINLOOP_FACTORY_AGENTCORE_RUNTIME_METADATA_PATH", "SPINLOOP_FACTORY_RUNTIME_METADATA"); path != "" {
		return []string{path}
	}
	_, configPath, _, _ := hostedConfigPaths()
	configDir := filepath.Dir(configPath)
	return []string{
		filepath.Join(configDir, defaultAgentcoreRuntimeMetadataName),
		filepath.Join(configDir, "agentcore", "spinloop-runtime.json"),
	}
}

// readHostedAgentcoreDeploymentFile reads only the non-secret deployment
// record. Sensitive-looking fields are rejected rather than being carried into
// a payload or an error message. In particular, a raw token in a staged file is
// not silently ignored and later mistaken for a secret reference.
func readHostedAgentcoreDeploymentFile(path string) (agentcoreDeploymentMetadata, bool, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return agentcoreDeploymentMetadata{}, false, nil
	}
	if err != nil {
		return agentcoreDeploymentMetadata{}, false, fmt.Errorf("reading staged AgentCore runtime metadata %s: %v", path, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return agentcoreDeploymentMetadata{}, false, fmt.Errorf("reading staged AgentCore runtime metadata %s: invalid JSON", path)
	}
	if err := validateHostedAgentcoreMetadataFields(data, path); err != nil {
		return agentcoreDeploymentMetadata{}, false, err
	}
	var deployment agentcoreDeploymentMetadata
	if err := json.Unmarshal(data, &deployment); err != nil {
		return agentcoreDeploymentMetadata{}, false, fmt.Errorf("reading staged AgentCore runtime metadata %s: invalid deployment record", path)
	}
	return deployment, true, nil
}

// ValidateAgentcoreMetadataFields applies the credential-field boundary at
// every depth. Names are normalized across YAML/JSON spellings, maxTokens is an
// invocation limit, and an ARN-suffixed field must contain an exact ARN rather
// than a raw value merely because its name ends in "arn".
func ValidateAgentcoreMetadataFields(data []byte) error {
	return validateHostedAgentcoreMetadataFields(data, "runtime metadata")
}

func validateHostedAgentcoreMetadataFields(data []byte, filePath string) error {
	normalize := func(name string) string {
		return strings.Map(func(r rune) rune {
			if r == '-' || r == '_' || r == '.' || unicode.IsSpace(r) {
				return -1
			}
			return r
		}, strings.ToLower(name))
	}
	canonicalFields := map[string]string{
		"version": "version", "scaffoldcontractversion": "scaffoldContractVersion", "project": "project",
		"runtime": "runtime", "runtimearn": "runtimeArn", "region": "region", "target": "target",
		"account": "account", "state": "state", "model": "model", "endpoint": "endpoint",
		"factoryapiurl": "factoryApiUrl", "factoryapisecretarn": "factoryApiSecretArn",
		"maxiterations": "maxIterations", "maxtokens": "maxTokens", "timeoutseconds": "timeoutSeconds",
		"workspace": "workspace", "bucket": "bucket", "prefix": "prefix", "logsbucket": "logsBucket",
		"logsprefix": "logsPrefix", "excludes": "excludes",
	}
	invalid := func() error {
		return fmt.Errorf("staged AgentCore runtime metadata %s: invalid JSON", filePath)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	var walk func(string) error
	walk = func(prefix string) error {
		token, err := decoder.Token()
		if err != nil {
			return invalid()
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := make(map[string]bool)
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return invalid()
				}
				name, ok := keyToken.(string)
				if !ok {
					return fmt.Errorf("staged AgentCore runtime metadata %s contains a duplicate or invalid field", filePath)
				}
				normalized := normalize(name)
				if seen[normalized] {
					return fmt.Errorf("staged AgentCore runtime metadata %s contains a duplicate or invalid field", filePath)
				}
				if canonical, known := canonicalFields[normalized]; known && name != canonical {
					return fmt.Errorf("staged AgentCore runtime metadata %s contains a non-canonical identity field", filePath)
				}
				seen[normalized] = true
				isReference := strings.HasSuffix(normalized, "arn")
				isLimit := normalized == "maxtokens"
				sensitive := strings.Contains(normalized, "secret") || strings.Contains(normalized, "token") ||
					strings.Contains(normalized, "credential") || strings.Contains(normalized, "password") ||
					strings.Contains(normalized, "apikey") || strings.Contains(normalized, "accesskey") ||
					strings.Contains(normalized, "privatekey")
				fieldPath := prefix + name
				if isReference {
					child, err := decoder.Token()
					if err != nil {
						return invalid()
					}
					reference, isString := child.(string)
					if child != nil && !isString {
						return fmt.Errorf("staged AgentCore runtime metadata %s field %q is not an ARN reference", filePath, fieldPath)
					}
					if reference != "" {
						if strings.ContainsAny(reference, "*?") {
							return fmt.Errorf("staged AgentCore runtime metadata %s field %q is not an exact ARN", filePath, fieldPath)
						}
						if _, err := awsarn.Parse(reference); err != nil {
							return fmt.Errorf("staged AgentCore runtime metadata %s field %q is not an ARN reference", filePath, fieldPath)
						}
					}
					continue
				}
				if sensitive && !isLimit {
					return fmt.Errorf("staged AgentCore runtime metadata %s contains a credential field %q; stage only secret references", filePath, fieldPath)
				}
				if err := walk(fieldPath + "."); err != nil {
					return err
				}
			}
			if _, err := decoder.Token(); err != nil {
				return invalid()
			}
			return nil
		case '[':
			for i := 0; decoder.More(); i++ {
				if err := walk(fmt.Sprintf("%s%d.", prefix, i)); err != nil {
					return err
				}
			}
			if _, err := decoder.Token(); err != nil {
				return invalid()
			}
			return nil
		default:
			return invalid()
		}
	}
	if err := walk(""); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return invalid()
	}
	return nil
}

// agentcoreRuntimeNameFromSecretReference derives the runtime name encoded by
// the deterministic factory-api secret ARN. This lets the CDK environment be
// the metadata source without introducing a raw credential or a second file.
func agentcoreRuntimeNameFromSecretReference(raw string) (string, error) {
	parsed, err := awsarn.Parse(raw)
	if err != nil || parsed.Service != "secretsmanager" {
		return "", fmt.Errorf("the factory API secret reference is not a Secrets Manager ARN")
	}
	const prefix = "secret:spinloop/runtime/"
	resource := parsed.Resource
	if !strings.HasPrefix(resource, prefix) {
		return "", fmt.Errorf("the factory API secret reference does not name a runtime")
	}
	remainder := strings.TrimPrefix(resource, prefix)
	name, suffix, ok := strings.Cut(remainder, "/factory-api-")
	if !ok || name == "" || suffix == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("the factory API secret reference does not name a runtime")
	}
	return name, nil
}

func sameAgentcoreTarget(left, right string) bool {
	leftQualifier, leftErr := agentcoreQualifier(left)
	rightQualifier, rightErr := agentcoreQualifier(right)
	return leftErr == nil && rightErr == nil && leftQualifier == rightQualifier
}

// hostedAgentcoreDeploymentFromEnvironment merges the CDK's non-secret
// environment identity with an optional staged record. Conflicting identities
// are refused; environment values fill omissions but never silently replace a
// recorded runtime, region, target, API endpoint or secret reference.
func hostedAgentcoreDeploymentFromEnvironment() (agentcoreDeploymentMetadata, bool, error) {
	var deployment agentcoreDeploymentMetadata
	fromFile := false
	for _, path := range agentcoreRuntimeMetadataPaths() {
		candidate, found, err := readHostedAgentcoreDeploymentFile(path)
		if err != nil {
			return agentcoreDeploymentMetadata{}, false, err
		}
		if found {
			deployment, fromFile = candidate, true
			break
		}
	}

	present := fromFile
	overlay := func(field *string, name string) error {
		value := os.Getenv(name)
		if value == "" {
			return nil
		}
		present = true
		if *field != "" && *field != value {
			return fmt.Errorf("hosted AgentCore metadata %s conflicts with the staged runtime identity", name)
		}
		*field = value
		return nil
	}
	for _, item := range []struct {
		field *string
		name  string
	}{
		{&deployment.RuntimeARN, AgentcoreRuntimeARNEnv},
		{&deployment.Region, AgentcoreRuntimeRegionEnv},
		{&deployment.FactoryAPIURL, AgentcoreFactoryAPIURLEnv},
		{&deployment.FactoryAPISecretArn, AgentcoreFactoryAPISecretARNEnv},
	} {
		if err := overlay(item.field, item.name); err != nil {
			return agentcoreDeploymentMetadata{}, false, err
		}
	}

	qualifier := os.Getenv(AgentcoreRuntimeQualifierEnv)
	target := os.Getenv(AgentcoreRuntimeTargetEnv)
	if qualifier != "" || target != "" {
		present = true
	}
	if qualifier != "" {
		if deployment.Target != "" && !sameAgentcoreTarget(deployment.Target, qualifier) {
			return agentcoreDeploymentMetadata{}, false, fmt.Errorf("hosted AgentCore runtime qualifier conflicts with the staged target")
		}
		deployment.Target = qualifier
	}
	if target != "" {
		if deployment.Target != "" && !sameAgentcoreTarget(deployment.Target, target) {
			return agentcoreDeploymentMetadata{}, false, fmt.Errorf("hosted AgentCore runtime target conflicts with the staged target")
		}
		deployment.Target = target
	}

	// The API URL, region and target are also present on the API during
	// infrastructure-only bootstrap. They are not, by themselves, runtime
	// metadata. Without a staged record, an empty runtime ARN and secret ARN
	// mean that runtime deployment has not happened yet.
	if !fromFile && deployment.RuntimeARN == "" && deployment.FactoryAPISecretArn == "" {
		return agentcoreDeploymentMetadata{}, false, nil
	}

	if !fromFile && deployment.RuntimeARN != "" {
		// Environment-only identity has no recorded scaffold contract. Treat it
		// as legacy so no-context dispatch remains compatible, while a
		// context-enabled invocation fails closed instead of assuming that an
		// older deployed runtime can consume a context bundle.
		deployment.ScaffoldContractVersion = runtimecontract.LegacyScaffoldContractVersion
		deployment.State = "deployed"
	}
	if deployment.Runtime == "" && deployment.FactoryAPISecretArn != "" {
		name, err := agentcoreRuntimeNameFromSecretReference(deployment.FactoryAPISecretArn)
		if err != nil {
			return agentcoreDeploymentMetadata{}, false, err
		}
		deployment.Runtime = name
	}
	normalizeAgentcoreDeploymentIdentity(&deployment)
	if deployment.Target == "" {
		deployment.Target = "default"
	}
	if !present {
		return agentcoreDeploymentMetadata{}, false, nil
	}
	if deployment.State != "" && deployment.State != runtimecontract.DeployedState {
		return agentcoreDeploymentMetadata{}, false, fmt.Errorf("hosted AgentCore runtime metadata state is %q, not deployed", deployment.State)
	}
	if deployment.RuntimeARN == "" {
		return agentcoreDeploymentMetadata{}, false, fmt.Errorf("hosted AgentCore dispatch needs %s or staged runtime metadata with runtimeArn", AgentcoreRuntimeARNEnv)
	}
	if deployment.Region == "" || deployment.Account == "" {
		return agentcoreDeploymentMetadata{}, false, fmt.Errorf("hosted AgentCore dispatch needs a runtime region and account")
	}
	if deployment.Runtime == "" {
		return agentcoreDeploymentMetadata{}, false, fmt.Errorf("hosted AgentCore dispatch needs a runtime name")
	}
	if deployment.FactoryAPIURL == "" {
		return agentcoreDeploymentMetadata{}, false, fmt.Errorf("hosted AgentCore dispatch needs %s or staged factoryApiUrl", AgentcoreFactoryAPIURLEnv)
	}
	if deployment.FactoryAPISecretArn == "" {
		return agentcoreDeploymentMetadata{}, false, fmt.Errorf("hosted AgentCore dispatch needs %s or staged factoryApiSecretArn", AgentcoreFactoryAPISecretARNEnv)
	}
	if err := runtimecontract.ValidateScaffoldContractVersion(deployment.ScaffoldContractVersion); err != nil {
		return agentcoreDeploymentMetadata{}, false, fmt.Errorf("the hosted AgentCore runtime metadata is invalid: %v", err)
	}
	if err := runtimecontract.ValidateRuntimeARNIdentity(deployment.RuntimeARN, deployment.Region, deployment.Account, deployment.Runtime); err != nil {
		return agentcoreDeploymentMetadata{}, false, fmt.Errorf("the hosted AgentCore runtime ARN is invalid: %v", err)
	}
	if err := runtimecontract.ValidateSecretARN(deployment.FactoryAPISecretArn, deployment.Region, deployment.Account, deployment.Runtime, "factory-api"); err != nil {
		return agentcoreDeploymentMetadata{}, false, fmt.Errorf("the hosted AgentCore factory API secret reference is invalid: %v", err)
	}
	if err := validateAgentcoreFactoryAPIURL(deployment.FactoryAPIURL); err != nil {
		return agentcoreDeploymentMetadata{}, false, err
	}
	if err := validateAgentcoreDeploymentMetadata(&deployment); err != nil {
		return agentcoreDeploymentMetadata{}, false, fmt.Errorf("the hosted AgentCore runtime metadata is invalid: %v", err)
	}
	return deployment, true, nil
}

// configureHostedAgentcore applies the recorded deployment fallback and builds
// the credential provider used by durable admission. required=false is used by
// the API during infrastructure bootstrap, before runtime metadata exists.
func configureHostedAgentcore(ctx context.Context, hc *FactoryConfig, required bool) (AttemptCredentialProvider, agentcoreDeploymentMetadata, error) {
	if hc == nil {
		return nil, agentcoreDeploymentMetadata{}, fmt.Errorf("hosted AgentCore configuration is missing")
	}
	deployment, present, err := hostedAgentcoreDeploymentFromEnvironment()
	if err != nil {
		return nil, agentcoreDeploymentMetadata{}, err
	}
	if !present {
		if required {
			return nil, agentcoreDeploymentMetadata{}, fmt.Errorf("hosted AgentCore dispatch needs runtime metadata; stage agentcore-runtime.json or set %s", AgentcoreRuntimeARNEnv)
		}
		return nil, agentcoreDeploymentMetadata{}, nil
	}
	if hc.DispatchAgentcoreFactoryAPIURL != "" && !sameAgentcoreFactoryURL(hc.DispatchAgentcoreFactoryAPIURL, deployment.FactoryAPIURL) {
		return nil, agentcoreDeploymentMetadata{}, fmt.Errorf("the explicit factory API URL does not match the hosted AgentCore deployment")
	}
	if hc.DispatchAgentcoreFactoryAPIURL == "" {
		hc.DispatchAgentcoreFactoryAPIURL = deployment.FactoryAPIURL
	}
	// The deployed model is part of the invocation contract. An explicit
	// hosted model must agree with it; an omitted model inherits the recorded
	// value instead of leaving the API to admit work it cannot route.
	if hc.Model != "" && deployment.Model != "" && hc.Model != deployment.Model {
		return nil, agentcoreDeploymentMetadata{}, fmt.Errorf("the explicit hosted model does not match the recorded AgentCore deployment; use the recorded model or deploy a new runtime")
	}
	if hc.Model == "" {
		hc.Model = deployment.Model
	}
	if hc.State != nil && hc.State.Region != "" && deployment.Region != "" && hc.State.Region != deployment.Region {
		return nil, agentcoreDeploymentMetadata{}, fmt.Errorf("the hosted state region %q does not match the AgentCore runtime region %q; deploy the factory stack in the runtime region", hc.State.Region, deployment.Region)
	}
	runtimeDeployment := deployment.runtimeDeployment()
	if err := ValidateAgentcoreDeploymentConfig(*hc, runtimeDeployment); err != nil {
		return nil, agentcoreDeploymentMetadata{}, err
	}
	if err := ApplyAgentcoreDeploymentFallback(hc, &runtimeDeployment); err != nil {
		return nil, agentcoreDeploymentMetadata{}, err
	}
	deployment.Workspace.Bucket = runtimeDeployment.Workspace.Bucket
	deployment.Workspace.Prefix = runtimeDeployment.Workspace.Prefix
	deployment.Workspace.LogsBucket = runtimeDeployment.Workspace.LogsBucket
	deployment.Workspace.LogsPrefix = runtimeDeployment.Workspace.LogsPrefix
	deployment.Workspace.Excludes = runtimeDeployment.Workspace.Excludes
	if hc.MaxIterations == 0 {
		hc.MaxIterations = deployment.MaxIterations
	}
	if hc.MaxTokens == 0 {
		hc.MaxTokens = deployment.MaxTokens
	}
	if hc.TimeoutSeconds == 0 {
		hc.TimeoutSeconds = deployment.TimeoutSeconds
	}
	provider, err := newHostedAttemptCredentialProvider(ctx, deployment.Region, deployment.Account, deployment.FactoryAPISecretArn)
	if err != nil {
		return nil, agentcoreDeploymentMetadata{}, err
	}
	return provider, deployment, nil
}
