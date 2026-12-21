package cloud

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

// FactoryFunctionPrefix is the prefix of the API function created by the
// factory stack. The stack id is stable so status can find the live function
// without reading a machine-local deployment record.
const FactoryFunctionPrefix = "cloud-vm-llm-factory"

// FactoryFunctionInfo is the live API Lambda configuration reported by
// `spinloop factory status`.
type FactoryFunctionInfo struct {
	Name           string
	Runtime        string
	MemoryMB       int32
	TimeoutSeconds int32
	LogGroup       string
}

// GetFactoryFunctionInfo reads the factory API function's live configuration.
func GetFactoryFunctionInfo(ctx context.Context, cfg aws.Config) (FactoryFunctionInfo, error) {
	lc := lambda.NewFromConfig(cfg)
	var fnName string
	var marker *string
	for fnName == "" {
		listed, err := lc.ListFunctions(ctx, &lambda.ListFunctionsInput{Marker: marker})
		if err != nil {
			return FactoryFunctionInfo{}, fmt.Errorf("reading the factory function: %w", err)
		}
		for _, fn := range listed.Functions {
			if name := aws.ToString(fn.FunctionName); strings.HasPrefix(name, FactoryFunctionPrefix) {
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
		return FactoryFunctionInfo{}, fmt.Errorf("the factory is not deployed — no function matches %s*", FactoryFunctionPrefix)
	}
	config, err := lc.GetFunctionConfiguration(ctx, &lambda.GetFunctionConfigurationInput{FunctionName: aws.String(fnName)})
	if err != nil {
		return FactoryFunctionInfo{}, fmt.Errorf("reading the factory function: %w", err)
	}
	info := FactoryFunctionInfo{
		Name:           aws.ToString(config.FunctionName),
		Runtime:        string(config.Runtime),
		MemoryMB:       aws.ToInt32(config.MemorySize),
		TimeoutSeconds: aws.ToInt32(config.Timeout),
	}
	if config.LoggingConfig != nil {
		info.LogGroup = aws.ToString(config.LoggingConfig.LogGroup)
	}
	return info, nil
}

// factoryTableDescriber is the small DynamoDB read seam used by the shape
// check. Keeping it small makes the validation testable without AWS.
type factoryTableDescriber interface {
	DescribeTable(context.Context, *dynamodb.DescribeTableInput, ...func(*dynamodb.Options)) (*dynamodb.DescribeTableOutput, error)
}

// ValidateFactoryTable checks an existing table's key shape before a deploy
// can adopt it. It never creates or replaces a table.
func ValidateFactoryTable(ctx context.Context, cfg aws.Config, table string) error {
	return validateFactoryTable(ctx, dynamodb.NewFromConfig(cfg), table)
}

func validateFactoryTable(ctx context.Context, client factoryTableDescriber, table string) error {
	out, err := client.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: aws.String(table)})
	if err != nil {
		return fmt.Errorf("reading the factory state table %s: %w", table, err)
	}
	if out.Table == nil {
		return fmt.Errorf("the factory state table %s has no description", table)
	}
	if err := validateFactoryTableSchema(out.Table); err != nil {
		return fmt.Errorf("the factory state table %s: %w", table, err)
	}
	return nil
}

// FactoryTableInfo describes whether a named table can be adopted by the
// hosted stack. A missing table is a create request, not an error.
type FactoryTableInfo struct {
	Exists    bool
	StreamARN string
}

// InspectFactoryTable validates an existing table and returns its stream for
// CDK import. It never creates or replaces anything.
func InspectFactoryTable(ctx context.Context, cfg aws.Config, table string) (FactoryTableInfo, error) {
	return inspectFactoryTable(ctx, dynamodb.NewFromConfig(cfg), table)
}

func inspectFactoryTable(ctx context.Context, client factoryTableDescriber, table string) (FactoryTableInfo, error) {
	out, err := client.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: aws.String(table)})
	if err != nil {
		var apiErr smithy.APIError
		if errors.As(err, &apiErr) && apiErr.ErrorCode() == "ResourceNotFoundException" {
			return FactoryTableInfo{}, nil
		}
		return FactoryTableInfo{}, fmt.Errorf("reading the factory state table %s: %w", table, err)
	}
	if out.Table == nil {
		return FactoryTableInfo{}, fmt.Errorf("the factory state table %s has no description", table)
	}
	if out.Table.TableStatus != types.TableStatusActive {
		return FactoryTableInfo{}, fmt.Errorf("the factory state table %s is %s, not ACTIVE; wait for it to become active before adoption", table, out.Table.TableStatus)
	}
	streamARN := aws.ToString(out.Table.LatestStreamArn)
	if streamARN == "" {
		return FactoryTableInfo{}, fmt.Errorf("the factory state table %s has no stream; an existing hosted table needs a NEW_AND_OLD_IMAGES stream for dispatch", table)
	}
	if out.Table.StreamSpecification == nil || !aws.ToBool(out.Table.StreamSpecification.StreamEnabled) || out.Table.StreamSpecification.StreamViewType != types.StreamViewTypeNewAndOldImages {
		view := types.StreamViewType("")
		if out.Table.StreamSpecification != nil {
			view = out.Table.StreamSpecification.StreamViewType
		}
		return FactoryTableInfo{}, fmt.Errorf("the factory state table %s stream view is %s or disabled; an existing hosted table needs an enabled NEW_AND_OLD_IMAGES stream for dispatch", table, view)
	}
	if err := validateFactoryTableSchema(out.Table); err != nil {
		return FactoryTableInfo{}, fmt.Errorf("the factory state table %s: %w", table, err)
	}
	return FactoryTableInfo{Exists: true, StreamARN: streamARN}, nil
}

// InspectFactoryBucket reports whether a named log bucket can be imported.
// A missing bucket is a create request; access faults are not treated as
// absence.
func InspectFactoryBucket(ctx context.Context, cfg aws.Config, bucket string) (bool, error) {
	_, err := s3.NewFromConfig(cfg).HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(bucket)})
	if err == nil {
		return true, nil
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NotFound", "NoSuchBucket", "404":
			return false, nil
		}
	}
	return false, fmt.Errorf("reading the factory log bucket %s: %w", bucket, err)
}

func validateFactoryTableSchema(table *types.TableDescription) error {
	if len(table.KeySchema) != 2 {
		return fmt.Errorf("expected partition key ns and sort key k, both strings")
	}
	keys := map[string]string{}
	for _, key := range table.KeySchema {
		keys[aws.ToString(key.AttributeName)] = string(key.KeyType)
	}
	if keys["ns"] != string(types.KeyTypeHash) || keys["k"] != string(types.KeyTypeRange) {
		return fmt.Errorf("expected partition key ns and sort key k, both strings")
	}
	seen := map[string]bool{}
	for _, attr := range table.AttributeDefinitions {
		name := aws.ToString(attr.AttributeName)
		if name != "ns" && name != "k" {
			continue
		}
		seen[name] = true
		if attr.AttributeType != types.ScalarAttributeTypeS {
			return fmt.Errorf("expected partition key ns and sort key k, both strings")
		}
	}
	if !seen["ns"] || !seen["k"] {
		return fmt.Errorf("expected partition key ns and sort key k, both strings")
	}
	return nil
}
