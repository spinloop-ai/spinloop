// Command hostedstub is the local hosted-factory integration double. It serves
// the real durable API, emulates the metadata endpoint, and turns pending
// outbox rows into supervisor invocations. DynamoDB and S3 still come from the
// same ministack instance as the foreground durable-state example.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/spinloop-ai/spinloop/internal/factory"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:4012", "the hosted API address")
	configDir := flag.String("config-dir", ".", "the staged factory configuration directory")
	metadataAddr := flag.String("metadata-addr", "127.0.0.1:4113", "the ECS metadata stub address")
	gatewayURL := flag.String("gateway-url", "http://127.0.0.1:4111", "the stub gateway URL")
	flag.Parse()

	ctx := context.Background()
	hc, err := factory.LoadFactoryConfig(filepath.Join(*configDir, "factory.yaml"), filepath.Join(*configDir, "work.yaml"))
	if err != nil {
		log.Fatal(err)
	}
	if err := factory.ValidateHostedConfig(hc); err != nil {
		log.Fatal(err)
	}
	workflows, workflowResolver, err := factory.LoadHostedWorkflows("", *configDir)
	if err != nil {
		log.Fatal(err)
	}
	items, err := factory.LoadItemsWithWorkflowDefault(filepath.Join(*configDir, "work.yaml"), hc.DefaultWorkflow())
	if err != nil {
		log.Fatal(err)
	}
	workflows, workflowResolver, err = factory.ResolveWorkflowReferencesWithDefault(items, workflows, hc.DefaultWorkflow(), workflowResolver)
	if err != nil {
		log.Fatal(err)
	}
	if err := factory.CheckItemsWorkflows(items, workflows); err != nil {
		log.Fatal(err)
	}
	state, err := factory.OpenDurableState(ctx, hc.State, factory.DurableStateOptions{
		ModelRules: factory.ModelRules{Default: hc.Model}, Workflows: workflows, WorkflowResolver: workflowResolver, DefaultWorkflow: hc.DefaultWorkflow(), BaseDir: hc.BaseDir,
	})
	if err != nil {
		log.Fatal(err)
	}
	if err := state.EnsureBacklog(ctx, items); err != nil {
		log.Fatal(err)
	}

	metadataMux := http.NewServeMux()
	metadataMux.HandleFunc("/v4/test/task", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"TaskARN":"arn:aws:ecs:us-east-1:123456789012:task/stub-cluster/local"}`))
	})
	errCh := make(chan error, 3)
	go func() { errCh <- http.ListenAndServe(*metadataAddr, metadataMux) }()
	go func() {
		log.Printf("hosted factory API on %s", *addr)
		errCh <- http.ListenAndServe(*addr, factory.NewHostedHandler(state, "hosted-token", nil))
	}()
	go func() {
		if err := runPipeStub(ctx, *configDir, *metadataAddr, *gatewayURL, hc); err != nil {
			errCh <- err
		}
	}()
	log.Fatal(<-errCh)
}

func runPipeStub(ctx context.Context, configDir, metadataAddr, gatewayURL string, hc factory.FactoryConfig) error {
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return err
	}
	client := dynamodb.NewFromConfig(awsCfg)
	for {
		rows, err := pendingOutbox(ctx, client, hc.State.Table, hc.State.Namespace)
		if err != nil {
			log.Printf("outbox poll: %v", err)
			time.Sleep(time.Second)
			continue
		}
		for _, row := range rows {
			doc := attributeString(row, "doc")
			if doc == "" {
				continue
			}
			var intent factory.DispatchIntent
			if err := json.Unmarshal([]byte(doc), &intent); err != nil {
				log.Printf("decoding outbox intent: %v", err)
				continue
			}
			if intent.Operation != factory.OutboxOperationDispatch || !intent.Dispatch {
				continue
			}
			setSupervisorEnvironment(configDir, metadataAddr, gatewayURL, hc, intent.ItemID)
			os.Setenv(factory.FargateIntentEnvVar, doc)
			if err := factory.RunFargateSupervisorFromEnvironment(); err != nil {
				log.Printf("supervisor for %s: %v", intent.AttemptID, err)
				time.Sleep(time.Second)
			}
			os.Unsetenv(factory.FargateIntentEnvVar)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func pendingOutbox(ctx context.Context, client *dynamodb.Client, table, namespace string) ([]map[string]types.AttributeValue, error) {
	out, err := client.Query(ctx, &dynamodb.QueryInput{
		TableName:                aws.String(table),
		KeyConditionExpression:   aws.String("#ns = :ns AND begins_with (#k, :prefix)"),
		ExpressionAttributeNames: map[string]string{"#ns": "ns", "#k": "k"},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":ns":     &types.AttributeValueMemberS{Value: namespace},
			":prefix": &types.AttributeValueMemberS{Value: "outbox#"},
		},
	})
	if err != nil {
		return nil, err
	}
	rows := make([]map[string]types.AttributeValue, 0, len(out.Items))
	for _, row := range out.Items {
		if attributeString(row, "status") == factory.OutboxStatusPending {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func setSupervisorEnvironment(configDir, metadataAddr, gatewayURL string, hc factory.FactoryConfig, itemID string) {
	values := map[string]string{
		"SPINLOOP_FACTORY_CONFIG_DIR":       configDir,
		"SPINLOOP_FACTORY_DISPATCH":         factory.DispatchFargate,
		"SPINLOOP_FACTORY_TABLE":            hc.State.Table,
		"SPINLOOP_FACTORY_NAMESPACE":        hc.State.Namespace,
		"SPINLOOP_FACTORY_LOG_BUCKET":       hc.State.LogsBucket,
		"SPINLOOP_FACTORY_LOG_PREFIX":       hc.State.LogPrefix(),
		"SPINLOOP_FACTORY_WORKSPACE_STORE":  "s3",
		"SPINLOOP_FACTORY_WORKSPACE_BUCKET": hc.Workspace.Bucket,
		"SPINLOOP_FACTORY_WORKSPACE_PREFIX": hc.Workspace.Prefix,
		"SPINLOOP_FACTORY_GATEWAY_URL":      gatewayURL,
		"SPINLOOP_FACTORY_GATEWAY_LABEL":    gatewayURL,
		"SPINLOOP_GATEWAY_API_TOKEN":        "test-token",
		"SPINLOOP_FACTORY_CLUSTER":          "stub-cluster",
		"SPINLOOP_FACTORY_REGION":           "us-east-1",
		"ECS_CONTAINER_METADATA_URI_V4":     "http://" + metadataAddr + "/v4/test",
		factory.FargateItemRootEnv:          filepath.Join(configDir, "item", itemID),
	}
	for key, value := range values {
		os.Setenv(key, value)
	}
}

func attributeString(row map[string]types.AttributeValue, name string) string {
	if value, ok := row[name].(*types.AttributeValueMemberS); ok {
		return value.Value
	}
	return ""
}
