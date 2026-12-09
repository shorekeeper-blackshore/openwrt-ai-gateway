package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aigateway/internal/admin"
	"aigateway/internal/config"
	"aigateway/internal/gateway"
	"aigateway/internal/meter"
)

func TestManagementAndStreamingUsage(t *testing.T) {
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := meter.OpenLedger(filepath.Join(dir, "usage.db"), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	metrics := newMetrics(ledger, store)
	passwordFile := filepath.Join(dir, "admin.hash")
	setPassword := func(password string) {
		t.Helper()
		hash, err := admin.HashPassword(password)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(passwordFile, []byte(hash), 0600); err != nil {
			t.Fatal(err)
		}
	}
	setPassword("test-only-password")
	management := httptest.NewServer(admin.New(store, passwordFile, time.UTC, metrics))
	defer management.Close()
	client := management.Client()
	client.Jar, _ = cookiejar.New(nil)
	call := func(method, path string, body any, want int) []byte {
		t.Helper()
		var reader io.Reader
		if method != http.MethodGet {
			raw, _ := json.Marshal(body)
			reader = bytes.NewReader(raw)
		}
		req, err := http.NewRequest(method, management.URL+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		if method != http.MethodGet {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", management.URL)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d (%s), want %d", method, path, resp.StatusCode, raw, want)
		}
		return raw
	}
	call("GET", "/api/admin/config", nil, 401)
	if body := call("GET", "/", nil, 200); !bytes.Contains(body, []byte(`id="login"`)) || !bytes.Contains(body, []byte(`/favicon.svg`)) {
		t.Fatal("dashboard or favicon link missing")
	}
	if body := call("GET", "/favicon.svg", nil, 200); !bytes.Contains(body, []byte("<svg")) {
		t.Fatal("favicon missing")
	}
	call("POST", "/api/admin/login", map[string]string{"password": "test-only-password"}, 200)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var forwarded map[string]any
		if err := json.NewDecoder(r.Body).Decode(&forwarded); err != nil || forwarded["reasoning_effort"] != nil {
			t.Errorf("gateway unexpectedly changed reasoning settings: %v (%v)", forwarded["reasoning_effort"], err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"chat-test\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"},\"finish_reason\":null}]}\n\ndata: {\"id\":\"chat-test\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: {\"id\":\"chat-test\",\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":5,\"total_tokens\":12}}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	call("PUT", "/api/admin/channels/local", config.Channel{Name: "Mock", Protocol: "chat", BaseURL: upstream.URL, APIKey: "mock-secret"}, 200)
	call("PUT", "/api/admin/models/demo", config.Model{ChannelID: "local", UpstreamModel: "internal", Enabled: true}, 200)
	raw := call("POST", "/api/admin/keys", map[string]any{"name": "Example", "enabled": true, "models": []string{"demo"}}, 201)
	var key map[string]string
	if err = json.Unmarshal(raw, &key); err != nil || !strings.HasPrefix(key["key"], "sk-") {
		t.Fatalf("invalid key creation: %v", err)
	}
	api := gateway.New(store, metrics.record, ledger.LifetimeTokens)
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"demo","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", key["key"])
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "hello") || !strings.Contains(rec.Body.String(), "message_stop") {
		t.Fatalf("stream %d: %s", rec.Code, rec.Body.String())
	}
	requireUsage := func(period string) {
		t.Helper()
		raw := call("GET", "/api/admin/usage?period="+period, nil, 200)
		var out struct {
			Rows []admin.UsageTotal `json:"rows"`
		}
		if err := json.Unmarshal(raw, &out); err != nil || len(out.Rows) != 1 || out.Rows[0].TotalTokens != 12 || out.Rows[0].Requests != 1 || out.Rows[0].KeyName != "Example" {
			t.Fatalf("usage %s (%v)", raw, err)
		}
	}
	requireUsage("today")
	requireUsage("7d")
	requireUsage("30d")
	date := time.Now().UTC().Format("2006-01-02")
	requireUsage("custom&from=" + date + "&to=" + date)
	log := call("GET", "/api/admin/logs?key_id="+key["id"], nil, 200)
	if !bytes.Contains(log, []byte(`"total_tokens":12`)) || !bytes.Contains(log, []byte(`"ip":"192.0.2.1"`)) || bytes.Contains(log, []byte(key["key"])) {
		t.Fatalf("unexpected log %s", log)
	}
	call("DELETE", "/api/admin/logs", nil, 200)
	requireUsage("today")
	if log := call("GET", "/api/admin/logs", nil, 200); !bytes.Contains(log, []byte(`"rows":[]`)) {
		t.Fatalf("uncleared logs: %s", log)
	}
	keyPath := "/api/admin/keys/" + key["id"]
	settings := map[string]any{"name": "Example", "enabled": true, "models": []string{"demo"}, "token_limit": 12}
	call("PUT", keyPath, settings, 200)
	checkInference := func(want int) {
		t.Helper()
		request := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"demo","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
		request.Header.Set("x-api-key", key["key"])
		response := httptest.NewRecorder()
		api.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("inference %d, want %d: %s", response.Code, want, response.Body.String())
		}
	}
	checkInference(429)
	settings["token_limit"] = 0
	settings["expires_at"] = time.Now().Add(-time.Minute).UTC()
	call("PUT", keyPath, settings, 200)
	checkInference(401)
	settings["expires_at"] = nil
	call("PUT", keyPath, settings, 200)
	checkInference(200)
	for _, id := range []string{"batch-a", "batch-b"} {
		call("PUT", "/api/admin/models/"+id, config.Model{ChannelID: "local", UpstreamModel: id, Enabled: true}, 200)
	}
	settings["models"] = []string{"demo", "batch-a", "batch-b"}
	call("PUT", keyPath, settings, 200)
	call("DELETE", "/api/admin/models", map[string][]string{"ids": {}}, 400)
	call("DELETE", "/api/admin/models", map[string][]string{"ids": {"batch-a", "missing"}}, 400)
	if data := store.Snapshot(); len(data.Models) != 3 || len(data.Keys[0].Models) != 3 {
		t.Fatalf("invalid batch changed the configuration: models=%d, whitelist=%v", len(data.Models), data.Keys[0].Models)
	}
	call("DELETE", "/api/admin/models", map[string][]string{"ids": {"batch-a", "batch-b", "batch-a"}}, 200)
	if data := store.Snapshot(); len(data.Models) != 1 || data.Models[0].ID != "demo" || len(data.Keys[0].Models) != 1 || data.Keys[0].Models[0] != "demo" {
		t.Fatalf("batch did not preserve the unrelated route and whitelist entry: models=%d, whitelist=%v", len(data.Models), data.Keys[0].Models)
	}
	checkInference(200)
	call("PUT", "/api/admin/channels/other", config.Channel{Name: "Other", Protocol: "chat", BaseURL: upstream.URL}, 200)
	call("PUT", "/api/admin/models/other-model", config.Model{ChannelID: "other", UpstreamModel: "other", Enabled: true}, 200)
	selection := map[string]any{
		"models":     []map[string]string{{"id": "new-model", "upstream_model": "new-upstream"}},
		"delete_ids": []string{"demo", "other-model"},
	}
	importPath := "/api/admin/channels/local/import"
	call("POST", importPath, selection, 400)
	if data := store.Snapshot(); len(data.Models) != 2 || data.Models[0].ID != "demo" || len(data.Keys[0].Models) != 1 {
		t.Fatalf("invalid discovery selection changed the configuration: models=%v, whitelist=%v", data.Models, data.Keys[0].Models)
	}
	selection["delete_ids"] = []string{"demo"}
	call("POST", importPath, selection, 200)
	if data := store.Snapshot(); len(data.Models) != 2 || data.Models[0].ID != "other-model" || data.Models[1].ID != "new-model" || len(data.Keys[0].Models) != 0 {
		t.Fatalf("discovery selection did not apply correctly: models=%v, whitelist=%v", data.Models, data.Keys[0].Models)
	}
	call("POST", importPath, map[string]any{"models": []any{}, "delete_ids": []string{"new-model"}}, 200)
	if data := store.Snapshot(); len(data.Models) != 1 || data.Models[0].ID != "other-model" {
		t.Fatalf("discovery deletion did not preserve the other channel: %v", data.Models)
	}
	setPassword("test-password-rotated")
	call("GET", "/api/admin/config", nil, 401)
}
