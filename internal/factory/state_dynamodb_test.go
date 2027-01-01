package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/smithy-go"
)

// memTable is the in-memory double for the shared state's table seam:
// rows in a map, a lease with a movable clock, and the same conditional
// acquire the real expressions impose.
type memTable struct {
	mu   sync.RWMutex
	rows map[string]map[string]types.AttributeValue
	skew int64 // seconds to add to the clock the lease is judged by
}

func newMemTable() *memTable {
	return &memTable{rows: map[string]map[string]types.AttributeValue{}}
}

func tkey(ns, kind string) string { return ns + "|" + kind }

func cloneTestAttrs(in map[string]types.AttributeValue) map[string]types.AttributeValue {
	if in == nil {
		return nil
	}
	out := make(map[string]types.AttributeValue, len(in))
	for name, value := range in {
		out[name] = value
	}
	return out
}

func (m *memTable) clock() int64 { return time.Now().Unix() + m.skew }

func (m *memTable) get(_ context.Context, ns, kind string) (map[string]types.AttributeValue, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	row, ok := m.rows[tkey(ns, kind)]
	return cloneTestAttrs(row), ok, nil
}

func (m *memTable) put(_ context.Context, ns, kind string, attrs map[string]types.AttributeValue) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[tkey(ns, kind)] = cloneTestAttrs(attrs)
	return nil
}

func (m *memTable) del(_ context.Context, ns, kind string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, tkey(ns, kind))
	return nil
}

// The in-memory table implements the same conditional primitives as the AWS
// table so snapshot tests exercise the production fencing path rather than an
// unconditional fallback.
func (m *memTable) putIfAbsent(_ context.Context, ns string, write durableWrite) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := tkey(ns, write.kind)
	row, exists := m.rows[key]
	met, err := hostedConditionMet(row, exists, write.condition, write.names, write.values)
	if err != nil {
		return err
	}
	if !met {
		return &errConflict{msg: "the durable workflow snapshot changed concurrently"}
	}
	m.rows[key] = cloneTestAttrs(write.attrs)
	return nil
}

func (m *memTable) deleteIfMatches(_ context.Context, ns string, write durableWrite) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := tkey(ns, write.kind)
	row, exists := m.rows[key]
	met, err := hostedConditionMet(row, exists, write.condition, write.names, write.values)
	if err != nil {
		return err
	}
	if !met {
		return &errConflict{msg: "the durable workflow snapshot changed concurrently"}
	}
	delete(m.rows, key)
	return nil
}

func (m *memTable) queryPrefix(_ context.Context, ns, prefix string) ([]map[string]types.AttributeValue, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []map[string]types.AttributeValue
	keys := make([]string, 0, len(m.rows))
	for k := range m.rows {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		head, kind, _ := strings.Cut(k, "|")
		if head == ns && strings.HasPrefix(kind, prefix) {
			out = append(out, cloneTestAttrs(m.rows[k]))
		}
	}
	return out, nil
}

func (m *memTable) acquireLease(_ context.Context, ns, holder string, expiresAt int64) (bool, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := tkey(ns, dynamoRowLease)
	if row, ok := m.rows[key]; ok {
		held := attrStr(row, "holder")
		exp := attrNum(row, "expiresAt")
		if held != holder && exp >= m.clock() {
			return false, held, nil
		}
	}
	row := m.rows[key]
	if row == nil {
		row = map[string]types.AttributeValue{}
		m.rows[key] = row
	}
	epoch := attrNum(row, "epoch")
	row["ns"] = sAttr(ns)
	row["k"] = sAttr(dynamoRowLease)
	row["holder"] = sAttr(holder)
	row["expiresAt"] = nAttr(expiresAt)
	row["epoch"] = nAttr(epoch + 1)
	return true, "", nil
}

func (m *memTable) renewLease(_ context.Context, ns, holder string, expiresAt int64) (bool, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.rows[tkey(ns, dynamoRowLease)]
	if !ok {
		return false, "", nil
	}
	held := attrStr(row, "holder")
	if held != holder {
		return false, held, nil
	}
	// A heartbeat arriving after the term lapsed is a loss, unnamed —
	// the same law the real condition imposes, so a stalled holder can
	// never keep working a backlog another factory has taken.
	if attrNum(row, "expiresAt") < m.clock() {
		return false, "", nil
	}
	row["expiresAt"] = nAttr(expiresAt)
	return true, "", nil
}

