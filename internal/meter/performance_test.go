package meter

import (
	"encoding/json"
	"math"
	"path/filepath"
	"testing"
	"time"
)

func TestLedgerPerformanceSamples(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	ledger, err := OpenLedger(path, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()

	if got := ledger.Performance(); got != (PerformanceStats{}) {
		t.Fatalf("initial performance = %+v", got)
	}
	settle, err := ledger.ReserveQuota("key", 10, 8)
	if err != nil || settle == nil {
		t.Fatalf("expected quota reservation, err = %v", err)
	}
	if denied, err := ledger.ReserveQuota("key", 10, 3); err != nil || denied != nil {
		t.Fatalf("expected outstanding quota to reject the second reservation, err = %v", err)
	}
	entry := Entry{KeyID: "key", UsageKnown: true, TotalTokens: 4}
	if err := settle(entry, nil); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Add(entry); err != nil {
		t.Fatal(err)
	}
	if got := ledger.Performance(); got.QuotaLockWait.Count != 2 || got.RequestWriteTransaction.Count != 2 {
		t.Fatalf("expected two quota waits and two committed request writes, got %+v", got)
	}

	// Rejection before db.Update is not a transaction attempt.
	if err := ledger.Add(Entry{TotalTokens: -1}); err == nil {
		t.Fatal("expected a negative token count to be rejected")
	}
	if got := ledger.Performance().RequestWriteTransaction.Count; got != 2 {
		t.Fatalf("transactions after validation error = %d, want 2", got)
	}

	// JSON encoding fails inside db.Update and the attempted transaction rolls back.
	ratio := math.NaN()
	entry.ReasoningRatio = &ratio
	if err := ledger.Add(entry); err == nil {
		t.Fatal("expected the NaN encoding error to roll back the write")
	}
	if got := ledger.Performance().RequestWriteTransaction.Count; got != 3 {
		t.Fatalf("transactions after rollback = %d, want 3", got)
	}
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenLedger(path, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := reopened.Performance(); got != (PerformanceStats{}) {
		t.Fatalf("performance should not persist, got %+v", got)
	}
	if got, err := reopened.LifetimeTokens("key"); err != nil || got != 8 {
		t.Fatalf("persisted lifetime tokens = %d, %v; want 8, nil", got, err)
	}
}

func TestLedgerPerformanceDoesNotWaitForLedgerLock(t *testing.T) {
	var ledger Ledger
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	ledger.perf.recordQuotaLockWait(4 * time.Nanosecond)
	ledger.perf.recordQuotaLockWait(7 * time.Nanosecond)
	ledger.perf.recordRequestWriteTransaction(10 * time.Nanosecond)
	ledger.perf.recordRequestWriteTransaction(3 * time.Nanosecond)

	result := make(chan PerformanceStats, 1)
	go func() { result <- ledger.Performance() }()
	select {
	case got := <-result:
		want := PerformanceStats{
			QuotaLockWait:           DurationStats{Count: 2, TotalNS: 11, MaxNS: 7},
			RequestWriteTransaction: DurationStats{Count: 2, TotalNS: 13, MaxNS: 10},
		}
		if got != want {
			t.Fatalf("performance = %+v, want %+v", got, want)
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		const wantJSON = `{"quota_lock_wait":{"count":2,"total_ns":11,"max_ns":7},"request_write_transaction":{"count":2,"total_ns":13,"max_ns":10}}`
		if string(raw) != wantJSON {
			t.Fatalf("performance JSON = %s, want %s", raw, wantJSON)
		}
	case <-time.After(time.Second):
		t.Fatal("Performance blocked while ledger.mu was held")
	}
}
