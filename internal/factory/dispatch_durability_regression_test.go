package factory

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/factorycontext"
)

// durableRegressionManifest resolves a real, fully validated manifest without
// relying on the smaller hand-written fixtures used by older context tests.
func durableRegressionManifest(t *testing.T) *ContextManifest {
	t.Helper()
	source, _ := makeContextTestRepo(t)
	checkout := filepath.Join(t.TempDir(), "repo")
	if output, err := exec.Command("git", "clone", "-q", "--", source, checkout).CombinedOutput(); err != nil {
		t.Fatalf("clone context fixture: %v: %s", err, output)
	}
	old := registryCloneContextRepository
	registryCloneContextRepository = func(ContextItem) (string, error) { return checkout, nil }
	t.Cleanup(func() { registryCloneContextRepository = old })
	registry := factorycontext.Registry{
		Path:  filepath.Join(t.TempDir(), "context.yaml"),
		Repos: []factorycontext.Item{{ID: "repo", Source: "owner/repo"}},
	}
	manifest, err := NewRegistryContextResolver(registry).ResolveContext([]string{"repo"})
	if err != nil {
		t.Fatal(err)
	}
	// Keep the test checkout as a process-local asset so materialisation does
	// not try to clone the canonical owner/repo coordinate over the network.
	for i := range manifest.Items {
		manifest.Items[i].Asset = checkout
	}
	if err := validateContextManifest(manifest); err != nil {
		t.Fatalf("invalid test manifest: %v", err)
	}
	return manifest
}

func changedDurableRegressionManifest(manifest *ContextManifest) *ContextManifest {
	items := append([]ContextItem(nil), manifest.Items...)
	for i := range items {
		items[i].Commit = strings.Repeat("b", 40)
		items[i].ContentHash = strings.Repeat("b", 64)
		for j := range items[i].Skills {
			items[i].Skills[j].ContentHash = strings.Repeat("b", 64)
		}
	}
	return NewContextManifest(items)
}

// durableRegressionLaunch builds the resolved launch shape required by the
// durable workflow contract, including the authored definition snapshot and
// the fingerprint of the effective prompt (which may include an item brief).
func durableRegressionLaunch(item Item, workflows map[string][]WorkflowStep, stepIndex int, prompt string, manifest *ContextManifest) DispatchItem {
	defs := workflows[item.Workflow]
	step := defs[stepIndex]
	snapshot := snapshotWorkflowDefinition(item.Workflow, defs)
	launch := dispatchItemFromItem(item)
	launch.Step = step.Name
	launch.StepIndex = stepIndex + 1
	launch.StepCount = len(defs)
	launch.DefinitionSnapshot = &snapshot
	launch.Prompt = prompt
	launch.Run = step.Run
	launch.Context = manifest
	definition := WorkflowStep{Prompt: prompt, Run: step.Run, promptSet: prompt != "", runSet: step.Run != ""}
	launch.StepKind = stepKind(definition)
	launch.InputFingerprint = stepInputFingerprint(definition)
	return launch
}

type erroringDurableContextResolver struct {
	manifest *ContextManifest
	err      error
	calls    int
}

func (r *erroringDurableContextResolver) ResolveContext([]string) (*ContextManifest, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	return r.manifest, nil
}

func TestDurableWorkflowLaunchReusesRecordedManifestWithoutResolver(t *testing.T) {
	manifest := durableRegressionManifest(t)
	hash, err := validatedContextHash(manifest)
	if err != nil {
		t.Fatal(err)
	}
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Prompt: "first", Context: []string{"repo"}},
		{Name: "two", Prompt: "second", Context: []string{"repo"}},
	}}
	resolver := &erroringDurableContextResolver{err: errors.New("git/network unavailable")}
	state := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{Workflows: workflows, ContextResolver: resolver})
	item := Item{ID: "item", Workflow: "wf", Context: manifest}
	snapshot := snapshotWorkflowDefinition("wf", workflows["wf"])
	item.DefinitionSnapshot = &snapshot
	recorded := &ItemState{
		State: StateBacklog, ContextHash: hash,
		Steps: []StepState{{Name: "one", State: StepDone}, {Name: "two", State: StepPending}},
	}
	launch, step, index, _, err := state.durableWorkflowLaunch(item, recorded)
	if err != nil {
		t.Fatal(err)
	}
	if step != "two" || index != 1 || !sameContextManifest(launch.Context, manifest) {
		t.Fatalf("recorded launch was not reused: step=%q index=%d context=%#v", step, index, launch.Context)
	}
	if resolver.calls != 0 {
		t.Fatalf("recorded retry called the resolver %d times", resolver.calls)
	}

	// A changed selection is a permanent conflict, not an invitation to fetch
	// a replacement context under existing progress.
	workflows["wf"][1].Context = []string{"other"}
	if _, _, _, _, err := state.durableWorkflowLaunch(item, recorded); err == nil {
		t.Fatal("changed context IDs were accepted under recorded progress")
	} else {
		var conflict *errConflict
		if !errors.As(err, &conflict) {
			t.Fatalf("changed context IDs returned %T, want errConflict: %v", err, err)
		}
	}
	if resolver.calls != 0 {
		t.Fatalf("changed selection called the resolver %d times", resolver.calls)
	}
}

