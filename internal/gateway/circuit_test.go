package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aigateway/internal/config"
)

func TestCircuitBreakerFallback(t *testing.T) {
	const token = "sk-test-circuit"
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":{"message":"overloaded"}}`, http.StatusServiceUnavailable)
	}))
	defer primary.Close()
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	defer fallback.Close()

	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(d *config.Data) error {
		d.Channels = []config.Channel{
			{ID: "primary", Name: "Primary", Protocol: "chat", BaseURL: primary.URL},
			{ID: "secondary", Name: "Secondary", Protocol: "chat", BaseURL: fallback.URL},
		}
		d.Models = []config.Model{
			{ID: "main", ChannelID: "primary", UpstreamModel: "upstream-main", Enabled: true},
			{ID: "backup", ChannelID: "secondary", UpstreamModel: "upstream-backup", Enabled: true},
		}
		d.Keys = []config.Key{{ID: "k1", Name: "K1", Models: []string{"main"}, Digest: config.Digest(token), Enabled: true}}
		d.CircuitBreaker = config.CircuitBreakerPolicy{FailureThreshold: 1, CooldownSeconds: 60, FallbackModels: []string{"backup"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var records []Record
	h := New(store, func(r Record) error { records = append(records, r); return nil })
	send := func() *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"main","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := send(); rec.Code != http.StatusBadGateway {
		t.Fatalf("primary failure: status %d, want 502: %s", rec.Code, rec.Body)
	}
	history := h.CircuitHistory()
	if len(history) != 1 || history[0].ChannelID != "primary" || history[0].Trigger != "Upstream returned HTTP 503 Service Unavailable" {
		t.Fatalf("unexpected circuit history: %+v", history)
	}

	rec := send()
	if rec.Code != http.StatusOK || rec.Header().Get("X-AIGateway-Fallback-Model") != "backup" {
		t.Fatalf("fallback request: status %d, header %q, body %s", rec.Code, rec.Header().Get("X-AIGateway-Fallback-Model"), rec.Body)
	}
	history = h.CircuitHistory()
	if history[0].Requests != 1 || history[0].RoutedModels["backup"] != 1 || history[0].Blocked != 0 {
		t.Fatalf("fallback traffic was not recorded: %+v", history[0])
	}
	last := records[len(records)-1]
	if last.Model != "backup" || last.Channel != "Secondary" || last.Status != http.StatusOK || !last.Known || last.Total != 2 {
		t.Fatalf("unexpected record for fallback request: %+v", last)
	}
}

func TestCircuitBreakerWithoutFallbackFailsFast(t *testing.T) {
	const token = "sk-test-circuit"
	var hits int
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		http.Error(w, `{"error":{"message":"overloaded"}}`, http.StatusServiceUnavailable)
	}))
	defer primary.Close()

	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(d *config.Data) error {
		d.Channels = []config.Channel{{ID: "primary", Name: "Primary", Protocol: "chat", BaseURL: primary.URL}}
		d.Models = []config.Model{{ID: "main", ChannelID: "primary", UpstreamModel: "upstream-main", Enabled: true}}
		d.Keys = []config.Key{{ID: "k1", Name: "K1", Models: []string{"main"}, Digest: config.Digest(token), Enabled: true}}
		d.CircuitBreaker = config.CircuitBreakerPolicy{FailureThreshold: 1, CooldownSeconds: 60, FallbackModels: []string{}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h := New(store, nil)
	send := func() *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"main","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := send(); rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", rec.Code)
	}
	rec := send()
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "circuit_open") {
		t.Fatalf("open circuit should fail fast with 503 circuit_open, got %d: %s", rec.Code, rec.Body)
	}
	if hits != 1 {
		t.Fatalf("open circuit sent another upstream request: %d", hits)
	}
	history := h.CircuitHistory()
	if len(history) != 1 || history[0].Blocked != 1 || history[0].Requests != 1 {
		t.Fatalf("blocked request was not recorded: %+v", history)
	}
}
