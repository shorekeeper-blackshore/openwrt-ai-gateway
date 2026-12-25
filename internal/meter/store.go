// Package meter's Ledger stores aggregates and independently-retained request logs.
package meter

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	ledgerLogs       = []byte("logs")
	ledgerLogOrder   = []byte("logs-by-time")
	ledgerAggregates = []byte("aggregates")
	ledgerModels     = []byte("model-aggregates")
	ledgerLifetime   = []byte("lifetime-tokens")
	ledgerMeta       = []byte("meta")
	ledgerSequence   = []byte("sequence")
	ledgerLogBytes   = []byte("log-bytes")
)

// Entry is the completed request information retained by the ledger. UsageKnown
// distinguishes a known zero-token response from an unavailable usage report.
type Entry struct {
	KeyName             string   `json:"key_name,omitempty"`
	Protocol            string   `json:"protocol,omitempty"`
	DownstreamReasoning string   `json:"downstream_reasoning,omitempty"`
	ReasoningBudget     int64    `json:"reasoning_budget,omitempty"`
	ReasoningRatio      *float64 `json:"reasoning_ratio,omitempty"`
	ReasoningMapped     string   `json:"reasoning_mapped,omitempty"`
	ReasoningAuto       bool     `json:"reasoning_auto,omitempty"`
	// Keep old request-side values from being misread as response metadata.
	UpstreamReasoning string        `json:"upstream_reported_reasoning,omitempty"`
	Time              time.Time     `json:"time"`
	IP                string        `json:"ip,omitempty"`
	KeyID             string        `json:"key_id,omitempty"`
	Model             string        `json:"model,omitempty"`
	Channel           string        `json:"channel,omitempty"`
	CachedInputTokens *int64        `json:"cached_input_tokens,omitempty"`
	Status            int           `json:"status,omitempty"`
	InputTokens       int64         `json:"input_tokens"`
	OutputTokens      int64         `json:"output_tokens"`
	TotalTokens       int64         `json:"total_tokens"`
	UsageKnown        bool          `json:"usage_known"`
	Duration          time.Duration `json:"duration,omitempty"`
	UpstreamStatus    int           `json:"upstream_status,omitempty"`
	RequestID         string        `json:"request_id,omitempty"`
}

// Aggregate reports totals for a key and local calendar date.
type Aggregate struct {
	Requests                 uint64 `json:"requests"`
	KeyID                    string `json:"key_id"`
	Date                     string `json:"date"`
	InputTokens              int64  `json:"input_tokens"`
	OutputTokens             int64  `json:"output_tokens"`
	TotalTokens              int64  `json:"total_tokens"`
	UnknownUsage             uint64 `json:"unknown_usage"`
	KeyName                  string `json:"key_name,omitempty"`
	Model                    string `json:"model,omitempty"`
	CachedInputTokens        *int64 `json:"cached_input_tokens,omitempty"`
	CacheEligibleInputTokens *int64 `json:"cache_eligible_input_tokens,omitempty"`
}

// addCacheUsage counts input only from requests with measured cache telemetry.
func (a *Aggregate) addCacheUsage(e Entry) {
	if e.CachedInputTokens == nil {
		return
	}
	cached, eligible := *e.CachedInputTokens, e.InputTokens
	if a.CachedInputTokens != nil {
		cached = saturatingTokenSum(*a.CachedInputTokens, cached)
	}
	if a.CacheEligibleInputTokens != nil {
		eligible = saturatingTokenSum(*a.CacheEligibleInputTokens, eligible)
	}
	a.CachedInputTokens, a.CacheEligibleInputTokens = &cached, &eligible
}

// LogEntry associates a stable monotonically increasing ID with a request.
type LogEntry struct {
	ID    uint64 `json:"id"`
	Entry Entry  `json:"entry"`
}

// Policy bounds logical log bytes and optionally their age. A zero MaxAge
// disables age pruning. Aggregates are retained independently.
type Policy struct {
	MaxBytes              int64
	MaxAge                time.Duration
	UpstreamErrorMaxBytes int64
}

// Ledger is a transactional BoltDB-backed meter. Multiple Ledger instances
// must not open the same path concurrently (BoltDB enforces this at the file level).
type Ledger struct {
	mu                   sync.Mutex
	perf                 ledgerPerformance
	db                   *bolt.DB
	loc                  *time.Location
	policy               Policy
	reserved             map[string]int64
	quotaWriteFailed     error
	hourlyRepairAttempts map[string]time.Time
}