func TestDurableWorkflowLaunchRejectsChangedResolvedContext(t *testing.T) {
	manifest := durableRegressionManifest(t)
	changed := changedDurableRegressionManifest(manifest)
	hash, err := validatedContextHash(manifest)
	if err != nil {
		t.Fatal(err)
	}
	workflows := map[string][]WorkflowStep{"wf": {{Name: "one", Prompt: "work", Context: []string{"repo"}}}}
	resolver := &erroringDurableContextResolver{manifest: changed}
	state := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{Workflows: workflows, ContextResolver: resolver})
	recorded := &ItemState{State: StateBacklog, ContextHash: hash, Steps: []StepState{{Name: "one", State: StepPending}}}
	item := Item{ID: "item", Workflow: "wf"}
	snapshot := snapshotWorkflowDefinition("wf", workflows["wf"])
	item.DefinitionSnapshot = &snapshot
	if _, _, _, _, err := state.durableWorkflowLaunch(item, recorded); err == nil {
		t.Fatal("changed resolved context was accepted under recorded progress")
	} else {
		var conflict *errConflict
		if !errors.As(err, &conflict) {
			t.Fatalf("changed context returned %T, want errConflict: %v", err, err)
		}
	}
	if resolver.calls != 1 {
		t.Fatalf("resolver calls = %d, want one validation attempt", resolver.calls)
	}
}

func TestDynamoRetryRecoversPriorEffectiveManifest(t *testing.T) {
	manifest := durableRegressionManifest(t)
	hash, err := validatedContextHash(manifest)
	if err != nil {
		t.Fatal(err)
	}
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Prompt: "first", Context: []string{"repo"}},
		{Name: "two", Prompt: "second", Context: []string{"repo"}},
	}}
	item := Item{ID: "wf", Workflow: "wf", Dir: "./wf", Model: "org/m"}
	tbl, _ := newAttemptTestStore(t, item, workflows)
	seedWorkflowDefinitionSnapshot(t, tbl, "ns", item.ID, "wf", workflows["wf"])
	state := ItemState{
		State: StateFailed, ContextHash: hash,
		Steps: []StepState{{Name: "one", State: StepFailed, Why: "failed"}, {Name: "two", State: StepPending}},
	}
	seedHostedState(t, tbl, item.ID, state)
	index := 0
	intent := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: item.ID, AttemptID: "att_old", Operation: OutboxOperationDispatch,
		Dispatch: true, Item: authoredDispatchItemFromItem(item), Step: "one", StepIndex: &index,
	}
	launch := durableRegressionLaunch(item, workflows, 0, appendLead("first", item.Prompt), manifest)
	intent.Launch = &launch
	intent.Item.DefinitionSnapshot = cloneWorkflowDefinitionSnapshotPtr(launch.DefinitionSnapshot)
	intent.CreatedAt = "2026-01-01T00:00:00Z"
	attrs, err := durableIntentRow(intent, OutboxStatusFailed)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	resolver := &erroringDurableContextResolver{err: errors.New("must not resolve")}
	durable := NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{Workflows: workflows, ContextResolver: resolver})
	durable.attemptID = func() (string, error) { return "att_retry", nil }
	if err := durable.Retry(context.Background(), item.ID); err != nil {
		t.Fatal(err)
	}
	if resolver.calls != 0 {
		t.Fatalf("retry called resolver %d times", resolver.calls)
	}
	row, found, err := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_retry")
	if err != nil || !found {
		t.Fatalf("retry intent missing: %v, %v", found, err)
	}
	retry, err := durableIntentFromRow(row)
	if err != nil {
		t.Fatal(err)
	}
	if retry.Launch == nil || !sameContextManifest(retry.Launch.Context, manifest) {
		t.Fatalf("retry lost the recorded manifest: %+v", retry.Launch)
	}
}

