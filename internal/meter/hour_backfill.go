package meter

import (
	"bytes"
	"encoding/json"
	"time"

	bolt "go.etcd.io/bbolt"
)

var hourlyBackfillStarted = []byte("hourly-backfill-started")
var hourlyBackfillAfterID = []byte("hourly-backfill-after-id")

// backfillHours repairs all retained dates at startup, or only wanted dates
// on demand. Logs must explain the daily totals and all existing hourly rows.
func (l *Ledger) backfillHours(tx *bolt.Tx, now time.Time, wanted map[string]bool) error {
	meta := tx.Bucket(ledgerMeta)
	type dayUsage struct {
		totals, models, existing []Aggregate
		fromLogs                 map[string]Aggregate
	}
	days := make(map[string]*dayUsage)
	first, last := hourlyCutoff(now, l.loc), now.In(l.loc).Format(usageDateLayout)
	for _, name := range [][]byte{ledgerAggregates, ledgerModels, ledgerHours} {
		c := tx.Bucket(name).Cursor()
		for k, raw := c.Seek([]byte(first)); len(k) >= len(first) && string(k[:len(first)]) <= last; k, raw = c.Next() {
			date := string(k[:len(first)])
			if wanted != nil && !wanted[date] {
				continue
			}
			var row Aggregate
			if err := json.Unmarshal(raw, &row); err != nil {
				return err
			}
			d := days[date]
			if d == nil {
				d = &dayUsage{}
				days[date] = d
			}
			switch {
			case bytes.Equal(name, ledgerAggregates):
				d.totals = append(d.totals, row)
			case bytes.Equal(name, ledgerModels):
				d.models = append(d.models, row)
			default:
				d.existing = append(d.existing, row)
			}
		}
	}
	for date, d := range days {
		if len(d.totals) == 0 || reconcileHours(d.existing, d.models, d.totals) {
			delete(days, date)
		} else {
			d.fromLogs = make(map[string]Aggregate)
		}
	}
	if len(days) > 0 {
		after := meta.Get(hourlyBackfillAfterID)
		if err := tx.Bucket(ledgerLogs).ForEach(func(id, raw []byte) error {
			if bytes.Compare(id, after) <= 0 {
				return nil
			}
			var row LogEntry
			if err := json.Unmarshal(raw, &row); err != nil {
				// An unreadable log cannot contribute to a reconciled day.
				return nil
			}
			e := row.Entry
			at := e.Time.In(l.loc)
			if d := days[at.Format(usageDateLayout)]; d != nil {
				hour, model := hourStart(at).Format(time.RFC3339), usageModel(e.Model)
				k := string(modelAggregateKey(hour, e.KeyID, model))
				a, ok := d.fromLogs[k]
				if !ok {
					a = Aggregate{Date: hour, KeyID: e.KeyID, Model: model}
				}
				if e.KeyName != "" {
					a.KeyName = e.KeyName
				}
				addHourlyUsage(&a, e)
				d.fromLogs[k] = a
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for _, d := range days {
		rows := make([]Aggregate, 0, len(d.fromLogs))
		for _, row := range d.fromLogs {
			rows = append(rows, row)
		}
		if !reconcileHours(rows, d.models, d.totals) {
			continue
		}
		consistent := true
		for _, row := range d.existing {
			recorded := (hourlyCounts{}).add(row)
			logged := (hourlyCounts{}).add(d.fromLogs[string(modelAggregateKey(row.Date, row.KeyID, row.Model))])
			if logged.requests < recorded.requests || logged.unknown < recorded.unknown ||
				logged.requests-logged.unknown < recorded.requests-recorded.unknown ||
				logged.input < recorded.input || logged.output < recorded.output || logged.total < recorded.total ||
				(logged.requests == recorded.requests && logged != recorded) {
				consistent = false
				break
			}
		}
		if !consistent {
			continue
		}
		for k, row := range d.fromLogs {
			raw, err := json.Marshal(row)
			if err != nil {
				return err
			}
			if err := tx.Bucket(ledgerHours).Put([]byte(k), raw); err != nil {
				return err
			}
		}
	}
	if meta.Get(hourlyBackfillStarted) == nil {
		return meta.Put(hourlyBackfillStarted, []byte(now.UTC().Format(time.RFC3339Nano)))
	}
	return nil
}

// retryHourlyBackfill runs under the ledger lock. Rate limit each eligible
// date so polling a permanently incomplete range doesn't rescan logs.
func (l *Ledger) retryHourlyBackfill(t UsageTimeline, totals []Aggregate, now time.Time) bool {
	if len(t.UnavailableBuckets) == 0 {
		return false
	}
	cutoff := hourlyCutoff(now, l.loc)
	for date := range l.hourlyRepairAttempts {
		if date < cutoff {
			delete(l.hourlyRepairAttempts, date)
		}
	}
	missing := make(map[string]bool)
	for _, bucket := range t.UnavailableBuckets {
		missing[bucket[:len(usageDateLayout)]] = true
	}
	wanted := make(map[string]bool)
	today := now.In(l.loc).Format(usageDateLayout)
	for _, row := range totals {
		if missing[row.Date] && row.Date >= cutoff && row.Date <= today && now.Sub(l.hourlyRepairAttempts[row.Date]) >= time.Minute {
			wanted[row.Date] = true
		}
	}
	if len(wanted) == 0 {
		return false
	}
	if l.hourlyRepairAttempts == nil {
		l.hourlyRepairAttempts = make(map[string]time.Time)
	}
	for date := range wanted {
		l.hourlyRepairAttempts[date] = now
	}
	return l.db.Update(func(tx *bolt.Tx) error { return l.backfillHours(tx, now, wanted) }) == nil
}
