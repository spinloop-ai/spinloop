package cloud

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/smithy-go"
)

type fakeFactorySecretsClient struct {
	values map[string]string
	puts   int
}

func (f *fakeFactorySecretsClient) CreateSecret(_ context.Context, in *secretsmanager.CreateSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.CreateSecretOutput, error) {
	if f.values == nil {
		f.values = map[string]string{}
	}
	name := aws.ToString(in.Name)
	f.values[name] = aws.ToString(in.SecretString)
	return &secretsmanager.CreateSecretOutput{ARN: aws.String("arn:aws:secretsmanager:us-east-1:123456789012:secret:" + name)}, nil
}

func (f *fakeFactorySecretsClient) DescribeSecret(_ context.Context, in *secretsmanager.DescribeSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error) {
	name := aws.ToString(in.SecretId)
	if _, ok := f.values[name]; !ok {
		return nil, &smithy.GenericAPIError{Code: "ResourceNotFoundException", Message: "missing"}
	}
	return &secretsmanager.DescribeSecretOutput{ARN: aws.String("arn:aws:secretsmanager:us-east-1:123456789012:secret:" + name)}, nil
}

func (f *fakeFactorySecretsClient) PutSecretValue(_ context.Context, in *secretsmanager.PutSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.PutSecretValueOutput, error) {
	f.puts++
	f.values[aws.ToString(in.SecretId)] = aws.ToString(in.SecretString)
	return &secretsmanager.PutSecretValueOutput{}, nil
}

func (f *fakeFactorySecretsClient) DeleteSecret(_ context.Context, in *secretsmanager.DeleteSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.DeleteSecretOutput, error) {
	delete(f.values, aws.ToString(in.SecretId))
	return &secretsmanager.DeleteSecretOutput{}, nil
}

func TestEnsureFactorySecretsCreatesAndRotatesNamespacedValues(t *testing.T) {
	client := &fakeFactorySecretsClient{values: map[string]string{}}
	arns, err := ensureFactorySecrets(context.Background(), client, "nightly", "api-secret", map[string]string{"GH_TOKEN": "gh-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if arns.APIToken == "" || arns.RuntimeEnvironment == "" {
		t.Fatalf("missing secret ARNs: %+v", arns)
	}
	if got := client.values[factorySecretName("nightly", "api-token")]; got != "api-secret" {
		t.Fatalf("API secret = %q", got)
	}
	if got := client.values[factorySecretName("nightly", "supervisor-environment")]; got != `{"GH_TOKEN":"gh-secret"}` {
		t.Fatalf("runtime secret = %q", got)
	}
	if _, err := ensureFactorySecrets(context.Background(), client, "nightly", "new-api-secret", map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if client.puts != 2 || client.values[factorySecretName("nightly", "api-token")] != "new-api-secret" {
		t.Fatalf("existing secrets were not rotated: puts=%d values=%+v", client.puts, client.values)
	}
	other, err := ensureFactorySecrets(context.Background(), client, "other", "other-api", nil)
	if err != nil {
		t.Fatal(err)
	}
	if other.APIToken == arns.APIToken {
		t.Fatal("different namespaces share a secret ARN")
	}
}

func TestDeleteFactorySecretsRemovesOnlyNamespaceObjects(t *testing.T) {
	client := &fakeFactorySecretsClient{values: map[string]string{
		factorySecretName("nightly", "api-token"):              "api",
		factorySecretName("nightly", "supervisor-environment"): "runtime",
		factorySecretName("other", "api-token"):                "other",
	}}
	if err := deleteFactorySecrets(context.Background(), client, "nightly"); err != nil {
		t.Fatal(err)
	}
	if len(client.values) != 1 || client.values[factorySecretName("other", "api-token")] != "other" {
		t.Fatalf("delete removed unrelated secrets: %+v", client.values)
	}
}