const ledgerHistoryDays = 400
const ledgerDefaultBytes int64 = 8 << 20
const ledgerDefaultAge = 30 * 24 * time.Hour

// OpenLedger opens or initializes a ledger; loc determines aggregate calendar days.
func OpenLedger(path string, loc *time.Location) (*Ledger, error) {
	if path == "" {
		return nil, errors.New("meter: ledger path required")
	}
	if loc == nil {
		loc = time.UTC
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	l := &Ledger{db: db, loc: loc, policy: Policy{MaxBytes: ledgerDefaultBytes, MaxAge: ledgerDefaultAge, UpstreamErrorMaxBytes: defaultUpstreamErrorMaxBytes}}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{ledgerLogs, ledgerAggregates, ledgerMeta, ledgerHours} {
			if _, e := tx.CreateBucketIfNotExists(name); e != nil {
				return e
			}
		}
		models := tx.Bucket(ledgerModels)
		if models == nil {
			var e error
			models, e = tx.CreateBucket(ledgerModels)
			if e != nil {
				return e
			}
			// Seed complete totals before attributing the subset still present in logs.
			if err := tx.Bucket(ledgerAggregates).ForEach(func(_, raw []byte) error {
				var a Aggregate
				if err := json.Unmarshal(raw, &a); err != nil {
					return err
				}
				a.Model = ""
				v, err := json.Marshal(a)
				if err != nil {
					return err
				}
				return models.Put(modelAggregateKey(a.Date, a.KeyID, ""), v)
			}); err != nil {
				return err
			}
			if err := attributeLegacyModels(tx.Bucket(ledgerLogs), models, loc); err != nil {
				return err
			}
		}
		if tx.Bucket(ledgerLifetime) == nil {
			if err := seedLifetimeTokens(tx); err != nil {
				return err
			}
		}
		if err := ensureExportSource(tx.Bucket(ledgerMeta), ledgerExportSource); err != nil {
			return err
		}
		if tx.Bucket(ledgerLogOrder) == nil {
			order, err := tx.CreateBucket(ledgerLogOrder)
			if err != nil {
				return err
			}
			if err := tx.Bucket(ledgerLogs).ForEach(func(k, raw []byte) error {
				var row LogEntry
				if err := json.Unmarshal(raw, &row); err != nil {
					return err
				}
				return order.Put(logOrderKey(row.Entry.Time, k), nil)
			}); err != nil {
				return err
			}
		}
		if tx.Bucket(ledgerMeta).Get(ledgerSequence) == nil {
			if err := tx.Bucket(ledgerMeta).Put(ledgerSequence, make([]byte, 8)); err != nil {
				return err
			}
		}
		if tx.Bucket(ledgerMeta).Get(ledgerLogBytes) == nil {
			var n uint64
			if err := tx.Bucket(ledgerLogs).ForEach(func(k, v []byte) error { n += uint64(len(k) + len(v)); return nil }); err != nil {
				return err
			}
			if err := tx.Bucket(ledgerMeta).Put(ledgerLogBytes, logKey(n)); err != nil {
				return err
			}
		}
		if err := pruneHours(tx.Bucket(ledgerHours), hourlyCutoff(time.Now(), l.loc)); err != nil {
			return err
		}
		if err := l.backfillHours(tx, time.Now(), nil); err != nil {
			return err
		}
		return initUpstreamErrors(tx, uint64(l.policy.UpstreamErrorMaxBytes))
	})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return l, nil
}

func logKey(id uint64) []byte              { k := make([]byte, 8); binary.BigEndian.PutUint64(k, id); return k }
func aggregateKey(date, key string) []byte { return []byte(date + "\x00" + key) }

// Order by signed Unix seconds, fractional seconds, then the monotonic log ID.
func logOrderKey(t time.Time, id []byte) []byte {
	key := make([]byte, 20)
	binary.BigEndian.PutUint64(key, uint64(t.Unix())^(1<<63))
	binary.BigEndian.PutUint32(key[8:], uint32(t.Nanosecond()))
	copy(key[12:], id)
	return key
}
func modelAggregateKey(date, key, model string) []byte {
	return []byte(date + "\x00" + key + "\x00" + model)
}

