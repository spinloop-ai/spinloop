package factory

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

// AttemptCredentialProvider turns a deployment-held secret reference into the
// one-time bearer credential for one attempt. The reference is returned alongside
// the credential so the invocation can carry only the reference, never the value.
// Implementations must derive the same credential as the generated TypeScript
// runtime; attemptCredentials derives it with HMAC-SHA256.
type AttemptCredentialProvider interface {
	Credential(context.Context, string) (credential, secretRef string, err error)
}

// AttemptVersionedCredentialProvider is implemented by providers that can read
// one exact secret version. An empty version requests the current version and
// returns the version actually read; a non-empty version must return that same
// version or an error. Durable attempt stores use this optional capability to
// prevent rotation from changing the credential behind a stored hash.
type AttemptVersionedCredentialProvider interface {
	CredentialForVersion(context.Context, string, string) (credential, secretRef, version string, err error)
}

const attemptCredentialDomain = "spinloop-attempt-completion/v1:"

// attemptCredential derives an attempt-scoped credential without persisting the
// deployment secret or putting it in an invocation payload. The attempt ID is
// the message, so a credential for one attempt cannot be used for another.
func attemptCredential(secret, attemptID string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(attemptCredentialDomain + attemptID))
	return hex.EncodeToString(mac.Sum(nil))
}

func attemptCredentialHash(credential string) string {
	sum := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(sum[:])
}

// parseAttemptSecret applies the same JSON secret contract as the generated
// TypeScript runtime. Plain values and JSON null/scalars remain opaque; JSON
// objects and arrays must carry a non-empty string token. In particular, an
// object without a token is an error rather than a different HMAC key on the
// factory and runtime sides.
func parseAttemptSecret(secret string) (string, error) {
	var value any
	if err := json.Unmarshal([]byte(secret), &value); err != nil {
		return secret, nil
	}
	switch value := value.(type) {
	case nil:
		return secret, nil
	case map[string]any:
		token, ok := value["token"].(string)
		if !ok {
			return "", fmt.Errorf("the factory API secret has no token field")
		}
		if token == "" {
			return "", fmt.Errorf("the factory API secret has an empty token")
		}
		return token, nil
	case []any:
		return "", fmt.Errorf("the factory API secret has no token field")
	default:
		return secret, nil
	}
}

// SecretsManagerAttemptCredentialProvider reads one shared deployment secret
// and derives attempt credentials from it. The secret value is cached only in
// memory; the returned reference is the Secrets Manager ARN.
type SecretsManagerAttemptCredentialProvider struct {
	client    attemptSecretsManagerClient
	secretRef string

	// awsConfig is shared with the Secrets Manager client. When the deployment
	// records an account, the same config is used for the identity check, so a
	// mismatch cannot be hidden by resolving a different ambient chain.
	awsConfig aws.Config
	account   string

	mu        sync.Mutex
	secret    string
	versionID string
	loaded    bool
	verified  bool
}

