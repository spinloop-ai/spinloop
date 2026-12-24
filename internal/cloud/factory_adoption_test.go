package cloud

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	dynamodbtypes "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

type fakeFactoryAdoptionBucket struct {
	encryption    *s3.GetBucketEncryptionOutput
	encryptionErr error
	public        *s3.GetPublicAccessBlockOutput
	publicErr     error
	policy        *s3.GetBucketPolicyOutput
	policyErr     error
}

func (f *fakeFactoryAdoptionBucket) GetBucketEncryption(context.Context, *s3.GetBucketEncryptionInput, ...func(*s3.Options)) (*s3.GetBucketEncryptionOutput, error) {
	return f.encryption, f.encryptionErr
}
func (f *fakeFactoryAdoptionBucket) GetPublicAccessBlock(context.Context, *s3.GetPublicAccessBlockInput, ...func(*s3.Options)) (*s3.GetPublicAccessBlockOutput, error) {
	return f.public, f.publicErr
}
func (f *fakeFactoryAdoptionBucket) GetBucketPolicy(context.Context, *s3.GetBucketPolicyInput, ...func(*s3.Options)) (*s3.GetBucketPolicyOutput, error) {
	return f.policy, f.policyErr
}

func validFactoryAdoptionBucket() *fakeFactoryAdoptionBucket {
	return &fakeFactoryAdoptionBucket{
		encryption: &s3.GetBucketEncryptionOutput{ServerSideEncryptionConfiguration: &s3types.ServerSideEncryptionConfiguration{Rules: []s3types.ServerSideEncryptionRule{{
			ApplyServerSideEncryptionByDefault: &s3types.ServerSideEncryptionByDefault{SSEAlgorithm: s3types.ServerSideEncryptionAes256},
		}}}},
		public: &s3.GetPublicAccessBlockOutput{PublicAccessBlockConfiguration: &s3types.PublicAccessBlockConfiguration{
			BlockPublicAcls: aws.Bool(true), BlockPublicPolicy: aws.Bool(true),
			IgnorePublicAcls: aws.Bool(true), RestrictPublicBuckets: aws.Bool(true),
		}},
		policy: &s3.GetBucketPolicyOutput{Policy: aws.String(`{"Statement":[{"Effect":"Deny","Action":"s3:*","Resource":"arn:aws:s3:::factory-logs/*","Condition":{"Bool":{"aws:SecureTransport":"false"}}}]}`)},
	}
}

func validFactoryAdoptionTable() fakeFactoryTableDescriber {
	return fakeFactoryTableDescriber{out: &dynamodb.DescribeTableOutput{Table: &dynamodbtypes.TableDescription{}}}
}

func TestValidateFactoryAdoptionAcceptsAwsManagedResources(t *testing.T) {
	if err := validateFactoryAdoption(context.Background(), validFactoryAdoptionTable(), validFactoryAdoptionBucket(), "factory-state", "factory-logs"); err != nil {
		t.Fatal(err)
	}
}

func TestValidateFactoryAdoptionRejectsDisabledTableEncryption(t *testing.T) {
	table := validFactoryAdoptionTable()
	table.out.Table.SSEDescription = &dynamodbtypes.SSEDescription{Status: dynamodbtypes.SSEStatusDisabled}
	if err := validateFactoryAdoption(context.Background(), table, validFactoryAdoptionBucket(), "factory-state", "factory-logs"); err == nil {
		t.Fatal("a table with disabled encryption was accepted")
	}
}

func TestFactoryBucketPolicyDoesNotMatchLookalikeBucket(t *testing.T) {
	document := `{"Statement":[{"Effect":"Deny","Resource":"arn:aws:s3:::factory-logs-backup/*","Condition":{"Bool":{"aws:SecureTransport":"false"}}}]}`
	if factoryBucketPolicyDeniesInsecureTransport(document, "factory-logs") {
		t.Fatal("a lookalike bucket ARN satisfied the SSL-deny check")
	}
}

func TestFactoryBucketPolicyRequiresS3ObjectActions(t *testing.T) {
	for _, tc := range []struct {
		name     string
		document string
		want     bool
	}{
		{"unrelated action", `{"Statement":[{"Effect":"Deny","Action":"s3:PutObject","Resource":"arn:aws:s3:::factory-logs","Condition":{"Bool":{"aws:SecureTransport":"false"}}}]}`, false},
		{"unrelated action on objects", `{"Statement":[{"Effect":"Deny","Action":"s3:PutObject","Resource":"arn:aws:s3:::factory-logs/*","Condition":{"Bool":{"aws:SecureTransport":"false"}}}]}`, false},
		{"explicit object actions", `{"Statement":[{"Effect":"Deny","Action":["s3:GetObject","s3:PutObject","s3:DeleteObject"],"Resource":"arn:aws:s3:::factory-logs/*","Condition":{"Bool":{"aws:SecureTransport":"false"}}}]}`, true},
		{"wildcard action", `{"Statement":[{"Effect":"Deny","Action":"s3:*","Resource":["arn:aws:s3:::factory-logs","arn:aws:s3:::factory-logs/*"],"Condition":{"Bool":{"aws:SecureTransport":"false"}}}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := factoryBucketPolicyDeniesInsecureTransport(tc.document, "factory-logs"); got != tc.want {
				t.Fatalf("SSL-deny match = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestValidateFactoryAdoptionRejectsIncompatibleBuckets(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*fakeFactoryAdoptionBucket)
		want   string
	}{
		{"customer managed encryption", func(bucket *fakeFactoryAdoptionBucket) {
			bucket.encryption.ServerSideEncryptionConfiguration.Rules[0].ApplyServerSideEncryptionByDefault.SSEAlgorithm = s3types.ServerSideEncryptionAwsKms
		}, "KMS"},
		{"missing encryption", func(bucket *fakeFactoryAdoptionBucket) {
			bucket.encryptionErr = &smithy.GenericAPIError{Code: "ServerSideEncryptionConfigurationNotFoundError"}
		}, "encryption"},
		{"public access", func(bucket *fakeFactoryAdoptionBucket) {
			bucket.public.PublicAccessBlockConfiguration.BlockPublicAcls = aws.Bool(false)
		}, "public access"},
		{"insecure transport", func(bucket *fakeFactoryAdoptionBucket) {
			bucket.policy.Policy = aws.String(`{"Statement":[]}`)
		}, "SecureTransport"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bucket := validFactoryAdoptionBucket()
			tc.mutate(bucket)
			if err := validateFactoryAdoption(context.Background(), validFactoryAdoptionTable(), bucket, "factory-state", "factory-logs"); err == nil {
				t.Fatal("incompatible bucket was accepted")
			} else if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to name %q", err, tc.want)
			}
		})
	}
}
