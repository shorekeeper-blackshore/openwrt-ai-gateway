package gateway

import (
	"testing"

	"aigateway/internal/config"
)

func TestConcurrencyLimitChangesLive(t *testing.T) {
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := New(store, nil)
	setLimit := func(limit int) {
		t.Helper()
		if err := store.Update(func(d *config.Data) error {
			d.MaxConcurrentRequests = limit
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for range 8 {
		if !h.acquireSlot() {
			t.Fatal("default limit rejected one of the first eight requests")
		}
	}
	if h.acquireSlot() {
		t.Fatal("default limit admitted a ninth request")
	}
	setLimit(0)
	for range 32 {
		if !h.acquireSlot() {
			t.Fatal("unlimited mode rejected a request")
		}
	}
	reopened, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.MaxConcurrentRequests() != 0 {
		t.Fatal("unlimited setting did not persist")
	}
	setLimit(2)
	if h.acquireSlot() {
		t.Fatal("lowering the limit lost track of active requests")
	}
	for range 39 {
		h.releaseSlot()
	}
	if !h.acquireSlot() || h.acquireSlot() {
		t.Fatal("new limit did not apply after requests drained")
	}
	setLimit(1000000)
	if !h.acquireSlot() {
		t.Fatal("raising the limit did not take effect")
	}
}