func TestDynamoRetryChangedContextIDsConflictWithoutResolver(t *testing.T) {
	manifest := durableRegressionManifest(t)
	hash, err := validatedContextHash(manifest)
	if err != nil {
		t.Fatal(err)
	}
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Prompt: "first", Context: []string{"other"}},
		{Name: "two", Prompt: "second", Context: []string{"repo"}},
	}}
	item := Item{ID: "wf", Workflow: "wf", Dir: "./wf", Model: "org/m"}
	tbl, _ := newAttemptTestStore(t, item, workflows)
	state := ItemState{State: StateFailed, ContextHash: hash, Steps: []StepState{{Name: "one", State: StepFailed}, {Name: "two", State: StepPending}}}
	seedHostedState(t, tbl, item.ID, state)
	index := 0
	intent := DispatchIntent{Version: 1, Namespace: "ns", ItemID: item.ID, AttemptID: "att_old", Operation: OutboxOperationDispatch, Dispatch: true, Item: authoredDispatchItemFromItem(item), Step: "one", StepIndex: &index, CreatedAt: "2026-01-01T00:00:00Z"}
	launch := durableRegressionLaunch(item, workflows, 0, "first", manifest)
	intent.Launch = &launch
	intent.Item.DefinitionSnapshot = cloneWorkflowDefinitionSnapshotPtr(launch.DefinitionSnapshot)
	attrs, err := durableIntentRow(intent, OutboxStatusFailed)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+"att_old", attrs); err != nil {
		t.Fatal(err)
	}
	resolver := &erroringDurableContextResolver{err: errors.New("must not resolve")}
	durable := NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{Workflows: workflows, ContextResolver: resolver})
	durable.attemptID = func() (string, error) { return "att_retry", nil }
	if err := durable.Retry(context.Background(), item.ID); err == nil {
		t.Fatal("Retry accepted changed context IDs")
	} else {
		var conflict *errConflict
		if !errors.As(err, &conflict) {
			t.Fatalf("Retry returned %T, want errConflict: %v", err, err)
		}
	}
	if resolver.calls != 0 {
		t.Fatalf("changed Retry called resolver %d times", resolver.calls)
	}
	if _, found, err := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_retry"); err != nil || found {
		t.Fatalf("changed Retry wrote a replacement intent: found=%v err=%v", found, err)
	}
}

func TestDynamoRetryResolutionFailurePreservesRecord(t *testing.T) {
	manifest := durableRegressionManifest(t)
	hash, err := validatedContextHash(manifest)
	if err != nil {
		t.Fatal(err)
	}
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Prompt: "first", Context: []string{"repo"}},
		{Name: "two", Prompt: "second", Context: []string{"repo"}},
	}}
	item := Item{ID: "wf", Workflow: "wf", Dir: "./wf", Model: "org/m"}
	tbl, _ := newAttemptTestStore(t, item, workflows)
	state := ItemState{State: StateFailed, ContextHash: hash, Steps: []StepState{{Name: "one", State: StepFailed, Why: "failed"}, {Name: "two", State: StepPending}}}
	seedHostedState(t, tbl, item.ID, state)
	index := 0
	intent := DispatchIntent{Version: 1, Namespace: "ns", ItemID: item.ID, AttemptID: "att_old", Operation: OutboxOperationDispatch, Dispatch: true, Item: authoredDispatchItemFromItem(item), Step: "one", StepIndex: &index, CreatedAt: "2026-01-01T00:00:00Z"}
	attrs, err := durableIntentRow(intent, OutboxStatusFailed)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+"att_old", attrs); err != nil {
		t.Fatal(err)
	}
	resolver := &erroringDurableContextResolver{err: errors.New("temporary resolver outage")}
	durable := NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{Workflows: workflows, ContextResolver: resolver})
	durable.attemptID = func() (string, error) { return "att_retry", nil }
	if err := durable.Retry(context.Background(), item.ID); err == nil {
		t.Fatal("Retry hid a resolver failure")
	} else if !isTransientContextResolutionError(err) {
		t.Fatalf("Retry returned %T, want transient context error: %v", err, err)
	}
	if resolver.calls != 0 {
		t.Fatalf("Retry re-resolved context without a recorded manifest: %d calls", resolver.calls)
	}
	if _, found, err := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_retry"); err != nil || found {
		t.Fatalf("Retry without a recorded manifest wrote a replacement intent: found=%v err=%v", found, err)
	}
	row, _, err := tbl.get(context.Background(), "ns", dynamoRowState+item.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got ItemState
	if err := json.Unmarshal([]byte(attrStr(row, "doc")), &got); err != nil {
		t.Fatal(err)
	}
	if got.State != StateFailed || got.ContextHash != hash || got.Steps[0].State != StepFailed || got.Steps[1].State != StepPending {
		t.Fatalf("resolver failure erased durable progress: %+v", got)
	}
}