func attributeLegacyModels(logs, models *bolt.Bucket, loc *time.Location) error {
	return logs.ForEach(func(_, raw []byte) error {
		var log LogEntry
		if err := json.Unmarshal(raw, &log); err != nil {
			return err
		}
		e := log.Entry
		if e.Model == "" || len(e.Model) > 128 || strings.ContainsRune(e.Model, '\x00') {
			return nil
		}
		date := e.Time.In(loc).Format("2006-01-02")
		unattributedKey := modelAggregateKey(date, e.KeyID, "")
		raw = models.Get(unattributedKey)
		if raw == nil {
			return nil
		}
		var residual Aggregate
		if err := json.Unmarshal(raw, &residual); err != nil {
			return err
		}
		if !e.UsageKnown {
			e.InputTokens, e.OutputTokens, e.TotalTokens = 0, 0, 0
		}
		// A retained log can only move usage that exists in the daily total.
		if residual.Requests == 0 || (e.UsageKnown && residual.Requests <= residual.UnknownUsage) ||
			(!e.UsageKnown && residual.UnknownUsage == 0) || e.InputTokens < 0 || e.OutputTokens < 0 || e.TotalTokens < 0 ||
			e.InputTokens > residual.InputTokens || e.OutputTokens > residual.OutputTokens || e.TotalTokens > residual.TotalTokens {
			return nil
		}
		key := modelAggregateKey(date, e.KeyID, e.Model)
		model := Aggregate{Date: date, KeyID: e.KeyID, KeyName: e.KeyName, Model: e.Model}
		if raw := models.Get(key); raw != nil {
			if err := json.Unmarshal(raw, &model); err != nil {
				return err
			}
		}
		model.Requests++
		residual.Requests--
		if !e.UsageKnown {
			model.UnknownUsage++
			residual.UnknownUsage--
		}
		model.InputTokens += e.InputTokens
		model.OutputTokens += e.OutputTokens
		model.TotalTokens += e.TotalTokens
		residual.InputTokens -= e.InputTokens
		residual.OutputTokens -= e.OutputTokens
		residual.TotalTokens -= e.TotalTokens
		raw, err := json.Marshal(model)
		if err != nil {
			return err
		}
		if err := models.Put(key, raw); err != nil {
			return err
		}
		if residual.Requests == 0 && residual.InputTokens == 0 && residual.OutputTokens == 0 && residual.TotalTokens == 0 {
			return models.Delete(unattributedKey)
		}
		raw, err = json.Marshal(residual)
		if err != nil {
			return err
		}
		return models.Put(unattributedKey, raw)
	})
}

// seedLifetimeTokens runs only when the bucket is absent. A failed seed rolls
// back the new bucket so the next open cannot mistake it for a completed seed.
func seedLifetimeTokens(tx *bolt.Tx) error {
	lifetime, err := tx.CreateBucket(ledgerLifetime)
	if err != nil {
		return err
	}
	return tx.Bucket(ledgerAggregates).ForEach(func(k, v []byte) error {
		var a Aggregate
		if err := json.Unmarshal(v, &a); err != nil {
			return fmt.Errorf("meter: seed lifetime tokens: %w", err)
		}
		sep := bytes.IndexByte(k, 0)
		if sep < 0 {
			return errors.New("meter: invalid daily aggregate key")
		}
		// Keep the separator so empty key IDs still use a nonempty bucket key.
		lifetimeKey := k[sep:]
		return addLifetimeTokens(lifetime, lifetimeKey, a.TotalTokens)
	})
}

// Token counts are nonnegative. A negative legacy aggregate indicates wraparound
// from the old unchecked addition, so treat it as already saturated.
func saturatingTokenSum(a, b int64) int64 {
	if a < 0 || b < 0 || a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func readLifetimeTokens(b *bolt.Bucket, key []byte) (int64, error) {
	raw := b.Get(key)
	if raw == nil {
		return 0, nil
	}
	if len(raw) != 8 {
		return 0, errors.New("meter: invalid lifetime token count")
	}
	total := binary.BigEndian.Uint64(raw)
	if total > math.MaxInt64 {
		return 0, errors.New("meter: invalid lifetime token count")
	}
	return int64(total), nil
}

func addLifetimeTokens(b *bolt.Bucket, key []byte, delta int64) error {
	if delta == 0 {
		return nil
	}
	total, err := readLifetimeTokens(b, key)
	if err != nil {
		return err
	}
	next := saturatingTokenSum(total, delta)
	if next == total {
		return nil
	}
	return b.Put(key, logKey(uint64(next)))
}

// Add atomically updates the usage and lifetime aggregates and any retained log.
func (l *Ledger) Add(e Entry) error {
	return l.AddWithUpstreamError(e, nil)
}

// AddWithUpstreamError records an exception under its own retention policy,
// even when the associated request row cannot be retained.
func (l *Ledger) AddWithUpstreamError(e Entry, failure *UpstreamFailure) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.addLocked(e, failure)
	if err != nil && e.UsageKnown {
		l.quotaWriteFailed = err
	}
	return err
}

