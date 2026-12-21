package cloud

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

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

func ensureFactorySecret(ctx context.Context, client factorySecretsClient, name, value string) (string, error) {
	described, err := client.DescribeSecret(ctx, &secretsmanager.DescribeSecretInput{SecretId: aws.String(name)})
	if err != nil {
		if !factorySecretMissing(err) {
			return "", fmt.Errorf("describing factory secret %s: %w", name, err)
		}
		created, createErr := client.CreateSecret(ctx, &secretsmanager.CreateSecretInput{
			Name: aws.String(name), SecretString: aws.String(value),
		})
		if createErr != nil {
			return "", fmt.Errorf("creating factory secret %s: %w", name, createErr)
		}
		if aws.ToString(created.ARN) == "" {
			return "", fmt.Errorf("creating factory secret %s returned no ARN", name)
		}
		return aws.ToString(created.ARN), nil
	}
	if _, err := client.PutSecretValue(ctx, &secretsmanager.PutSecretValueInput{
		SecretId: aws.String(name), SecretString: aws.String(value),
	}); err != nil {
		return "", fmt.Errorf("updating factory secret %s: %w", name, err)
	}
	if aws.ToString(described.ARN) == "" {
		return "", fmt.Errorf("factory secret %s has no ARN", name)
	}
	return aws.ToString(described.ARN), nil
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
	apiARN, err := ensureFactorySecret(ctx, client, factorySecretName(namespace, "api-token"), apiToken)
	if err != nil {
		return FactorySecretArns{}, err
	}
	runtimeARN, err := ensureFactorySecret(ctx, client, factorySecretName(namespace, "supervisor-environment"), string(document))
	if err != nil {
		return FactorySecretArns{}, err
	}
	return FactorySecretArns{APIToken: apiARN, RuntimeEnvironment: runtimeARN}, nil
}

// DeleteFactorySecrets removes only the two secrets owned by a factory
// namespace. It is called after a successful stack destroy; a failed destroy
// leaves the running API's credentials intact.
func DeleteFactorySecrets(ctx context.Context, cfg aws.Config, namespace string) error {
	client := secretsmanager.NewFromConfig(cfg)
	return deleteFactorySecrets(ctx, client, namespace)
}

func deleteFactorySecrets(ctx context.Context, client factorySecretsClient, namespace string) error {
	for _, kind := range []string{"api-token", "supervisor-environment"} {
		name := factorySecretName(namespace, kind)
		if _, err := client.DeleteSecret(ctx, &secretsmanager.DeleteSecretInput{
			SecretId: aws.String(name), ForceDeleteWithoutRecovery: aws.Bool(true),
		}); err != nil && !factorySecretMissing(err) {
			return fmt.Errorf("deleting factory secret %s: %w", name, err)
		}
	}
	return nil
}