func TestDynamoAttemptRejectsContextSubstitution(t *testing.T) {
	manifest := durableRegressionManifest(t)
	changed := changedDurableRegressionManifest(manifest)
	item := Item{ID: "a", Prompt: "authored", Dir: "./a", Model: "org/m", Context: manifest}
	launch := item
	launch.Context = changed
	_, store := newAttemptTestStore(t, item, nil)
	if _, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: launch}); err == nil {
		t.Fatal("Dynamo attempt accepted a substituted effective context")
	}
	rows, err := store.tbl.queryPrefix(context.Background(), "ns", dynamoRowOutbox)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("context substitution wrote an intent: %+v", rows)
	}
}

func TestMemoryAttemptResolvesAndReusesWorkflowContext(t *testing.T) {
	manifest := durableRegressionManifest(t)
	workflows := map[string][]WorkflowStep{"wf": {{Name: "one", Prompt: "work", Context: []string{"repo"}}}}
	item := Item{ID: "wf", Workflow: "wf", Dir: "./wf", Model: "org/m"}
	store := NewMemoryAttemptStore()
	req := AttemptRequest{Item: item, Launch: item, Step: "one", StepIndex: 0, SessionID: "session", Workflows: workflows}
	if _, err := store.BeginAttempt(context.Background(), req); err == nil {
		t.Fatal("context-selected workflow was admitted without a resolver or manifest")
	}
	resolver := &erroringDurableContextResolver{manifest: manifest}
	req.ContextResolver = resolver
	attempt, err := store.BeginAttempt(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resolver.calls != 1 || attempt.Dispatch.Launch == nil || !sameContextManifest(attempt.Dispatch.Launch.Context, manifest) {
		t.Fatalf("memory attempt did not resolve its workflow context: calls=%d launch=%+v", resolver.calls, attempt.Dispatch.Launch)
	}
	// Replay uses the recorded launch and does not call the resolver again.
	req.ContextResolver = &erroringDurableContextResolver{err: errors.New("must not resolve")}
	replayed, err := store.BeginAttempt(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !replayed.Reused {
		t.Fatal("memory attempt replay was not reused")
	}

	tampered := *manifest
	tampered.Hash = "incorrect"
	req = AttemptRequest{Item: item, Launch: item, Step: "one", StepIndex: 0, SessionID: "tampered", Workflows: workflows}
	req.Launch.Context = &tampered
	req.ContextResolver = &erroringDurableContextResolver{manifest: manifest}
	if _, err := store.BeginAttempt(context.Background(), req); err == nil {
		t.Fatal("tampered manifest hash was accepted")
	}
}

func TestWorkListContextFailurePreservesWorkflowProgress(t *testing.T) {
	manifest := durableRegressionManifest(t)
	workflows := twoStepWorkflows()
	for i := range workflows["design-build"] {
		workflows["design-build"][i].Context = []string{"repo"}
	}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(itemSpec{id: "a", dir: t.TempDir(), workflow: "design-build"}), workflows)
	defer wl.Close()
	wl.WithContextResolver(&erroringDurableContextResolver{manifest: manifest})
	wl.pass(nil)
	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.Steps[0].State == StepDone })
	before := wl.records["a"]

	// A transient resolver failure leaves the between-steps record untouched.
	wl.WithContextResolver(&erroringDurableContextResolver{err: errors.New("network down")})
	wl.pass(nil)
	after := wl.records["a"]
	if after.State != StateRunning || after.ContextHash != before.ContextHash || len(after.Steps) != 2 || after.Steps[0].State != StepDone || after.Steps[1].State != StepPending {
		t.Fatalf("transient resolution erased workflow progress: before=%+v after=%+v", before, after)
	}
	if rec.launchCount() != 1 {
		t.Fatalf("transient failure launched another step: %d", rec.launchCount())
	}

	// A permanent changed context fails deliberately but retains the same
	// completed steps and original context identity.
	changed := changedDurableRegressionManifest(manifest)
	wl.WithContextResolver(&erroringDurableContextResolver{manifest: changed})
	wl.pass(nil)
	failed := wl.records["a"]
	if failed.State != StateFailed || failed.ContextHash != before.ContextHash || failed.Steps[0].State != StepDone || failed.Steps[1].State != StepPending {
		t.Fatalf("permanent failure did not retain progress: %+v", failed)
	}
}

