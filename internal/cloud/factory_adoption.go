package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	dynamodbtypes "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

// factoryAdoptionBucketClient is the read-only S3 surface used to validate
// security compatibility before a fresh explicit adoption.
type factoryAdoptionBucketClient interface {
	GetBucketEncryption(context.Context, *s3.GetBucketEncryptionInput, ...func(*s3.Options)) (*s3.GetBucketEncryptionOutput, error)
	GetPublicAccessBlock(context.Context, *s3.GetPublicAccessBlockInput, ...func(*s3.Options)) (*s3.GetPublicAccessBlockOutput, error)
	GetBucketPolicy(context.Context, *s3.GetBucketPolicyInput, ...func(*s3.Options)) (*s3.GetBucketPolicyOutput, error)
}

// ValidateFactoryAdoption checks retained resource encryption status and the
// log bucket's public-access and transport security. DynamoDB customer-managed
// KMS grants remain an operator-supplied adoption prerequisite; the CLI does
// not provision or infer those grants.
func ValidateFactoryAdoption(ctx context.Context, cfg aws.Config, table, bucket string) error {
	return validateFactoryAdoption(ctx, dynamodb.NewFromConfig(cfg), s3.NewFromConfig(cfg), table, bucket)
}

func validateFactoryAdoption(ctx context.Context, tables factoryTableDescriber, buckets factoryAdoptionBucketClient, table, bucket string) error {
	if table != "" {
		out, err := tables.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: aws.String(table)})
		if err != nil {
			return fmt.Errorf("reading the factory state table %s for adoption: %w", table, err)
		}
		if out == nil || out.Table == nil {
			return fmt.Errorf("the factory state table %s has no description for adoption", table)
		}
		if out.Table.SSEDescription != nil && out.Table.SSEDescription.Status != dynamodbtypes.SSEStatusEnabled {
			return fmt.Errorf("the factory state table %s encryption status is %s, not ENABLED", table, out.Table.SSEDescription.Status)
		}
	}
	if bucket != "" {
		if err := validateFactoryBucketAdoption(ctx, buckets, bucket); err != nil {
			return err
		}
	}
	return nil
}

func validateFactoryBucketAdoption(ctx context.Context, client factoryAdoptionBucketClient, bucket string) error {
	encryption, err := client.GetBucketEncryption(ctx, &s3.GetBucketEncryptionInput{Bucket: aws.String(bucket)})
	if err != nil {
		if factoryAdoptionErrorCode(err, "ServerSideEncryptionConfigurationNotFoundError") {
			return fmt.Errorf("the factory log bucket %s has no default server-side encryption; enable AES256 encryption before adoption", bucket)
		}
		return fmt.Errorf("reading the factory log bucket %s encryption: %w", bucket, err)
	}
	if encryption == nil || encryption.ServerSideEncryptionConfiguration == nil {
		return fmt.Errorf("the factory log bucket %s has no default server-side encryption; enable AES256 encryption before adoption", bucket)
	}
	aes256 := false
	for _, rule := range encryption.ServerSideEncryptionConfiguration.Rules {
		byDefault := rule.ApplyServerSideEncryptionByDefault
		if byDefault == nil {
			continue
		}
		switch string(byDefault.SSEAlgorithm) {
		case "AES256":
			aes256 = true
		case "aws:kms", "aws:kms:dsse":
			return fmt.Errorf("the factory log bucket %s uses customer-managed KMS encryption; fresh adoption does not grant KMS access, so use S3-managed AES256 encryption", bucket)
		default:
			return fmt.Errorf("the factory log bucket %s uses unsupported encryption %q; use S3-managed AES256 encryption", bucket, byDefault.SSEAlgorithm)
		}
	}
	if !aes256 {
		return fmt.Errorf("the factory log bucket %s has no AES256 default encryption rule; enable S3-managed encryption before adoption", bucket)
	}

	public, err := client.GetPublicAccessBlock(ctx, &s3.GetPublicAccessBlockInput{Bucket: aws.String(bucket)})
	if err != nil {
		if factoryAdoptionErrorCode(err, "NoSuchPublicAccessBlockConfiguration") {
			return fmt.Errorf("the factory log bucket %s has no public-access block; enable all four public-access block settings before adoption", bucket)
		}
		return fmt.Errorf("reading the factory log bucket %s public-access block: %w", bucket, err)
	}
	if public == nil || public.PublicAccessBlockConfiguration == nil {
		return fmt.Errorf("the factory log bucket %s has no public-access block; enable all four public-access block settings before adoption", bucket)
	}
	configuration := public.PublicAccessBlockConfiguration
	if !aws.ToBool(configuration.BlockPublicAcls) || !aws.ToBool(configuration.BlockPublicPolicy) ||
		!aws.ToBool(configuration.IgnorePublicAcls) || !aws.ToBool(configuration.RestrictPublicBuckets) {
		return fmt.Errorf("the factory log bucket %s does not block all public access; enable BlockPublicAcls, BlockPublicPolicy, IgnorePublicAcls and RestrictPublicBuckets", bucket)
	}

	policy, err := client.GetBucketPolicy(ctx, &s3.GetBucketPolicyInput{Bucket: aws.String(bucket)})
	if err != nil {
		if factoryAdoptionErrorCode(err, "NoSuchBucketPolicy") {
			return fmt.Errorf("the factory log bucket %s has no bucket policy denying insecure transport; add a Deny for aws:SecureTransport=false", bucket)
		}
		return fmt.Errorf("reading the factory log bucket %s policy: %w", bucket, err)
	}
	if policy == nil || !factoryBucketPolicyDeniesInsecureTransport(aws.ToString(policy.Policy), bucket) {
		return fmt.Errorf("the factory log bucket %s does not deny insecure transport; add a Deny for aws:SecureTransport=false", bucket)
	}
	return nil
}

