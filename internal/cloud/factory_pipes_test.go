package cloud

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/pipes"
	pipetypes "github.com/aws/aws-sdk-go-v2/service/pipes/types"
	"github.com/aws/smithy-go"
)

type fakeFactoryPipeClient struct {
	stopErr       error
	describeErr   error
	states        []pipetypes.PipeState
	stopCalls     int
	describeCalls int
	onDescribe    func()
}

func (f *fakeFactoryPipeClient) StopPipe(context.Context, *pipes.StopPipeInput, ...func(*pipes.Options)) (*pipes.StopPipeOutput, error) {
	f.stopCalls++
	if f.stopErr != nil {
		return nil, f.stopErr
	}
	return &pipes.StopPipeOutput{}, nil
}

func (f *fakeFactoryPipeClient) DescribePipe(context.Context, *pipes.DescribePipeInput, ...func(*pipes.Options)) (*pipes.DescribePipeOutput, error) {
	f.describeCalls++
	if f.describeErr != nil {
		return nil, f.describeErr
	}
	state := pipetypes.PipeStateStopped
	if len(f.states) > 0 {
		state = f.states[0]
		f.states = f.states[1:]
	}
	if f.onDescribe != nil {
		f.onDescribe()
	}
	return &pipes.DescribePipeOutput{CurrentState: state}, nil
}

func TestDisableFactoryPipeWaitsForStoppedState(t *testing.T) {
	oldInterval, oldGrace := factoryPipePollInterval, factoryPipeStoppedGracePeriod
	factoryPipePollInterval = 0
	factoryPipeStoppedGracePeriod = 0
	t.Cleanup(func() {
		factoryPipePollInterval = oldInterval
		factoryPipeStoppedGracePeriod = oldGrace
	})
	client := &fakeFactoryPipeClient{states: []pipetypes.PipeState{pipetypes.PipeStateStopping, pipetypes.PipeStateStopped}}
	if err := disableFactoryPipe(context.Background(), client, "factory-pipe"); err != nil {
		t.Fatal(err)
	}
	if client.stopCalls != 1 || client.describeCalls != 2 {
		t.Fatalf("stop calls=%d describe calls=%d, want 1 and 2", client.stopCalls, client.describeCalls)
	}
}

func TestDisableFactoryPipeFailsClosed(t *testing.T) {
	client := &fakeFactoryPipeClient{stopErr: errors.New("stop denied")}
	if err := disableFactoryPipe(context.Background(), client, "factory-pipe"); err == nil {
		t.Fatal("a failed StopPipe was treated as quiescent")
	}
	client = &fakeFactoryPipeClient{states: []pipetypes.PipeState{pipetypes.PipeStateStopFailed}}
	if err := disableFactoryPipe(context.Background(), client, "factory-pipe"); err == nil {
		t.Fatal("a failed pipe stop was treated as quiescent")
	}
}

func TestDisableFactoryPipeIgnoresAlreadyMissingPipe(t *testing.T) {
	for _, code := range []string{"ResourceNotFoundException", "NotFoundException"} {
		client := &fakeFactoryPipeClient{stopErr: &smithy.GenericAPIError{Code: code}}
		if err := disableFactoryPipe(context.Background(), client, "factory-pipe"); err != nil {
			t.Fatalf("%s was not treated as missing: %v", code, err)
		}
	}
}

func TestDisableFactoryPipeBoundsTheStopBeforeGrace(t *testing.T) {
	oldInterval, oldTimeout, oldGrace := factoryPipePollInterval, factoryPipeStopTimeout, factoryPipeStoppedGracePeriod
	factoryPipePollInterval = 0
	factoryPipeStopTimeout = -time.Second
	factoryPipeStoppedGracePeriod = 0
	t.Cleanup(func() {
		factoryPipePollInterval, factoryPipeStopTimeout, factoryPipeStoppedGracePeriod = oldInterval, oldTimeout, oldGrace
	})
	client := &fakeFactoryPipeClient{states: []pipetypes.PipeState{pipetypes.PipeStateStopping, pipetypes.PipeStateStopped}}
	if err := disableFactoryPipe(context.Background(), client, "factory-pipe"); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("a stop that exceeded its own deadline was accepted: %v", err)
	}
}

func TestDisableFactoryPipeAcceptsAlreadyStoppedOrStoppingConflict(t *testing.T) {
	oldInterval, oldGrace := factoryPipePollInterval, factoryPipeStoppedGracePeriod
	factoryPipePollInterval = 0
	factoryPipeStoppedGracePeriod = 0
	t.Cleanup(func() {
		factoryPipePollInterval = oldInterval
		factoryPipeStoppedGracePeriod = oldGrace
	})
	for _, states := range [][]pipetypes.PipeState{{pipetypes.PipeStateStopped}, {pipetypes.PipeStateStopping, pipetypes.PipeStateStopped}} {
		client := &fakeFactoryPipeClient{
			stopErr: &smithy.GenericAPIError{Code: "ConflictException"}, states: states,
		}
		if err := disableFactoryPipe(context.Background(), client, "factory-pipe"); err != nil {
			t.Fatalf("an already quiescent pipe was rejected: %v", err)
		}
	}
	client := &fakeFactoryPipeClient{
		stopErr: &smithy.GenericAPIError{Code: "ConflictException"},
		states:  []pipetypes.PipeState{pipetypes.PipeStateRunning},
	}
	if err := disableFactoryPipe(context.Background(), client, "factory-pipe"); err == nil {
		t.Fatal("a conflict while the pipe is still running was treated as quiescent")
	}
}

func TestDisableFactoryPipeWaitsForPropagationGrace(t *testing.T) {
	oldInterval, oldGrace := factoryPipePollInterval, factoryPipeStoppedGracePeriod
	factoryPipePollInterval = time.Hour
	factoryPipeStoppedGracePeriod = time.Hour
	t.Cleanup(func() {
		factoryPipePollInterval = oldInterval
		factoryPipeStoppedGracePeriod = oldGrace
	})
	ctx, cancel := context.WithCancel(context.Background())
	client := &fakeFactoryPipeClient{
		states:     []pipetypes.PipeState{pipetypes.PipeStateStopped},
		onDescribe: cancel,
	}
	if err := disableFactoryPipe(ctx, client, "factory-pipe"); !errors.Is(err, context.Canceled) {
		t.Fatalf("pipe returned before the propagation grace period: %v", err)
	}
}

func TestDisableFactoryPipeHonoursCancellation(t *testing.T) {
	oldInterval := factoryPipePollInterval
	factoryPipePollInterval = time.Hour
	t.Cleanup(func() { factoryPipePollInterval = oldInterval })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := &fakeFactoryPipeClient{states: []pipetypes.PipeState{pipetypes.PipeStateStopping}}
	if err := disableFactoryPipe(ctx, client, "factory-pipe"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation error = %v", err)
	}
}