func stagedDurableRegressionContext(t *testing.T) (*ContextManifest, ContextResolver, string) {
	t.Helper()
	source, _ := makeContextTestRepo(t)
	checkout := filepath.Join(t.TempDir(), "repo")
	if output, err := exec.Command("git", "clone", "-q", "--", source, checkout).CombinedOutput(); err != nil {
		t.Fatalf("clone staged context fixture: %v: %s", err, output)
	}
	oldRegistry, oldStage := registryCloneContextRepository, stageContextCloneRepository
	registryCloneContextRepository = func(ContextItem) (string, error) { return checkout, nil }
	stageContextCloneRepository = func(ContextItem) (string, error) { return checkout, nil }
	t.Cleanup(func() {
		registryCloneContextRepository = oldRegistry
		stageContextCloneRepository = oldStage
	})
	registry := factorycontext.Registry{
		Path:  filepath.Join(t.TempDir(), "context.yaml"),
		Repos: []factorycontext.Item{{ID: "repo", Source: "owner/repo"}},
	}
	configDir := t.TempDir()
	manifest, err := StageContextAssets(registry, configDir)
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := NewStagedContextResolver(registry, configDir)
	if err != nil {
		t.Fatal(err)
	}
	return manifest, resolver, configDir
}

func TestHostedFargateNextContextFailureUsesRecordedManifest(t *testing.T) {
	manifest, resolver, configDir := stagedDurableRegressionContext(t)
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Prompt: "first", Context: []string{"repo"}},
		{Name: "two", Prompt: "second", Context: []string{"repo"}},
	}}
	tbl := newHostedMemTable()
	oldID, oldClock := hostedFargateAttemptID, hostedFargateClock
	hostedFargateAttemptID = func() (string, error) { return "att_next", nil }
	hostedFargateClock = func() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { hostedFargateAttemptID, hostedFargateClock = oldID, oldClock })
	index := 0
	item := Item{ID: "wf", Workflow: "wf", Prompt: "brief", Dir: "./wf", Model: "org/m"}
	intent := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: item.ID, AttemptID: "att_first", Operation: OutboxOperationDispatch,
		Dispatch: true, Item: authoredDispatchItemFromItem(item), Step: "one", StepIndex: &index,
	}
	launch := durableRegressionLaunch(item, workflows, 0, appendLead("first", item.Prompt), manifest)
	intent.Launch = &launch
	intent.Item.DefinitionSnapshot = cloneWorkflowDefinitionSnapshotPtr(launch.DefinitionSnapshot)
	attrs, err := durableIntentRow(intent, OutboxStatusPending)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	run, err := beginHostedFargateRun(context.Background(), tbl, tbl, "ns", intent, fargateLaunchSpec{SessionID: "ses_first"}, workflows, resolver)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(configDir, ContextAssetsDirectory, "repo")); err != nil {
		t.Fatal(err)
	}
	if err := finishHostedFargateRun(context.Background(), tbl, run, nil); err != nil {
		t.Fatal(err)
	}
	currentRow, found, err := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_first")
	if err != nil || !found || attrStr(currentRow, "status") != OutboxStatusDone {
		t.Fatalf("successful step did not finish: found=%v status=%q err=%v", found, attrStr(currentRow, "status"), err)
	}
	nextRow, found, err := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_next")
	if err != nil || !found || attrStr(nextRow, "status") != OutboxStatusPending {
		t.Fatalf("recorded next intent was not committed: found=%v status=%q err=%v", found, attrStr(nextRow, "status"), err)
	}
	next, err := durableIntentFromRow(nextRow)
	if err != nil {
		t.Fatal(err)
	}
	if next.Launch == nil || !sameContextManifest(next.Launch.Context, manifest) {
		t.Fatalf("next intent lost the recorded manifest: %+v", next.Launch)
	}
}

func TestHostedFargateNextContextFailureCommitsExplicitOutcome(t *testing.T) {
	manifest := durableRegressionManifest(t)
	hash, err := validatedContextHash(manifest)
	if err != nil {
		t.Fatal(err)
	}
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Prompt: "first", Context: []string{"repo"}},
		{Name: "two", Prompt: "second", Context: []string{"repo"}},
	}}
	tbl := newHostedMemTable()
	state := ItemState{
		State: StateRunning, Session: "ses_first", AttemptID: "att_first", ClaimID: "claim_first", ContextHash: hash,
		Steps: []StepState{{Name: "one", State: StepRunning}, {Name: "two", State: StepPending}},
	}
	stateAttrs, err := durableStateAttrsForAttempt("wf", state, "2026-01-01T00:00:00Z", "att_first")
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowState+"wf", stateAttrs); err != nil {
		t.Fatal(err)
	}
	index := 0
	item := Item{ID: "wf", Workflow: "wf", Dir: "./wf", Model: "org/m"}
	intent := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: item.ID, AttemptID: "att_first", Operation: OutboxOperationDispatch,
		Dispatch: true, Item: authoredDispatchItemFromItem(item), Step: "one", StepIndex: &index,
	}
	attrs, err := durableIntentRow(intent, OutboxStatusRunning)
	if err != nil {
		t.Fatal(err)
	}
	attrs["claimId"] = sAttr("claim_first")
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+"att_first", attrs); err != nil {
		t.Fatal(err)
	}
	stateRow, _, err := tbl.get(context.Background(), "ns", dynamoRowState+"wf")
	if err != nil {
		t.Fatal(err)
	}
	run := &hostedFargateRun{
		intent: intent, state: state, stateRow: stateRow, hasState: true, stepIndex: 0,
		startedAt: "2026-01-01T00:00:00Z", workflows: workflows, workflow: "wf", claimID: "claim_first",
		contextResolver: &erroringDurableContextResolver{err: errors.New("context unavailable")},
	}
	if err := finishHostedFargateRun(context.Background(), tbl, run, nil); err == nil {
		t.Fatal("next-step resolution failure was not reported")
	}
	currentRow, found, err := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_first")
	if err != nil || !found || attrStr(currentRow, "status") != OutboxStatusDone {
		t.Fatalf("successful step was left running: found=%v status=%q err=%v", found, attrStr(currentRow, "status"), err)
	}
	stateRow, _, err = tbl.get(context.Background(), "ns", dynamoRowState+"wf")
	if err != nil {
		t.Fatal(err)
	}
	var got ItemState
	if err := json.Unmarshal([]byte(attrStr(stateRow, "doc")), &got); err != nil {
		t.Fatal(err)
	}
	if got.State != StateFailed || got.ContextHash != hash || got.Steps[0].State != StepDone || got.Steps[1].State != StepFailed {
		t.Fatalf("explicit next-step outcome was not retained: %+v", got)
	}
}