func (m *memTable) releaseLease(_ context.Context, ns, holder string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if row, ok := m.rows[tkey(ns, dynamoRowLease)]; ok && attrStr(row, "holder") == holder {
		delete(m.rows, tkey(ns, dynamoRowLease))
	}
}

// memObjects is the in-memory double for the durable log mirror.
type memObjects struct {
	objs map[string]string
}

func newMemObjects() *memObjects { return &memObjects{objs: map[string]string{}} }

func (o *memObjects) fetch(_ context.Context, key string) (string, bool, error) {
	v, ok := o.objs[key]
	return v, ok, nil
}

func (o *memObjects) validateLocation(location string) error {
	_, _, err := parseFactoryS3URI(location)
	return err
}

func (o *memObjects) fetchLocation(_ context.Context, location string) (string, bool, error) {
	_, key, found := strings.Cut(strings.TrimPrefix(location, "s3://"), "/")
	if !found {
		return "", false, nil
	}
	return o.fetch(context.Background(), key)
}

func (o *memObjects) headLocation(_ context.Context, location string) (attemptObjectMetadata, bool, error) {
	_, key, err := parseFactoryS3URI(location)
	if err != nil {
		return attemptObjectMetadata{}, false, err
	}
	_, ok := o.objs[key]
	return attemptObjectMetadata{ETag: "memory"}, ok, nil
}

func (o *memObjects) put(_ context.Context, key, body string) error {
	o.objs[key] = body
	return nil
}

func (o *memObjects) deletePrefix(_ context.Context, key string) error {
	for k := range o.objs {
		if strings.HasPrefix(k, key) {
			delete(o.objs, k)
		}
	}
	return nil
}

// openTestState opens the shared state with the table and the log
// mirror standing in memory, the scratch in a temp directory. It returns
// the opened state beside its doubles.
func openTestState(t *testing.T, ns string) (*OpenedState, *memTable, *memObjects) {
	t.Helper()
	tbl, objects := newMemTable(), newMemObjects()
	oldTable, oldObjects := newDynamoTable, newLogObjects
	newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
	newLogObjects = func(context.Context, string, string) (logObjectStore, error) { return objects, nil }
	t.Cleanup(func() { newDynamoTable, newLogObjects = oldTable, oldObjects })

	itemsPath := filepath.Join(t.TempDir(), "work.yaml")
	hc := FactoryConfig{State: &StateConfig{
		Store:      StateDynamoDB,
		Table:      "spinloop-state",
		Namespace:  ns,
		LogsBucket: "spinloop-logs",
		Scratch:    t.TempDir(),
	}}
	w, err := OpenState(context.Background(), itemsPath, hc)
	if err != nil {
		t.Fatalf("OpenState: %v", err)
	}
	t.Cleanup(func() { w.Store.Close() })
	return w, tbl, objects
}

func dynamoItems() []fileItem {
	p := 3
	return []fileItem{
		{ID: "alpha", Prompt: "first", Dir: "./a", Model: "org/a", Tags: []string{"team=x"}},
		{ID: "beta", Workflow: "design-build", Dir: "./b", Priority: &p},
	}
}