func factoryAdoptionErrorCode(err error, code string) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == code
}

func factoryBucketPolicyDeniesInsecureTransport(document, bucket string) bool {
	var root map[string]json.RawMessage
	if json.Unmarshal([]byte(document), &root) != nil {
		return false
	}
	raw, ok := root["Statement"]
	if !ok {
		return false
	}
	var statements []map[string]any
	if json.Unmarshal(raw, &statements) != nil {
		var one map[string]any
		if json.Unmarshal(raw, &one) != nil {
			return false
		}
		statements = []map[string]any{one}
	}
	for _, statement := range statements {
		effect, _ := statement["Effect"].(string)
		if !strings.EqualFold(effect, "Deny") || !factoryPolicyResourceApplies(statement["Resource"], bucket) || !factoryPolicyDeniesS3Actions(statement, bucket) {
			continue
		}
		condition, _ := statement["Condition"].(map[string]any)
		for operator, value := range condition {
			if !strings.EqualFold(operator, "Bool") {
				continue
			}
			keys, _ := value.(map[string]any)
			for key, expected := range keys {
				if strings.EqualFold(key, "aws:SecureTransport") && factoryJSONFalse(expected) {
					return true
				}
			}
		}
	}
	return false
}

// factoryPolicyDeniesS3Actions requires the statement to deny the S3 object
// operations used by the hosted log store on object ARNs. A statement for an
// unrelated action, or for only the bucket ARN, does not protect GetObject or
// the other object reads and writes.
func factoryPolicyDeniesS3Actions(statement map[string]any, bucket string) bool {
	var actions []string
	switch value := statement["Action"].(type) {
	case string:
		actions = []string{value}
	case []any:
		for _, entry := range value {
			if action, ok := entry.(string); ok {
				actions = append(actions, action)
			}
		}
	}
	resource := statement["Resource"]
	for _, action := range actions {
		if (strings.EqualFold(action, "s3:*") || action == "*") &&
			(factoryPolicyResourceExact(resource, bucket+"/*") || factoryPolicyResourceExact(resource, "*")) {
			return true
		}
	}
	for _, required := range []string{"s3:GetObject", "s3:PutObject", "s3:DeleteObject"} {
		found := false
		for _, action := range actions {
			if strings.EqualFold(action, required) &&
				(factoryPolicyResourceExact(resource, bucket+"/*") || factoryPolicyResourceExact(resource, "*")) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func factoryPolicyResourceExact(resource any, target string) bool {
	if target != "*" && !strings.HasPrefix(target, "arn:") {
		target = "arn:aws:s3:::" + target
	}
	switch value := resource.(type) {
	case string:
		return value == target
	case []any:
		for _, entry := range value {
			if factoryPolicyResourceExact(entry, target) {
				return true
			}
		}
	}
	return false
}

func factoryPolicyResourceApplies(resource any, bucket string) bool {
	switch value := resource.(type) {
	case string:
		if value == "*" {
			return true
		}
		// Match the complete S3 ARN, not a substring. A bucket named
		// factory-logs-backup must not satisfy a policy for factory-logs.
		parts := strings.SplitN(value, ":", 6)
		return len(parts) == 6 && parts[0] == "arn" && parts[2] == "s3" &&
			(parts[5] == bucket || parts[5] == bucket+"/*")
	case []any:
		for _, entry := range value {
			if factoryPolicyResourceApplies(entry, bucket) {
				return true
			}
		}
	}
	return false
}

func factoryJSONFalse(value any) bool {
	switch typed := value.(type) {
	case bool:
		return !typed
	case string:
		return strings.EqualFold(typed, "false")
	case []any:
		for _, entry := range typed {
			if factoryJSONFalse(entry) {
				return true
			}
		}
	}
	return false
}