func prepareDurableAgentcoreContextLauncher(t *testing.T) (*agentcoreLauncher, *MemoryAttemptStore) {
	t.Helper()
	launcher, store := testCustomAgentcoreLauncher(t)
	deployment := testRecordedAgentcoreDeployment()
	deployment.ScaffoldContractVersion = contextBundleContractVersion
	deployment.Workspace.Bucket = "bucket"
	deployment.Workspace.Prefix = "workspaces"
	launcher.deployment = &deployment
	launcher.contractVersion = contextBundleContractVersion
	launcher.factoryAPIURL = deployment.FactoryAPIURL
	launcher.factoryConfig.Workspace = &WorkspaceConfig{Store: "s3", Bucket: "bucket", Prefix: "workspaces"}
	objects := newMemObjects()
	old := newContextBundleObjects
	newContextBundleObjects = func(context.Context, string, string, string) (logObjectStore, error) { return objects, nil }
	t.Cleanup(func() { newContextBundleObjects = old })
	return launcher, store
}

func TestAgentcoreCanonicalLaunchRetainsReattachedAssets(t *testing.T) {
	manifest := durableRegressionManifest(t)
	recorded := *manifest
	recorded.Items = append([]ContextItem(nil), manifest.Items...)
	for i := range recorded.Items {
		recorded.Items[i].Asset = ""
	}
	launch := dispatchItemFromItem(Item{ID: "a", Context: &recorded})
	attempt := Attempt{AttemptRecord: AttemptRecord{AttemptID: "att_a", ItemID: "a", Dispatch: DispatchIntent{ItemID: "a", Launch: &launch}}}
	supplied := Item{ID: "a", Context: manifest}
	got, err := canonicalAgentcoreAttemptItem(supplied, attempt)
	if err != nil {
		t.Fatal(err)
	}
	if !contextManifestHasAssets(got.Context) || !sameContextManifest(got.Context, manifest) {
		t.Fatalf("canonical launch lost reattached assets: %+v", got.Context)
	}
}

func TestAgentcoreLaunchAttemptRejectsSubstitutedContext(t *testing.T) {
	launcher, store := testCustomAgentcoreLauncher(t)
	manifest := durableRegressionManifest(t)
	changed := changedDurableRegressionManifest(manifest)
	item := Item{ID: "a", Prompt: "recorded", Dir: t.TempDir(), Context: manifest}
	attempt := beginTestAttempt(t, store, item)
	itemB := item
	itemB.Prompt = "item B"
	itemB.Context = changed
	invoked := false
	launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		invoked = true
		return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
	}
	if _, _, err := launcher.LaunchAttempt(itemB, filepath.Join(t.TempDir(), "a.log"), attempt); err == nil {
		t.Fatal("LaunchAttempt accepted item B's substituted context")
	}
	if invoked {
		t.Fatal("LaunchAttempt invoked the runtime for a substituted item")
	}
}

type canonicalizingDurableAttemptStore struct {
	*MemoryAttemptStore
	launch            Item
	factoryAPIURL     string
	credentialRef     string
	credentialVersion string
}

