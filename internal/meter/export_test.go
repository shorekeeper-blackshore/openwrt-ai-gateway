package meter

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestExportLogsSnapshotBoundaryAndCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.db")
	l, err := OpenLedger(path, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	const retained = 280
	for range retained {
		if err := l.Add(Entry{Time: time.Now(), Status: 200}); err != nil {
			t.Fatal(err)
		}
	}
	var source string
	var received uint64
	if err := l.ExportLogs(context.Background(), func(id string, rows []LogEntry) error {
		if received == 0 {
			source = id
			if len(rows) == 0 || len(rows) >= retained {
				t.Fatalf("expected a bounded page, got %d rows", len(rows))
			}
			// Export has released its transaction and lock before delivering a page.
			if err := l.Add(Entry{Time: time.Now(), Status: 201}); err != nil {
				return err
			}
		}
		if id != source {
			t.Fatal("source changed within export")
		}
		for _, row := range rows {
			received++
			if row.ID != received || row.Entry.Status != 200 {
				t.Fatalf("unexpected row %d: %+v", received, row)
			}
		}
		return nil
	}); err != nil || received != retained || len(source) != 32 {
		t.Fatalf("export: rows=%d, source=%q, error=%v", received, source, err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenLedger(path, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pages := 0
	err = reopened.ExportLogs(ctx, func(id string, _ []LogEntry) error {
		if id != source {
			t.Fatalf("source changed after reopen: got %q want %q", id, source)
		}
		pages++
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || pages != 1 {
		t.Fatalf("expected cancellation after 1 page, got %d pages and error %v", pages, err)
	}
}
