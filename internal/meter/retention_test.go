package meter

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestRollingRetentionPrunesChronologicalOrderAndSkipsOversizedRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	l, err := OpenLedger(path, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	if err := l.SetPolicy(Policy{MaxBytes: 4096}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second).Add(123 * time.Millisecond)
	add := func(stamp time.Time, model string) {
		t.Helper()
		if err := l.Add(Entry{Time: stamp, KeyID: "key", Model: model, TotalTokens: 1, UsageKnown: true}); err != nil {
			t.Fatal(err)
		}
	}
	bytes := func() int64 {
		t.Helper()
		got, err := l.LogBytes()
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	assertRows := func(ids ...uint64) {
		t.Helper()
		rows, err := l.QueryLogs("", 0, 100)
		if err != nil || len(rows) != len(ids) {
			t.Fatalf("query rows = %+v, %v; want IDs %v", rows, err, ids)
		}
		for i, want := range ids {
			if rows[i].ID != want {
				t.Fatalf("row %d ID = %d; want %d", i, rows[i].ID, want)
			}
		}
	}
	add(now, "normal")
	budget := 2 * bytes()
	add(now.AddDate(0, 0, -90), "normal")
	assertRows(2, 1) // Age pruning is disabled.
	if err := l.SetPolicy(Policy{MaxBytes: budget}); err != nil {
		t.Fatal(err)
	}
	add(now, "normal")
	assertRows(3, 1) // An out-of-order row was oldest by time, regardless of ID.
	add(now, "normal")
	assertRows(4, 3) // Tied timestamps evict the smallest ID first.
	add(now, strings.Repeat("x", int(budget)))
	assertRows(4, 3) // An oversized row must not displace the others.
	if got := bytes(); got != budget {
		t.Fatalf("log bytes=%d; want %d", got, budget)
	}
	if n, err := l.LifetimeTokens("key"); err != nil || n != 5 {
		t.Fatalf("lifetime tokens=%d, %v; want 5", n, err)
	}

	// Reopening a pre-index ledger must recreate the index from retained rows.
	if err := l.db.Update(func(tx *bolt.Tx) error { return tx.DeleteBucket(ledgerLogOrder) }); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l, err = OpenLedger(path, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SetPolicy(Policy{MaxBytes: budget / 2}); err != nil {
		t.Fatal(err)
	}
	assertRows(4)
	if n, err := l.ClearLogs(now); err != nil || n != 0 {
		t.Fatalf("clear before exact timestamp=%d, %v; want 0", n, err)
	}
	if n, err := l.ClearLogs(now.Add(time.Nanosecond)); err != nil || n != 1 || bytes() != 0 {
		t.Fatalf("clear after timestamp=%d, %v; want 1 and zero log bytes", n, err)
	}
}

func TestRollingRetentionAcrossIndexPages(t *testing.T) {
	l, err := OpenLedger(filepath.Join(t.TempDir(), "usage.db"), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.SetPolicy(Policy{MaxBytes: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for i := 0; i < 500; i++ {
		if err := l.Add(Entry{Time: now.Add(time.Duration(i-499) * time.Hour), KeyID: "key"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.SetPolicy(Policy{MaxBytes: 1 << 20, MaxAge: 24 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	if err := l.Add(Entry{Time: now.Add(-25 * time.Hour), KeyID: "key"}); err != nil {
		t.Fatal(err)
	}
	rows, err := l.QueryLogs("", 0, 100)
	if err != nil || len(rows) != 24 || rows[0].ID != 500 || rows[23].ID != 477 {
		t.Fatalf("age pruning returned %d rows, %v; want IDs 500 through 477", len(rows), err)
	}
}
