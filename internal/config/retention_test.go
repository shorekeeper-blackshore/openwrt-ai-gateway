package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRetentionBytes(t *testing.T) {
	for text, want := range map[string]int64{
		"1": 1, "12k": 12 << 10, " 2M ": 2 << 20, "3G": 3 << 30,
		"9007199254740991": MaxRetentionBytes,
	} {
		if got, err := ParseRetentionBytes(text); err != nil || got != want {
			t.Errorf("ParseRetentionBytes(%q) = %d, %v; want %d", text, got, err, want)
		}
	}
	for _, text := range []string{"", "0", "-1", "1.5M", "2T", "1 MB", "9007199254740992", "9007199254740991G"} {
		if got, err := ParseRetentionBytes(text); err == nil {
			t.Errorf("ParseRetentionBytes(%q) = %d; want error", text, got)
		}
	}
}

func TestRetentionConfigMigrationAndOverrides(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().Retention; got.MaxAgeDays != 7 || got.MaxBytes != 1<<20 {
		t.Fatalf("unexpected defaults: %+v", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"retention":{"max_age_days":3,"max_bytes":0,"protect_minutes":60}}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().Retention; got.MaxAgeDays != 3 || got.MaxBytes != 8<<20 || got.UpstreamErrorLogMaxBytes != 8<<20 {
		t.Fatalf("unexpected legacy policy: %+v", got)
	}
	if err := s.SetRetentionOverrides(Retention{AgeManaged: true, MaxAgeDays: 0}); err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().Retention; got.MaxAgeDays != 0 || !got.AgeManaged {
		t.Fatalf("age override missing: %+v", got)
	}
	if err := s.UpdateRetention(RetentionInput{MaxAgeDays: json.RawMessage(`5`)}, nil); err == nil {
		t.Fatal("a managed field was writable")
	}
	if err := s.UpdateRetention(RetentionInput{MaxBytes: json.RawMessage(`"2G"`), UpstreamErrorLogMaxBytes: json.RawMessage(`"4m"`)}, func(r Retention) error {
		if r.MaxAgeDays != 0 || r.MaxBytes != 2<<30 || r.UpstreamErrorLogMaxBytes != 4<<20 {
			t.Errorf("unexpected applied policy: %+v", r)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().Retention; got.MaxAgeDays != 3 || got.MaxBytes != 2<<30 || got.UpstreamErrorLogMaxBytes != 4<<20 || got.AgeManaged {
		t.Fatalf("override replaced persisted settings: %+v", got)
	}
	for _, age := range []string{`null`, `""`, `0`} {
		if err := s.UpdateRetention(RetentionInput{MaxAgeDays: json.RawMessage(`7`)}, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.UpdateRetention(RetentionInput{MaxAgeDays: json.RawMessage(age)}, nil); err != nil {
			t.Fatal(err)
		}
		s, err = Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.Snapshot().Retention; got.MaxAgeDays != 0 || got.MaxBytes != 2<<30 {
			t.Fatalf("age %s failed to persist disabled setting: %+v", age, got)
		}
	}
}