func (s *canonicalizingDurableAttemptStore) BeginAttempt(ctx context.Context, req AttemptRequest) (Attempt, error) {
	req.Launch = s.launch
	attempt, err := s.MemoryAttemptStore.BeginAttempt(ctx, req)
	if err == nil {
		attempt.FactoryAPIURL = s.factoryAPIURL
		attempt.CredentialRef = s.credentialRef
		attempt.CredentialVersion = s.credentialVersion
	}
	return attempt, err
}

func TestAgentcoreLaunchAndLaunchAttemptUseRecordedLaunch(t *testing.T) {
	manifest := durableRegressionManifest(t)
	for _, direct := range []bool{false, true} {
		t.Run(map[bool]string{false: "LaunchAttempt", true: "Launch"}[direct], func(t *testing.T) {
			launcher, store := prepareDurableAgentcoreContextLauncher(t)
			item := Item{ID: "a", Prompt: "original", Dir: t.TempDir(), Context: manifest}
			recorded := item
			recorded.Prompt = "canonical recorded prompt"
			var attempt Attempt
			if direct {
				canonicalStore := &canonicalizingDurableAttemptStore{
					MemoryAttemptStore: store, launch: recorded,
					factoryAPIURL: launcher.factoryAPIURL, credentialRef: launcher.deployment.FactoryAPISecretArn, credentialVersion: "version-1",
				}
				launcher.WithAttemptStore(canonicalStore)
				launcher.invoke = func(_ context.Context, inv agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
					var input agentcoreRuntimeInput
					if err := json.Unmarshal(inv.payload, &input); err != nil {
						t.Fatal(err)
					}
					if input.Prompt != recorded.Prompt || input.ContextManifestHash != contextHash(manifest) {
						t.Fatalf("Launch used a substituted launch: %+v", input)
					}
					return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
				}
				if _, _, err := launcher.Launch(item, filepath.Join(t.TempDir(), "a.log")); err != nil {
					t.Fatal(err)
				}
				return
			}
			attempt = beginTestAttempt(t, store, recorded)
			attempt.FactoryAPIURL = launcher.factoryAPIURL
			attempt.CredentialRef = launcher.deployment.FactoryAPISecretArn
			attempt.CredentialVersion = "version-1"
			launcher.invoke = func(_ context.Context, inv agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
				var input agentcoreRuntimeInput
				if err := json.Unmarshal(inv.payload, &input); err != nil {
					t.Fatal(err)
				}
				if input.Prompt != recorded.Prompt || input.ContextManifestHash != contextHash(manifest) {
					t.Fatalf("LaunchAttempt used a substituted launch: %+v", input)
				}
				return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
			}
			substituted := Item{ID: item.ID, Prompt: "item B prompt", Dir: item.Dir}
			if _, _, err := launcher.LaunchAttempt(substituted, filepath.Join(t.TempDir(), "a.log"), attempt); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWorkListLegacyContextProgressFailsClosed(t *testing.T) {
	workflows := twoStepWorkflows()
	for i := range workflows["design-build"] {
		workflows["design-build"][i].Context = []string{"repo"}
	}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(itemSpec{id: "a", dir: t.TempDir(), workflow: "design-build"}), workflows)
	defer wl.Close()
	resolver := &erroringDurableContextResolver{err: errors.New("must not resolve legacy progress")}
	wl.WithContextResolver(resolver)
	wl.records["a"] = ItemState{State: StateBacklog, Steps: []StepState{{Name: "design", State: StepDone}, {Name: "implement", State: StepPending}}}
	wl.pass(nil)
	got := wl.records["a"]
	if got.State != StateFailed || got.Steps[0].State != StepDone || got.Steps[1].State != StepPending || resolver.calls != 0 || rec.launchCount() != 0 {
		t.Fatalf("legacy progress was not failed closed with progress retained: state=%+v resolver=%d launches=%d", got, resolver.calls, rec.launchCount())
	}
}

func TestWorkListHistoryReattachesStagedAssets(t *testing.T) {
	manifest, resolver, _ := stagedDurableRegressionContext(t)
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Prompt: "first", Context: []string{"repo"}},
		{Name: "two", Prompt: "second", Context: []string{"repo"}},
	}}
	item := Item{ID: "wf", Workflow: "wf", Dir: t.TempDir(), Model: "org/m"}
	launch := item
	launch.Context = manifest
	attempts := NewMemoryAttemptStore()
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: launch, Step: "one", StepIndex: 0, SessionID: "ses_staged_history", Workflows: workflows,
	})
	if err != nil {
		t.Fatal(err)
	}
	wl := &WorkList{
		attempts: attempts, records: map[string]ItemState{item.ID: attempt.State},
		contexts: map[string]*ContextManifest{}, contextResolver: resolver,
	}
	got, err := wl.contextForWorkflow(item, workflows["wf"][1])
	if err != nil {
		t.Fatal(err)
	}
	if !contextManifestHasAssets(got) || !sameContextManifest(got, manifest) {
		t.Fatalf("cold history did not reattach staged assets: %+v", got)
	}
}

