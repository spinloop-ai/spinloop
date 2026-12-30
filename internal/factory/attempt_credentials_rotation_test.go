package factory

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

func TestSecretsManagerAttemptCredentialProviderRefreshesRotatedSecret(t *testing.T) {
	secrets := &accountCheckingSecretsClient{output: &secretsmanager.GetSecretValueOutput{
		SecretString: aws.String("before-rotation"), VersionId: aws.String("version-1"),
	}}
	provider := &SecretsManagerAttemptCredentialProvider{client: secrets, secretRef: "factory-api-secret"}
	first, _, err := provider.Credential(context.Background(), "att_rotation")
	if err != nil {
		t.Fatal(err)
	}
	secrets.output.SecretString = aws.String("after-rotation")
	secrets.output.VersionId = aws.String("version-2")
	second, _, err := provider.Credential(context.Background(), "att_rotation")
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("a rotated secret reused the old derived credential")
	}
	if secrets.calls != 2 || secrets.describeCalls != 1 || !secrets.sawDeadline {
		t.Fatalf("rotation calls = get %d, describe %d, deadline %v", secrets.calls, secrets.describeCalls, secrets.sawDeadline)
	}
}

type getOnlySecretsClient struct {
	calls  int
	output *secretsmanager.GetSecretValueOutput
}

func (c *getOnlySecretsClient) GetSecretValue(_ context.Context, _ *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	c.calls++
	return c.output, nil
}

func TestSecretsManagerAttemptCredentialProviderWithoutVersionMetadataRefreshes(t *testing.T) {
	secrets := &getOnlySecretsClient{output: &secretsmanager.GetSecretValueOutput{SecretString: aws.String("before")}}
	provider := &SecretsManagerAttemptCredentialProvider{client: secrets, secretRef: "factory-api-secret"}
	first, _, err := provider.Credential(context.Background(), "att_refresh")
	if err != nil {
		t.Fatal(err)
	}
	secrets.output.SecretString = aws.String("after")
	second, _, err := provider.Credential(context.Background(), "att_refresh")
	if err != nil {
		t.Fatal(err)
	}
	if first == second || secrets.calls != 2 {
		t.Fatalf("client without version metadata served a stale credential: first=%q second=%q calls=%d", first, second, secrets.calls)
	}
}
