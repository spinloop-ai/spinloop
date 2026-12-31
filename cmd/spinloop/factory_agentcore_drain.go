package main

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdaTypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
)

// drainFactoryAgentcore asks the existing dispatcher to quiesce durable work
// through its normal abort/control state machine. Only the function ARN and a
// private drain flag cross the boundary; no credential or workspace data does.
func drainFactoryAgentcore(ctx context.Context, cfg aws.Config, functionARN string) error {
	if functionARN == "" {
		return fmt.Errorf("the live factory stack has no AgentCore dispatcher ARN to drain")
	}
	client := lambda.NewFromConfig(cfg)
	out, err := client.Invoke(ctx, &lambda.InvokeInput{
		FunctionName: aws.String(functionARN), InvocationType: lambdaTypes.InvocationTypeRequestResponse,
		Payload: []byte(`{"drain":true}`),
	})
	if err != nil {
		return fmt.Errorf("invoking the AgentCore drain: %w", err)
	}
	if out == nil {
		return fmt.Errorf("the AgentCore drain returned no response")
	}
	if out.FunctionError != nil {
		return fmt.Errorf("the AgentCore drain failed; retry destroy after the active invocation settles")
	}
	if out.StatusCode != 200 {
		return fmt.Errorf("the AgentCore drain returned status %d", out.StatusCode)
	}
	return nil
}