// ReserveQuota holds an estimate for a live request. A nil settlement and no
// error means the estimate does not fit. Holds are process-local because the
// ledger has one owner and requests do not survive a process restart.
func (l *Ledger) ReserveQuota(keyID string, limit, estimate int64) (func(Entry, *UpstreamFailure) error, error) {
	start := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.perf.recordQuotaLockWait(time.Since(start))
	if l.db == nil {
		return nil, errors.New("meter: ledger closed")
	}
	if l.quotaWriteFailed != nil {
		return nil, l.quotaWriteFailed
	}
	if limit <= 0 || estimate <= 0 {
		return nil, errors.New("meter: invalid quota reservation")
	}
	var used int64
	if err := l.db.View(func(tx *bolt.Tx) error {
		var err error
		used, err = readLifetimeTokens(tx.Bucket(ledgerLifetime), aggregateKey("", keyID))
		return err
	}); err != nil {
		return nil, err
	}
	if estimate > limit-used || l.reserved[keyID] > limit-used-estimate {
		return nil, nil
	}
	if l.reserved == nil {
		l.reserved = make(map[string]int64)
	}
	l.reserved[keyID] += estimate
	settled := false
	return func(e Entry, failure *UpstreamFailure) error {
		l.mu.Lock()
		defer l.mu.Unlock()
		if settled || e.KeyID != keyID {
			return errors.New("meter: invalid quota settlement")
		}
		settled = true
		err := l.addLocked(e, failure)
		if err != nil && e.UsageKnown {
			l.quotaWriteFailed = err
		}
		if l.reserved[keyID] == estimate {
			delete(l.reserved, keyID)
		} else {
			l.reserved[keyID] -= estimate
		}
		return err
	}, nil
}

// usageModel keeps unattributed requests even when a model identifier is invalid.
func usageModel(model string) string {
	if len(model) > 128 || strings.ContainsRune(model, '\x00') {
		return ""
	}
	return model
}

