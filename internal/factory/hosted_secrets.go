package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

// hostedSecretValue is the runtime secret-read seam. Tests replace it with a
// local value; production uses the execution role's narrowly scoped grant.
var hostedSecretValue = func(ctx context.Context, arn string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	cfg, err := loadFactoryAWSConfig(ctx)
	if err != nil {
		return "", fmt.Errorf("resolving the AWS configuration for hosted secrets: %w", err)
	}
	out, err := secretsmanager.NewFromConfig(cfg).GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(arn)})
	if err != nil {
		return "", fmt.Errorf("reading hosted secret %s: %w", arn, err)
	}
	if out.SecretString == nil {
		return "", fmt.Errorf("hosted secret %s has no string value", arn)
	}
	return aws.ToString(out.SecretString), nil
}

func hostedAPITokenFromSecret() (string, error) {
	arn := os.Getenv(HostedAPISecretARNEnv)
	if arn == "" {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return hostedSecretValue(ctx, arn)
}

// loadHostedRuntimeEnvironment materialises the supervisor's secret-backed
// environment before staged references and provider configuration are
// resolved. The process is a one-shot supervisor, so setting these variables
// also gives the harness the same environment contract as a direct launch.
func loadHostedRuntimeEnvironment() error {
	arn := os.Getenv(HostedRuntimeSecretARNEnv)
	if arn == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	document, err := hostedSecretValue(ctx, arn)
	if err != nil {
		return err
	}
	var values map[string]string
	if err := json.Unmarshal([]byte(document), &values); err != nil {
		return fmt.Errorf("parsing the hosted supervisor environment secret: %w", err)
	}
	for name, value := range values {
		if err := os.Setenv(name, value); err != nil {
			return fmt.Errorf("setting hosted supervisor environment %s: %w", name, err)
		}
	}
	return nil
}
