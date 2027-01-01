// Command provision is the operator's side of the durable-state example
// made runnable: the factory creates no table and no bucket by contract, so
// here that first step is a command. `up` stands the table and the bucket up
// (a CDK stack or two console clicks on real AWS); the reading verbs —
// `rows`, `objects`, `object` — let the test assert against the durable
// state itself, and the planting verbs (`add-item`, `put-state`) write the
// rows an earlier host would have left, so recovery can be driven across
// processes rather than simulated inside one.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

func main() {
	table := flag.String("table", envOr("TABLE", "spinloop-state"), "the state table")
	bucket := flag.String("bucket", envOr("BUCKET", "spinloop-logs"), "the logs bucket")
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: provision [-table t] [-bucket b] up|rows <ns>|objects|object <key>|put-object <key> <body>|add-item <ns> <id> <dir> <model> <workflow> <prompt>|put-state <ns> <id> <doc>|put-workflow-input <ns> <id> <workflow> <steps-json>")
		os.Exit(2)
	}

	ctx := context.Background()
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	exitOn(err)

	switch args[0] {
	case "up":
		upTable(ctx, cfg, *table)
		upBucket(ctx, cfg, *bucket)
		fmt.Printf("stood up %s and s3://%s\n", *table, *bucket)
	case "rows":
		rows(ctx, cfg, *table, arg(args, 1, "e2e"))
	case "add-item":
		addItem(ctx, cfg, *table, arg(args, 1, ""), arg(args, 2, ""), arg(args, 3, ""), arg(args, 4, ""), arg(args, 5, ""), arg(args, 6, ""))
	case "put-state":
		putState(ctx, cfg, *table, arg(args, 1, ""), arg(args, 2, ""), arg(args, 3, ""))
	case "put-workflow-input":
		putWorkflowInput(ctx, cfg, *table, arg(args, 1, ""), arg(args, 2, ""), arg(args, 3, ""), arg(args, 4, ""))
	case "objects":
		objects(ctx, cfg, *bucket)
	case "object":
		object(ctx, cfg, *bucket, arg(args, 1, ""))
	case "put-object":
		putObject(ctx, cfg, *bucket, arg(args, 1, ""), arg(args, 2, ""))
	default:
		fmt.Fprintf(os.Stderr, "unknown verb %q\n", args[0])
		os.Exit(2)
	}
}

func envOr(key, fall string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fall
}

func arg(args []string, i int, fall string) string {
	if i < len(args) {
		return args[i]
	}
	return fall
}

func exitOn(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func upTable(ctx context.Context, cfg aws.Config, table string) {
	dynamo := dynamodb.NewFromConfig(cfg)
	_, err := dynamo.CreateTable(ctx, &dynamodb.CreateTableInput{
		TableName: aws.String(table),
		AttributeDefinitions: []types.AttributeDefinition{
			{AttributeName: aws.String("ns"), AttributeType: types.ScalarAttributeTypeS},
			{AttributeName: aws.String("k"), AttributeType: types.ScalarAttributeTypeS},
		},
		KeySchema: []types.KeySchemaElement{
			{AttributeName: aws.String("ns"), KeyType: types.KeyTypeHash},
			{AttributeName: aws.String("k"), KeyType: types.KeyTypeRange},
		},
		BillingMode: types.BillingModePayPerRequest,
	})
	// A run left standing by --keep has already stood it up; that is the
	// wanted end state, not a fault.
	if err != nil && !strings.Contains(err.Error(), "ResourceInUseException") {
		exitOn(err)
	}
	for i := 0; i < 60; i++ {
		out, err := dynamo.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: aws.String(table)})
		exitOn(err)
		if out.Table.TableStatus == types.TableStatusActive {
			return
		}
		time.Sleep(time.Second)
	}
	exitOn(fmt.Errorf("table %s never became active", table))
}

