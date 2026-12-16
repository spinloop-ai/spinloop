package cloud

import (
	"context"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
)

// GatewayFunctionPrefix is the prefix every deployed gateway function carries
// — the gateway stack's function name is GatewayFn, the stack's own id.
const GatewayFunctionPrefix = "cloud-vm-llm-gateway"

// GatewayFunctionInfo is the live configuration of the deployed gateway
// Lambda — the diagnostics `gateway status --verbose` reports. It is read at
// invocation time, not from the stack's outputs, so it always describes the
// function as it is now.
type GatewayFunctionInfo struct {
	Name             string
	Runtime          string
	MemoryMB         int32
	TimeoutSeconds   int32
	VpcId            string
	SubnetIds        []string
	SecurityGroupIds []string
	LogGroup         string
}

// GetGatewayFunctionInfo reads the gateway function's live configuration: its
// name, runtime, memory and timeout, its VPC (through the subnet it runs in),
// its subnets, its security groups and its log group. It fails when the
// gateway is not deployed — no function carrying the gateway prefix — or when
// the read fails, naming the problem.
func GetGatewayFunctionInfo(ctx context.Context, cfg aws.Config) (GatewayFunctionInfo, error) {
	lc := lambda.NewFromConfig(cfg)
	var fnName string
	var marker *string
	for fnName == "" {
		listed, err := lc.ListFunctions(ctx, &lambda.ListFunctionsInput{Marker: marker})
		if err != nil {
			return GatewayFunctionInfo{}, fmt.Errorf("reading the gateway function: %w", err)
		}
		for _, fn := range listed.Functions {
			if name := aws.ToString(fn.FunctionName); strings.HasPrefix(name, GatewayFunctionPrefix) {
				fnName = name
				break
			}
		}
		if fnName != "" || listed.NextMarker == nil {
			break
		}
		marker = listed.NextMarker
	}
	if fnName == "" {
		return GatewayFunctionInfo{}, fmt.Errorf("the gateway is not deployed — no function matches %s*", GatewayFunctionPrefix)
	}
	config, err := lc.GetFunctionConfiguration(ctx, &lambda.GetFunctionConfigurationInput{
		FunctionName: aws.String(fnName),
	})
	if err != nil {
		return GatewayFunctionInfo{}, fmt.Errorf("reading the gateway function: %w", err)
	}
	info := GatewayFunctionInfo{
		Name:           aws.ToString(config.FunctionName),
		Runtime:        string(config.Runtime),
		MemoryMB:       aws.ToInt32(config.MemorySize),
		TimeoutSeconds: aws.ToInt32(config.Timeout),
	}
	if vpc := config.VpcConfig; vpc != nil {
		info.SubnetIds = make([]string, 0, len(vpc.SubnetIds))
		for _, id := range vpc.SubnetIds {
			info.SubnetIds = append(info.SubnetIds, id)
		}
		info.SecurityGroupIds = make([]string, 0, len(vpc.SecurityGroupIds))
		for _, id := range vpc.SecurityGroupIds {
			info.SecurityGroupIds = append(info.SecurityGroupIds, id)
		}
	}
	if log := config.LoggingConfig; log != nil {
		info.LogGroup = aws.ToString(log.LogGroup)
	}
	// The function config names the subnets but not the VPC — the VPC comes
	// from one of them.
	if len(info.SubnetIds) > 0 {
		ec2Cfg := ec2.NewFromConfig(cfg)
		sub, err := ec2Cfg.DescribeSubnets(ctx, &ec2.DescribeSubnetsInput{
			SubnetIds: []string{info.SubnetIds[0]},
		})
		if err != nil {
			return GatewayFunctionInfo{}, fmt.Errorf("reading the gateway function's subnet: %w", err)
		}
		if len(sub.Subnets) > 0 {
			info.VpcId = aws.ToString(sub.Subnets[0].VpcId)
		}
	}
	return info, nil
}
