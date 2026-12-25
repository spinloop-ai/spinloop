package factory

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

type accountCheckingSecretsClient struct {
	calls         int
	describeCalls int
	sawDeadline   bool
	output        *secretsmanager.GetSecretValueOutput
	err           error
}

func (c *accountCheckingSecretsClient) GetSecretValue(ctx context.Context, _ *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	c.calls++
	if _, ok := ctx.Deadline(); ok {
		c.sawDeadline = true
	}
	if c.output != nil && c.output.VersionId == nil {
		c.output.VersionId = aws.String("version-1")
	}
	return c.output, c.err
}

func (c *accountCheckingSecretsClient) DescribeSecret(ctx context.Context, _ *secretsmanager.DescribeSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error) {
	c.describeCalls++
	if _, ok := ctx.Deadline(); ok {
		c.sawDeadline = true
	}
	version := "version-1"
	if c.output != nil && aws.ToString(c.output.VersionId) != "" {
		version = aws.ToString(c.output.VersionId)
	}
	return &secretsmanager.DescribeSecretOutput{VersionIdsToStages: map[string][]string{version: {"AWSCURRENT"}}}, nil
}

func stubFactoryDeploymentCallerAccount(t *testing.T, account string, calls *int) {
	t.Helper()
	original := agentcoreCallerAccountFn
	t.Cleanup(func() { agentcoreCallerAccountFn = original })
	agentcoreCallerAccountFn = func(ctx context.Context, _ aws.Config) (string, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("the deployment identity check has no deadline")
		}
		if calls != nil {
			(*calls)++
		}
		return account, nil
	}
}

func TestParseAttemptSecretMatchesRuntimeContract(t *testing.T) {
	for _, test := range []struct {
		name, secret, want string
		wantErr            bool
	}{
		{name: "plain", secret: "random-value", want: "random-value"},
		{name: "json token", secret: `{"token":"scoped-token"}`, want: "scoped-token"},
		{name: "json null", secret: `null`, want: `null`},
		{name: "json scalar", secret: `"random-value"`, want: `"random-value"`},
		{name: "missing token", secret: `{}`, wantErr: true},
		{name: "empty token", secret: `{"token":""}`, wantErr: true},
		{name: "wrong token type", secret: `{"token":42}`, wantErr: true},
		{name: "array", secret: `[]`, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseAttemptSecret(test.secret)
			if test.wantErr {
				if err == nil {
					t.Fatalf("secret %q was accepted as %q", test.secret, got)
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("parseAttemptSecret(%q) = %q, %v; want %q", test.secret, got, err, test.want)
			}
		})
	}
}

func TestSecretsManagerAttemptCredentialProviderRejectsWrongAccountBeforeSecretRead(t *testing.T) {
	identityCalls := 0
	stubFactoryDeploymentCallerAccount(t, "999999999999", &identityCalls)
	secrets := &accountCheckingSecretsClient{
		output: &secretsmanager.GetSecretValueOutput{SecretString: aws.String("deployment-secret")},
	}
	provider := &SecretsManagerAttemptCredentialProvider{
		client: secrets, secretRef: "arn:aws:secretsmanager:us-east-1:123456789012:secret:factory-api",
		awsConfig: aws.Config{Region: "us-east-1"}, account: "123456789012",
	}

	_, _, err := provider.Credential(context.Background(), "att_account")
	if err == nil || !strings.Contains(err.Error(), "AWS caller is account 999999999999") {
		t.Fatalf("wrong-account error = %v", err)
	}
	if identityCalls != 1 {
		t.Fatalf("identity checks = %d, want 1", identityCalls)
	}
	if secrets.calls != 0 {
		t.Fatalf("Secrets Manager calls = %d, want 0 after an account mismatch", secrets.calls)
	}
}

func TestSecretsManagerAttemptCredentialProviderChecksAccountOnceBeforeSecretRead(t *testing.T) {
	identityCalls := 0
	stubFactoryDeploymentCallerAccount(t, "123456789012", &identityCalls)
	secrets := &accountCheckingSecretsClient{
		output: &secretsmanager.GetSecretValueOutput{SecretString: aws.String("deployment-secret")},
	}
	provider := &SecretsManagerAttemptCredentialProvider{
		client: secrets, secretRef: "factory-api-secret", awsConfig: aws.Config{Region: "us-east-1"}, account: "123456789012",
	}

	for _, attemptID := range []string{"att_first", "att_second"} {
		if _, _, err := provider.Credential(context.Background(), attemptID); err != nil {
			t.Fatalf("Credential(%s): %v", attemptID, err)
		}
	}
	if identityCalls != 1 {
		t.Fatalf("identity checks = %d, want 1", identityCalls)
	}
	if secrets.calls != 1 {
		t.Fatalf("Secrets Manager calls = %d, want 1", secrets.calls)
	}
}

func TestSecretsManagerAttemptCredentialProviderWithoutAccountKeepsLegacyBehaviour(t *testing.T) {
	identityCalls := 0
	stubFactoryDeploymentCallerAccount(t, "999999999999", &identityCalls)
	secrets := &accountCheckingSecretsClient{
		output: &secretsmanager.GetSecretValueOutput{SecretString: aws.String("deployment-secret")},
	}
	provider := &SecretsManagerAttemptCredentialProvider{
		client: secrets, secretRef: "factory-api-secret",
	}

	if _, _, err := provider.Credential(context.Background(), "att_legacy"); err != nil {
		t.Fatalf("legacy credential: %v", err)
	}
	if identityCalls != 0 {
		t.Fatalf("identity checks = %d, want 0 when no account is recorded", identityCalls)
	}
	if secrets.calls != 1 {
		t.Fatalf("Secrets Manager calls = %d, want 1", secrets.calls)
	}
}
