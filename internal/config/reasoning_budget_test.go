package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"aigateway/internal/protocol"
)

func TestReasoningBudgetPersistence(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.Snapshot().ReasoningBudget; got != nil {
		t.Fatalf("new store opted out of defaults: %+v", got)
	}

	policy := protocol.DefaultReasoningBudgetPolicy()
	policy.Enabled = !policy.Enabled
	if err := store.Update(func(d *Data) error {
		d.ReasoningBudget = &policy
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	store, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := store.Snapshot().ReasoningBudget
	if !reflect.DeepEqual(got, &policy) {
		t.Fatalf("reopened override = %+v, want %+v", got, policy)
	}

	got.Enabled = !got.Enabled
	got.Bands[0].MaxTokens++
	got.RatioFloors[0].Ratio = 0.123
	if !reflect.DeepEqual(store.Snapshot().ReasoningBudget, &policy) {
		t.Fatal("changing a snapshot changed the stored policy")
	}
	if err := store.Update(func(d *Data) error {
		d.ReasoningBudget = &protocol.ReasoningBudgetPolicy{}
		return nil
	}); err == nil {
		t.Fatal("invalid budget policy was persisted")
	}
	if !reflect.DeepEqual(store.Snapshot().ReasoningBudget, &policy) {
		t.Fatal("failed update changed the stored policy")
	}

	if err := store.Update(func(d *Data) error {
		d.ReasoningBudget = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	store, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.Snapshot().ReasoningBudget; got != nil {
		t.Fatalf("reopened config retained a budget override: %+v", got)
	}
}

func TestMigrateLegacyGeminiMaxMappings(t *testing.T) {
	dir := t.TempDir()
	stored := `{"reasoning_mappings":{"gemini":{"openai_chat":{"max":"medium"},"openai_responses":{"max":"low","xhigh":"high"}}}}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(stored), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := store.Snapshot().ReasoningMappings[protocol.Gemini]
	want := map[protocol.Protocol]map[string]string{
		protocol.OpenAIChat:      {"xhigh": "medium"},
		protocol.OpenAIResponses: {"xhigh": "high"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("migrated mappings = %v, want %v", got, want)
	}
}

func TestRejectInvalidReasoningBudgetOnOpen(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"reasoning_budget":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("opened config with an invalid reasoning budget")
	}
}
