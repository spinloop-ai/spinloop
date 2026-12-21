package cloud

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

type fakeFactoryTasksClient struct {
	tasks         []string
	status        string
	stopErr       error
	describeErr   error
	stopped       []string
	describeBatch [][]string
}

func (f *fakeFactoryTasksClient) ListTasks(context.Context, *ecs.ListTasksInput, ...func(*ecs.Options)) (*ecs.ListTasksOutput, error) {
	return &ecs.ListTasksOutput{TaskArns: f.tasks}, nil
}

func (f *fakeFactoryTasksClient) StopTask(_ context.Context, in *ecs.StopTaskInput, _ ...func(*ecs.Options)) (*ecs.StopTaskOutput, error) {
	if f.stopErr != nil {
		return nil, f.stopErr
	}
	f.stopped = append(f.stopped, aws.ToString(in.Task))
	return &ecs.StopTaskOutput{}, nil
}

func (f *fakeFactoryTasksClient) DescribeTasks(_ context.Context, in *ecs.DescribeTasksInput, _ ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error) {
	if f.describeErr != nil {
		return nil, f.describeErr
	}
	f.describeBatch = append(f.describeBatch, append([]string(nil), in.Tasks...))
	out := &ecs.DescribeTasksOutput{}
	for _, arn := range in.Tasks {
		out.Tasks = append(out.Tasks, types.Task{TaskArn: aws.String(arn), LastStatus: aws.String(f.status)})
	}
	return out, nil
}

func TestDrainFactoryTasksStopsAndConfirmsTasks(t *testing.T) {
	client := &fakeFactoryTasksClient{tasks: []string{"task-a"}, status: "STOPPED"}
	if err := drainFactoryTasks(context.Background(), client, "factory"); err != nil {
		t.Fatal(err)
	}
	if len(client.stopped) != 1 || client.stopped[0] != "task-a" {
		t.Fatalf("stopped tasks = %v", client.stopped)
	}
}

func TestDrainFactoryTasksEmptyClusterIsNoop(t *testing.T) {
	client := &fakeFactoryTasksClient{}
	if err := drainFactoryTasks(context.Background(), client, "factory"); err != nil {
		t.Fatal(err)
	}
	if len(client.stopped) != 0 {
		t.Fatalf("empty cluster stopped tasks: %v", client.stopped)
	}
}

func TestDrainFactoryTasksDoesNotHideDescribeFailure(t *testing.T) {
	client := &fakeFactoryTasksClient{tasks: []string{"task-a"}, status: "RUNNING", describeErr: errors.New("describe failed")}
	if err := drainFactoryTasks(context.Background(), client, "factory"); err == nil {
		t.Fatal("drain succeeded despite a describe failure")
	}
}

func TestDrainFactoryTasksBatchesDescribeRequests(t *testing.T) {
	tasks := make([]string, 101)
	for i := range tasks {
		tasks[i] = fmt.Sprintf("task-%d", i)
	}
	client := &fakeFactoryTasksClient{tasks: tasks, status: "STOPPED"}
	if err := drainFactoryTasks(context.Background(), client, "factory"); err != nil {
		t.Fatal(err)
	}
	if len(client.describeBatch) != 2 || len(client.describeBatch[0]) != 100 || len(client.describeBatch[1]) != 1 {
		t.Fatalf("DescribeTasks batches = %v, want 100 and 1", client.describeBatch)
	}
	if len(client.stopped) != len(tasks) {
		t.Fatalf("stopped %d tasks, want %d", len(client.stopped), len(tasks))
	}
}