func (l *Ledger) addLocked(e Entry, failure *UpstreamFailure) error {
	if l.db == nil {
		return errors.New("meter: ledger closed")
	}
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	if e.InputTokens < 0 || e.OutputTokens < 0 || e.TotalTokens < 0 {
		return errors.New("meter: token counts cannot be negative")
	}
	if e.TotalTokens == 0 {
		e.TotalTokens = saturatingTokenSum(e.InputTokens, e.OutputTokens)
	}
	if e.CachedInputTokens != nil && (!e.UsageKnown || *e.CachedInputTokens < 0 || *e.CachedInputTokens > e.InputTokens) {
		e.CachedInputTokens = nil
	}
	start := time.Now()
	err := l.db.Update(func(tx *bolt.Tx) error {
		if failure != nil {
			if err := putUpstreamError(tx, e, *failure, uint64(l.policy.UpstreamErrorMaxBytes)); err != nil {
				return err
			}
		}
		meta := tx.Bucket(ledgerMeta)
		seq := binary.BigEndian.Uint64(meta.Get(ledgerSequence))
		if seq == ^uint64(0) {
			return errors.New("meter: log ID exhausted")
		}
		seq++
		row := LogEntry{ID: seq, Entry: e}
		raw, err := json.Marshal(row)
		if err != nil {
			return err
		}
		size := binary.BigEndian.Uint64(meta.Get(ledgerLogBytes))
		logs := tx.Bucket(ledgerLogs)
		id := logKey(seq)
		rowSize := uint64(len(id) + len(raw))
		now := time.Now()
		// An oversized row cannot fit alone. Preserve existing rows and still count usage.
		if rowSize <= uint64(l.policy.MaxBytes) && (l.policy.MaxAge == 0 || !e.Time.Before(now.Add(-l.policy.MaxAge))) {
			if err := logs.Put(id, raw); err != nil {
				return err
			}
			if err := tx.Bucket(ledgerLogOrder).Put(logOrderKey(e.Time, id), nil); err != nil {
				return err
			}
			size += rowSize
		}
		if err := meta.Put(ledgerSequence, id); err != nil {
			return err
		}
		if err := trimLogs(tx, size, l.policy, now); err != nil {
			return err
		}
		date := e.Time.In(l.loc).Format("2006-01-02")
		b := tx.Bucket(ledgerAggregates)
		k := aggregateKey(date, e.KeyID)
		a := Aggregate{KeyID: e.KeyID, Date: date}
		if old := b.Get(k); old != nil {
			if err = json.Unmarshal(old, &a); err != nil {
				return err
			}
		}
		a.Requests++
		if e.KeyName != "" {
			a.KeyName = e.KeyName
		}
		if e.UsageKnown {
			a.InputTokens = saturatingTokenSum(a.InputTokens, e.InputTokens)
			a.OutputTokens = saturatingTokenSum(a.OutputTokens, e.OutputTokens)
			a.TotalTokens = saturatingTokenSum(a.TotalTokens, e.TotalTokens)
			a.addCacheUsage(e)
			if err := addLifetimeTokens(tx.Bucket(ledgerLifetime), aggregateKey("", e.KeyID), e.TotalTokens); err != nil {
				return err
			}
		} else {
			a.UnknownUsage++
		}
		raw, err = json.Marshal(a)
		if err != nil {
			return err
		}
		if err := b.Put(k, raw); err != nil {
			return err
		}
		mb := tx.Bucket(ledgerModels)
		model := usageModel(e.Model)
		mk := modelAggregateKey(date, e.KeyID, model)
		ma := Aggregate{KeyID: e.KeyID, KeyName: a.KeyName, Date: date, Model: model}
		if old := mb.Get(mk); old != nil {
			if err := json.Unmarshal(old, &ma); err != nil {
				return err
			}
			if e.KeyName != "" {
				ma.KeyName = e.KeyName
			}
		}
		ma.Requests++
		if e.UsageKnown {
			ma.InputTokens = saturatingTokenSum(ma.InputTokens, e.InputTokens)
			ma.OutputTokens = saturatingTokenSum(ma.OutputTokens, e.OutputTokens)
			ma.TotalTokens = saturatingTokenSum(ma.TotalTokens, e.TotalTokens)
			ma.addCacheUsage(e)
		} else {
			ma.UnknownUsage++
		}
		raw, err = json.Marshal(ma)
		if err != nil {
			return err
		}
		if err := mb.Put(mk, raw); err != nil {
			return err
		}
		return l.addHour(tx.Bucket(ledgerHours), e, date, a.KeyName, model, now)
	})
	l.perf.recordRequestWriteTransaction(time.Since(start))
	return err
}

// LifetimeTokens returns the known-token quota count for a key since its last
// reset. A legacy ledger starts with the daily aggregates present at migration.
// Keys without recorded tokens return zero.
func (l *Ledger) LifetimeTokens(keyID string) (total int64, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.db == nil {
		return 0, errors.New("meter: ledger closed")
	}
	err = l.db.View(func(tx *bolt.Tx) error {
		var readErr error
		total, readErr = readLifetimeTokens(tx.Bucket(ledgerLifetime), aggregateKey("", keyID))
		return readErr
	})
	return total, err
}

// KeyQuotaTotals reads the current quota counters in a single transaction.
// Missing entries in the result indicate that no reliable count was available.
func (l *Ledger) KeyQuotaTotals(keyIDs []string) map[string]int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.db == nil {
		return nil
	}
	totals := make(map[string]int64, len(keyIDs))
	if err := l.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(ledgerLifetime)
		for _, id := range keyIDs {
			if total, err := readLifetimeTokens(bucket, aggregateKey("", id)); err == nil {
				totals[id] = total
			}
		}
		return nil
	}); err != nil {
		return nil
	}
	return totals
}

// ResetKeyQuota clears a single key's quota counter. Requests recorded after
// this transaction count toward the new quota period.
func (l *Ledger) ResetKeyQuota(keyID string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.db == nil {
		return errors.New("meter: ledger closed")
	}
	return l.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(ledgerLifetime).Delete(aggregateKey("", keyID))
	})
}

