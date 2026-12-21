package cloud

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/smithy-go"
)

type factoryTasksClient interface {
	ListTasks(context.Context, *ecs.ListTasksInput, ...func(*ecs.Options)) (*ecs.ListTasksOutput, error)
	StopTask(context.Context, *ecs.StopTaskInput, ...func(*ecs.Options)) (*ecs.StopTaskOutput, error)
	DescribeTasks(context.Context, *ecs.DescribeTasksInput, ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error)
}

// DrainFactoryTasks stops every task in the factory cluster and waits until
// ECS confirms they have stopped. It never treats a watch error as a stopped
// task; callers therefore fail closed rather than deleting a live cluster.
func DrainFactoryTasks(ctx context.Context, cfg aws.Config, cluster string) error {
	return drainFactoryTasks(ctx, ecs.NewFromConfig(cfg), cluster)
}

func drainFactoryTasks(ctx context.Context, client factoryTasksClient, cluster string) error {
	if cluster == "" {
		return fmt.Errorf("the factory cluster name is empty")
	}
	var taskARNs []string
	var nextToken *string
	for {
		out, err := client.ListTasks(ctx, &ecs.ListTasksInput{Cluster: aws.String(cluster), NextToken: nextToken})
		if err != nil {
			return fmt.Errorf("listing factory tasks: %w", err)
		}
		taskARNs = append(taskARNs, out.TaskArns...)
		if out.NextToken == nil || aws.ToString(out.NextToken) == "" {
			break
		}
		nextToken = out.NextToken
	}
	for _, arn := range taskARNs {
		if _, err := client.StopTask(ctx, &ecs.StopTaskInput{
			Cluster: aws.String(cluster), Task: aws.String(arn), Reason: aws.String("factory destroy requested"),
		}); err != nil && !factoryTaskMissing(err) {
			return fmt.Errorf("stopping factory task %s: %w", arn, err)
		}
	}
	if len(taskARNs) == 0 {
		return nil
	}

	deadline := time.Now().Add(2 * time.Minute)
	const describeBatchSize = 100 // ECS DescribeTasks accepts at most 100 ARNs.
	for start := 0; start < len(taskARNs); start += describeBatchSize {
		end := start + describeBatchSize
		if end > len(taskARNs) {
			end = len(taskARNs)
		}
		if err := waitForFactoryTasks(ctx, client, cluster, taskARNs[start:end], deadline); err != nil {
			return err
		}
	}
	return nil
}

func waitForFactoryTasks(ctx context.Context, client factoryTasksClient, cluster string, taskARNs []string, deadline time.Time) error {
	for {
		out, err := client.DescribeTasks(ctx, &ecs.DescribeTasksInput{
			Cluster: aws.String(cluster), Tasks: taskARNs,
		})
		if err != nil {
			return fmt.Errorf("describing factory tasks while draining: %w", err)
		}
		stopped := make(map[string]bool, len(out.Failures))
		for _, failure := range out.Failures {
			if failure.Arn != nil && factoryTaskMissingReason(aws.ToString(failure.Reason)) {
				stopped[aws.ToString(failure.Arn)] = true
			}
		}
		allStopped := true
		for _, task := range out.Tasks {
			if !stopped[aws.ToString(task.TaskArn)] && aws.ToString(task.LastStatus) != "STOPPED" {
				allStopped = false
				break
			}
		}
		for _, arn := range taskARNs {
			found := false
			for _, task := range out.Tasks {
				if aws.ToString(task.TaskArn) == arn {
					found = true
					break
				}
			}
			if !found && !stopped[arn] {
				allStopped = false
				break
			}
		}
		if allStopped {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for factory tasks to stop")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func factoryTaskMissing(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == "TaskNotFoundException"
}

func factoryTaskMissingReason(reason string) bool {
	return reason == "MISSING" || reason == "TaskNotFoundException"
}
