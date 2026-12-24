package cloud

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/pipes"
	pipetypes "github.com/aws/aws-sdk-go-v2/service/pipes/types"
	"github.com/aws/smithy-go"
)

// factoryPipeClient is the EventBridge Pipes surface needed to quiesce a
// factory before its compute is destroyed.
var (
	factoryPipePollInterval       = time.Second
	factoryPipeStopTimeout        = 30 * time.Second
	factoryPipeStoppedGracePeriod = 2 * time.Minute
)

type factoryPipeClient interface {
	StopPipe(context.Context, *pipes.StopPipeInput, ...func(*pipes.Options)) (*pipes.StopPipeOutput, error)
	DescribePipe(context.Context, *pipes.DescribePipeInput, ...func(*pipes.Options)) (*pipes.DescribePipeOutput, error)
}

// DisableFactoryPipe stops the dispatch pipe and waits until EventBridge
// reports it stopped. Once this returns, no new outbox record can start an ECS
// supervisor while the existing tasks are drained.
func DisableFactoryPipe(ctx context.Context, cfg aws.Config, name string) error {
	return disableFactoryPipe(ctx, pipes.NewFromConfig(cfg), name)
}

func disableFactoryPipe(ctx context.Context, client factoryPipeClient, name string) error {
	if name == "" {
		return fmt.Errorf("the factory pipe name is empty")
	}
	var stopErr error
	if _, err := client.StopPipe(ctx, &pipes.StopPipeInput{Name: aws.String(name)}); err != nil {
		// A partially deployed stack may already have lost its pipe. There is
		// then no producer left to race the drain; other failures stay fatal.
		if factoryPipeMissing(err) {
			return nil
		}
		// StopPipe is not idempotent: an already STOPPED or STOPPING pipe
		// returns ConflictException. DescribePipe below distinguishes that
		// harmless case from a pipe which is still able to dispatch.
		if !factoryPipeConflict(err) {
			return fmt.Errorf("stopping the factory dispatch pipe %s: %w", name, err)
		}
		stopErr = err
	}
	// EventBridge can take a short propagation delay after reporting STOPPED
	// before a stream source stops delivering records. Keep observing during
	// that grace period so an in-flight record cannot start a task after the
	// drain begins.
	stopDeadline := time.Now().Add(factoryPipeStopTimeout)
	var graceDeadline time.Time
	for {
		out, err := client.DescribePipe(ctx, &pipes.DescribePipeInput{Name: aws.String(name)})
		if err != nil {
			if factoryPipeMissing(err) {
				return nil
			}
			return fmt.Errorf("describing the factory dispatch pipe %s while stopping it: %w", name, err)
		}
		if out == nil {
			return fmt.Errorf("describing the factory dispatch pipe %s returned no state", name)
		}
		switch out.CurrentState {
		case pipetypes.PipeStateStopped:
			if graceDeadline.IsZero() {
				// The propagation grace starts when STOPPED is first observed,
				// not when StopPipe was first requested.
				graceDeadline = time.Now().Add(factoryPipeStoppedGracePeriod)
			}
			if !time.Now().Before(graceDeadline) {
				return nil
			}
		case pipetypes.PipeStateStopping:
			graceDeadline = time.Time{}
		case pipetypes.PipeStateStopFailed:
			return fmt.Errorf("stopping the factory dispatch pipe %s failed: %s", name, aws.ToString(out.StateReason))
		default:
			if stopErr != nil {
				return fmt.Errorf("the factory dispatch pipe %s is %s, not quiescent: %w", name, out.CurrentState, stopErr)
			}
			return fmt.Errorf("the factory dispatch pipe %s is %s, not stopping", name, out.CurrentState)
		}
		if (graceDeadline.IsZero() && time.Now().After(stopDeadline)) || (!graceDeadline.IsZero() && time.Now().After(graceDeadline)) {
			return fmt.Errorf("timed out waiting for the factory dispatch pipe %s to stop", name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(factoryPipePollInterval):
		}
	}
}

func factoryPipeMissing(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && (apiErr.ErrorCode() == "ResourceNotFoundException" || apiErr.ErrorCode() == "NotFoundException")
}

func factoryPipeConflict(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == "ConflictException"
}
