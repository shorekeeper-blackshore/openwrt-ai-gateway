package meter

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"unicode/utf8"

	bolt "go.etcd.io/bbolt"
)

const defaultUpstreamErrorMaxBytes int64 = 8 << 20

var (
	ledgerUpstreamErrors      = []byte("upstream-errors")
	ledgerUpstreamErrorBytes  = []byte("upstream-error-bytes")
	ledgerUpstreamErrorSource = []byte("upstream-error-export-source")
)

// UpstreamFailure is the diagnostic payload stored with a failed request.
// The name and JSON keys are retained for compatibility with upstream diagnostics.
type UpstreamFailure struct {
	Direction     string `json:"direction,omitempty"`
	Stage         string `json:"stage"`
	Summary       string `json:"upstream_error"`
	Detail        string `json:"detail,omitempty"`
	Body          string `json:"upstream_body,omitempty"`
	BodyTruncated bool   `json:"upstream_body_truncated"`
	RequestID     string `json:"upstream_request_id,omitempty"`
	ContentType   string `json:"upstream_content_type,omitempty"`
	Protocol      string `json:"upstream_protocol,omitempty"`
	Model         string `json:"upstream_model,omitempty"`
	Host          string `json:"upstream_host,omitempty"`
	Stream        bool   `json:"stream"`
}

type UpstreamErrorEntry struct {
	ID      uint64          `json:"id"`
	Entry   Entry           `json:"entry"`
	Failure UpstreamFailure `json:"failure"`
}

// The new bucket is the migration marker. Creating it, importing the retained
// summaries, and normalizing request rows share one transaction.
func initUpstreamErrors(tx *bolt.Tx, maxBytes uint64) error {
	if tx.Bucket(ledgerUpstreamErrors) != nil {
		return nil
	}
	if _, err := tx.CreateBucket(ledgerUpstreamErrors); err != nil {
		return err
	}
	meta := tx.Bucket(ledgerMeta)
	if err := ensureExportSource(meta, ledgerUpstreamErrorSource); err != nil {
		return err
	}
	if err := meta.Put(ledgerUpstreamErrorBytes, logKey(0)); err != nil {
		return err
	}
	logs := tx.Bucket(ledgerLogs)
	cursor := logs.Cursor()
	size := logBytes(tx)
	for key, raw := cursor.First(); key != nil; key, raw = cursor.Next() {
		var legacy struct {
			ID    uint64 `json:"id"`
			Entry struct {
				Entry
				Summary string `json:"upstream_error"`
			} `json:"entry"`
		}
		if err := json.Unmarshal(raw, &legacy); err != nil {
			return err
		}
		if legacy.Entry.Summary == "" {
			continue
		}
		if err := putUpstreamError(tx, legacy.Entry.Entry, UpstreamFailure{Stage: "legacy", Summary: legacy.Entry.Summary}, maxBytes); err != nil {
			return err
		}
		newRaw, err := json.Marshal(LogEntry{ID: legacy.ID, Entry: legacy.Entry.Entry})
		if err != nil {
			return err
		}
		// A write invalidates the cursor position. Seek the row again before Next.
		id := append([]byte(nil), key...)
		if oldSize := uint64(len(raw)); oldSize <= size {
			size = size - oldSize + uint64(len(newRaw))
		} else {
			return errors.New("meter: inconsistent request log byte count")
		}
		if err := logs.Put(id, newRaw); err != nil {
			return err
		}
		cursor.Seek(id)
	}
	return meta.Put(ledgerLogBytes, logKey(size))
}

func upstreamErrorBytes(tx *bolt.Tx) uint64 {
	return binary.BigEndian.Uint64(tx.Bucket(ledgerMeta).Get(ledgerUpstreamErrorBytes))
}

