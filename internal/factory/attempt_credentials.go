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

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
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

// SecretsManagerAttemptCredentialProvider reads one shared deployment secret
// and derives attempt credentials from it. The secret value is cached only in
// memory; the returned reference is the Secrets Manager ARN.
type SecretsManagerAttemptCredentialProvider struct {
	client    attemptSecretsManagerClient
	secretRef string

	mu     sync.Mutex
	secret string
	loaded bool
}

type attemptSecretsManagerClient interface {
	GetSecretValue(context.Context, *secretsmanager.GetSecretValueInput, ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

// NewSecretsManagerAttemptCredentialProvider constructs the production provider.
// It does not read the secret until the first attempt, keeping construction
// side-effect free; the first admission then fails closed if the reference or
// runtime identity cannot read it.
func NewSecretsManagerAttemptCredentialProvider(ctx context.Context, region, secretRef string) (*SecretsManagerAttemptCredentialProvider, error) {
	if secretRef == "" {
		return nil, fmt.Errorf("the custom runtime deployment has no factory API secret reference; run `spinloop runtime deploy` again")
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("loading AWS configuration for the factory API secret: %v", err)
	}
	return &SecretsManagerAttemptCredentialProvider{
		client: secretsmanager.NewFromConfig(cfg), secretRef: secretRef,
	}, nil
}

// Credential returns the derived bearer token and the stable secret reference.
func (p *SecretsManagerAttemptCredentialProvider) Credential(ctx context.Context, attemptID string) (string, string, error) {
	if attemptID == "" {
		return "", "", fmt.Errorf("an attempt credential needs an attempt id")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.loaded {
		out, err := p.client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(p.secretRef)})
		if err != nil {
			return "", "", fmt.Errorf("reading the factory API secret reference: %v", err)
		}
		if out == nil || aws.ToString(out.SecretString) == "" {
			return "", "", fmt.Errorf("the factory API secret has no string value")
		}
		secret := aws.ToString(out.SecretString)
		// Accept a JSON {token: ...} value as well as the plain random value
		// written by runtime deploy. The value is never logged or persisted here.
		var document struct {
			Token string `json:"token"`
		}
		if json.Unmarshal([]byte(secret), &document) == nil && document.Token != "" {
			secret = document.Token
		}
		p.secret = secret
		p.loaded = true
	}
	return attemptCredential(p.secret, attemptID), p.secretRef, nil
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
	ref := p.Ref
	if ref == "" {
		ref = "memory://factory-api"
	}
	return attemptCredential(p.Secret, attemptID), ref, nil
}

// Keep strings imported here for callers that used to accept JSON secret
// values with surrounding whitespace. The runtime uses the same plain-value
// rule; this helper is intentionally small and side-effect free.
func cleanSecretValue(value string) string {
	return strings.TrimSpace(value)
}