// QueryUsage returns aggregates whose local date lies inclusively within from/to.
func (l *Ledger) QueryUsage(from, to time.Time) []Aggregate {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []Aggregate{}
	if l.db == nil {
		return out
	}
	start, end := from.In(l.loc).Format("2006-01-02"), to.In(l.loc).Format("2006-01-02")
	if start > end {
		return out
	}
	_ = l.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(ledgerAggregates).ForEach(func(_, v []byte) error {
			var a Aggregate
			if err := json.Unmarshal(v, &a); err != nil {
				return err
			}
			if a.Date >= start && a.Date <= end {
				out = append(out, a)
			}
			return nil
		})
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].Date == out[j].Date {
			return out[i].KeyID < out[j].KeyID
		}
		return out[i].Date < out[j].Date
	})
	return out
}

// QueryUsageWithModels returns key/day totals and model/day breakdown from one
// Bolt snapshot. Model=="" denotes legacy totals that cannot be attributed safely.
func (l *Ledger) QueryUsageWithModels(from, to time.Time) (totals, models []Aggregate) {
	totals, models, _ = l.queryUsage(from, to, false)
	return
}

// QueryUsageWithTimeline reads daily totals and the timeline from one snapshot.
func (l *Ledger) QueryUsageWithTimeline(from, to time.Time) ([]Aggregate, []Aggregate, UsageTimeline) {
	return l.queryUsage(from, to, true)
}

func (l *Ledger) queryUsage(from, to time.Time, includeTimeline bool) (totals, models []Aggregate, timeline UsageTimeline) {
	l.mu.Lock()
	defer l.mu.Unlock()
	totals, models = []Aggregate{}, []Aggregate{}
	if includeTimeline {
		timeline = UsageTimeline{Granularity: "day", Buckets: []string{}, Rows: []Aggregate{}}
	}
	if l.db == nil {
		return
	}
	firstDay, lastDay := civilDate(from.In(l.loc)), civilDate(to.In(l.loc))
	if firstDay.After(lastDay) {
		return
	}
	start, end := firstDay.Format(usageDateLayout), lastDay.Format(usageDateLayout)
	lastKey := append([]byte(end), 1)
	err := l.db.View(func(tx *bolt.Tx) error {
		for _, pair := range []struct {
			bucket *bolt.Bucket
			out    *[]Aggregate
		}{{tx.Bucket(ledgerAggregates), &totals}, {tx.Bucket(ledgerModels), &models}} {
			c := pair.bucket.Cursor()
			for k, v := c.Seek([]byte(start)); k != nil && bytes.Compare(k, lastKey) < 0; k, v = c.Next() {
				var a Aggregate
				if err := json.Unmarshal(v, &a); err != nil {
					return err
				}
				*pair.out = append(*pair.out, a)
			}
		}
		// Compare civil dates, not elapsed local time across DST transitions.
		if includeTimeline && !lastDay.After(firstDay.AddDate(0, 0, 2)) {
			timeline = l.hourlyTimeline(tx, firstDay, lastDay, totals, models)
		}
		return nil
	})
	sortAggregates(totals, false)
	sortAggregates(models, true)
	if err == nil && timeline.Granularity == "hour" && l.retryHourlyBackfill(timeline, totals, time.Now()) {
		_ = l.db.View(func(tx *bolt.Tx) error {
			timeline = l.hourlyTimeline(tx, firstDay, lastDay, totals, models)
			return nil
		})
	}
	if includeTimeline && timeline.Granularity != "hour" {
		timeline = dailyTimeline(firstDay, lastDay, totals, models)
	}
	return
}

func sortAggregates(rows []Aggregate, byModel bool) {
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Date != rows[j].Date {
			return rows[i].Date < rows[j].Date
		}
		if rows[i].KeyID != rows[j].KeyID {
			return rows[i].KeyID < rows[j].KeyID
		}
		if byModel {
			return rows[i].Model < rows[j].Model
		}
		return false
	})
}