func putUpstreamError(tx *bolt.Tx, e Entry, failure UpstreamFailure, maxBytes uint64) error {
	logs := tx.Bucket(ledgerUpstreamErrors)
	if logs.Sequence() == ^uint64(0) {
		return errors.New("meter: upstream error ID exhausted")
	}
	id, err := logs.NextSequence()
	if err != nil {
		return err
	}
	key := logKey(id)
	if maxBytes <= uint64(len(key)) {
		return nil
	}
	raw, err := fitUpstreamError(UpstreamErrorEntry{ID: id, Entry: e, Failure: failure}, maxBytes-uint64(len(key)))
	if err != nil || raw == nil {
		return err
	}
	rowBytes := uint64(len(key) + len(raw))
	if err := logs.Put(key, raw); err != nil {
		return err
	}
	return trimUpstreamErrors(tx, upstreamErrorBytes(tx)+rowBytes, maxBytes)
}

// Charge the encoded size, including JSON escapes. Keep the longest body
// that fits, or omit it and trim Detail when the remaining metadata is too large.
func fitUpstreamError(row UpstreamErrorEntry, maxBytes uint64) ([]byte, error) {
	encode := func() ([]byte, error) { return json.Marshal(row) }
	raw, err := encode()
	if err != nil || uint64(len(raw)) <= maxBytes {
		return raw, err
	}
	for _, field := range []*string{&row.Failure.Body, &row.Failure.Detail} {
		original := *field
		if original == "" {
			continue
		}
		if field == &row.Failure.Body {
			row.Failure.BodyTruncated = true
		}
		*field = ""
		raw, err = encode()
		if err != nil {
			return nil, err
		}
		if uint64(len(raw)) > maxBytes {
			continue
		}
		var encodeErr error
		sort.Search(len(original), func(i int) bool {
			n := i + 1
			for n < len(original) && !utf8.RuneStart(original[n]) {
				n--
				if n == 0 {
					break
				}
			}
			*field = original[:n]
			candidate, err := encode()
			if err != nil {
				encodeErr = err
				return true
			}
			if uint64(len(candidate)) > maxBytes {
				return true
			}
			raw = candidate
			return false
		})
		return raw, encodeErr
	}
	// Preserve previously retained rows if the essential metadata cannot fit.
	return nil, nil
}

func trimUpstreamErrors(tx *bolt.Tx, size, maxBytes uint64) error {
	cursor := tx.Bucket(ledgerUpstreamErrors).Cursor()
	for size > maxBytes {
		key, raw := cursor.First()
		rowBytes := uint64(len(key) + len(raw))
		if key == nil || rowBytes > size {
			return errors.New("meter: inconsistent upstream error byte count")
		}
		size -= rowBytes
		if err := cursor.Delete(); err != nil {
			return err
		}
	}
	return tx.Bucket(ledgerMeta).Put(ledgerUpstreamErrorBytes, logKey(size))
}

type UpstreamErrorQuery struct {
	KeyID, Model, Channel, Stage string
	Direction                    string
	Status                       *int
	Before                       uint64
	Limit                        int
	IncludeFilters               bool
}

type UpstreamErrorPage struct {
	Rows                     []UpstreamErrorEntry
	NextBefore               uint64
	Bytes                    int64
	Models, Channels, Stages []string
	Statuses                 []int
}

