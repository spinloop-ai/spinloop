package cloud

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type fakeFactoryTableDescriber struct {
	out *dynamodb.DescribeTableOutput
}

func (f fakeFactoryTableDescriber) DescribeTable(context.Context, *dynamodb.DescribeTableInput, ...func(*dynamodb.Options)) (*dynamodb.DescribeTableOutput, error) {
	return f.out, nil
}

func TestInspectFactoryTableRequiresActiveNewAndOldImagesStream(t *testing.T) {
	valid := &types.TableDescription{
		TableStatus: types.TableStatusActive,
		StreamSpecification: &types.StreamSpecification{
			StreamEnabled: aws.Bool(true), StreamViewType: types.StreamViewTypeNewAndOldImages,
		},
		LatestStreamArn: aws.String("arn:aws:dynamodb:us-east-1:123456789012:table/factory-state/stream/test"),
		KeySchema: []types.KeySchemaElement{
			{AttributeName: aws.String("ns"), KeyType: types.KeyTypeHash},
			{AttributeName: aws.String("k"), KeyType: types.KeyTypeRange},
		},
		AttributeDefinitions: []types.AttributeDefinition{
			{AttributeName: aws.String("ns"), AttributeType: types.ScalarAttributeTypeS},
			{AttributeName: aws.String("k"), AttributeType: types.ScalarAttributeTypeS},
		},
	}
	for _, tc := range []struct {
		name string
		edit func(*types.TableDescription)
		want string
	}{
		{"deleting table", func(table *types.TableDescription) { table.TableStatus = types.TableStatusDeleting }, "not ACTIVE"},
		{"disabled stream", func(table *types.TableDescription) { table.StreamSpecification.StreamEnabled = aws.Bool(false) }, "disabled"},
		{"keys only stream", func(table *types.TableDescription) {
			table.StreamSpecification.StreamViewType = types.StreamViewTypeKeysOnly
		}, "NEW_AND_OLD_IMAGES"},
		{"new image only stream", func(table *types.TableDescription) {
			table.StreamSpecification.StreamViewType = types.StreamViewTypeNewImage
		}, "NEW_AND_OLD_IMAGES"},
		{"missing stream", func(table *types.TableDescription) { table.LatestStreamArn = nil; table.StreamSpecification = nil }, "no stream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			description := *valid
			stream := *valid.StreamSpecification
			description.StreamSpecification = &stream
			tc.edit(&description)
			_, err := inspectFactoryTable(context.Background(), fakeFactoryTableDescriber{out: &dynamodb.DescribeTableOutput{Table: &description}}, "factory-state")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to name %q", err, tc.want)
			}
		})
	}
	info, err := inspectFactoryTable(context.Background(), fakeFactoryTableDescriber{out: &dynamodb.DescribeTableOutput{Table: valid}}, "factory-state")
	if err != nil || !info.Exists || info.StreamARN == "" {
		t.Fatalf("valid retained table was refused: info=%+v err=%v", info, err)
	}
}

func TestValidateFactoryTableSchema(t *testing.T) {
	valid := &types.TableDescription{
		KeySchema: []types.KeySchemaElement{
			{AttributeName: aws.String("ns"), KeyType: types.KeyTypeHash},
			{AttributeName: aws.String("k"), KeyType: types.KeyTypeRange},
		},
		AttributeDefinitions: []types.AttributeDefinition{
			{AttributeName: aws.String("ns"), AttributeType: types.ScalarAttributeTypeS},
			{AttributeName: aws.String("k"), AttributeType: types.ScalarAttributeTypeS},
		},
	}
	if err := validateFactoryTableSchema(valid); err != nil {
		t.Fatalf("the ns/k string shape was refused: %v", err)
	}
	for _, tc := range []struct {
		name string
		edit func(*types.TableDescription)
		want string
	}{
		{"wrong keys", func(t *types.TableDescription) { t.KeySchema[0].AttributeName = aws.String("other") }, "ns"},
		{"wrong type", func(t *types.TableDescription) { t.AttributeDefinitions[0].AttributeType = types.ScalarAttributeTypeN }, "both strings"},
		{"missing sort key", func(t *types.TableDescription) { t.KeySchema = t.KeySchema[:1] }, "sort key k"},
		{"missing key definition", func(t *types.TableDescription) { t.AttributeDefinitions = t.AttributeDefinitions[:1] }, "both strings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			desc := *valid
			desc.KeySchema = append([]types.KeySchemaElement(nil), valid.KeySchema...)
			desc.AttributeDefinitions = append([]types.AttributeDefinition(nil), valid.AttributeDefinitions...)
			tc.edit(&desc)
			if err := validateFactoryTableSchema(&desc); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to name %q", err, tc.want)
			}
		})
	}
}
