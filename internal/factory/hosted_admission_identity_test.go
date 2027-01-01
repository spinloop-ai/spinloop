package factory

import (
	"context"
	"testing"
)

func TestHostedAdmissionDefaultWorkflowAndCompletionFallback(t *testing.T) {
	authored := Item{ID: "wf", Instructions: "brief", Dir: "./wf", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, authored, twoStepWorkflows())
	store.defaultWorkflow = "design-build"

	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: authored, Launch: authored})
	if err != nil {
		t.Fatal(err)
	}
	if attempt.Dispatch.Item.Workflow != "" {
		t.Fatalf("default workflow changed the authored item: %+v", attempt.Dispatch.Item)
	}
	if attempt.Dispatch.Launch == nil || attempt.Dispatch.Launch.Workflow != "design-build" || attempt.Step != "design" {
		t.Fatalf("default workflow was not applied to the effective launch: %+v", attempt.Dispatch)
	}

	// Simulate a legacy attempt which predates carrying the inherited workflow
	// in Launch. Completion must still use the store's default workflow rather
	// than treating the step as a plain item.
	legacy := attempt.AttemptRecord
	legacy.Dispatch.Launch = nil
	attrs, err := attemptRecordRow(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+legacy.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	completed, err := store.CompleteAttempt(context.Background(), legacy.AttemptID, attempt.Credential, AttemptCompletion{
		ClaimID: legacy.ClaimID, Status: AttemptStatusDone, Result: "designed",
	})
	if err != nil {
		t.Fatal(err)
	}
	if completed.State.State != StateRunning || len(completed.State.Steps) != 2 || completed.State.Steps[0].State != StepDone || completed.State.Steps[1].State != StepPending {
		t.Fatalf("default workflow completion did not advance the step: %+v", completed.State)
	}
}

func TestHostedAdmissionPreservesEffectiveWorkflowModel(t *testing.T) {
	authored := Item{ID: "wf", Workflow: "design-build", Instructions: "brief", Dir: "./wf", Model: "org/authored"}
	_, store := newAttemptTestStore(t, authored, twoStepWorkflows())
	launch := authored
	launch.Model = "org/effective"

	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{
		Item: authored, Launch: launch, FactoryAPIURL: "http://factory.test", HostedAdmission: true,
	})
	if err != nil {
		t.Fatalf("effective workflow model override was rejected as stale: %v", err)
	}
	if attempt.Dispatch.Item.Model != "org/authored" || attempt.Dispatch.Launch == nil || attempt.Dispatch.Launch.Model != "org/effective" {
		t.Fatalf("authored and effective models were conflated: %+v", attempt.Dispatch)
	}
}

func TestAttemptReplayRequiresCanonicalFactoryEndpoint(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	store := NewMemoryAttemptStore()
	req := AttemptRequest{Item: item, Launch: item, SessionID: "ses_endpoint", FactoryAPIURL: "http://factory.test"}
	first, err := store.BeginAttempt(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}

	canonical := req
	canonical.FactoryAPIURL = "http://factory.test/"
	replayed, err := store.BeginAttempt(context.Background(), canonical)
	if err != nil || !replayed.Reused || replayed.AttemptID != first.AttemptID {
		t.Fatalf("canonical endpoint replay was not reused: attempt=%+v err=%v", replayed, err)
	}

	different := req
	different.FactoryAPIURL = "http://other.test"
	if _, err := store.BeginAttempt(context.Background(), different); err == nil {
		t.Fatal("the same session replayed work for a different factory endpoint")
	}
}

func TestAttemptReplayRequiresExactEffectiveModel(t *testing.T) {
	for _, test := range []struct {
		name       string
		firstModel string
		nextModel  string
	}{
		{name: "empty model is not a wildcard", firstModel: "", nextModel: "org/effective"},
		{name: "different nonempty model", firstModel: "org/first", nextModel: "org/second"},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: test.firstModel}
			store := NewMemoryAttemptStore()
			req := AttemptRequest{Item: item, Launch: item, SessionID: "ses_model"}
			if _, err := store.BeginAttempt(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			changed := req
			changed.Item.Model = test.nextModel
			changed.Launch = changed.Item
			if _, err := store.BeginAttempt(context.Background(), changed); err == nil {
				t.Fatal("the same session replayed a different effective model")
			}
		})
	}
}
