package factory

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
)

// awsRegionContextKey carries a deployment-selected region through the existing
// state constructors without changing their test seams or public signatures.
type awsRegionContextKey struct{}

func withAWSRegion(ctx context.Context, region string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if region == "" {
		return ctx
	}
	return context.WithValue(ctx, awsRegionContextKey{}, region)
}

const (
	factoryAWSConfigTimeout    = 10 * time.Second
	factoryAWSOperationTimeout = 30 * time.Second
)

// factoryAWSOperationContext bounds a complete AWS operation when a caller did
// not supply a deadline. Configuration-only helpers use the shorter timeout
// above; object probes and secret reads use this whole-operation bound.
func factoryAWSOperationContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, factoryAWSOperationTimeout)
}

func loadFactoryAWSConfig(ctx context.Context) (aws.Config, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, factoryAWSConfigTimeout)
		defer cancel()
	}
	if region, _ := ctx.Value(awsRegionContextKey{}).(string); region != "" {
		return awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	}
	return awsconfig.LoadDefaultConfig(ctx)
}

const factoryDeploymentAccountCheckTimeout = 10 * time.Second

// VerifyFactoryDeploymentAccount checks that the ambient AWS identity is the
// account recorded for a custom runtime deployment. An empty account is the
// legacy ambient-credential behaviour and deliberately performs no STS call.
// The timeout covers both configuration resolution and GetCallerIdentity so a
// stalled identity check cannot hold up factory startup or admission.
func VerifyFactoryDeploymentAccount(ctx context.Context, region, account string) error {
	if account == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, factoryDeploymentAccountCheckTimeout)
	defer cancel()
	cfg, err := loadFactoryAWSConfig(withAWSRegion(ctx, region))
	if err != nil {
		return fmt.Errorf("loading AWS configuration for the custom runtime deployment: %v", err)
	}
	return checkFactoryDeploymentAccount(ctx, cfg, account)
}

// checkFactoryDeploymentAccountWithTimeout is the provider-side counterpart:
// it uses the config that also constructs the Secrets Manager client, rather
// than resolving a potentially different ambient credential chain again.
func checkFactoryDeploymentAccountWithTimeout(ctx context.Context, cfg aws.Config, account string) error {
	if account == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, factoryDeploymentAccountCheckTimeout)
	defer cancel()
	return checkFactoryDeploymentAccount(ctx, cfg, account)
}

func checkFactoryDeploymentAccount(ctx context.Context, cfg aws.Config, account string) error {
	caller, err := agentcoreCallerAccountFn(ctx, cfg)
	if err != nil {
		return fmt.Errorf("verifying the custom runtime deployment account: %v", err)
	}
	if caller == "" {
		return fmt.Errorf("verifying the custom runtime deployment account returned no account")
	}
	if caller != account {
		return fmt.Errorf("the custom runtime deployment belongs to account %s, but the AWS caller is account %s", account, caller)
	}
	return nil
}
