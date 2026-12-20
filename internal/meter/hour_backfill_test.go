package meter

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestHourlyBackfillOnQuery(t *testing.T) {
	day := civilDate(time.Now().UTC()).AddDate(0, 0, -1)
	for _, clearUsage := range []bool{false, true} {
		l, err := OpenLedger(filepath.Join(t.TempDir(), "usage.db"), time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		entry := Entry{Time: day.Add(10 * time.Hour), KeyID: "key", Model: "model", UsageKnown: true, TotalTokens: 7}
		if err := l.Add(entry); err != nil {
			t.Fatal(err)
		}
		if clearUsage {
			if _, err := l.ClearUsage(); err != nil {
				t.Fatal(err)
			}
			entry.Time = entry.Time.Add(-time.Hour)
			if err := l.Add(entry); err != nil {
				t.Fatal(err)
			}
			// Only the pre-clear log survives, with indistinguishable day totals.
			if _, err := l.ClearLogs(entry.Time.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
		if err := l.db.Update(func(tx *bolt.Tx) error {
			return tx.Bucket(ledgerHours).Delete(modelAggregateKey(entry.Time.Format(time.RFC3339), entry.KeyID, entry.Model))
		}); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			totals, _, timeline := l.QueryUsageWithTimeline(day, day)
			if len(totals) != 1 || totals[0].TotalTokens != 7 {
				t.Fatalf("repair changed daily totals: %+v", totals)
			}
			if clearUsage {
				if len(timeline.Rows) != 0 || !slices.Equal(timeline.UnavailableBuckets, timeline.Buckets) {
					t.Fatal("restored a log from before usage was cleared")
				}
			} else if len(timeline.Rows) != 1 || timeline.Rows[0].TotalTokens != 7 || timeline.Rows[0].Requests != 1 || len(timeline.UnavailableBuckets) != 0 {
				t.Fatalf("hourly query did not repair exactly once: %+v", timeline)
			}
		}
	}
}

func TestHourlyBackfillOnUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	open := func() *Ledger {
		t.Helper()
		l, err := OpenLedger(path, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		return l
	}
	l := open()
	day := civilDate(time.Now().UTC()).AddDate(0, 0, -2)
	partial := day.AddDate(0, 0, 1)
	old, newer := day.Add(9*time.Hour), day.Add(10*time.Hour)
	missing, tracked := partial.Add(8*time.Hour), partial.Add(11*time.Hour)
	for i, at := range []time.Time{old, newer, missing, tracked} {
		if err := l.Add(Entry{Time: at, KeyID: "k", Model: "model", UsageKnown: true, TotalTokens: int64(i + 1)}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := l.ClearLogs(missing.Add(time.Minute)); err != nil || n != 3 {
		t.Fatalf("clear logs: %d, %v", n, err)
	}
	// Restore a separate fully logged day to exercise successful migration.
	complete := day.AddDate(0, 0, -1)
	for i := range 2 {
		if err := l.Add(Entry{Time: complete.Add(time.Duration(i+9) * time.Hour), KeyID: "k", Model: "model", UsageKnown: true, TotalTokens: int64(i + 10)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.db.Update(func(tx *bolt.Tx) error {
		for _, at := range []time.Time{complete.Add(9 * time.Hour), missing} {
			if err := tx.Bucket(ledgerHours).Delete(modelAggregateKey(at.Format(time.RFC3339), "k", "model")); err != nil {
				return err
			}
		}
		return nil // Keep the existing migration marker to exercise startup retry.
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = open()
	check := func() {
		t.Helper()
		totals, _, timeline := l.QueryUsageWithTimeline(complete, complete)
		if len(totals) != 1 || totals[0].TotalTokens != 21 || len(timeline.Rows) != 2 || len(timeline.UnavailableBuckets) != 0 || timeline.Rows[0].TotalTokens != 10 || timeline.Rows[1].TotalTokens != 11 {
			t.Fatalf("backfill did not reconcile exactly once: %+v / %+v", totals, timeline)
		}
	}
	check()
	if err := l.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(ledgerMeta).Put(hourlyBackfillStarted, []byte(partial.Add(10*time.Hour+time.Minute).Format(time.RFC3339Nano)))
	}); err != nil {
		t.Fatal(err)
	}
	_, _, timeline := l.QueryUsageWithTimeline(partial, partial)
	if len(timeline.Rows) != 1 || timeline.Rows[0].TotalTokens != 4 || !slices.Equal(timeline.UnavailableBuckets, timeline.Buckets[:11]) {
		t.Fatalf("partial day should expose only full tracked hours: %+v", timeline)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = open()
	check()
	if got, err := l.LifetimeTokens("k"); err != nil || got != 31 {
		t.Fatalf("backfill changed quota: %d, %v", got, err)
	}
}
