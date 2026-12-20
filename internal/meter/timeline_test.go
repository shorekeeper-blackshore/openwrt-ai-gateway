package meter

import (
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestUsageTimelinePersistenceAndClear(t *testing.T) {
	loc := time.FixedZone("UTC+05:30", 5*3600+30*60)
	day := time.Now().In(loc).AddDate(0, 0, -1)
	at := time.Date(day.Year(), day.Month(), day.Day(), 10, 17, 0, 0, loc)
	path := filepath.Join(t.TempDir(), "usage.db")
	open := func() *Ledger {
		t.Helper()
		l, err := OpenLedger(path, loc)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		return l
	}
	l := open()
	for _, e := range []Entry{
		{Time: at, KeyID: "k1", KeyName: "first", Model: "a", UsageKnown: true, TotalTokens: 3},
		{Time: at.Add(20 * time.Minute), KeyID: "k1", Model: "a", UsageKnown: true, TotalTokens: 2},
		{Time: at, KeyID: "k2", Model: "a", UsageKnown: true, TotalTokens: 7},
		{Time: at.Add(2 * time.Hour), KeyID: "k1", Model: "b", UsageKnown: true, TotalTokens: 11},
	} {
		if err := l.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := l.ClearLogs(time.Time{}); err != nil || n != 4 {
		t.Fatalf("clear logs: %d, %v", n, err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = open()
	totals, models, timeline := l.QueryUsageWithTimeline(at, at)
	legacyTotals, legacyModels := l.QueryUsageWithModels(at, at)
	if !reflect.DeepEqual(totals, legacyTotals) || !reflect.DeepEqual(models, legacyModels) {
		t.Fatal("timeline changed the aggregate rows")
	}
	date := at.Format(usageDateLayout)
	if timeline.Granularity != "hour" || len(timeline.Buckets) != 24 || timeline.Buckets[10] != date+"T10:00:00+05:30" || len(timeline.Rows) != 3 {
		t.Fatalf("unexpected timeline: %+v", timeline)
	}
	if row := timeline.Rows[0]; row.Date != timeline.Buckets[10] || row.KeyID != "k1" || row.KeyName != "first" || row.Model != "a" || row.TotalTokens != 5 {
		t.Fatalf("unexpected first row: %+v", row)
	}
	if timeline.Rows[1].KeyID != "k2" || timeline.Rows[2].Date != timeline.Buckets[12] || timeline.Rows[2].Model != "b" {
		t.Fatalf("unexpected joint rows: %+v", timeline.Rows)
	}
	_, _, multi := l.QueryUsageWithTimeline(at.AddDate(0, 0, -1), at.AddDate(0, 0, 1))
	if multi.Granularity != "hour" || len(multi.Buckets) != 72 || multi.Buckets[34] != timeline.Buckets[10] || len(multi.UnavailableBuckets) != 0 || !reflect.DeepEqual(multi.Rows, timeline.Rows) {
		t.Fatalf("unexpected three-day timeline: %+v", multi)
	}
	_, _, daily := l.QueryUsageWithTimeline(at.AddDate(0, 0, -2), at.AddDate(0, 0, 1))
	if daily.Granularity != "day" || len(daily.Buckets) != 4 || daily.Buckets[2] != date || len(daily.UnavailableBuckets) != 0 || len(daily.Rows) != 3 {
		t.Fatalf("unexpected four-day timeline: %+v", daily)
	}
	if err := l.Add(Entry{Time: at, KeyID: "k1", Model: "b"}); err != nil {
		t.Fatal(err)
	}
	if n, err := l.ClearUsage(); err != nil || n != 5 {
		t.Fatalf("clear usage: %d, %v", n, err)
	}
	if totals, models, timeline := l.QueryUsageWithTimeline(at, at); len(totals) != 0 || len(models) != 0 || len(timeline.Rows) != 0 || timeline.Granularity != "hour" {
		t.Fatalf("usage not cleared: %v, %v, %+v", totals, models, timeline)
	}
	if rows, err := l.QueryLogs("", 0, 10); err != nil || len(rows) != 1 {
		t.Fatalf("clear usage changed logs: %v, %v", rows, err)
	}
	if total, err := l.LifetimeTokens("k1"); err != nil || total != 16 {
		t.Fatalf("clear usage changed quota: %d, %v", total, err)
	}
}

func TestUsageTimelineLegacyAndHourlyRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	l, err := OpenLedger(path, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	now := time.Now().UTC()
	legacy := civilDate(now).AddDate(0, 0, -2).Add(5 * time.Hour)
	add := func(e Entry) {
		t.Helper()
		if err := l.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	add(Entry{Time: legacy, KeyID: "k", UsageKnown: true, TotalTokens: 9})
	add(Entry{Time: legacy.AddDate(0, 0, 1), KeyID: "k", Model: "a"})
	// Simulate an old ledger whose original request logs have been pruned.
	if _, err := l.ClearLogs(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := l.db.Update(func(tx *bolt.Tx) error { return tx.DeleteBucket(ledgerHours) }); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l, err = OpenLedger(path, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	add(Entry{Time: legacy.Add(time.Hour), KeyID: "k", Model: "a", UsageKnown: true, TotalTokens: 3})
	assertAllUnavailable := func(timeline UsageTimeline, count int) {
		t.Helper()
		if timeline.Granularity != "hour" || len(timeline.Buckets) != count || !slices.Equal(timeline.UnavailableBuckets, timeline.Buckets) || len(timeline.Rows) != 0 {
			t.Fatalf("expected every hourly bucket to be unavailable: %+v", timeline)
		}
	}
	totals, models, timeline := l.QueryUsageWithTimeline(legacy, legacy)
	assertAllUnavailable(timeline, 24)
	if len(totals) != 1 || totals[0].TotalTokens != 12 || len(models) != 2 || models[0].Model != "" || models[0].TotalTokens != 9 || models[1].TotalTokens != 3 {
		t.Fatalf("uneven historical coverage changed aggregate rows: %+v, %+v", totals, models)
	}
	zero := legacy.AddDate(0, 0, 1)
	add(Entry{Time: zero, KeyID: "k", Model: "a", UsageKnown: true, TotalTokens: 4})
	_, _, timeline = l.QueryUsageWithTimeline(zero, zero)
	assertAllUnavailable(timeline, 24) // a legacy request can be missing even when token totals match
	_, _, timeline = l.QueryUsageWithTimeline(legacy, zero)
	assertAllUnavailable(timeline, 48)
	add(Entry{Time: now, KeyID: "k", Model: "a", UsageKnown: true, TotalTokens: 5})
	totals, models, mixed := l.QueryUsageWithTimeline(legacy, now)
	wantTotals, wantModels := l.QueryUsageWithModels(legacy, now)
	if mixed.Granularity != "hour" || len(mixed.Buckets) != 72 || !slices.Equal(mixed.UnavailableBuckets, mixed.Buckets[:48]) || len(mixed.Rows) != 1 || mixed.Rows[0].TotalTokens != 5 || !slices.Contains(mixed.Buckets[48:], mixed.Rows[0].Date) || !slices.Equal(totals, wantTotals) || !slices.Equal(models, wantModels) {
		t.Fatalf("unexpected mixed-coverage timeline: %+v", mixed)
	}
	old := now.AddDate(0, 0, -hourlyHistoryDays)
	add(Entry{Time: old, KeyID: "k", Model: "a", UsageKnown: true, TotalTokens: 6})
	_, _, timeline = l.QueryUsageWithTimeline(old.AddDate(0, 0, -1), old)
	assertAllUnavailable(timeline, 48)
	future := now.AddDate(0, 0, 1)
	_, _, timeline = l.QueryUsageWithTimeline(future, future.AddDate(0, 0, 1))
	assertAllUnavailable(timeline, 48)
	assertHours := func(want int) {
		t.Helper()
		if err := l.db.View(func(tx *bolt.Tx) error {
			if got := tx.Bucket(ledgerHours).Stats().KeyN; got != want {
				t.Fatalf("hourly rows = %d; want %d", got, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	assertHours(3)
	if err := l.pruneLocked(now.AddDate(0, 0, hourlyHistoryDays-1), l.policy); err != nil {
		t.Fatal(err)
	}
	assertHours(1)
	if err := l.pruneLocked(now.AddDate(0, 0, hourlyHistoryDays), l.policy); err != nil {
		t.Fatal(err)
	}
	assertHours(0)
	// The test advances pruning time, but queries still see the actual clock.
	// Remove the boundary log so querying cannot recover the pruned hour.
	if _, err := l.ClearLogs(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if totals, _, timeline := l.QueryUsageWithTimeline(now, now); len(totals) != 1 || totals[0].TotalTokens != 5 {
		t.Fatalf("hourly pruning changed daily usage: %+v", totals)
	} else {
		assertAllUnavailable(timeline, 24)
	}
}

func TestUsageTimelineLocalHourLabels(t *testing.T) {
	for _, tc := range []struct {
		zone, day string
		count     int
		labels    []string
	}{
		{"America/New_York", "2026-11-01", 25, []string{"01:00:00-04:00", "01:00:00-05:00"}},
		{"America/New_York", "2026-03-08", 23, []string{"01:00:00-05:00", "03:00:00-04:00"}},
		{"Australia/Lord_Howe", "2026-10-04", 24, []string{"01:00:00+10:30", "02:30:00+11:00"}},
		{"America/Sao_Paulo", "2018-11-04", 23, []string{"01:00:00-02:00", "23:00:00-02:00"}},
	} {
		t.Run(tc.zone+"/"+tc.day, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			day, err := time.Parse(usageDateLayout, tc.day)
			if err != nil {
				t.Fatal(err)
			}
			labels := hourLabels(day, day, loc)
			span := hourLabels(day.AddDate(0, 0, -1), day.AddDate(0, 0, 1), loc)
			if len(span) != tc.count+48 || !slices.Equal(span[24:24+tc.count], labels) {
				t.Fatalf("unexpected three-day DST span: %v", span)
			}
			if len(labels) != tc.count {
				t.Fatalf("got %d buckets: %v", len(labels), labels)
			}
			for _, label := range tc.labels {
				if !slices.Contains(labels, tc.day+"T"+label) {
					t.Fatalf("bucket %q missing from %v", label, labels)
				}
			}
			var prev time.Time
			for _, label := range labels {
				at, err := time.Parse(time.RFC3339, label)
				if err != nil || !at.After(prev) || hourStart(at.Add(time.Minute).In(loc)).Format(time.RFC3339) != label {
					t.Fatalf("invalid chronological bucket %q (after %v): %v", label, prev, err)
				}
				prev = at
			}
		})
	}
}