func upBucket(ctx context.Context, cfg aws.Config, bucket string) {
	s3c := s3.NewFromConfig(cfg, usePathStyle(cfg))
	in := &s3.CreateBucketInput{Bucket: aws.String(bucket)}
	// The one AWS quirk: us-east-1 is the default location and refuses an
	// explicit constraint. Any other region must name its own.
	if cfg.Region != "" && cfg.Region != "us-east-1" {
		in.CreateBucketConfiguration = &s3types.CreateBucketConfiguration{
			LocationConstraint: s3types.BucketLocationConstraint(cfg.Region),
		}
	}
	var err error
	for i := 0; i < 10; i++ {
		_, err = s3c.CreateBucket(ctx, in)
		if err == nil || strings.Contains(err.Error(), "BucketAlreadyOwnedByYou") ||
			strings.Contains(err.Error(), "BucketAlreadyExists") {
			return
		}
		time.Sleep(time.Second)
	}
	exitOn(err)
}

// usePathStyle mirrors the factory's own rule: a named endpoint is
// addressed path-style, so the emulator is reachable without wildcard DNS.
func usePathStyle(cfg aws.Config) func(*s3.Options) {
	return func(o *s3.Options) {
		if cfg.BaseEndpoint != nil && *cfg.BaseEndpoint != "" {
			o.UsePathStyle = true
		}
	}
}

func rows(ctx context.Context, cfg aws.Config, table, ns string) {
	dynamo := dynamodb.NewFromConfig(cfg)
	out, err := dynamo.Scan(ctx, &dynamodb.ScanInput{
		TableName:                 aws.String(table),
		FilterExpression:          aws.String("#ns = :ns"),
		ExpressionAttributeNames:  map[string]string{"#ns": "ns"},
		ExpressionAttributeValues: map[string]types.AttributeValue{":ns": &types.AttributeValueMemberS{Value: ns}},
	})
	exitOn(err)
	for _, item := range out.Items {
		k := str(item, "k")
		line := k
		if doc := str(item, "doc"); doc != "" {
			line += " " + doc
		}
		if p, ok := item["pos"].(*types.AttributeValueMemberN); ok {
			line += " pos=" + p.Value
		}
		fmt.Println(line)
	}
}

func addItem(ctx context.Context, cfg aws.Config, table, ns, id, dir, model, workflow, prompt string) {
	dynamo := dynamodb.NewFromConfig(cfg)
	_, err := dynamo.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(table),
		Item: map[string]types.AttributeValue{
			"ns":        &types.AttributeValueMemberS{Value: ns},
			"k":         &types.AttributeValueMemberS{Value: "item#" + id},
			"id":        &types.AttributeValueMemberS{Value: id},
			"prompt":    &types.AttributeValueMemberS{Value: prompt},
			"dir":       &types.AttributeValueMemberS{Value: dir},
			"model":     &types.AttributeValueMemberS{Value: model},
			"pos":       &types.AttributeValueMemberN{Value: "1"},
			"priority":  &types.AttributeValueMemberN{Value: "0"},
			"updatedAt": &types.AttributeValueMemberS{Value: time.Now().UTC().Format(time.RFC3339Nano)},
		},
	})
	if workflow != "" && workflow != "-" {
		_, err = dynamo.UpdateItem(ctx, &dynamodb.UpdateItemInput{
			TableName: aws.String(table),
			Key: map[string]types.AttributeValue{
				"ns": &types.AttributeValueMemberS{Value: ns},
				"k":  &types.AttributeValueMemberS{Value: "item#" + id},
			},
			UpdateExpression:          aws.String("SET #w = :w"),
			ExpressionAttributeNames:  map[string]string{"#w": "workflow"},
			ExpressionAttributeValues: map[string]types.AttributeValue{":w": &types.AttributeValueMemberS{Value: workflow}},
		})
	}
	exitOn(err)
}

