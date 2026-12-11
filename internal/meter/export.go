package meter

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"

	bolt "go.etcd.io/bbolt"
)

var ledgerExportSource = []byte("log-export-source")

func ensureExportSource(meta *bolt.Bucket, key []byte) error {
	if meta.Get(key) != nil {
		return nil
	}
	var source [16]byte
	if _, err := rand.Read(source[:]); err != nil {
		return err
	}
	return meta.Put(key, source[:])
}

// ExportLogs walks retained logs up to the newest ID at the start. Each page
// is copied out of Bolt before calling write, so slow downloads do not block
// ledger operations. Concurrent retention may remove rows not yet read.
func (l *Ledger) ExportLogs(ctx context.Context, write func(sourceID string, rows []LogEntry) error) error {
	return exportLedgerRows(l, ctx, ledgerLogs, ledgerExportSource, func(row LogEntry) uint64 { return row.ID }, write)
}

func exportLedgerRows[T any](l *Ledger, ctx context.Context, bucket, sourceKey []byte, rowID func(T) uint64, write func(string, []T) error) error {
	var sourceID string
	var maxID uint64
	err := l.viewLogs(ctx, func(tx *bolt.Tx) error {
		source := tx.Bucket(ledgerMeta).Get(sourceKey)
		if len(source) != 16 {
			return errors.New("meter: missing or invalid log export source")
		}
		sourceID = hex.EncodeToString(source)
		key, _ := tx.Bucket(bucket).Cursor().Last()
		if len(key) == 8 {
			maxID = binary.BigEndian.Uint64(key)
		}
		return nil
	})
	if err != nil {
		return err
	}
	const maxPageBytes = 128 << 10
	const maxPageRows = 256
	var after uint64
	for {
		rows := make([]T, 0, maxPageRows)
		if after < maxID {
			err = l.viewLogs(ctx, func(tx *bolt.Tx) error {
				size := 0
				c := tx.Bucket(bucket).Cursor()
				for k, raw := c.Seek(logKey(after + 1)); len(k) == 8; k, raw = c.Next() {
					id := binary.BigEndian.Uint64(k)
					if id > maxID || len(rows) == maxPageRows || (len(rows) != 0 && size+len(raw) > maxPageBytes) {
						break
					}
					if err := ctx.Err(); err != nil {
						return err
					}
					var row T
					if err := json.Unmarshal(raw, &row); err != nil {
						return err
					}
					if rowID(row) != id {
						return errors.New("meter: mismatched log ID")
					}
					rows = append(rows, row)
					size += len(raw)
					after = id
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := write(sourceID, rows); err != nil {
			return err
		}
		if len(rows) == 0 || after >= maxID {
			return nil
		}
	}
}

func (l *Ledger) viewLogs(ctx context.Context, read func(*bolt.Tx) error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.db == nil {
		return errors.New("meter: ledger closed")
	}
	return l.db.View(read)
}
