package meter

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestLedgerRetentionAndPersistence(t *testing.T) {
	now := time.Now()
	path := filepath.Join(t.TempDir(), "usage.db")
	ledger, err := OpenLedger(path, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	for _, offset := range []time.Duration{72 * time.Hour, 48 * time.Hour, 0} {
		for i := 0; i < 3; i++ {
			err = ledger.Add(Entry{Time: now.Add(-offset), IP: "192.0.2.7", KeyID: "test", KeyName: "demo", Protocol: "chat", Model: "public", Status: 200, InputTokens: 3, OutputTokens: 2, TotalTokens: 5, UsageKnown: true})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if err = ledger.SetPolicy(Policy{MaxAge: 60 * time.Hour, MaxBytes: 200, ProtectRecent: time.Hour}); err != nil {
		t.Fatal(err)
	}
	rows, err := ledger.QueryLogs("test", 0, 2)
	if err != nil || len(rows) != 2 || rows[0].ID != 9 || rows[1].ID != 8 {
		t.Fatalf("first page %+v, %v", rows, err)
	}
	rows, err = ledger.QueryLogs("test", 8, 2)
	if err != nil || len(rows) != 1 || rows[0].ID != 7 {
		t.Fatalf("second page %+v, %v", rows, err)
	}
	if n, e := ledger.ClearLogs(time.Time{}); e != nil || n != 3 {
		t.Fatalf("clear %d, %v", n, e)
	}
	if err = ledger.Close(); err != nil {
		t.Fatal(err)
	}
	ledger, err = OpenLedger(path, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	var requests uint64
	var tokens int64
	for _, a := range ledger.QueryUsage(now.Add(-96*time.Hour), now) {
		requests += a.Requests
		tokens += a.TotalTokens
	}
	if requests != 9 || tokens != 45 {
		t.Fatalf("aggregate after clear and reopen %d / %d", requests, tokens)
	}
	rows, err = ledger.QueryLogs("", 0, 20)
	if err != nil || len(rows) != 0 {
		t.Fatalf("logs after clear and reopen %+v, %v", rows, err)
	}
}

func TestModelUsageAndClearPreserveLogsAndLifetime(t *testing.T) {
	ledger, err := OpenLedger(filepath.Join(t.TempDir(), "usage.db"), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	now := time.Now().UTC()
	for _, e := range []Entry{
		{Time: now, KeyID: "k", KeyName: "current", Model: "m1", InputTokens: 2, TotalTokens: 2, UsageKnown: true},
		{Time: now, KeyID: "k", KeyName: "current", Model: "m2", OutputTokens: 3, TotalTokens: 3, UsageKnown: true},
	} {
		if err := ledger.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	totals, models := ledger.QueryUsageWithModels(now, now)
	if len(totals) != 1 || totals[0].TotalTokens != 5 || totals[0].KeyName != "current" || len(models) != 2 {
		t.Fatalf("snapshot totals=%+v models=%+v", totals, models)
	}
	if err := ledger.SeedKeyNames(map[string]string{"k": "replacement"}); err != nil {
		t.Fatal(err)
	}
	if got := ledger.QueryUsage(now, now)[0].KeyName; got != "current" {
		t.Fatalf("seed overwrote known name: %q", got)
	}
	if n, err := ledger.ClearUsage(); err != nil || n != 3 {
		t.Fatalf("ClearUsage=%d,%v", n, err)
	}
	if len(ledger.QueryUsage(now, now)) != 0 {
		t.Fatal("usage remains after clear")
	}
	logs, err := ledger.QueryLogs("", 0, 10)
	if err != nil || len(logs) != 2 {
		t.Fatalf("logs lost by usage clear: %d %v", len(logs), err)
	}
	if got, err := ledger.LifetimeTokens("k"); err != nil || got != 5 {
		t.Fatalf("lifetime after usage clear=%d,%v", got, err)
	}
}

func TestLedgerLifetimeTokensMigrationAndRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	now := time.Now()
	old := now.AddDate(0, 0, -ledgerHistoryDays-2)
	legacy, err := bolt.Open(path, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = legacy.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucket(ledgerAggregates)
		if err != nil {
			return err
		}
		for _, daily := range []Aggregate{
			{Date: old.UTC().Format(time.DateOnly), KeyID: "key", TotalTokens: 20, UnknownUsage: 1},
			{Date: now.UTC().Format(time.DateOnly), KeyID: "key", TotalTokens: 30},
			{Date: now.UTC().Format(time.DateOnly), KeyID: "other", TotalTokens: 60},
		} {
			raw, err := json.Marshal(daily)
			if err != nil {
				return err
			}
			if err := b.Put(aggregateKey(daily.Date, daily.KeyID), raw); err != nil {
				return err
			}
		}
		return nil
	})
	closeErr := legacy.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("create legacy ledger: %v, close: %v", err, closeErr)
	}

	ledger, err := OpenLedger(path, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { ledger.Close() }()
	assertLifetime := func(key string, want int64) {
		t.Helper()
		if got, err := ledger.LifetimeTokens(key); err != nil || got != want {
			t.Fatalf("LifetimeTokens(%q) = %d, %v; want %d", key, got, err, want)
		}
	}
	assertLifetime("key", 50)
	assertLifetime("other", 60)
	assertLifetime("missing", 0)

	// Drop the large request log at the hard budget while retaining its tokens.
	if err := ledger.SetPolicy(Policy{MaxBytes: 1}); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Add(Entry{KeyID: "key", Model: strings.Repeat("x", 1<<20), InputTokens: 2, OutputTokens: 3, UsageKnown: true}); err != nil {
		t.Fatal(err)
	}
	if n, err := ledger.LogBytes(); err != nil || n != 0 {
		t.Fatalf("log bytes = %d, %v; want zero", n, err)
	}
	if err := ledger.Add(Entry{KeyID: "key", TotalTokens: 100, UsageKnown: false}); err != nil {
		t.Fatal(err)
	}
	if n, err := ledger.ClearLogs(time.Time{}); err != nil || n != 1 {
		t.Fatalf("clear logs = %d, %v; want one", n, err)
	}
	if rows := ledger.QueryUsage(old, old); len(rows) != 0 {
		t.Fatalf("daily history was not pruned: %+v", rows)
	}
	assertLifetime("key", 55)
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.LifetimeTokens("key"); err == nil {
		t.Fatal("expected closed-ledger error")
	}
	reopened, err := OpenLedger(path, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	ledger = reopened
	assertLifetime("key", 55)
	assertLifetime("other", 60)
}

func TestLedgerLifetimeSeedRollsBackOnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	legacy, err := bolt.Open(path, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = legacy.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucket(ledgerAggregates)
		if err != nil {
			return err
		}
		if err := b.Put(aggregateKey("2026-01-01", "key"), []byte(`{"total_tokens":20}`)); err != nil {
			return err
		}
		return b.Put(aggregateKey("2026-01-02", "key"), []byte(`{`))
	})
	closeErr := legacy.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("create legacy ledger: %v, close: %v", err, closeErr)
	}

	if ledger, err := OpenLedger(path, time.UTC); err == nil {
		ledger.Close()
		t.Fatal("expected malformed aggregate to fail migration")
	}
	legacy, err = bolt.Open(path, 0600, &bolt.Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if err := legacy.View(func(tx *bolt.Tx) error {
		if tx.Bucket(ledgerLifetime) != nil {
			t.Error("failed migration left a lifetime bucket in the database")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLedgerLifetimeTokensSaturate(t *testing.T) {
	ledger, err := OpenLedger(filepath.Join(t.TempDir(), "usage.db"), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	for _, entry := range []Entry{
		{KeyID: "sum", TotalTokens: math.MaxInt64 - 1, UsageKnown: true},
		{KeyID: "sum", TotalTokens: 5, UsageKnown: true},
		{InputTokens: math.MaxInt64, OutputTokens: 7, UsageKnown: true},
	} {
		if err := ledger.Add(entry); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"sum", ""} {
		got, err := ledger.LifetimeTokens(key)
		if err != nil || got != math.MaxInt64 {
			t.Fatalf("LifetimeTokens(%q) = %d, %v; want MaxInt64", key, got, err)
		}
	}
}