// SeedKeyNames fills missing historical names without overwriting names already
// recorded in aggregate rows. Callers may pass deleted-key tombstone metadata.
func (l *Ledger) SeedKeyNames(names map[string]string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.db == nil {
		return errors.New("meter: ledger closed")
	}
	return l.db.Update(func(tx *bolt.Tx) error {
		for _, bucket := range []*bolt.Bucket{tx.Bucket(ledgerAggregates), tx.Bucket(ledgerModels), tx.Bucket(ledgerHours)} {
			if bucket == nil {
				continue
			}
			var updates = make([]struct{ k, v []byte }, 0)
			if err := bucket.ForEach(func(k, v []byte) error {
				var a Aggregate
				if err := json.Unmarshal(v, &a); err != nil {
					return err
				}
				if a.KeyName == "" && names[a.KeyID] != "" {
					a.KeyName = names[a.KeyID]
					raw, err := json.Marshal(a)
					if err != nil {
						return err
					}
					updates = append(updates, struct{ k, v []byte }{append([]byte(nil), k...), raw})
				}
				return nil
			}); err != nil {
				return err
			}
			for _, u := range updates {
				if err := bucket.Put(u.k, u.v); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// ClearUsage deletes daily and hourly usage. Request logs and lifetime quota
// counters are retained. The return count is the number of daily rows deleted.
func (l *Ledger) ClearUsage() (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.db == nil {
		return 0, errors.New("meter: ledger closed")
	}
	n := 0
	err := l.db.Update(func(tx *bolt.Tx) error {
		for i, name := range [][]byte{ledgerAggregates, ledgerModels, ledgerHours} {
			if i < 2 {
				n += tx.Bucket(name).Stats().KeyN
			}
			if err := tx.DeleteBucket(name); err != nil {
				return err
			}
			if _, err := tx.CreateBucket(name); err != nil {
				return err
			}
		}
		meta := tx.Bucket(ledgerMeta)
		return meta.Put(hourlyBackfillAfterID, bytes.Clone(meta.Get(ledgerSequence)))
	})
	return n, err
}

// QueryLogs returns newest-first rows with ID < before (or all rows when before=0).
// A nonempty keyID filters the result. The cursor is a stable numeric ID.
func (l *Ledger) QueryLogs(keyID string, before uint64, limit int) ([]LogEntry, error) {
	return l.QueryFilteredLogs(context.Background(), keyID, "", "", before, limit)
}

// QueryFilteredLogs applies exact filters before taking the page limit. Scan in
// batches so sparse filters do not hold up request recording for the whole scan.
func (l *Ledger) QueryFilteredLogs(ctx context.Context, keyID, model, channel string, before uint64, limit int) ([]LogEntry, error) {
	const scanBatch = 512
	out := []LogEntry{}
	for len(out) < limit {
		var more bool
		err := l.viewLogs(ctx, func(tx *bolt.Tx) error {
			c := tx.Bucket(ledgerLogs).Cursor()
			k, v := c.Last()
			if before > 0 {
				k, v = c.Seek(logKey(before))
				if k == nil {
					k, v = c.Last()
				} else {
					k, v = c.Prev()
				}
			}
			scanned := 0
			for ; k != nil; k, v = c.Prev() {
				if scanned == scanBatch {
					more = true
					break
				}
				scanned++
				if len(k) != 8 {
					return errors.New("meter: invalid log key")
				}
				before = binary.BigEndian.Uint64(k)
				var row LogEntry
				if err := json.Unmarshal(v, &row); err != nil {
					return err
				}
				if row.ID != before || before == 0 {
					return errors.New("meter: mismatched log ID")
				}
				if (keyID != "" && row.Entry.KeyID != keyID) ||
					(model != "" && row.Entry.Model != model) ||
					(channel != "" && row.Entry.Channel != channel) {
					continue
				}
				out = append(out, row)
				if len(out) == limit {
					break
				}
			}
			return nil
		})
		if err != nil || !more {
			return out, err
		}
	}
	return out, nil
}

// ClearLogs removes request metadata older than before without changing usage aggregates.
func (l *Ledger) ClearLogs(before time.Time) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.db == nil {
		return 0, errors.New("meter: ledger closed")
	}
	n := 0
	err := l.db.Update(func(tx *bolt.Tx) error {
		var cutoff []byte
		var maxSize uint64
		if !before.IsZero() {
			cutoff = logOrderKey(before, nil)
			maxSize = math.MaxUint64
		}
		var err error
		n, err = deleteOldestLogs(tx, logBytes(tx), cutoff, maxSize)
		return err
	})
	return n, err
}

// SetPolicy applies retention immediately and keeps the old policy if pruning fails.
func (l *Ledger) SetPolicy(p Policy) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.db == nil {
		return errors.New("meter: ledger closed")
	}
	if p.MaxBytes <= 0 {
		p.MaxBytes = ledgerDefaultBytes
	}
	if p.UpstreamErrorMaxBytes <= 0 {
		p.UpstreamErrorMaxBytes = defaultUpstreamErrorMaxBytes
	}
	if p.MaxAge < 0 {
		return fmt.Errorf("meter: negative max age")
	}
	if err := l.pruneLocked(time.Now(), p); err != nil {
		return err
	}
	l.policy = p
	return nil
}

// Prune applies log retention and the daily and hourly aggregate retention windows.
func (l *Ledger) Prune() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.db == nil {
		return errors.New("meter: ledger closed")
	}
	return l.pruneLocked(time.Now(), l.policy)
}

func logBytes(tx *bolt.Tx) uint64 {
	return binary.BigEndian.Uint64(tx.Bucket(ledgerMeta).Get(ledgerLogBytes))
}

func trimLogs(tx *bolt.Tx, size uint64, policy Policy, now time.Time) error {
	var cutoff []byte
	if policy.MaxAge > 0 {
		cutoff = logOrderKey(now.Add(-policy.MaxAge), nil)
	}
	_, err := deleteOldestLogs(tx, size, cutoff, uint64(policy.MaxBytes))
	return err
}

// With a maxSize larger than any ledger, only rows before cutoff are deleted.
func deleteOldestLogs(tx *bolt.Tx, size uint64, cutoff []byte, maxSize uint64) (int, error) {
	logs := tx.Bucket(ledgerLogs)
	order := tx.Bucket(ledgerLogOrder)
	cursor := order.Cursor()
	n := 0
	for key, _ := cursor.First(); key != nil; key, _ = cursor.First() {
		if size <= maxSize && (cutoff == nil || bytes.Compare(key, cutoff) >= 0) {
			break
		}
		id := key[12:]
		raw := logs.Get(id)
		if raw == nil || uint64(len(id)+len(raw)) > size {
			return 0, errors.New("meter: inconsistent log index or byte count")
		}
		size -= uint64(len(id) + len(raw))
		if err := logs.Delete(id); err != nil {
			return 0, err
		}
		if err := cursor.Delete(); err != nil {
			return 0, err
		}
		n++
	}
	if size != logBytes(tx) {
		if err := tx.Bucket(ledgerMeta).Put(ledgerLogBytes, logKey(size)); err != nil {
			return 0, err
		}
	}
	return n, nil
}

func (l *Ledger) pruneLocked(now time.Time, policy Policy) error {
	return l.db.Update(func(tx *bolt.Tx) error {
		if err := trimLogs(tx, logBytes(tx), policy, now); err != nil {
			return err
		}
		if size := upstreamErrorBytes(tx); size > uint64(policy.UpstreamErrorMaxBytes) {
			if err := trimUpstreamErrors(tx, size, uint64(policy.UpstreamErrorMaxBytes)); err != nil {
				return err
			}
		}
		cutoff := now.In(l.loc).AddDate(0, 0, -ledgerHistoryDays).Format("2006-01-02")
		ag := tx.Bucket(ledgerAggregates)
		var expired [][]byte
		ac := ag.Cursor()
		for k, _ := ac.First(); k != nil && string(k) < cutoff; k, _ = ac.Next() {
			expired = append(expired, append([]byte(nil), k...))
		}
		for _, k := range expired {
			if err := ag.Delete(k); err != nil {
				return err
			}
		}
		mb := tx.Bucket(ledgerModels)
		var expiredModels [][]byte
		mc := mb.Cursor()
		for k, _ := mc.First(); k != nil; k, _ = mc.Next() {
			sep := bytes.IndexByte(k, 0)
			if sep >= 0 && string(k[:sep]) < cutoff {
				expiredModels = append(expiredModels, append([]byte(nil), k...))
			}
		}
		for _, k := range expiredModels {
			if err := mb.Delete(k); err != nil {
				return err
			}
		}
		return pruneHours(tx.Bucket(ledgerHours), hourlyCutoff(now, l.loc))
	})
}

// Close closes the underlying BoltDB file; repeated calls are safe.
func (l *Ledger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.db == nil {
		return nil
	}
	err := l.db.Close()
	l.db = nil
	return err
}

func (l *Ledger) LogBytes() (total int64, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.db == nil {
		return 0, errors.New("meter: ledger closed")
	}
	err = l.db.View(func(tx *bolt.Tx) error {
		total = int64(binary.BigEndian.Uint64(tx.Bucket(ledgerMeta).Get(ledgerLogBytes)))
		return nil
	})
	return
}