func TestDynamoAbortMarkersAreTargetedAndNonOverwriting(t *testing.T) {
	tbl := newHostedMemTable()
	backlog := &dynamoBacklog{w: &dynamoState{tbl: tbl, ns: "ns"}}
	markerA := AttemptAbortMarker{
		ItemID: "a", ControlAttemptID: "control-a", TargetAttemptID: "att_a", ClaimID: "claim_a", RequestedAt: "2026-01-02T03:04:05Z",
	}
	if err := backlog.AskAbortMarker(markerA); err != nil {
		t.Fatal(err)
	}
	markerB := markerA
	markerB.ControlAttemptID = "control-b"
	markerB.TargetAttemptID = "att_b"
	markerB.ClaimID = "claim_b"
	markerB.RequestedAt = "2026-01-02T03:04:06Z"
	if err := backlog.AskAbortMarker(markerB); err == nil {
		t.Fatal("a newer marker overwrote the attempt-a request")
	}
	row, found, err := tbl.get(context.Background(), "ns", dynamoRowAbort+"a")
	if err != nil || !found || attrStr(row, "targetAttemptId") != "att_a" {
		t.Fatalf("marker a was overwritten: %+v, %v, %v", row, found, err)
	}
	// Simulate a replacement marker arriving while attempt A is stopping.
	if err := tbl.put(context.Background(), "ns", dynamoRowAbort+"a", map[string]types.AttributeValue{
		"id": sAttr("a"), "requestedAt": sAttr(markerB.RequestedAt), "attemptId": sAttr("control-b"),
		"targetAttemptId": sAttr("att_b"), "claimId": sAttr("claim_b"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := backlog.TakeAbortMarker(markerA); err == nil {
		t.Fatal("attempt a consumed attempt b's newer marker")
	}
	row, _, err = tbl.get(context.Background(), "ns", dynamoRowAbort+"a")
	if err != nil || attrStr(row, "targetAttemptId") != "att_b" {
		t.Fatalf("newer marker was deleted: %+v, %v", row, err)
	}
}

func TestState_DynamoOpenTakesTheLeaseAndSecondOpenIsRefusedNamingTheHolder(t *testing.T) {
	w, _, _ := openTestState(t, "ns")
	// The lease stands under this state's holder.
	s := w.Store.(*dynamoStore)
	if s.holder == "" {
		t.Fatal("the opened store holds no lease")
	}
	// A second factory cannot open the same backlog: the refusal names
	// the holder and the backlog.
	itemsPath := filepath.Join(t.TempDir(), "work.yaml")
	hc := FactoryConfig{State: &StateConfig{
		Store: StateDynamoDB, Table: "t", Namespace: "ns", Scratch: t.TempDir(),
	}}
	oldTable := newDynamoTable
	newDynamoTable = func(context.Context, string) (dynamoTable, error) {
		return w.Store.(*dynamoStore).w.tbl, nil
	}
	defer func() { newDynamoTable = oldTable }()
	if _, err := OpenState(context.Background(), itemsPath, hc); err == nil {
		t.Fatal("a second factory on the same backlog should be refused")
	} else if !strings.Contains(err.Error(), "ns") || !strings.Contains(err.Error(), s.holder) {
		t.Errorf("the refusal should name the backlog and the holder, got %v", err)
	}
}

func TestState_DynamoLapsedLeaseIsAcquirableByTheNextFactory(t *testing.T) {
	w, tbl, _ := openTestState(t, "ns")
	first := w.Store.(*dynamoStore).holder
	w.Store.Close() // returns the lease — simulate the lapse without waiting
	// Stand the lease back up held by the first factory, lapsed.
	tbl.acquireLease(context.Background(), "ns", first, tbl.clock()-1)
	tbl.rows[tkey("ns", dynamoRowLease)]["holder"] = sAttr("ghost:9999:ffff")
	hc := FactoryConfig{State: &StateConfig{
		Store: StateDynamoDB, Table: "t", Namespace: "ns", Scratch: t.TempDir(),
	}}
	oldTable := newDynamoTable
	newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
	defer func() { newDynamoTable = oldTable }()
	w2, err := OpenState(context.Background(), filepath.Join(t.TempDir(), "work.yaml"), hc)
	if err != nil {
		t.Fatalf("a lapsed lease should be acquirable: %v", err)
	}
	defer w2.Store.Close()
	if got := w2.Store.(*dynamoStore).holder; got == first {
		t.Error("the second factory took the ghost's holder")
	}
}

func TestState_DynamoRenewHoldsTheLeaseAndLossNamesTheHolder(t *testing.T) {
	w, tbl, _ := openTestState(t, "ns")
	if err := w.Store.Renew(); err != nil {
		t.Fatalf("Renew of a held lease: %v", err)
	}
	// The term bounds the holder: a heartbeat arriving after the lease
	// lapsed is a loss even with no rival in sight — the late holder
	// never carries on past its own expiry.
	tbl.skew += LeaseSeconds + 1
	err := w.Store.Renew()
	if err == nil {
		t.Fatal("Renew after the term lapsed must fail: a held-expired lease is no longer a hold")
	}
	if !strings.Contains(err.Error(), "lapsed") {
		t.Errorf("the lapse should name itself, got %v", err)
	}
	// Another factory takes the lapsed lease up. The heartbeat of the old
	// holder now names the new one.
	who := "other:4242:aaaa"
	if ok, _, err := tbl.acquireLease(context.Background(), "ns", who, tbl.clock()+LeaseSeconds); err != nil || !ok {
		t.Fatalf("a lapsed lease should be takable: ok=%v err=%v", ok, err)
	}
	err = w.Store.Renew()
	if err == nil {
		t.Fatal("Renew of a lost lease should fail")
	}
	if !strings.Contains(err.Error(), "ns") || !strings.Contains(err.Error(), who) {
		t.Errorf("the loss should name the backlog and the new holder, got %v", err)
	}
}

func TestState_DynamoBacklogRoundTripsInOrderThroughRows(t *testing.T) {
	w, _, _ := openTestState(t, "ns")
	if err := w.Backlog.PutAll(dynamoItems()); err != nil {
		t.Fatal(err)
	}
	items, err := w.Backlog.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].ID != "alpha" || items[1].ID != "beta" {
		t.Fatalf("the backlog lost its order: %+v", items)
	}
	if items[0].Model != "org/a" || len(items[0].Tags) != 1 || items[0].Tags[0] != "team=x" {
		t.Errorf("the first item lost its fields: %+v", items[0])
	}
	if items[1].Workflow != "design-build" || items[1].Priority != 3 {
		t.Errorf("the workflow item lost its fields: %+v", items[1])
	}
	// The backlog as loaded is the backlog unchanged: no spurious change.
	if changed, err := w.Backlog.Changed(); err != nil || changed {
		t.Errorf("an unchanged backlog reads as changed (changed=%v err=%v)", changed, err)
	}
	// A rewrite — the way an add rewrites the whole view — is a change.
	rewritten := append(dynamoItems(), fileItem{ID: "gamma", Prompt: "third", Dir: "./c"})
	if err := w.Backlog.PutAll(rewritten); err != nil {
		t.Fatal(err)
	}
	again, err := w.Backlog.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 3 || again[2].ID != "gamma" {
		t.Fatalf("the added item did not enter the backlog: %+v", again)
	}
	// And dropping the middle one takes it out of the backlog.
	if err := w.Backlog.PutAll([]fileItem{rewritten[0], rewritten[2]}); err != nil {
		t.Fatal(err)
	}
	gone, err := w.Backlog.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(gone) != 2 || gone[0].ID != "alpha" || gone[1].ID != "gamma" {
		t.Fatalf("the dropped item stands in the backlog: %+v", gone)
	}
}

func TestState_DynamoAbortsAskTakeAndChangeTheBacklogSees(t *testing.T) {
	w, _, _ := openTestState(t, "ns")
	if err := w.Backlog.PutAll(dynamoItems()); err != nil {
		t.Fatal(err)
	}
	if err := w.Backlog.AskAbort("alpha"); err != nil {
		t.Fatal(err)
	}
	pending, err := w.Backlog.PendingAborts()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0] != "alpha" {
		t.Fatalf("the ask did not stand: %v", pending)
	}
	if err := w.Backlog.TakeAbort("alpha"); err != nil {
		t.Fatal(err)
	}
	pending, err = w.Backlog.PendingAborts()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("the ask was not consumed: %v", pending)
	}
	// Taking an ask that stands nowhere is no fault.
	if err := w.Backlog.TakeAbort("never"); err != nil {
		t.Errorf("consuming an absent ask: %v", err)
	}
}