func TestWorkListClaimedRecoveryReusesRecordedContext(t *testing.T) {
	manifest := durableRegressionManifest(t)
	hash, err := validatedContextHash(manifest)
	if err != nil {
		t.Fatal(err)
	}
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Prompt: "first", Context: []string{"repo"}},
		{Name: "two", Prompt: "second", Context: []string{"repo"}},
	}}
	item := Item{ID: "wf", Workflow: "wf", Prompt: "brief", Dir: t.TempDir(), Model: "org/m"}
	launch := item
	launch.Context = manifest
	launch.Prompt = appendLead("first", item.Prompt)
	attempts := NewMemoryAttemptStore()
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: launch, Step: "one", StepIndex: 0, SessionID: "ses_context_recovery", Workflows: workflows,
	})
	if err != nil {
		t.Fatal(err)
	}
	launcher := &fakeAttemptLauncher{store: attempts}
	resolver := &erroringDurableContextResolver{err: errors.New("must not resolve during recovery")}
	wl := &WorkList{
		dispatch: launcher, attempts: attempts, store: newMemStore(t), items: []Item{item},
		records: map[string]ItemState{item.ID: attempt.State}, inflight: map[string]*flight{}, results: make(chan result, 1),
		log: slog.New(slog.DiscardHandler), workflows: workflows, contextResolver: resolver,
	}
	if err := wl.resumeClaimedAttempt(attempt.AttemptRecord); err != nil {
		t.Fatal(err)
	}
	if resolver.calls != 0 {
		t.Fatalf("recovery called resolver %d times", resolver.calls)
	}
	if len(launcher.launchItems) != 1 || !sameContextManifest(launcher.launchItems[0].Context, manifest) {
		t.Fatalf("recovery did not use the recorded launch: %+v", launcher.launchItems)
	}
	if wl.records[item.ID].ContextHash != hash {
		t.Fatalf("recovery changed the recorded context hash: %+v", wl.records[item.ID])
	}
	completeTestAttempt(t, attempts, attempt, "recovered context transcript\n")
	wl.reap()
}

func TestContextValidationRejectsIncorrectHashAtRuntimeAndRecovery(t *testing.T) {
	manifest := durableRegressionManifest(t)
	tampered := *manifest
	tampered.Hash = "incorrect"
	launcher, _ := testCustomAgentcoreLauncher(t)
	if _, err := launcher.runtimePayload(Item{ID: "a", Context: &tampered}, Attempt{AttemptRecord: AttemptRecord{AttemptID: "att_a"}}); err == nil {
		t.Fatal("runtimePayload accepted an incorrect context hash")
	}
	record := AttemptRecord{ItemID: "a", AttemptID: "att_a", Dispatch: DispatchIntent{
		ItemID: "a", Launch: &DispatchItem{ID: "a", Context: &tampered},
	}}
	if _, err := attemptRecoveryItem(record); err == nil {
		t.Fatal("recovery accepted an incorrect context hash")
	}
}

func TestLegacyContextProgressFailsClosed(t *testing.T) {
	pendingOnly := &ItemState{State: StateBacklog, Steps: []StepState{{Name: "one", State: StepPending}}}
	defs := []WorkflowStep{{Name: "one", Context: []string{"repo"}}}
	if err := validateWorkflowContextProgress(pendingOnly, defs); err != nil {
		t.Fatalf("pending-only initialization was mistaken for legacy context progress: %v", err)
	}
	mixed := &ItemState{State: StateBacklog, Steps: []StepState{{Name: "one", State: StepDone}, {Name: "two", State: StepPending}}}
	mixedDefs := []WorkflowStep{{Name: "one"}, {Name: "two", Context: []string{"repo"}}}
	if err := validateWorkflowContextProgress(mixed, mixedDefs); err != nil {
		t.Fatalf("a later context selection was mistaken for legacy progress: %v", err)
	}
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Prompt: "first", Context: []string{"repo"}},
		{Name: "two", Prompt: "second", Context: []string{"repo"}},
	}}
	state := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{Workflows: workflows})
	recorded := &ItemState{State: StateBacklog, Steps: []StepState{{Name: "one", State: StepDone}, {Name: "two", State: StepPending}}}
	if _, _, _, _, err := state.durableWorkflowLaunch(Item{ID: "item", Workflow: "wf"}, recorded); err == nil {
		t.Fatal("legacy context progress with an empty hash was admitted")
	} else {
		var conflict *errConflict
		if !errors.As(err, &conflict) {
			t.Fatalf("legacy progress returned %T, want errConflict: %v", err, err)
		}
	}
}
