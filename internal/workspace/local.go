package workspace

import (
	"context"
	"os"
	"path/filepath"
)

// LocalStore keeps the item's durable workspace in a `workspace-store`
// subdirectory of the item's own directory on the factory host, and
// moves it to and from the scratch with host file copies. A marker file
// stands in the store once a sync has ever completed: a directory with
// no marker was never the item's durable workspace — it is an operator's
// or an earlier build's, and the store refuses to treat it as state.
type LocalStore struct{}

// localStoreDir is where the local store lives for one item's directory.
func localStoreDir(s Scope) string {
	return filepath.Join(s.Dir, "workspace-store")
}

// localMarker is the file that says a local store has been synced once.
const localMarker = ".spinloop-synced"

func localMarkerPath(s Scope) string {
	return filepath.Join(localStoreDir(s), localMarker)
}

// HasSnapshot reports whether a sync has ever completed into the local
// store.
func (*LocalStore) HasSnapshot(_ context.Context, s Scope) (bool, error) {
	_, err := os.Stat(localMarkerPath(s))
	switch {
	case err == nil:
		return true, nil
	case os.IsNotExist(err):
		return false, nil
	default:
		return false, err
	}
}

// MirrorIn replaces the scratch with an exact copy of the store — an
// empty scratch where the store holds no snapshot.
func (*LocalStore) MirrorIn(_ context.Context, s Scope, scratch string) (int64, error) {
	store := localStoreDir(s)
	if _, err := os.Stat(localMarkerPath(s)); err != nil {
		if err := os.RemoveAll(scratch); err != nil {
			return 0, err
		}
		return 0, os.MkdirAll(scratch, 0o755)
	}
	total, err := copyTree(store, scratch)
	if err != nil {
		return 0, err
	}
	return total, os.Remove(filepath.Join(scratch, localMarker))
}

// SyncBack replaces the store with an exact copy of the scratch, marker
// included: deletions propagate, and the marker is written last, so an
// interrupted sync leaves the previous snapshot standing — and standing
// with its marker, because the copy completes before the rename.
func (*LocalStore) SyncBack(_ context.Context, s Scope, scratch string) (int64, error) {
	total, err := copyTree(scratch, localStoreDir(s))
	if err != nil {
		return 0, err
	}
	f, err := os.OpenFile(localMarkerPath(s), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	return total, nil
}

// RetireStore moves a pre-existing, never-synced store directory aside —
// the same relocation the scratch gets, so an operator's directory is
// never deleted but never silently inherited either. aside moves one
// directory out of the item's directory and is told its name; ok says it
// moved something.
func RetireStore(s Scope, aside func(from, name string) error) (bool, error) {
	store := localStoreDir(s)
	if _, err := os.Stat(localMarkerPath(s)); err == nil {
		return false, nil // a real snapshot: nothing to retire
	}
	entries, err := os.ReadDir(store)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if len(entries) == 0 {
		return false, nil
	}
	if err := aside(store, "workspace-store"); err != nil {
		return false, err
	}
	return true, nil
}