func putState(ctx context.Context, cfg aws.Config, table, ns, id, doc string) {
	dynamo := dynamodb.NewFromConfig(cfg)
	_, err := dynamo.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(table),
		Item: map[string]types.AttributeValue{
			"ns":        &types.AttributeValueMemberS{Value: ns},
			"k":         &types.AttributeValueMemberS{Value: "state#" + id},
			"id":        &types.AttributeValueMemberS{Value: id},
			"doc":       &types.AttributeValueMemberS{Value: doc},
			"updatedAt": &types.AttributeValueMemberS{Value: time.Now().UTC().Format(time.RFC3339Nano)},
		},
	})
	exitOn(err)
}

// workflowInputStep is the operator-facing form of a workflow step for the
// integration fixture. The helper derives the same durable identity as the
// factory, so a planted interrupted record can be recovered by a cold host.
type workflowInputStep struct {
	Name   string `json:"name"`
	Prompt string `json:"prompt"`
	Run    string `json:"run"`
}

type workflowInputIdentity struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Fingerprint string `json:"fingerprint"`
}

type workflowInputSnapshot struct {
	Workflow string                  `json:"workflow"`
	Steps    []workflowInputIdentity `json:"steps"`
}

func putWorkflowInput(ctx context.Context, cfg aws.Config, table, ns, id, workflow, stepsJSON string) {
	var steps []workflowInputStep
	exitOn(json.Unmarshal([]byte(stepsJSON), &steps))
	if id == "" || workflow == "" || len(steps) == 0 {
		exitOn(fmt.Errorf("put-workflow-input needs an item, workflow and at least one step"))
	}
	snapshot := workflowInputSnapshot{Workflow: workflow, Steps: make([]workflowInputIdentity, len(steps))}
	for i, step := range steps {
		kind, input := "prompt", step.Prompt
		if step.Run != "" {
			if step.Prompt != "" {
				exitOn(fmt.Errorf("step %q has both prompt and run", step.Name))
			}
			kind, input = "run", step.Run
		} else if step.Prompt == "" {
			exitOn(fmt.Errorf("step %q has neither prompt nor run", step.Name))
		}
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s", kind, len(input), input)))
		snapshot.Steps[i] = workflowInputIdentity{Name: step.Name, Kind: kind, Fingerprint: hex.EncodeToString(sum[:])}
	}
	doc, err := json.Marshal(snapshot)
	exitOn(err)
	dynamo := dynamodb.NewFromConfig(cfg)
	_, err = dynamo.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(table),
		Item: map[string]types.AttributeValue{
			"ns":        &types.AttributeValueMemberS{Value: ns},
			"k":         &types.AttributeValueMemberS{Value: "workflow#" + id},
			"id":        &types.AttributeValueMemberS{Value: id},
			"workflow":  &types.AttributeValueMemberS{Value: workflow},
			"doc":       &types.AttributeValueMemberS{Value: string(doc)},
			"updatedAt": &types.AttributeValueMemberS{Value: time.Now().UTC().Format(time.RFC3339Nano)},
		},
	})
	exitOn(err)
}

func objects(ctx context.Context, cfg aws.Config, bucket string) {
	s3c := s3.NewFromConfig(cfg, usePathStyle(cfg))
	out, err := s3c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(bucket)})
	exitOn(err)
	for _, o := range out.Contents {
		fmt.Println(aws.ToString(o.Key))
	}
}

func object(ctx context.Context, cfg aws.Config, bucket, key string) {
	s3c := s3.NewFromConfig(cfg, usePathStyle(cfg))
	out, err := s3c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	exitOn(err)
	defer out.Body.Close()
	body, err := io.ReadAll(out.Body)
	exitOn(err)
	fmt.Print(string(body))
}

// putObject stands an object where an earlier host's run would have left
// one, so the cold host's appends can be shown continuing words it never
// held locally.
func putObject(ctx context.Context, cfg aws.Config, bucket, key, body string) {
	s3c := s3.NewFromConfig(cfg, usePathStyle(cfg))
	_, err := s3c.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
		Body:   strings.NewReader(body),
	})
	exitOn(err)
}

func str(item map[string]types.AttributeValue, name string) string {
	if s, ok := item[name].(*types.AttributeValueMemberS); ok {
		return s.Value
	}
	return ""
}
