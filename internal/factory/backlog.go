// The state: where the work itself lives. The backlog, the records,
// the abort asks, the kept logs, and the hold that keeps a second factory
// off them. The file state stands beside the items file, as the factory
// has always worked it; the shared state stands in one namespace of one
// DynamoDB table with its logs mirrored to S3, so a process can die and
// another — on any machine that can reach the table — picks the work up
// with the same eyes. The run and the work list API move through these
// seams, so no backend is a path and no path pretends to be shared.
package factory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"gopkg.in/yaml.v3"
)

// Backlog is the set of items the run works, in order. The file
// implementation is the items file itself; the shared implementation is a
// namespace's item rows in one DynamoDB table. PutAll is the write the run
// already made — the whole-view rewrite behind an add, a priority change,
// and a remove — so every implementation carries the same call, and the
// lease's single writer is what keeps the rewrite safe, not the file.
// AttemptAbortMarker identifies the exact abort request, not just its item.
// TargetAttemptID and ClaimID are required for attempt-aware expiry stops;
// ControlAttemptID and RequestedAt preserve the marker's generation identity.
type AttemptAbortMarker struct {
	ItemID           string
	ControlAttemptID string
	TargetAttemptID  string
	ClaimID          string
	RequestedAt      string
}

// AttemptAbortBacklog is implemented by durable backlogs that can preserve
// marker identity across a stop and a later replacement request. Existing
// Backlog implementations retain their legacy item-only contract.
type AttemptAbortBacklog interface {
	PendingAbortMarkers() ([]AttemptAbortMarker, error)
	AskAbortMarker(AttemptAbortMarker) error
	TakeAbortMarker(AttemptAbortMarker) error
}

type Backlog interface {
	// Load reads the backlog in order, validating the way the run's
	// re-read validates.
	Load() ([]Item, error)
	// Changed reports whether the backlog differs from the Load before
	// it: the file's mtime and size, the table's row stamps. A changed
	// backlog has not been Loaded since; the run's pass re-reads on the
	// call that says so.
	Changed() (bool, error)
	// PutAll writes the backlog whole: the order it is given is the order
	// it stands, and an id not in the list is gone from the backlog.
	PutAll(items []fileItem) error
	// PendingAborts is the ids with an abort ask standing, an absent
	// store of asks being none.
	PendingAborts() ([]string, error)
	// AskAbort leaves an ask for the run to take up. An ask already
	// standing is no fault: the ask is in, and the run takes it up once.
	AskAbort(id string) error
	// TakeAbort consumes the ask for an id. Absent is no fault.
	TakeAbort(id string) error
}

// fileBacklog is the items file: the backlog the factory has always
// worked, with the abort markers beside it.
type fileBacklog struct {
	path            string
	defaultWorkflow string
	lastMod         time.Time
	lastSize        int64
}

func (b *fileBacklog) DefaultWorkflow() string { return b.defaultWorkflow }

func (b *fileBacklog) Load() ([]Item, error) {
	items, err := LoadItemsWithWorkflowDefault(b.path, b.defaultWorkflow)
	if err != nil {
		return nil, err
	}
	if fi, statErr := os.Stat(b.path); statErr == nil {
		b.lastMod, b.lastSize = fi.ModTime(), fi.Size()
	}
	return items, nil
}

func (b *fileBacklog) Changed() (bool, error) {
	fi, err := os.Stat(b.path)
	if err != nil {
		return false, fmt.Errorf("reading the work items file: %v", err)
	}
	return !fi.ModTime().Equal(b.lastMod) || fi.Size() != b.lastSize, nil
}

func (b *fileBacklog) PutAll(items []fileItem) error {
	return writeItemsFile(b.path, items)
}

func (b *fileBacklog) PendingAborts() ([]string, error) { return AbortsPending(b.path) }

func (b *fileBacklog) AskAbort(id string) error { return RequestAbort(b.path, id) }

func (b *fileBacklog) TakeAbort(id string) error {
	if err := os.Remove(filepath.Join(abortsDirFor(b.path), id)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// marshalFiles renders the backlog in its file form so ParseItems can
// validate it: the same grammar rules govern the backlog wherever it
// stands, the table's rows and the file alike.
func marshalFiles(files []fileItem) []byte {
	data, err := yaml.Marshal(files)
	if err != nil {
		return nil
	}
	return data
}

// LeaseSeconds is how long the shared state's lease stands between
// heartbeats: three times the run's tick with room for one slow pass, so a
// wedged factory stops holding the work long before an operator notices,
// and a live one never loses it.
const LeaseSeconds = 30

// OpenedState is a state opened for a run: the backlog the run works,
// the store it keeps its records and logs in, and the one line that says
// where the work stands — for the startup banner, so a restart says its
// ground before it works.
type OpenedState struct {
	Backlog Backlog
	Store   Store
	// Addr names where the work stands: the items file for the file
	// state, `dynamodb://<table>/<namespace>` for the shared one.
	Addr string
	// LogsMirror names where the kept logs mirror, empty where they stand
	// only with the state.
	LogsMirror string
}

// OpenState opens the state factory.yaml names — the file state
// beside itemsPath where the section is absent, the shared state where
// it sets the table. Opening is the verify: the shared lease is acquired
// here, so a table that cannot be reached or a backlog another factory
// holds fails the startup naming the fix, and the factory creates nothing
// — no table, no bucket. The AWS probes come last, after every local
// refusal has spoken, the way the workspace store's do.
func OpenState(ctx context.Context, itemsPath string, hc FactoryConfig) (*OpenedState, error) {
	cfg := hc.State
	if cfg.StoreName() == StateFile {
		backlog := &fileBacklog{path: itemsPath, defaultWorkflow: hc.DefaultWorkflow()}
		store, err := OpenStore(itemsPath)
		if err != nil {
			return nil, err
		}
		return &OpenedState{Backlog: backlog, Store: store, Addr: itemsPath}, nil
	}
	return openDynamoState(withAWSRegion(ctx, cfg.Region), itemsPath, cfg, hc.DefaultWorkflow())
}

// sortItemsByPos orders rows by their position column, stable by id where
// the positions tie — the order the shared backlog stands in the file's
// places.
func sortItemsByPos[T any](rows []T, pos func(T) int64, id func(T) string) {
	sort.SliceStable(rows, func(i, j int) bool {
		pi, pj := pos(rows[i]), pos(rows[j])
		if pi != pj {
			return pi < pj
		}
		return id(rows[i]) < id(rows[j])
	})
}