type attemptSecretsManagerClient interface {
	GetSecretValue(context.Context, *secretsmanager.GetSecretValueInput, ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

// attemptSecretsManagerDescribeClient is optional so existing embedders and
// lightweight fakes remain valid. Production Secrets Manager clients implement
// it; without it Credential refreshes instead of trusting a permanent cache.
type attemptSecretsManagerDescribeClient interface {
	DescribeSecret(context.Context, *secretsmanager.DescribeSecretInput, ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error)
}

// NewSecretsManagerAttemptCredentialProvider constructs the production provider.
// It does not read the secret until the first attempt, keeping construction
// side-effect free; the first admission then fails closed if the reference or
// runtime identity cannot read it. With no recorded account it retains the
// legacy ambient-credential behaviour.
func NewSecretsManagerAttemptCredentialProvider(ctx context.Context, region, secretRef string) (*SecretsManagerAttemptCredentialProvider, error) {
	return newSecretsManagerAttemptCredentialProvider(ctx, region, "", secretRef)
}

// NewSecretsManagerAttemptCredentialProviderForDeployment also carries the
// account recorded by runtime deploy. The first credential request verifies
// that account with a bounded STS identity check before reading the secret.
func NewSecretsManagerAttemptCredentialProviderForDeployment(ctx context.Context, region, account, secretRef string) (*SecretsManagerAttemptCredentialProvider, error) {
	return newSecretsManagerAttemptCredentialProvider(ctx, region, account, secretRef)
}

func newSecretsManagerAttemptCredentialProvider(ctx context.Context, region, account, secretRef string) (*SecretsManagerAttemptCredentialProvider, error) {
	if secretRef == "" {
		return nil, fmt.Errorf("the custom runtime deployment has no factory API secret reference; run `spinloop runtime deploy` again")
	}
	cfg, err := loadFactoryAWSConfig(withAWSRegion(ctx, region))
	if err != nil {
		return nil, fmt.Errorf("loading AWS configuration for the factory API secret: %v", err)
	}
	return &SecretsManagerAttemptCredentialProvider{
		client: secretsmanager.NewFromConfig(cfg), secretRef: secretRef,
		awsConfig: cfg, account: account,
	}, nil
}

func (p *SecretsManagerAttemptCredentialProvider) verifyDeploymentAccount(ctx context.Context) error {
	if p.account == "" || p.verified {
		return nil
	}
	if err := checkFactoryDeploymentAccountWithTimeout(ctx, p.awsConfig, p.account); err != nil {
		return fmt.Errorf("verifying the factory API secret deployment account: %v", err)
	}
	p.verified = true
	return nil
}

const attemptCredentialOperationTimeout = 30 * time.Second

func attemptCredentialContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, attemptCredentialOperationTimeout)
}

// currentSecretVersion asks for AWSCURRENT without reading the secret value.
// The boolean is false for clients that cannot provide version metadata.
func (p *SecretsManagerAttemptCredentialProvider) currentSecretVersion(ctx context.Context) (string, bool, error) {
	describer, ok := p.client.(attemptSecretsManagerDescribeClient)
	if !ok {
		return "", false, nil
	}
	out, err := describer.DescribeSecret(ctx, &secretsmanager.DescribeSecretInput{SecretId: aws.String(p.secretRef)})
	if err != nil {
		return "", true, fmt.Errorf("checking the factory API secret version: %v", err)
	}
	if out == nil {
		return "", true, fmt.Errorf("checking the factory API secret version returned no response")
	}
	for version, stages := range out.VersionIdsToStages {
		for _, stage := range stages {
			if stage == "AWSCURRENT" {
				return version, true, nil
			}
		}
	}
	return "", true, nil
}

func (p *SecretsManagerAttemptCredentialProvider) readSecret(ctx context.Context) (string, string, error) {
	return p.readSecretVersion(ctx, "")
}

func (p *SecretsManagerAttemptCredentialProvider) readSecretVersion(ctx context.Context, versionID string) (string, string, error) {
	if p.client == nil {
		return "", "", fmt.Errorf("the factory API secret client is not configured")
	}
	input := &secretsmanager.GetSecretValueInput{SecretId: aws.String(p.secretRef)}
	if versionID != "" {
		input.VersionId = aws.String(versionID)
	}
	out, err := p.client.GetSecretValue(ctx, input)
	if err != nil {
		return "", "", fmt.Errorf("reading the factory API secret reference: %v", err)
	}
	if out == nil || aws.ToString(out.SecretString) == "" {
		return "", "", fmt.Errorf("the factory API secret has no string value")
	}
	actualVersion := aws.ToString(out.VersionId)
	if versionID != "" && actualVersion != versionID {
		return "", "", fmt.Errorf("Secrets Manager returned version %q, not the requested version %q", actualVersion, versionID)
	}
	if actualVersion == "" && versionID != "" {
		return "", "", fmt.Errorf("Secrets Manager returned no version id for the requested version %q", versionID)
	}
	secret, err := parseAttemptSecret(aws.ToString(out.SecretString))
	if err != nil {
		return "", "", err
	}
	return secret, actualVersion, nil
}