// QueryUpstreamErrors returns a newest-first page under an exclusive ID cursor.
// Small read batches let request recording continue during sparse scans.
func (l *Ledger) QueryUpstreamErrors(ctx context.Context, query UpstreamErrorQuery) (UpstreamErrorPage, error) {
	const scanBatch = 128
	const maxPageBytes = 2 << 20
	page := UpstreamErrorPage{Rows: []UpstreamErrorEntry{}}
	models, channels, stages, statuses := map[string]struct{}{}, map[string]struct{}{}, map[string]struct{}{}, map[int]struct{}{}
	var scanBefore uint64
	if !query.IncludeFilters {
		scanBefore = query.Before
	}
	first, more, pageFull := true, true, query.Limit <= 0
	var pageBytes int
	for more {
		more = false
		err := l.viewLogs(ctx, func(tx *bolt.Tx) error {
			if first {
				first = false
				page.Bytes = int64(upstreamErrorBytes(tx))
			}
			cursor := tx.Bucket(ledgerUpstreamErrors).Cursor()
			var key, raw []byte
			if scanBefore > 0 {
				if key, _ = cursor.Seek(logKey(scanBefore)); key != nil {
					key, raw = cursor.Prev()
				} else {
					key, raw = cursor.Last()
				}
			} else {
				key, raw = cursor.Last()
			}
			for scanned := 0; key != nil; key, raw = cursor.Prev() {
				if scanned == scanBatch {
					more = true
					break
				}
				scanned++
				if err := ctx.Err(); err != nil {
					return err
				}
				if len(key) != 8 {
					return errors.New("meter: invalid upstream error key")
				}
				scanBefore = binary.BigEndian.Uint64(key)
				var row UpstreamErrorEntry
				if err := json.Unmarshal(raw, &row); err != nil {
					return err
				}
				if row.ID != scanBefore || row.ID == 0 {
					return errors.New("meter: mismatched upstream error ID")
				}
				row.normalizeDirection()
				if query.Direction != "" && query.Direction != row.Failure.Direction {
					continue
				}
				if query.IncludeFilters {
					if row.Entry.Model != "" {
						models[row.Entry.Model] = struct{}{}
					}
					if row.Entry.Channel != "" {
						channels[row.Entry.Channel] = struct{}{}
					}
					if row.Failure.Stage != "" {
						stages[row.Failure.Stage] = struct{}{}
					}
					if row.Failure.Direction == "upstream" {
						statuses[row.Entry.UpstreamStatus] = struct{}{}
					}
				}
				if pageFull || (query.Before != 0 && row.ID >= query.Before) || !query.matches(row) {
					continue
				}
				if len(page.Rows) == query.Limit || (len(page.Rows) > 0 && pageBytes+len(raw) > maxPageBytes) {
					page.NextBefore = page.Rows[len(page.Rows)-1].ID
					if !query.IncludeFilters {
						return nil
					}
					pageFull = true
					continue
				}
				page.Rows = append(page.Rows, row)
				pageBytes += len(raw)
			}
			return nil
		})
		if err != nil {
			return UpstreamErrorPage{}, err
		}
	}
	page.Models, page.Channels, page.Stages, page.Statuses = sortedSet(models), sortedSet(channels), sortedSet(stages), sortedSet(statuses)
	return page, nil
}

func (q UpstreamErrorQuery) matches(row UpstreamErrorEntry) bool {
	return (q.KeyID == "" || q.KeyID == row.Entry.KeyID) &&
		(q.Model == "" || q.Model == row.Entry.Model) &&
		(q.Channel == "" || q.Channel == row.Entry.Channel) &&
		(q.Stage == "" || q.Stage == row.Failure.Stage) &&
		(q.Status == nil || (row.Failure.Direction == "upstream" && *q.Status == row.Entry.UpstreamStatus))
}

func sortedSet[T ~string | ~int](set map[T]struct{}) []T {
	out := make([]T, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}

func (row *UpstreamErrorEntry) normalizeDirection() {
	if row.Failure.Direction == "" { // Historical rows omit direction.
		row.Failure.Direction = "upstream"
	}
}

func (l *Ledger) ExportUpstreamErrors(ctx context.Context, write func(sourceID string, rows []UpstreamErrorEntry) error) error {
	return exportLedgerRows(l, ctx, ledgerUpstreamErrors, ledgerUpstreamErrorSource, func(row UpstreamErrorEntry) uint64 { return row.ID }, func(source string, rows []UpstreamErrorEntry) error {
		for i := range rows {
			rows[i].normalizeDirection()
		}
		return write(source, rows)
	})
}

// AddRejectedRequest records an exception for a pre-metering rejection.
func (l *Ledger) AddRejectedRequest(e Entry, failure UpstreamFailure) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.db == nil {
		return errors.New("meter: ledger closed")
	}
	return l.db.Update(func(tx *bolt.Tx) error {
		return putUpstreamError(tx, e, failure, uint64(l.policy.UpstreamErrorMaxBytes))
	})
}
