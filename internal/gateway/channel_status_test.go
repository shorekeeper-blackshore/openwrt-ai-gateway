package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"aigateway/internal/config"
)

func TestDisabledChannelsAreNeverContacted(t *testing.T) {
	const token = "sk-test-channel-status"
	var primaryHits, skippedHits atomic.Int32
	newUpstream := func(hits *atomic.Int32, model string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hits != nil {
				hits.Add(1)
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || !strings.Contains(string(body), `"model":"`+model+`"`) {
				t.Errorf("upstream expected model %s, got %s (%v)", model, body, err)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"chat-1","model":"`+model+`","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	primary := newUpstream(&primaryHits, "upstream-main")
	skipped := newUpstream(&skippedHits, "upstream-skipped")
	backup := newUpstream(nil, "upstream-backup")
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(d *config.Data) error {
		d.Channels = []config.Channel{
			{ID: "primary", Name: "Primary", Protocol: "chat", BaseURL: primary.URL, Disabled: true},
			{ID: "skipped", Name: "Skipped", Protocol: "chat", BaseURL: skipped.URL, Disabled: true},
			{ID: "backup", Name: "Backup", Protocol: "chat", BaseURL: backup.URL},
		}
		d.Models = []config.Model{
			{ID: "main", ChannelID: "primary", UpstreamModel: "upstream-main", Enabled: true},
			{ID: "skipped", ChannelID: "skipped", UpstreamModel: "upstream-skipped", Enabled: true},
			{ID: "backup", ChannelID: "backup", UpstreamModel: "upstream-backup", Enabled: true},
		}
		d.Keys = []config.Key{{ID: "key", Name: "Key", Models: []string{"main"}, Digest: config.Digest(token), Enabled: true}}
		d.CircuitBreaker.FallbackModels = []string{"skipped", "backup"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	store, err = config.Open(dir) // Disabled flags survive a restart.
	if err != nil {
		t.Fatal(err)
	}
	var record Record
	h := New(store, func(r Record) error { record = r; return nil })
	send := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"main","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := send(); w.Code != http.StatusOK || w.Header().Get("X-AIGateway-Fallback-Model") != "backup" || !strings.Contains(w.Body.String(), `"model":"upstream-backup"`) {
		t.Fatalf("expected transparent fallback to backup: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if record.Model != "backup" || record.Channel != "Backup" || !record.Known || record.Total != 5 {
		t.Fatalf("usage was not attributed to the backup route: %+v", record)
	}
	if err := store.Update(func(d *config.Data) error { d.Channels[2].Disabled = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if w := send(); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "channel_disabled") {
		t.Fatalf("expected 503 with no usable fallback: %d %s", w.Code, w.Body)
	}
	if primaryHits.Load() != 0 || skippedHits.Load() != 0 {
		t.Fatalf("disabled upstream was contacted: primary=%d skipped=%d", primaryHits.Load(), skippedHits.Load())
	}
	if err := store.Update(func(d *config.Data) error { d.Channels[0].Disabled = false; return nil }); err != nil {
		t.Fatal(err)
	}
	if w := send(); w.Code != http.StatusOK || w.Header().Get("X-AIGateway-Fallback-Model") != "" || primaryHits.Load() != 1 || record.Model != "main" {
		t.Fatalf("re-enabled primary did not immediately recover: %d %s", w.Code, w.Body)
	}
}
