package cloud

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/smithy-go"
)

const factorySecretPrefix = "cloud-vm-llm-factory"

// FactorySecretArns are the non-secret references passed to CDK. The values
// themselves stay in Secrets Manager and never enter a template or asset.
type FactorySecretArns struct {
	APIToken           string
	RuntimeEnvironment string
	// Created flags let a failed fresh deploy roll back only objects it created;
	// rotating an existing deployment must never delete its working secrets.
	APITokenCreated           bool
	RuntimeEnvironmentCreated bool
}

type factorySecretOptionsKey struct{}

// WithoutFactorySupervisorEnvironment marks a provisioning call for a backend
// which does not consume the Fargate supervisor environment. The API token is
// still created or rotated, and existing supervisor secrets are left for the
// normal destroy cleanup path.
func WithoutFactorySupervisorEnvironment(ctx context.Context) context.Context {
	return context.WithValue(ctx, factorySecretOptionsKey{}, true)
}

func factorySupervisorEnvironmentDisabled(ctx context.Context) bool {
	disabled, _ := ctx.Value(factorySecretOptionsKey{}).(bool)
	return disabled
}

type factorySecretsClient interface {
	CreateSecret(context.Context, *secretsmanager.CreateSecretInput, ...func(*secretsmanager.Options)) (*secretsmanager.CreateSecretOutput, error)
	DescribeSecret(context.Context, *secretsmanager.DescribeSecretInput, ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error)
	PutSecretValue(context.Context, *secretsmanager.PutSecretValueInput, ...func(*secretsmanager.Options)) (*secretsmanager.PutSecretValueOutput, error)
	DeleteSecret(context.Context, *secretsmanager.DeleteSecretInput, ...func(*secretsmanager.Options)) (*secretsmanager.DeleteSecretOutput, error)
}

func factorySecretName(namespace, kind string) string {
	digest := sha256.Sum256([]byte(namespace))
	return fmt.Sprintf("%s/%s/%s", factorySecretPrefix, hex.EncodeToString(digest[:]), kind)
}

func factorySecretMissing(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == "ResourceNotFoundException"
}

func ensureFactorySecret(ctx context.Context, client factorySecretsClient, name, value string) (string, bool, error) {
	described, err := client.DescribeSecret(ctx, &secretsmanager.DescribeSecretInput{SecretId: aws.String(name)})
	if err != nil {
		if !factorySecretMissing(err) {
			return "", false, fmt.Errorf("describing factory secret %s: %w", name, err)
		}
		created, createErr := client.CreateSecret(ctx, &secretsmanager.CreateSecretInput{
			Name: aws.String(name), SecretString: aws.String(value),
		})
		if createErr != nil {
			return "", false, fmt.Errorf("creating factory secret %s: %w", name, createErr)
		}
		if aws.ToString(created.ARN) == "" {
			return "", true, fmt.Errorf("creating factory secret %s returned no ARN", name)
		}
		return aws.ToString(created.ARN), true, nil
	}
	if _, err := client.PutSecretValue(ctx, &secretsmanager.PutSecretValueInput{
		SecretId: aws.String(name), SecretString: aws.String(value),
	}); err != nil {
		return "", false, fmt.Errorf("updating factory secret %s: %w", name, err)
	}
	if aws.ToString(described.ARN) == "" {
		return "", false, fmt.Errorf("factory secret %s has no ARN", name)
	}
	return aws.ToString(described.ARN), false, nil
}

// EnsureFactorySecrets creates or rotates the two deploy-time secret objects
// for a namespace. The namespace hash keeps independent factories from
// overwriting one another's credentials.
func EnsureFactorySecrets(ctx context.Context, cfg aws.Config, namespace, apiToken string, runtimeEnvironment map[string]string) (FactorySecretArns, error) {
	client := secretsmanager.NewFromConfig(cfg)
	return ensureFactorySecrets(ctx, client, namespace, apiToken, runtimeEnvironment)
}