func TestState_DynamoRecordsRoundTripAndRecoveryOnOpen(t *testing.T) {
	tbl, _ := newMemTable(), newMemObjects()
	oldTable, oldObjects := newDynamoTable, newLogObjects
	newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
	newLogObjects = func(context.Context, string, string) (logObjectStore, error) { return newMemObjects(), nil }
	defer func() { newDynamoTable, newLogObjects = oldTable, oldObjects }()

	ns := "recover"
	// The prior run left: a plain item running under a session, and a
	// workflow item running a step.
	left := map[string]ItemState{
		"plain": {State: StateRunning, StartedAt: "2026-01-01T00:00:00Z", Session: "sess-abc"},
		"workflow": {State: StateRunning, StartedAt: "2026-01-01T00:00:00Z", Session: "sess-def", Step: "build", Steps: []StepState{
			{Name: "design", State: StepDone, EndedAt: "2026-01-01T00:01:00Z"},
			{Name: "build", State: StepRunning, StartedAt: "2026-01-01T00:02:00Z"},
		}},
	}
	for id, st := range left {
		doc, _ := json.Marshal(st)
		tbl.put(context.Background(), ns, dynamoRowState+id, map[string]types.AttributeValue{"id": sAttr(id), "doc": sAttr(string(doc))})
	}
	hc := FactoryConfig{State: &StateConfig{
		Store: StateDynamoDB, Table: "t", Namespace: ns, Scratch: t.TempDir(),
	}}
	w, err := OpenState(context.Background(), filepath.Join(t.TempDir(), "work.yaml"), hc)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Store.Close()

	records, err := w.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	plain := records["plain"]
	if plain.State != StateFailed {
		t.Errorf("the interrupted plain item: %s", plain.State)
	}
	if !strings.Contains(plain.Why, interruptedWhy) || !strings.Contains(plain.Why, "sess-abc") {
		t.Errorf("the recovery reason should name the interruption and the session, got %q", plain.Why)
	}
	// The house recovery semantics, shared with the file store: the
	// resumed record keeps its running top level — it is the interrupted
	// step, back to pending, that the next admission runs again — with
	// its completed step standing done.
	wf := records["workflow"]
	if wf.State != StateRunning || len(wf.Steps) != 2 || wf.Steps[0].State != StepDone || wf.Steps[1].State != StepPending {
		t.Errorf("the interrupted workflow item should resume at its step: %+v", wf)
	}
	if wf.Step != "build" || wf.Why != "" || wf.EndedAt != "" {
		t.Errorf("the resumed record should stand at its pending step with no failure: %+v", wf)
	}
	// The recovery noted the plain item's log — read through the store.
	log, ok, err := w.Store.ReadLog("plain")
	if err != nil || !ok {
		t.Fatalf("the recovery note: ok=%v err=%v", ok, err)
	}
	if !strings.Contains(log, "failed: ") || !strings.Contains(log, "sess-abc") {
		t.Errorf("the note should carry the recovery reason, got %q", log)
	}
}

