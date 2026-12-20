package meter

import (
	"bytes"
	"encoding/json"
	"sort"
	"time"

	bolt "go.etcd.io/bbolt"
)

const (
	usageDateLayout   = "2006-01-02"
	hourlyHistoryDays = 30 // local calendar dates, including today
)

var ledgerHours = []byte("hourly-model-aggregates")

// UsageTimeline contains joint key/model rows. Rows use Date for the bucket
// label, which is an RFC3339 timestamp when Granularity is hour. Unavailable
// buckets have no rows when neither the hourly ledger nor reconciled logs
// establish coverage.
type UsageTimeline struct {
	Granularity        string
	Buckets            []string
	UnavailableBuckets []string
	Rows               []Aggregate
}

func civilDate(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func hourlyCutoff(now time.Time, loc *time.Location) string {
	return civilDate(now.In(loc)).AddDate(0, 0, 1-hourlyHistoryDays).Format(usageDateLayout)
}

// A local hour starts at the top of the wall-clock hour or at a zone
// transition within it. This handles repeated/skipped hours and non-integral
// offsets (including DST shifts shorter than an hour).
func hourStart(t time.Time) time.Time {
	start := t.Add(-time.Duration(t.Minute())*time.Minute - time.Duration(t.Second())*time.Second - time.Duration(t.Nanosecond()))
	if zoneStart, _ := t.ZoneBounds(); !zoneStart.IsZero() && start.Before(zoneStart) {
		return zoneStart
	}
	return start
}

func hourLabels(first, last time.Time, loc *time.Location) []string {
	start, end := first.Format(usageDateLayout), last.Format(usageDateLayout)
	buckets := []string{}
	// Search on the absolute timeline so nonexistent midnights and repeated
	// local times don't depend on time.Date's choice of offset.
	for t, stop := hourStart(first.Add(-24*time.Hour).In(loc)), last.Add(48*time.Hour); t.Before(stop); {
		if date := t.Format(usageDateLayout); start <= date && date <= end {
			buckets = append(buckets, t.Format(time.RFC3339))
		}
		next := t.Add(time.Hour - time.Duration(t.Minute())*time.Minute - time.Duration(t.Second())*time.Second)
		if _, zoneEnd := t.ZoneBounds(); !zoneEnd.IsZero() && zoneEnd.Before(next) {
			next = zoneEnd
		}
		t = next
	}
	return buckets
}

func pruneHours(b *bolt.Bucket, cutoff string) error {
	c := b.Cursor()
	for k, _ := c.First(); k != nil && string(k) < cutoff; k, _ = c.First() {
		if err := c.Delete(); err != nil {
			return err
		}
	}
	return nil
}

func (l *Ledger) addHour(b *bolt.Bucket, e Entry, date, keyName, model string, now time.Time) error {
	cutoff := hourlyCutoff(now, l.loc)
	if err := pruneHours(b, cutoff); err != nil {
		return err
	}
	if date < cutoff || date > now.In(l.loc).Format(usageDateLayout) {
		return nil
	}
	hour := hourStart(e.Time.In(l.loc)).Format(time.RFC3339)
	k := modelAggregateKey(hour, e.KeyID, model)
	a := Aggregate{Date: hour, KeyID: e.KeyID, KeyName: keyName, Model: model}
	if raw := b.Get(k); raw != nil {
		if err := json.Unmarshal(raw, &a); err != nil {
			return err
		}
		if e.KeyName != "" {
			a.KeyName = e.KeyName
		}
	}
	addHourlyUsage(&a, e)
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return b.Put(k, raw)
}

func addHourlyUsage(a *Aggregate, e Entry) {
	a.Requests++
	if e.UsageKnown {
		a.InputTokens = saturatingTokenSum(a.InputTokens, e.InputTokens)
		a.OutputTokens = saturatingTokenSum(a.OutputTokens, e.OutputTokens)
		a.TotalTokens = saturatingTokenSum(a.TotalTokens, e.TotalTokens)
	} else {
		a.UnknownUsage++
	}
}

// Use request counts in addition to tokens: pre-upgrade zero-token or unknown
// requests also indicate missing coverage. Check the joint model totals and
// their rollup by key so missing attribution can't be masked by another model.
type hourlyCounts struct {
	requests, unknown    uint64
	input, output, total int64
}

func (c hourlyCounts) add(a Aggregate) hourlyCounts {
	return hourlyCounts{c.requests + a.Requests, c.unknown + a.UnknownUsage,
		saturatingTokenSum(c.input, a.InputTokens), saturatingTokenSum(c.output, a.OutputTokens),
		saturatingTokenSum(c.total, a.TotalTokens)}
}

func reconcileHours(hours, models, totals []Aggregate) bool {
	type joint struct{ key, model string }
	byModel := make(map[joint]hourlyCounts)
	byKey := make(map[string]hourlyCounts)
	for _, a := range hours {
		j := joint{a.KeyID, a.Model}
		byModel[j] = byModel[j].add(a)
		byKey[a.KeyID] = byKey[a.KeyID].add(a)
	}
	for _, a := range models {
		j := joint{a.KeyID, a.Model}
		if counts, ok := byModel[j]; !ok || counts != (hourlyCounts{}).add(a) {
			return false
		}
		delete(byModel, j)
	}
	for _, a := range totals {
		if counts, ok := byKey[a.KeyID]; !ok || counts != (hourlyCounts{}).add(a) {
			return false
		}
		delete(byKey, a.KeyID)
	}
	return len(byModel) == 0 && len(byKey) == 0
}

func dailyTimeline(start, end time.Time, totals, models []Aggregate) UsageTimeline {
	t := UsageTimeline{Granularity: "day", Buckets: []string{}, Rows: append([]Aggregate{}, models...)}
	for day := start; !day.After(end); day = day.AddDate(0, 0, 1) {
		t.Buckets = append(t.Buckets, day.Format(usageDateLayout))
	}
	// The model migration normally already stores the unattributed row. Also
	// preserve any unrepresented tokens if an older binary subsequently wrote
	// to the daily totals without updating the model breakdown.
	type joint struct{ date, key string }
	sums := make(map[joint]int64)
	unknown := make(map[joint]int)
	for i, row := range t.Rows {
		j := joint{row.Date, row.KeyID}
		sums[j] = saturatingTokenSum(sums[j], row.TotalTokens)
		if row.Model == "" {
			unknown[j] = i
		}
	}
	for _, a := range totals {
		j := joint{a.Date, a.KeyID}
		if a.TotalTokens <= sums[j] {
			continue
		}
		missing := a.TotalTokens - sums[j]
		if i, ok := unknown[j]; ok {
			t.Rows[i].TotalTokens += missing
		} else {
			t.Rows = append(t.Rows, Aggregate{Date: a.Date, KeyID: a.KeyID, KeyName: a.KeyName, TotalTokens: missing})
		}
	}
	sortAggregates(t.Rows, true)
	return t
}

func (l *Ledger) hourlyTimeline(tx *bolt.Tx, first, last time.Time, totals, models []Aggregate) UsageTimeline {
	now := time.Now()
	cutoff, today := hourlyCutoff(now, l.loc), now.In(l.loc).Format(usageDateLayout)
	t := UsageTimeline{Granularity: "hour", Buckets: hourLabels(first, last, l.loc), Rows: []Aggregate{}}
	order := make(map[string]int, len(t.Buckets))
	for i, hour := range t.Buckets {
		order[hour] = i
	}
	byDate := func(rows []Aggregate) map[string][]Aggregate {
		dates := make(map[string][]Aggregate)
		for _, row := range rows {
			dates[row.Date] = append(dates[row.Date], row)
		}
		return dates
	}
	totalsByDate, modelsByDate := byDate(totals), byDate(models)
	unavailable := make(map[string]bool)
	started, _ := time.Parse(time.RFC3339Nano, string(tx.Bucket(ledgerMeta).Get(hourlyBackfillStarted)))
	firstTrackedDay := started.In(l.loc).Format(usageDateLayout)
	tracked := func(hour string) bool {
		stamp, err := time.Parse(time.RFC3339, hour)
		return !started.IsZero() && err == nil && !stamp.Before(started) && hour[:len(usageDateLayout)] == firstTrackedDay
	}
	partial := make(map[string]bool)
	for day := first; !day.After(last); day = day.AddDate(0, 0, 1) {
		date := day.Format(usageDateLayout)
		if date < cutoff || date > today {
			unavailable[date] = true
			continue
		}
		rows, ok := hourlyRows(tx.Bucket(ledgerHours), date, order)
		if !ok || !reconcileHours(rows, modelsByDate[date], totalsByDate[date]) {
			unavailable[date] = true
			if ok && date == firstTrackedDay {
				for _, row := range rows {
					if tracked(row.Date) {
						partial[date] = true
						t.Rows = append(t.Rows, row)
					}
				}
			}
			continue
		}
		t.Rows = append(t.Rows, rows...)
	}
	for _, hour := range t.Buckets {
		date := hour[:len(usageDateLayout)]
		if unavailable[date] && !(partial[date] && tracked(hour)) {
			t.UnavailableBuckets = append(t.UnavailableBuckets, hour)
		}
	}
	// Keys already sort by key/model within a timestamp. Offset changes can
	// make the lexical timestamp order differ from chronological bucket order.
	sort.SliceStable(t.Rows, func(i, j int) bool { return order[t.Rows[i].Date] < order[t.Rows[j].Date] })
	return t
}

func hourlyRows(b *bolt.Bucket, date string, order map[string]int) ([]Aggregate, bool) {
	if b == nil {
		return nil, false
	}
	var rows []Aggregate
	c := b.Cursor()
	prefix := []byte(date + "T")
	for k, v := c.Seek(prefix); bytes.HasPrefix(k, prefix); k, v = c.Next() {
		var a Aggregate
		if err := json.Unmarshal(v, &a); err != nil {
			return nil, false
		}
		if _, ok := order[a.Date]; !ok || a.Date[:len(date)] != date {
			return nil, false
		}
		rows = append(rows, a)
	}
	return rows, true
}
