package factory

import "testing"

// --- legacy and stepped state files ------------------------------------------------

// TestStore_ALegacyStateFileLoadsWithoutSteps: a state file written before
// workflows existed loads as it always did — the record stands, its steps
// empty: a plain record.
func TestStore_ALegacyStateFileLoadsWithoutSteps(t *testing.T) {
	path := writeItems(t, itemsFile(itemSpec{id: "a", dir: "./a"}))
	writeState(t, path, stateFile{Items: map[string]ItemState{
		"a": {State: StateDone, Node: "n1", StartedAt: "2026-01-01T00:00:00Z", EndedAt: "2026-01-01T00:10:00Z"},
	}})

	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	st := readState(t, path).Items["a"]
	if st.State != StateDone || st.Node != "n1" {
		t.Errorf("the legacy record stands as it was written, got %+v", st)
	}
	if len(st.Steps) != 0 || st.Step != "" {
		t.Errorf("a legacy record carries no steps, got %+v", st)
	}
}

// TestStore_ASteppedStateFileLoadsItsSteps: a stepped record round-trips
// through the state file with its steps and its current step.
func TestStore_ASteppedStateFileLoadsItsSteps(t *testing.T) {
	path := writeItems(t, itemsFile(itemSpec{id: "a", dir: "./a", workflow: "design-build"}))
	writeState(t, path, stateFile{Items: map[string]ItemState{
		"a": {
			State: StateDone, Node: "n1", Step: "",
			StartedAt: "2026-01-01T00:00:00Z", EndedAt: "2026-01-01T00:20:00Z",
			Steps: []StepState{
				{Name: "design", State: StepDone, Node: "n1", StartedAt: "2026-01-01T00:00:00Z", EndedAt: "2026-01-01T00:08:00Z"},
				{Name: "implement", State: StepDone, Node: "n1", StartedAt: "2026-01-01T00:08:00Z", EndedAt: "2026-01-01T00:20:00Z"},
			},
		},
	}})

	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	st := readState(t, path).Items["a"]
	if len(st.Steps) != 2 {
		t.Fatalf("the stepped record carries its steps, got %+v", st)
	}
	if st.Steps[0].Name != "design" || st.Steps[0].State != StepDone ||
		st.Steps[1].Name != "implement" || st.Steps[1].State != StepDone {
		t.Errorf("the steps stand as they were written, got %+v", st.Steps)
	}
	if st.Steps[0].EndedAt != "2026-01-01T00:08:00Z" {
		t.Errorf("the step's own times ride on the step, got %+v", st.Steps[0])
	}
}

// --- the restart's recovery, both branches ---------------------------------------------

// TestOpenStore_ARestartResumesAWorkflowItemAtItsStep: a restart finding a
// workflow item recorded running resumes it at its first step not done —
// the interrupted step pending to run again, the steps before it standing
// done — and does not record it failed. The recovery is noted in the item's
// kept log, naming the step. (A plain item's recovery is unchanged: the
// existing restart tests carry it.)
func TestOpenStore_ARestartResumesAWorkflowItemAtItsStep(t *testing.T) {
	pinNoteClock(t, "2026-12-10T08:00:00Z")
	path := writeItems(t, itemsFile(itemSpec{id: "a", dir: "./a", workflow: "design-build"}))
	writeState(t, path, stateFile{Items: map[string]ItemState{
		"a": {
			State: StateRunning, Node: "n1", Step: "implement",
			StartedAt: "2026-01-01T00:00:00Z",
			Steps: []StepState{
				{Name: "design", State: StepDone, Node: "n1", StartedAt: "2026-01-01T00:00:00Z", EndedAt: "2026-01-01T00:08:00Z"},
				{Name: "implement", State: StepRunning, Node: "n1", StartedAt: "2026-01-01T00:08:00Z"},
			},
		},
	}})

	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	st := readState(t, path).Items["a"]
	if st.State == StateFailed {
		t.Fatalf("a workflow item is not recorded failed on restart, got %+v", st)
	}
	if st.Why != "" || st.EndedAt != "" {
		t.Errorf("a resumed record carries no failure, got %+v", st)
	}
	if st.Step != "implement" {
		t.Errorf("the item resumes at the step it left running, got %q", st.Step)
	}
	if st.Steps[0].State != StepDone {
		t.Errorf("the completed step stands done, got %+v", st.Steps[0])
	}
	if st.Steps[1].State != StepPending {
		t.Errorf("the interrupted step is pending to run again, got %+v", st.Steps[1])
	}
	if st.Steps[1].Why != "" || st.Steps[1].StartedAt != "" || st.Steps[1].EndedAt != "" {
		t.Errorf("the interrupted step's half-finished attempt does not stand, got %+v", st.Steps[1])
	}

	// The recovery is noted in the item's kept log, naming the step.
	want := "spinloop: 2026-12-10T08:00:00Z resumed at step implement: the factory stopped while it was running\n"
	if got := readNoteLog(t, LogPathFor(path, "a")); got != want {
		t.Errorf("the recovery should be noted naming the step, got %q", got)
	}
}

// TestOpenStore_ARestartOfAMixedBacklogResumesOnlyTheWorkflowItem: the
// restart's two branches meet in one state file — the plain item is recorded
// failed, the workflow item resumed, and each's note lands in its own log.
func TestOpenStore_ARestartOfAMixedBacklogResumesOnlyTheWorkflowItem(t *testing.T) {
	pinNoteClock(t, "2026-12-10T09:30:00Z")
	path := writeItems(t, itemsFile(
		itemSpec{id: "plain", dir: "./plain"},
		itemSpec{id: "wf", dir: "./wf", workflow: "design-build"},
	))
	writeState(t, path, stateFile{Items: map[string]ItemState{
		"plain": {State: StateRunning, Node: "n1"},
		"wf": {
			State: StateRunning, Node: "n1", Step: "design",
			Steps: []StepState{
				{Name: "design", State: StepRunning, Node: "n1", StartedAt: "2026-01-01T00:00:00Z"},
				{Name: "implement", State: StepPending},
			},
		},
	}})

	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	sf := readState(t, path)
	if plain := sf.Items["plain"]; plain.State != StateFailed {
		t.Errorf("the plain item is recorded failed as it always was, got %+v", plain)
	}
	wf := sf.Items["wf"]
	if wf.State == StateFailed || wf.Step != "design" || wf.Steps[0].State != StepPending {
		t.Errorf("the workflow item resumes at its first step not done, got %+v", wf)
	}
	plainNote := "spinloop: 2026-12-10T09:30:00Z failed: the factory stopped while it was running\n"
	if got := readNoteLog(t, LogPathFor(path, "plain")); got != plainNote {
		t.Errorf("the plain item's recovery note is unchanged, got %q", got)
	}
	wfNote := "spinloop: 2026-12-10T09:30:00Z resumed at step design: the factory stopped while it was running\n"
	if got := readNoteLog(t, LogPathFor(path, "wf")); got != wfNote {
		t.Errorf("the workflow item's recovery names the step, got %q", got)
	}
}
