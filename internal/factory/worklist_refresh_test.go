package factory

import "testing"

// gatedRefreshBacklog pauses a refresh after Load has read the backlog. The
// gate is armed only after NewWorkList's initial load, so the test can overlap
// an API mutation with that refresh deterministically.
type gatedRefreshBacklog struct {
	Backlog
	loadStarted chan struct{}
	releaseLoad chan struct{}
	gate        bool
}

func (b *gatedRefreshBacklog) Load() ([]Item, error) {
	items, err := b.Backlog.Load()
	if b.gate {
		close(b.loadStarted)
		<-b.releaseLoad
	}
	return items, err
}

func (b *gatedRefreshBacklog) Changed() (bool, error) { return true, nil }

func TestWorkListRefreshItemsDoesNotOverwriteConcurrentAdd(t *testing.T) {
	dir := t.TempDir()
	path := writeItems(t, itemsFile(itemSpec{id: "a", dir: dir}))
	backlog := &gatedRefreshBacklog{
		Backlog:     &fileBacklog{path: path},
		loadStarted: make(chan struct{}),
		releaseLoad: make(chan struct{}),
	}
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	wl, err := NewWorkList(backlog, store, nil, "http://gateway:4000", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wl.Close()
	backlog.gate = true

	refreshDone := make(chan error, 1)
	go func() {
		refreshDone <- wl.refreshItems()
	}()
	<-backlog.loadStarted

	// If the refresh has not taken the work-list lock, finish Add before
	// releasing its stale read. With the fix, Add waits for the refresh and
	// then publishes its new item; without the fix, the stale refresh wins.
	addDone := make(chan error, 1)
	item := Item{ID: "b", Instructions: "do b", Dir: dir, Model: "org/m"}
	if wl.mu.TryLock() {
		wl.mu.Unlock()
		addDone <- wl.Add(item)
		close(backlog.releaseLoad)
	} else {
		go func() {
			addDone <- wl.Add(item)
		}()
		close(backlog.releaseLoad)
	}

	refreshErr := <-refreshDone
	addErr := <-addDone
	if refreshErr != nil {
		t.Fatalf("the refresh fails: %v", refreshErr)
	}
	if addErr != nil {
		t.Fatalf("the concurrent add fails: %v", addErr)
	}

	found := false
	for _, view := range wl.List() {
		if view.ID == item.ID {
			found = true
		}
	}
	if !found {
		t.Error("the work list lost the item added during a refresh")
	}
	items, err := LoadItems(path)
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, item := range items {
		if item.ID == "b" {
			found = true
		}
	}
	if !found {
		t.Error("the items file lost the item added during a refresh")
	}
}
