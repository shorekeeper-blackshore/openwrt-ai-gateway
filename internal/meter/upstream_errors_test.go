package meter

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	bolt "go.etcd.io/bbolt"
)

func TestUpstreamErrorRetentionIsIndependent(t *testing.T) {
	l, err := OpenLedger(filepath.Join(t.TempDir(), "usage.db"), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	policy := Policy{MaxBytes: 1 << 20, MaxAge: 24 * time.Hour, UpstreamErrorMaxBytes: 1600}
	if err := l.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
	failure := UpstreamFailure{Stage: "response", Summary: "bad response", Body: strings.Repeat("a", 500)}
	for range 4 {
		if err := l.AddWithUpstreamError(Entry{KeyID: "key", Status: 502, UsageKnown: true, InputTokens: 1}, &failure); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	query := func() UpstreamErrorPage {
		t.Helper()
		page, err := l.QueryUpstreamErrors(ctx, UpstreamErrorQuery{Limit: 10})
		if err != nil || page.Bytes > policy.UpstreamErrorMaxBytes {
			t.Fatalf("wrong byte accounting: %+v (%v)", page, err)
		}
		return page
	}
	if page := query(); len(page.Rows) != 2 || page.Rows[0].ID != 4 || page.Rows[1].ID != 3 {
		t.Fatalf("rotation did not retain the newest events: %+v", page)
	}
	if rows, err := l.QueryLogs("", 0, 10); err != nil || len(rows) != 4 {
		t.Fatalf("exception rotation removed request rows: %+v (%v)", rows, err)
	}
	if deleted, err := l.ClearLogs(time.Time{}); err != nil || deleted != 4 {
		t.Fatalf("clear logs: %d (%v)", deleted, err)
	}
	old := time.Now().Add(-48 * time.Hour)
	failure.Body = strings.Repeat("你<\n", 1000)
	if err := l.AddWithUpstreamError(Entry{Time: old, KeyID: "key", Status: 502, UsageKnown: true, InputTokens: 1}, &failure); err != nil {
		t.Fatal(err)
	}
	page := query()
	if len(page.Rows) != 1 || page.Rows[0].ID != 5 || !page.Rows[0].Failure.BodyTruncated || page.Rows[0].Failure.Body == "" || !utf8.ValidString(page.Rows[0].Failure.Body) || !strings.HasPrefix(failure.Body, page.Rows[0].Failure.Body) {
		t.Fatalf("large body was not trimmed under the encoded byte budget: %+v", page)
	}
	if rows, err := l.QueryLogs("", 0, 10); err != nil || len(rows) != 0 {
		t.Fatalf("request age limit failed: %+v (%v)", rows, err)
	}
	if total, err := l.LifetimeTokens("key"); err != nil || total != 5 {
		t.Fatalf("retention changed the quota counter: %d (%v)", total, err)
	}
	if _, err := l.ClearUsage(); err != nil || len(query().Rows) != 1 {
		t.Fatalf("clearing usage changed the exception archive: %v", err)
	}
	policy.UpstreamErrorMaxBytes = 1
	if err := l.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
	if page := query(); len(page.Rows) != 0 || page.Bytes != 0 {
		t.Fatalf("lowered cap did not immediately prune: %+v", page)
	}
}

func TestLegacyUpstreamErrorMigrationRunsOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	l, err := OpenLedger(path, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	for range 3 {
		if err := l.Add(Entry{Time: at, Model: "public", UpstreamStatus: 429}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.db.Update(func(tx *bolt.Tx) error {
		if err := tx.DeleteBucket(ledgerUpstreamErrors); err != nil {
			return err
		}
		logs, meta := tx.Bucket(ledgerLogs), tx.Bucket(ledgerMeta)
		var size uint64
		for id := uint64(1); id <= 3; id++ {
			key := logKey(id)
			raw := logs.Get(key)
			if id != 2 {
				var row struct {
					ID    uint64                     `json:"id"`
					Entry map[string]json.RawMessage `json:"entry"`
				}
				if err := json.Unmarshal(raw, &row); err != nil {
					return err
				}
				row.Entry["upstream_error"] = json.RawMessage(`"Upstream HTTP 429"`)
				var err error
				raw, err = json.Marshal(row)
				if err != nil {
					return err
				}
				if err := logs.Put(key, raw); err != nil {
					return err
				}
			}
			size += uint64(len(key) + len(raw))
		}
		return meta.Put(ledgerLogBytes, logKey(size))
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	var firstSource string
	for range 2 {
		func() {
			l, err := OpenLedger(path, time.UTC)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			if err := l.db.View(func(tx *bolt.Tx) error {
				var size uint64
				err := tx.Bucket(ledgerLogs).ForEach(func(key, raw []byte) error {
					if bytes.Contains(raw, []byte(`"upstream_error"`)) {
						t.Errorf("request row still includes diagnostic: %s", raw)
					}
					size += uint64(len(key) + len(raw))
					return nil
				})
				if logBytes(tx) != size {
					t.Errorf("wrong request byte count: tracked %d, actual %d", logBytes(tx), size)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := l.ExportUpstreamErrors(context.Background(), func(source string, rows []UpstreamErrorEntry) error {
				if len(source) != 32 || (firstSource != "" && source != firstSource) || len(rows) != 2 {
					t.Fatalf("unexpected source or row count: %s %+v", source, rows)
				}
				firstSource = source
				for i, row := range rows {
					if row.ID != uint64(i+1) || row.Entry.Model != "public" || row.Entry.UpstreamStatus != 429 || row.Failure.Stage != "legacy" || row.Failure.Summary != "Upstream HTTP 429" {
						t.Fatalf("wrong migrated row: %+v", row)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}()
	}
}
