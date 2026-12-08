// Package meter's Ledger stores aggregates and independently-retained request logs.
package meter

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	ledgerLogs       = []byte("logs")
	ledgerAggregates = []byte("aggregates")
	ledgerLifetime   = []byte("lifetime-tokens")
	ledgerMeta       = []byte("meta")
	ledgerSequence   = []byte("sequence")
	ledgerLogBytes   = []byte("log-bytes")
)

// Entry is the completed request information retained by the ledger. UsageKnown
// distinguishes a known zero-token response from an unavailable usage report.
type Entry struct {
	KeyName      string        `json:"key_name,omitempty"`
	Protocol     string        `json:"protocol,omitempty"`
	Time         time.Time     `json:"time"`
	IP           string        `json:"ip,omitempty"`
	KeyID        string        `json:"key_id,omitempty"`
	Model        string        `json:"model,omitempty"`
	Status       int           `json:"status,omitempty"`
	InputTokens  int64         `json:"input_tokens"`
	OutputTokens int64         `json:"output_tokens"`
	TotalTokens  int64         `json:"total_tokens"`
	UsageKnown   bool          `json:"usage_known"`
	Duration     time.Duration `json:"duration,omitempty"`
}

// Aggregate reports totals for a key and local calendar date.
type Aggregate struct {
	Requests     uint64 `json:"requests"`
	KeyID        string `json:"key_id"`
	Date         string `json:"date"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	TotalTokens  int64  `json:"total_tokens"`
	UnknownUsage uint64 `json:"unknown_usage"`
}

// LogEntry associates a stable monotonically increasing ID with a request.
type LogEntry struct {
	ID    uint64 `json:"id"`
	Entry Entry  `json:"entry"`
}

// Policy bounds log bytes and their age. The newest ProtectRecent duration is
// exempt from size pruning. Aggregates are retained independently.
type Policy struct {
	MaxBytes      int64
	MaxAge        time.Duration
	ProtectRecent time.Duration
}

// Ledger is a transactional BoltDB-backed meter. Multiple Ledger instances
// must not open the same path concurrently (BoltDB enforces this at the file level).
type Ledger struct {
	mu     sync.Mutex
	db     *bolt.DB
	loc    *time.Location
	policy Policy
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
	l := &Ledger{db: db, loc: loc, policy: Policy{MaxBytes: ledgerDefaultBytes, MaxAge: ledgerDefaultAge, ProtectRecent: 5 * time.Minute}}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{ledgerLogs, ledgerAggregates, ledgerMeta} {
			if _, e := tx.CreateBucketIfNotExists(name); e != nil {
				return e
			}
		}
		if tx.Bucket(ledgerLifetime) == nil {
			if err := seedLifetimeTokens(tx); err != nil {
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
			return tx.Bucket(ledgerMeta).Put(ledgerLogBytes, logKey(n))
		}
		return nil
	})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return l, nil
}

func logKey(id uint64) []byte              { k := make([]byte, 8); binary.BigEndian.PutUint64(k, id); return k }
func aggregateKey(date, key string) []byte { return []byte(date + "\x00" + key) }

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

// Add atomically updates the daily and lifetime aggregates and any retained log.
func (l *Ledger) Add(e Entry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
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
	return l.db.Update(func(tx *bolt.Tx) error {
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
		nextSize := size + uint64(8+len(raw))
		// With protected recent logs, allow an overflow window while imposing an independent disk budget.
		hardBudget := uint64(l.policy.MaxBytes) + (1 << 20)
		if nextSize <= hardBudget {
			if err = logs.Put(logKey(seq), raw); err != nil {
				return err
			}
			if err = meta.Put(ledgerSequence, logKey(seq)); err != nil {
				return err
			}
			if err = meta.Put(ledgerLogBytes, logKey(nextSize)); err != nil {
				return err
			}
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
		if e.UsageKnown {
			a.InputTokens = saturatingTokenSum(a.InputTokens, e.InputTokens)
			a.OutputTokens = saturatingTokenSum(a.OutputTokens, e.OutputTokens)
			a.TotalTokens = saturatingTokenSum(a.TotalTokens, e.TotalTokens)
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
		return b.Put(k, raw)
	})
}

// LifetimeTokens returns the known-token total for a key. A legacy ledger starts
// with the daily aggregates still present at migration. Later retention does not
// reduce this total. Keys without recorded tokens return zero.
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

// QueryLogs returns newest-first rows with ID < before (or all rows when before=0).
// A nonempty keyID filters the result. The cursor is a stable numeric ID.
func (l *Ledger) QueryLogs(keyID string, before uint64, limit int) ([]LogEntry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []LogEntry{}
	if l.db == nil {
		return out, errors.New("meter: ledger closed")
	}
	if limit <= 0 {
		return out, nil
	}
	err := l.db.View(func(tx *bolt.Tx) error {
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
		for ; k != nil; k, v = c.Prev() {
			if len(k) != 8 {
				continue
			}
			var row LogEntry
			if err := json.Unmarshal(v, &row); err != nil {
				return err
			}
			if before > 0 && row.ID >= before {
				continue
			}
			if keyID != "" && row.Entry.KeyID != keyID {
				continue
			}
			out = append(out, row)
			if len(out) >= limit {
				break
			}
		}
		return nil
	})
	return out, err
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
		b := tx.Bucket(ledgerLogs)
		meta := tx.Bucket(ledgerMeta)
		size := binary.BigEndian.Uint64(meta.Get(ledgerLogBytes))
		var ids []uint64
		if err := b.ForEach(func(k, v []byte) error {
			var row LogEntry
			if err := json.Unmarshal(v, &row); err != nil {
				return err
			}
			if before.IsZero() || row.Entry.Time.Before(before) {
				ids = append(ids, row.ID)
				size -= uint64(len(k) + len(v))
			}
			return nil
		}); err != nil {
			return err
		}
		for _, id := range ids {
			if err := b.Delete(logKey(id)); err != nil {
				return err
			}
		}
		n = len(ids)

		return meta.Put(ledgerLogBytes, logKey(size))
	})
	return n, err
}

// SetPolicy replaces retention policy; nonpositive limits select safe defaults.
func (l *Ledger) SetPolicy(p Policy) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.db == nil {
		return errors.New("meter: ledger closed")
	}
	if p.MaxBytes <= 0 {
		p.MaxBytes = ledgerDefaultBytes
	}
	if p.MaxAge < 0 {
		return fmt.Errorf("meter: negative max age")
	}
	if p.ProtectRecent < 0 {
		return fmt.Errorf("meter: negative protected duration")
	}
	l.policy = p
	return l.pruneLocked(time.Now())
}

// Prune applies age, logical log-byte budget and 400-day aggregate retention.
func (l *Ledger) Prune() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.db == nil {
		return errors.New("meter: ledger closed")
	}
	return l.pruneLocked(time.Now())
}

func (l *Ledger) pruneLocked(now time.Time) error {
	return l.db.Update(func(tx *bolt.Tx) error {
		logs := tx.Bucket(ledgerLogs)
		type candidate struct {
			k    []byte
			row  LogEntry
			size int
		}
		rows := []candidate{}
		total := int64(0)
		c := logs.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var row LogEntry
			if err := json.Unmarshal(v, &row); err != nil {
				return err
			}
			cp := append([]byte(nil), k...)
			rows = append(rows, candidate{cp, row, len(v) + len(k)})
			total += int64(len(v) + len(k))
		}
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].row.Entry.Time.Equal(rows[j].row.Entry.Time) {
				return binary.BigEndian.Uint64(rows[i].k) < binary.BigEndian.Uint64(rows[j].k)
			}
			return rows[i].row.Entry.Time.Before(rows[j].row.Entry.Time)
		})
		protectedAfter := now.Add(-l.policy.ProtectRecent)
		doomed := map[string]bool{}
		for _, r := range rows {
			if l.policy.MaxAge > 0 && r.row.Entry.Time.Before(now.Add(-l.policy.MaxAge)) {
				doomed[string(r.k)] = true
				total -= int64(r.size)
			}
		}
		for _, r := range rows {
			if total <= l.policy.MaxBytes {
				break
			}
			if doomed[string(r.k)] || !r.row.Entry.Time.Before(protectedAfter) {
				continue
			}
			doomed[string(r.k)] = true
			total -= int64(r.size)
		}
		for k := range doomed {
			if err := logs.Delete([]byte(k)); err != nil {
				return err
			}
		}
		meta := tx.Bucket(ledgerMeta)
		if uint64(total) != binary.BigEndian.Uint64(meta.Get(ledgerLogBytes)) {
			if err := meta.Put(ledgerLogBytes, logKey(uint64(total))); err != nil {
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

		return nil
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
