package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	acquire := func() bool {
		admitted, _ := h.acquireSlot(true)
		return admitted
	}
	for range 16 {
		if !acquire() {
			t.Fatal("default limit rejected one of the first 16 requests")
		}
	}
	if acquire() {
		t.Fatal("default limit admitted a 17th request")
	}
	setLimit(0)
	for range 32 {
		if !acquire() {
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
	if acquire() {
		t.Fatal("lowering the limit lost track of active requests")
	}
	for range 47 {
		h.releaseSlot()
	}
	if !acquire() || acquire() {
		t.Fatal("new limit did not apply after requests drained")
	}
	setLimit(1000000)
	if !acquire() {
		t.Fatal("raising the limit did not take effect")
	}
}

func TestConcurrencyRejectionDetailsResetEachWindow(t *testing.T) {
	var rejections concurrencyRejections
	now := time.Now()
	for i := range 10 {
		if got := rejections.sample(now); got != (i < concurrencyDetailsPerSecond) {
			t.Fatalf("rejection %d: log detail = %v", i+1, got)
		}
	}
	if !rejections.sample(now.Add(time.Second)) || rejections.rejected != 11 || rejections.suppressed != 6 {
		t.Fatalf("unexpected counters after new window: %+v", rejections)
	}
}

func TestConcurrencyRejectionReturns429WithSampledDetails(t *testing.T) {
	const token = "sk-test-concurrency"
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(d *config.Data) error {
		d.MaxConcurrentRequests = 1
		d.Keys = []config.Key{{ID: "key", Name: "Key", Digest: config.Digest(token), Enabled: true, AllModels: true}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var records []Record
	h := New(store, func(r Record) error { records = append(records, r); return nil })
	if admitted, _ := h.acquireSlot(true); !admitted {
		t.Fatal("could not occupy the only slot")
	}
	defer h.releaseSlot()
	// Keep this test within one detail window even on a heavily loaded host.
	h.concurrencyRejections.windowStart = time.Now().Add(time.Hour)
	for range 12 {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{}`))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "Too many concurrent gateway requests") || w.Header().Get("X-Request-ID") == "" {
			t.Fatalf("unexpected response: %d %s", w.Code, w.Body)
		}
	}
	if len(records) != concurrencyDetailsPerSecond {
		t.Fatalf("recorded %d detailed rejections, want %d", len(records), concurrencyDetailsPerSecond)
	}
	for _, r := range records {
		if r.Status != http.StatusTooManyRequests || r.UpstreamFailure == nil || r.UpstreamFailure.Stage != "concurrency" {
			t.Fatalf("unexpected detail: %+v", r)
		}
	}
	if got := h.ConcurrencyStats(); got.InFlight != 1 || got.RejectedTotal != 12 || got.SuppressedDetail != 8 {
		t.Fatalf("unexpected live stats: %+v", got)
	}
}