func TestState_DynamoLogsMirrorOnSyncAndMaterialiseAcrossHosts(t *testing.T) {
	w, _, objects := openTestState(t, "ns")
	s := w.Store.(*dynamoStore)

	// The launcher writes its scratch; the state-change note goes through
	// the store; Sync pushes both to the mirror.
	if err := os.WriteFile(s.LogPath("alpha"), []byte("agent output"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendLog("alpha", []byte(noteLine("alpha", "done"))); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(); err != nil {
		t.Fatal(err)
	}
	mirrored, ok := objects.objs["alpha.log"]
	if !ok {
		t.Fatalf("the log did not mirror: %v", objects.objs)
	}
	if !strings.Contains(mirrored, "agent output") || !strings.Contains(mirrored, "done") {
		t.Errorf("the mirror lost the agent's own words or the note: %q", mirrored)
	}

	// Another host: a fresh scratch over the same table and bucket reads
	// the durable copy — and appends onto it, never over it.
	scratch2 := t.TempDir()
	s2 := &dynamoStore{w: s.w, scratch: scratch2, mirror: s.mirror, holder: s.holder, synced: map[string]string{}}
	got, ok, err := s2.ReadLog("alpha")
	if err != nil || !ok {
		t.Fatalf("the new host should read the mirrored log: ok=%v err=%v", ok, err)
	}
	if !strings.Contains(got, "agent output") {
		t.Errorf("the new host read %q", got)
	}
	if err := s2.AppendLog("alpha", []byte(noteLine("alpha", "retried, back in the backlog"))); err != nil {
		t.Fatal(err)
	}
	if err := s2.Sync(); err != nil {
		t.Fatal(err)
	}
	if again := objects.objs["alpha.log"]; !strings.Contains(again, "agent output") || !strings.Contains(again, "retried") {
		t.Errorf("the append overwrote the durable copy: %q", again)
	}

	// A remove takes the logs out of both halves.
	if err := s2.DeleteLogs("alpha"); err != nil {
		t.Fatal(err)
	}
	if _, ok := objects.objs["alpha.log"]; ok {
		t.Error("the mirror stands after DeleteLogs")
	}
	if _, err := os.Stat(s2.LogPath("alpha")); !os.IsNotExist(err) {
		t.Error("the scratch stands after DeleteLogs")
	}
}

func TestState_DynamoAbsentTableRefusesNamingTheFix(t *testing.T) {
	oldTable := newDynamoTable
	// The resolver's own refusal shape: the table it tried to reach,
	// named, with the reason.
	newDynamoTable = func(_ context.Context, table string) (dynamoTable, error) {
		return nil, fmt.Errorf("resolving the AWS configuration for the state table %s: no credentials answer", table)
	}
	defer func() { newDynamoTable = oldTable }()
	hc := FactoryConfig{State: &StateConfig{Store: StateDynamoDB, Table: "gone", Namespace: "ns"}}
	_, err := OpenState(context.Background(), filepath.Join(t.TempDir(), "work.yaml"), hc)
	if err == nil || !strings.Contains(err.Error(), "gone") {
		t.Errorf("the refusal should name the table, got %v", err)
	}
}

// A table that does not answer — absent, or refusing the identity — is
// refused at the data plane too, naming the shape it needs and the fix.
func TestState_TableThatDoesNotAnswerNamesTheShapeItNeeds(t *testing.T) {
	for _, code := range []string{"ResourceNotFoundException", "AccessDeniedException", "UnrecognizedClientException"} {
		err := errUnreachable("spinloop-state", &smithy.GenericAPIError{Code: code, Message: "nope"})
		msg := err.Error()
		if !strings.Contains(msg, "spinloop-state") || !strings.Contains(msg, "stand the table up first") {
			t.Errorf("%s: the refusal should name the table and the fix, got %v", code, err)
		}
	}
	// Any other fault is the table worked wrong, not missing: no boiler-
	// plate about standing it up, just the failure.
	err := errUnreachable("t", &smithy.GenericAPIError{Code: "ThrottlingException", Message: "slow down"})
	if strings.Contains(err.Error(), "stand the table up") {
		t.Errorf("a throttled call should not say the table is missing: %v", err)
	}
	if !strings.Contains(err.Error(), "working the state table t") {
		t.Errorf("the plain wrapping should name the table worked: %v", err)
	}
}

func TestState_SectionValidations(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "dynamodb without a table",
			yaml: "state:\n  store: dynamodb\n  namespace: ns\n",
			want: "state.table",
		},
		{
			name: "dynamodb without a namespace",
			yaml: "state:\n  store: dynamodb\n  table: t\n",
			want: "state.namespace",
		},
		{
			name: "an unknown store",
			yaml: "state:\n  store: couchbase\n",
			want: "state.store",
		},
		{
			name: "logs without a shared state",
			yaml: "state:\n  logs-bucket: b\n",
			want: "state.store: dynamodb",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "factory.yaml")
			if err := os.WriteFile(path, []byte(tc.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadFactoryConfig("", filepath.Join(dir, "work.yaml"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("want a refusal naming %s, got %v", tc.want, err)
			}
		})
	}
	// The whole section, well-formed, loads with its defaults resolved.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"),
		[]byte("state:\n  store: dynamodb\n  table: t\n  namespace: ns\n  logs-bucket: b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig("", filepath.Join(dir, "work.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if hc.State == nil || hc.State.LogPrefix() != DefaultLogPrefix {
		t.Errorf("the prefix default did not resolve: %+v", hc.State)
	}
}

// The scratch stands where the section left it, the step logs ride the
// mirror too, and a state with no bucket reads only its own scratch —
// the paths and fallbacks of the shared store, seen whole.
func TestState_DynamoScratchDefaultsAndStepLogsAcrossHosts(t *testing.T) {
	w, _, objects := openTestState(t, "ns/deep:test")
	s := w.Store.(*dynamoStore)

	// The namespace's separators become one safe directory name.
	if got := sanitizeNamespace("ns/deep:test"); got != "ns-deep-test" {
		t.Errorf("sanitizeNamespace: %q", got)
	}

	// A workflow item's step log mirrors under its id directory and is
	// read back through the store on a host that never held it.
	stepPath := s.StepLogPath("beta", "build")
	if err := os.MkdirAll(filepath.Dir(stepPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stepPath, []byte("step output"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(); err != nil {
		t.Fatal(err)
	}
	if _, ok := objects.objs["beta/build.log"]; !ok {
		t.Fatalf("the step log did not mirror: %v", objects.objs)
	}
	s2 := &dynamoStore{w: s.w, scratch: t.TempDir(), mirror: s.mirror, holder: s.holder, synced: map[string]string{}}
	got, ok, err := s2.ReadStepLog("beta", "build")
	if err != nil || !ok || got != "step output" {
		t.Errorf("the new host read the step log as %q, ok=%v, %v", got, ok, err)
	}
	// A log standing nowhere reads absent without a fault.
	if _, ok, err := s2.ReadStepLog("beta", "never"); err != nil || ok {
		t.Errorf("an absent step log: ok=%v err=%v", ok, err)
	}

	// A state with no bucket: the scratch is all there is, and a log
	// it never held reads absent, not wrong.
	oldTable := newDynamoTable
	tbl := newMemTable()
	newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
	defer func() { newDynamoTable = oldTable }()
	hc := FactoryConfig{State: &StateConfig{
		Store: StateDynamoDB, Table: "t", Namespace: "plain",
	}}
	w2, err := OpenState(context.Background(), filepath.Join(t.TempDir(), "work.yaml"), hc)
	if err != nil {
		t.Fatal(err)
	}
	defer w2.Store.Close()
	// No scratch named: the namespace's own directory under the default
	// root, created on the open.
	wantScratch := filepath.Join(os.TempDir(), "spinloop-factory", "plain")
	if got := w2.Store.(*dynamoStore).scratch; got != wantScratch {
		t.Errorf("the default scratch: got %q, want %q", got, wantScratch)
	}
	defer os.RemoveAll(wantScratch)
	if w2.LogsMirror != "" {
		t.Errorf("a state without a bucket claims a mirror: %q", w2.LogsMirror)
	}
	if got, ok, err := w2.Store.ReadLog("nothing"); err != nil || ok || got != "" {
		t.Errorf("no mirror, no log: %q ok=%v err=%v", got, ok, err)
	}
	// AppendLog onto a log this host never held still lands, and only
	// this host ever sees it.
	if err := w2.Store.AppendLog("late", []byte("here only")); err != nil {
		t.Fatal(err)
	}
	if err := w2.Store.Sync(); err != nil {
		t.Fatal(err) // no mirror, no work, no fault
	}
	if got, ok, _ := w2.Store.ReadLog("late"); !ok || got != "here only" {
		t.Errorf("the scratch log: %q ok=%v", got, ok)
	}
}

func TestState_FileBacklogChangedAndAbortsRideTheItemsFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "work.yaml")
	if err := os.WriteFile(path, []byte("- id: a\n  prompt: do\n  dir: .\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := &fileBacklog{path: path}
	if _, err := b.Load(); err != nil {
		t.Fatal(err)
	}
	if changed, err := b.Changed(); err != nil || changed {
		t.Errorf("an unchanged file reads as changed (changed=%v err=%v)", changed, err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(path, []byte("- id: a\n  prompt: do\n  dir: .\n- id: b\n  prompt: more\n  dir: .\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := b.Changed(); err != nil || !changed {
		t.Errorf("a grown file reads as unchanged (changed=%v err=%v)", changed, err)
	}
	items, err := b.Load()
	if err != nil || len(items) != 2 {
		t.Fatalf("the re-read lost the added item: %d items, %v", len(items), err)
	}
	// The abort ask rides the markers beside the file, as it always did.
	if err := b.AskAbort("a"); err != nil {
		t.Fatal(err)
	}
	pending, err := b.PendingAborts()
	if err != nil || len(pending) != 1 || pending[0] != "a" {
		t.Fatalf("the ask: %v, %v", pending, err)
	}
	if err := b.TakeAbort("a"); err != nil {
		t.Fatal(err)
	}
	if pending, _ := b.PendingAborts(); len(pending) != 0 {
		t.Fatalf("the ask was not consumed: %v", pending)
	}
}

// TestLeaseWritesSpeakWhatTheySend takes the real table's lease writes
// through a stand-in endpoint that reads the JSON the way DynamoDB does.
// DynamoDB faults an ExpressionAttributeValues key or
// ExpressionAttributeNames alias the expressions never mention, and faults
// silently wrong renewals at the wire rather than the map — the two
// mistakes an in-memory double cannot see, and the two a stale emulator
// or CI is the only other witness of. So: every part of a lease write must
// appear in its condition or its update; the epoch rides the acquisition
// alone; and a renewal bounds itself to its term.
func TestLeaseWritesSpeakWhatTheySend(t *testing.T) {
	var mu sync.Mutex
	var last map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("a lease write is not JSON: %v", err)
		}
		mu.Lock()
		last = body
		mu.Unlock()
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()

	tbl := &awsTable{table: "t", client: dynamodb.NewFromConfig(aws.Config{
		Region:      "us-east-1",
		Credentials: credentials.StaticCredentialsProvider{Value: aws.Credentials{AccessKeyID: "t", SecretAccessKey: "t"}},
	}, func(o *dynamodb.Options) { o.BaseEndpoint = aws.String(srv.URL) })}

	speak := func(what string) map[string]any {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if last == nil {
			t.Fatalf("%s sent nothing", what)
		}
		expr, _ := last["ConditionExpression"].(string)
		if set, ok := last["UpdateExpression"].(string); ok {
			expr += " " + set
		}
		if values, ok := last["ExpressionAttributeValues"].(map[string]any); ok {
			for k := range values {
				if !strings.Contains(expr, k) {
					t.Errorf("%s sends value %s it never speaks in its expressions: %q", what, k, expr)
				}
			}
		}
		if names, ok := last["ExpressionAttributeNames"].(map[string]any); ok {
			for k := range names {
				if !strings.Contains(expr, k) {
					t.Errorf("%s sends alias %s it never speaks in its expressions: %q", what, k, expr)
				}
			}
		}
		out := last
		last = nil
		return out
	}

	ctx := context.Background()
	if ok, who, err := tbl.acquireLease(ctx, "ns", "h1", 2_000_000_000); !ok || err != nil || who != "" {
		t.Fatalf("acquire: ok=%v who=%q err=%v", ok, who, err)
	}
	acquired := speak("acquire")
	if !strings.Contains(acquired["UpdateExpression"].(string), "#e") {
		t.Error("acquisition does not bump the epoch")
	}
	if ok, who, err := tbl.renewLease(ctx, "ns", "h1", 2_000_000_001); !ok || err != nil || who != "" {
		t.Fatalf("renew: ok=%v who=%q err=%v", ok, who, err)
	}
	renewed := speak("renew")
	if strings.Contains(renewed["UpdateExpression"].(string), "#e") {
		t.Error("a renewal bumps the epoch — it must look like a heartbeat, not a new hold")
	}
	if cond, _ := renewed["ConditionExpression"].(string); !strings.Contains(cond, "#x >= :now") {
		t.Errorf("a renewal does not bound itself to its term: %q", cond)
	}
}

// DynamoDB rejects expression values that no condition mentions. Exercise the
// exact abort-marker and item-row guards through the real AWS serializer so a
// stale :id entry cannot hide behind an in-memory table double.
func TestDurableExactConditionsDoNotSendUnusedIDValue(t *testing.T) {
	var request map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decoding transaction: %v", err)
		}
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()
	tbl := &awsTable{table: "t", client: dynamodb.NewFromConfig(aws.Config{
		Region:      "us-east-1",
		Credentials: credentials.StaticCredentialsProvider{Value: aws.Credentials{AccessKeyID: "t", SecretAccessKey: "t"}},
	}, func(o *dynamodb.Options) { o.BaseEndpoint = aws.String(srv.URL) })}
	abortRow := map[string]types.AttributeValue{
		"id": sAttr("a"), "attemptId": sAttr("att_a"), "targetAttemptId": sAttr("att_a"),
		"claimId": sAttr("claim_a"), "requestedAt": sAttr("2026-01-01T00:00:00Z"),
	}
	stateRow := map[string]types.AttributeValue{
		"id": sAttr("a"), "updatedAt": sAttr("2026-01-01T00:00:00Z"),
		"attemptId": sAttr("att_a"), "claimId": sAttr("claim_a"),
	}
	condition, names, values := stateRowExactCondition(stateRow, "", "")
	emptyCondition, emptyNames, emptyValues := stateRowExactCondition(map[string]types.AttributeValue{"id": sAttr("empty")}, "", "")
	writes := []durableWrite{
		exactAbortMarkerGuard(abortRow),
		{kind: "item#a", delete: true, condition: condition, names: names, values: values},
		{kind: "item#empty", delete: true, condition: emptyCondition, names: emptyNames, values: emptyValues},
	}
	if err := tbl.transact(context.Background(), "ns", writes); err != nil {
		t.Fatal(err)
	}
	items, ok := request["TransactItems"].([]any)
	if !ok || len(items) != 3 {
		t.Fatalf("transaction items = %#v", request["TransactItems"])
	}
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("transaction item has type %T", raw)
		}
		for _, actionName := range []string{"Put", "Delete", "ConditionCheck"} {
			action, ok := item[actionName].(map[string]any)
			if !ok {
				continue
			}
			expression, _ := action["ConditionExpression"].(string)
			values, _ := action["ExpressionAttributeValues"].(map[string]any)
			if values != nil && len(values) == 0 {
				t.Errorf("%s sent an empty ExpressionAttributeValues map", actionName)
			}
			for name := range values {
				if !strings.Contains(expression, name) {
					t.Errorf("%s sends unused value %s in condition %q", actionName, name, expression)
				}
			}
		}
	}
}