// Credential returns the derived bearer token and the stable secret reference.
func (p *SecretsManagerAttemptCredentialProvider) Credential(ctx context.Context, attemptID string) (string, string, error) {
	if attemptID == "" {
		return "", "", fmt.Errorf("an attempt credential needs an attempt id")
	}
	ctx, cancel := attemptCredentialContext(ctx)
	defer cancel()
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.verifyDeploymentAccount(ctx); err != nil {
		return "", "", err
	}
	refresh := !p.loaded
	if p.loaded {
		version, described, err := p.currentSecretVersion(ctx)
		if err != nil {
			return "", "", err
		}
		// Without version metadata there is no safe way to prove that the
		// cached value is current, so refresh on every request.
		if !described || version == "" || version != p.versionID {
			refresh = true
		}
	}
	if refresh {
		secret, version, err := p.readSecret(ctx)
		if err != nil {
			return "", "", err
		}
		p.secret = secret
		p.versionID = version
		p.loaded = true
	}
	return attemptCredential(p.secret, attemptID), p.secretRef, nil
}

// CredentialForVersion reads and derives from one exact secret version. The
// durable store calls this instead of Credential whenever it persists or
// reuses an attempt, so a rotated AWSCURRENT cannot invalidate CredentialHash.
func (p *SecretsManagerAttemptCredentialProvider) CredentialForVersion(ctx context.Context, attemptID, versionID string) (string, string, string, error) {
	if attemptID == "" {
		return "", "", "", fmt.Errorf("an attempt credential needs an attempt id")
	}
	ctx, cancel := attemptCredentialContext(ctx)
	defer cancel()
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.verifyDeploymentAccount(ctx); err != nil {
		return "", "", "", err
	}
	if versionID == "" {
		if _, ok := p.client.(attemptSecretsManagerDescribeClient); ok {
			current, described, err := p.currentSecretVersion(ctx)
			if err != nil {
				return "", "", "", err
			}
			if described && current != "" {
				versionID = current
			}
		}
	}
	secret, actualVersion, err := p.readSecretVersion(ctx, versionID)
	if err != nil {
		return "", "", "", err
	}
	if actualVersion == "" {
		return "", "", "", fmt.Errorf("Secrets Manager returned no version id; an attempt credential cannot be pinned safely")
	}
	if versionID != "" && actualVersion != versionID {
		return "", "", "", fmt.Errorf("Secrets Manager returned version %q, not the requested version %q", actualVersion, versionID)
	}
	return attemptCredential(secret, attemptID), p.secretRef, actualVersion, nil
}

// MemoryAttemptCredentialProvider is a deterministic test/embedder provider.
// It returns an opaque reference; production launchers must use the Secrets
// Manager implementation so the reference is meaningful to the runtime.
type MemoryAttemptCredentialProvider struct {
	Secret string
	Ref    string
}

func (p *MemoryAttemptCredentialProvider) Credential(_ context.Context, attemptID string) (string, string, error) {
	if p.Secret == "" {
		return "", "", fmt.Errorf("the memory attempt credential provider has no secret")
	}
	secret, err := parseAttemptSecret(p.Secret)
	if err != nil {
		return "", "", err
	}
	ref := p.Ref
	if ref == "" {
		ref = "memory://factory-api"
	}
	return attemptCredential(secret, attemptID), ref, nil
}

// Keep strings imported here for callers that used to accept JSON secret
// values with surrounding whitespace. The runtime uses the same plain-value
// rule; this helper is intentionally small and side-effect free.
func cleanSecretValue(value string) string {
	return strings.TrimSpace(value)
}
