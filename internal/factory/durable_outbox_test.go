package factory

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestConditionalTransactionCancellationIsAConflict(t *testing.T) {
	canceled := &types.TransactionCanceledException{CancellationReasons: []types.CancellationReason{{
		Code: aws.String("ConditionalCheckFailed"), Message: aws.String("attempt was claimed"),
	}}}
	if !isConditionalTransactionError(canceled) {
		t.Fatal("a conditional transaction cancellation was not recognised")
	}
	if _, ok := durableConditionalConflict(canceled).(*errConflict); !ok {
		t.Fatalf("conditional cancellation returned %T, want errConflict", durableConditionalConflict(canceled))
	}
}

func TestAwsTableTransactWritesItemAndOutboxInOneRequest(t *testing.T) {
	var request map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("transaction request is not JSON: %v", err)
		}
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()
	tbl := &awsTable{table: "factory-state", client: dynamodb.NewFromConfig(aws.Config{
		Region:      "us-east-1",
		Credentials: credentials.StaticCredentialsProvider{Value: aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}},
	}, func(options *dynamodb.Options) { options.BaseEndpoint = aws.String(srv.URL) })}

	condition, names, values := durablePutIfAbsent()
	err := tbl.transact(context.Background(), "ns", []durableWrite{
		{kind: dynamoRowItem + "a", attrs: map[string]types.AttributeValue{"id": sAttr("a")}, condition: condition, names: names, values: values},
		{kind: dynamoRowOutbox + "att_a", attrs: map[string]types.AttributeValue{"attemptId": sAttr("att_a")}, condition: condition, names: names, values: values},
	})
	if err != nil {
		t.Fatal(err)
	}
	items, ok := request["TransactItems"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("transaction did not contain item and outbox writes: %+v", request)
	}
	if _, present := request["TableName"]; present {
		t.Fatal("TransactWriteItems must name the table on each Put, not at the top level")
	}
	for _, raw := range items {
		item := raw.(map[string]any)
		put := item["Put"].(map[string]any)
		if put["TableName"] != "factory-state" {
			t.Errorf("put names the wrong table: %+v", put)
		}
		key := put["Item"].(map[string]any)
		if key["ns"].(map[string]any)["S"] != "ns" {
			t.Errorf("put lost its namespace key: %+v", key)
		}
	}
}

func TestAwsTableTransactSerializesRemovalConditionCheck(t *testing.T) {
	var request map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("transaction request is not JSON: %v", err)
		}
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()
	tbl := &awsTable{table: "factory-state", client: dynamodb.NewFromConfig(aws.Config{
		Region:      "us-east-1",
		Credentials: credentials.StaticCredentialsProvider{Value: aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}},
	}, func(options *dynamodb.Options) { options.BaseEndpoint = aws.String(srv.URL) })}

	if err := tbl.transact(context.Background(), "ns", []durableWrite{durableRemovalGuard("a")}); err != nil {
		t.Fatal(err)
	}
	items, ok := request["TransactItems"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("transaction did not contain one condition check: %+v", request)
	}
	check, ok := items[0].(map[string]any)["ConditionCheck"].(map[string]any)
	if !ok {
		t.Fatalf("transaction did not serialize a ConditionCheck: %+v", items[0])
	}
	if check["TableName"] != "factory-state" || check["ConditionExpression"] != "attribute_not_exists(#k)" {
		t.Fatalf("condition check has the wrong shape: %+v", check)
	}
	key := check["Key"].(map[string]any)
	if key["k"].(map[string]any)["S"] != dynamoRowRemoval+"a" {
		t.Fatalf("condition check names the wrong row: %+v", key)
	}
}