func ensureFactorySecrets(ctx context.Context, client factorySecretsClient, namespace, apiToken string, runtimeEnvironment map[string]string) (FactorySecretArns, error) {
	if apiToken == "" {
		return FactorySecretArns{}, fmt.Errorf("the hosted factory API token is empty")
	}
	if runtimeEnvironment == nil {
		runtimeEnvironment = map[string]string{}
	}
	document, err := json.Marshal(runtimeEnvironment)
	if err != nil {
		return FactorySecretArns{}, fmt.Errorf("encoding the hosted supervisor environment: %w", err)
	}
	var created []string
	cleanupCreated := func() error {
		cleanupCtx, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancelCleanup()
		var cleanupErr error
		for _, kind := range created {
			if err := deleteFactorySecret(cleanupCtx, client, factorySecretName(namespace, kind)); err != nil {
				cleanupErr = errors.Join(cleanupErr, err)
			}
		}
		return cleanupErr
	}
	apiARN, apiCreated, err := ensureFactorySecret(ctx, client, factorySecretName(namespace, "api-token"), apiToken)
	if apiCreated {
		created = append(created, "api-token")
	}
	if err != nil {
		return FactorySecretArns{}, errors.Join(err, cleanupCreated())
	}
	if factorySupervisorEnvironmentDisabled(ctx) {
		return FactorySecretArns{APIToken: apiARN, APITokenCreated: apiCreated}, nil
	}
	runtimeARN, runtimeCreated, err := ensureFactorySecret(ctx, client, factorySecretName(namespace, "supervisor-environment"), string(document))
	if runtimeCreated {
		created = append(created, "supervisor-environment")
	}
	if err != nil {
		return FactorySecretArns{}, errors.Join(err, cleanupCreated())
	}
	return FactorySecretArns{
		APIToken: apiARN, RuntimeEnvironment: runtimeARN,
		APITokenCreated: apiCreated, RuntimeEnvironmentCreated: runtimeCreated,
	}, nil
}

// DeleteFactorySecrets removes only the two secrets owned by a factory
// namespace. It is called after a successful stack destroy; a failed destroy
// leaves the running API's credentials intact.
func DeleteFactorySecrets(ctx context.Context, cfg aws.Config, namespace string) error {
	client := secretsmanager.NewFromConfig(cfg)
	return deleteFactorySecrets(ctx, client, namespace)
}

// DeleteFactorySecretsCreated removes only objects a failed deploy created.
// Existing objects rotated by a redeploy are deliberately left untouched.
func DeleteFactorySecretsCreated(ctx context.Context, cfg aws.Config, namespace string, arns FactorySecretArns) error {
	return deleteFactorySecretsCreated(ctx, secretsmanager.NewFromConfig(cfg), namespace, arns)
}

func deleteFactorySecretsCreated(ctx context.Context, client factorySecretsClient, namespace string, arns FactorySecretArns) error {
	if arns.APITokenCreated {
		if err := deleteFactorySecret(ctx, client, factorySecretName(namespace, "api-token")); err != nil {
			return err
		}
	}
	if arns.RuntimeEnvironmentCreated {
		if err := deleteFactorySecret(ctx, client, factorySecretName(namespace, "supervisor-environment")); err != nil {
			return err
		}
	}
	return nil
}

func deleteFactorySecret(ctx context.Context, client factorySecretsClient, name string) error {
	if _, err := client.DeleteSecret(ctx, &secretsmanager.DeleteSecretInput{
		SecretId: aws.String(name), ForceDeleteWithoutRecovery: aws.Bool(true),
	}); err != nil && !factorySecretMissing(err) {
		return fmt.Errorf("deleting factory secret %s: %w", name, err)
	}
	return nil
}

func deleteFactorySecrets(ctx context.Context, client factorySecretsClient, namespace string) error {
	for _, kind := range []string{"api-token", "supervisor-environment"} {
		if err := deleteFactorySecret(ctx, client, factorySecretName(namespace, kind)); err != nil {
			return err
		}
	}
	return nil
}
