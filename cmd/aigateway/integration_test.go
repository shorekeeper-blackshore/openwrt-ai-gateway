package main

import (
	"bytes"
	"context"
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
	"aigateway/internal/protocol"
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
	t.Run("reasoning mapping persistence and reset", func(t *testing.T) {
		const path = "/api/admin/reasoning-mappings"
		type view struct {
			Defaults  protocol.ReasoningMappings
			Overrides protocol.ReasoningMappings
			Protocols []protocol.ReasoningLevels
		}
		read := func(raw []byte) view {
			t.Helper()
			var out view
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatal(err)
			}
			if out.Defaults[protocol.Chat][protocol.Gemini]["max"] != "xhigh" || out.Defaults[protocol.Chat][protocol.AnthropicMessages]["max"] != "max" {
				t.Fatalf("incorrect defaults: %s", raw)
			}
			for _, capability := range out.Protocols {
				if capability.ID == protocol.Gemini && (strings.Join(capability.SourceLevels, ",") != "disabled,minimal,low,medium,high,xhigh" || strings.Join(capability.TargetLevels, ",") != "disabled,minimal,low,medium,high,xhigh") {
					t.Fatalf("incorrect Gemini levels: %+v", capability)
				}
			}
			return out
		}
		if len(read(call("GET", path, nil, 200)).Overrides) != 0 {
			t.Fatal("new config has overrides")
		}
		for _, payload := range []string{
			`{"overrides":{"openai_chat":{"openai_chat":{"low":"medium"}}}}`,
			`{"overrides":{"openai_chat":{"gemini":{"low":"max"}}}}`,
			`{"overrides":{"gemini":{"openai_responses":{"max":"low"}}}}`,
			`{"overrides":{"gemini":{"openai_responses":{"xhigh":"max"}}}}`,
			`{"overrides":{"anthropic_messages":{"openai_chat":{"minimal":"low"}}}}`,
		} {
			call("PUT", path, json.RawMessage(payload), 400)
		}
		const custom = `{"overrides":{"openai_chat":{"gemini":{"max":"low","xhigh":"xhigh"},"anthropic_messages":{"max":"medium"}},"openai_responses":{"gemini":{"max":"medium"}}}}`
		if read(call("PUT", path, json.RawMessage(custom), 200)).Overrides[protocol.Chat][protocol.Gemini]["max"] != "low" {
			t.Fatal("saved override missing from response")
		}
		reopen := func() protocol.ReasoningMappings {
			t.Helper()
			disk, err := config.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			return disk.Snapshot().ReasoningMappings
		}
		if reopen()[protocol.Chat][protocol.Gemini]["max"] != "low" {
			t.Fatal("override lost when reopening store")
		}
		store.Snapshot().ReasoningMappings[protocol.Chat][protocol.Gemini]["max"] = "high"
		if read(call("GET", path, nil, 200)).Overrides[protocol.Chat][protocol.Gemini]["max"] != "low" {
			t.Fatal("snapshot shares mutable mappings with store")
		}
		if len(read(call("DELETE", path, nil, 200)).Overrides) != 0 || len(reopen()) != 0 {
			t.Fatal("reset did not clear persisted overrides")
		}
	})
	forwardedEfforts := make(chan string, 3)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var forwarded map[string]any
		if err := json.NewDecoder(r.Body).Decode(&forwarded); err != nil {
			t.Errorf("invalid upstream request: %v", err)
		}
		effort, _ := forwarded["reasoning_effort"].(string)
		if thinking, ok := forwarded["thinking"].(map[string]any); effort == "" && ok {
			effort, _ = thinking["type"].(string)
		}
		if effort != "" {
			select {
			case forwardedEfforts <- effort:
			default:
				t.Error("too many upstream requests with reasoning effort")
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch effort {
		case "low":
			_, _ = io.WriteString(w, "data: {\"choices\":[],\"reasoning_effort\":\"medium\"}\n\n")
		case "max":
			_, _ = io.WriteString(w, "data: {\"choices\":[],\"reasoning_effort\":\"high\"}\n\n")
		}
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
	api := gateway.New(store, metrics.record, metrics.reserveQuota)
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
	if raw := call("GET", "/api/admin/usage", nil, 200); bytes.Contains(raw, []byte(`"timeline"`)) {
		t.Fatalf("timeline must be opt-in: %s", raw)
	}
	for _, tc := range []struct {
		period, granularity string
		buckets             int
	}{{"today", "hour", 24}, {"custom&from=" + time.Now().UTC().AddDate(0, 0, -2).Format("2006-01-02") + "&to=" + date, "hour", 72}, {"7d", "day", 7}} {
		raw := call("GET", "/api/admin/usage?timeline=1&period="+tc.period+"&key_id="+key["id"], nil, 200)
		if bytes.Contains(raw, []byte(`"unavailable_buckets"`)) {
			t.Fatalf("available buckets should omit unavailable_buckets: %s", raw)
		}
		var out struct {
			Rows     []admin.UsageTotal  `json:"rows"`
			From     string              `json:"from"`
			To       string              `json:"to"`
			Timeline admin.UsageTimeline `json:"timeline"`
		}
		if err := json.Unmarshal(raw, &out); err != nil || len(out.Rows) != 1 || out.Rows[0].TotalTokens != 12 || out.From == "" || out.To != date || out.Timeline.Granularity != tc.granularity || len(out.Timeline.Buckets) != tc.buckets || len(out.Timeline.Rows) != 1 {
			t.Fatalf("unexpected timeline: %s (%v)", raw, err)
		}
		row := out.Timeline.Rows[0]
		if row.KeyID != key["id"] || row.KeyName != "Example" || row.Model != "demo" || row.TotalTokens != "12" || !strings.HasPrefix(row.Time, date) {
			t.Fatalf("unexpected timeline row: %+v", row)
		}
	}
	tomorrow := time.Now().UTC().AddDate(0, 0, 1).Format("2006-01-02")
	raw = call("GET", "/api/admin/usage?timeline=1&period=custom&from="+date+"&to="+tomorrow, nil, 200)
	var withFuture struct {
		Rows     []admin.UsageTotal  `json:"rows"`
		Timeline admin.UsageTimeline `json:"timeline"`
	}
	if err := json.Unmarshal(raw, &withFuture); err != nil || len(withFuture.Rows) != 1 || withFuture.Rows[0].TotalTokens != 12 || withFuture.Timeline.Granularity != "hour" || len(withFuture.Timeline.Buckets) != 48 || len(withFuture.Timeline.UnavailableBuckets) != 24 || len(withFuture.Timeline.Rows) != 1 {
		t.Fatalf("unexpected timeline spanning into the future: %s (%v)", raw, err)
	}
	for i, label := range withFuture.Timeline.UnavailableBuckets {
		if label != withFuture.Timeline.Buckets[24+i] || !strings.HasPrefix(label, tomorrow) {
			t.Fatalf("future gap %q does not match its bucket", label)
		}
	}
	log := call("GET", "/api/admin/logs?key_id="+key["id"], nil, 200)
	if !bytes.Contains(log, []byte(`"total_tokens":12`)) || !bytes.Contains(log, []byte(`"ip":"192.0.2.1"`)) || bytes.Contains(log, []byte(key["key"])) {
		t.Fatalf("unexpected log %s", log)
	}
	call("DELETE", "/api/admin/logs", nil, 200)
	requireUsage("today")
	if log := call("GET", "/api/admin/logs", nil, 200); !bytes.Contains(log, []byte(`"rows":[]`)) {
		t.Fatalf("uncleared logs: %s", log)
	}
	const privateRequest = "private-test-value"
	for _, tc := range []struct {
		body   string
		status int
		cancel bool
	}{
		{body: `{"model": "` + privateRequest + `", "messages":`, status: http.StatusBadRequest},
		{body: `{"model": "` + privateRequest + `"}`, status: http.StatusForbidden},
		{body: `{"model":`, status: http.StatusBadRequest, cancel: true},
	} {
		request := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(tc.body))
		request.Header.Set("x-api-key", key["key"])
		if tc.cancel {
			ctx, cancel := context.WithCancel(request.Context())
			cancel()
			request = request.WithContext(ctx)
		}
		response := httptest.NewRecorder()
		api.ServeHTTP(response, request)
		if response.Code != tc.status {
			t.Fatalf("request validation: got %d, want %d", response.Code, tc.status)
		}
	}
	raw = call("GET", "/api/admin/upstream-errors?direction=downstream", nil, 200)
	var exceptions admin.UpstreamErrorPage
	if err := json.Unmarshal(raw, &exceptions); err != nil || len(exceptions.Rows) != 2 || bytes.Contains(raw, []byte(privateRequest)) || bytes.Contains(raw, []byte(key["key"])) {
		t.Fatalf("unexpected downstream exceptions or sensitive data (%v)", err)
	}
	if exceptions.Rows[0].Stage != "model_access" || exceptions.Rows[1].Stage != "request_validation" || exceptions.Rows[0].Direction != "downstream" || exceptions.Rows[1].Direction != "downstream" {
		t.Fatalf("wrong downstream exception rows: %+v", exceptions.Rows)
	}
	call("DELETE", "/api/admin/usage", map[string]any{}, 200)
	if usage := call("GET", "/api/admin/usage?period=today", nil, 200); !bytes.Contains(usage, []byte(`"rows":[]`)) {
		t.Fatalf("zero-use key remained in usage statistics: %s", usage)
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
	t.Run("reasoning logs use upstream responses, not forwarded requests", func(t *testing.T) {
		const path = "/api/admin/reasoning-mappings"
		const cross = `{"model":"demo","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive"},"output_config":{"effort":"max"}}`
		const native = `{"model":"demo","stream":true,"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"xhigh"}`
		check := func(endpoint, body, downstream, forwarded, upstream string) {
			t.Helper()
			request := httptest.NewRequest("POST", endpoint, strings.NewReader(body))
			request.Header.Set("Authorization", "Bearer "+key["key"])
			response := httptest.NewRecorder()
			api.ServeHTTP(response, request)
			if response.Code != 200 {
				t.Fatalf("inference %d: %s", response.Code, response.Body.String())
			}
			select {
			case got := <-forwardedEfforts:
				if got != forwarded {
					t.Fatalf("forwarded effort %q, want %q", got, forwarded)
				}
			default:
				if forwarded != "" {
					t.Fatal("upstream request omitted effort")
				}
			}
			raw := call("GET", "/api/admin/logs?limit=1", nil, 200)
			var logs admin.LogPage
			if err := json.Unmarshal(raw, &logs); err != nil || len(logs.Rows) != 1 {
				t.Fatalf("unexpected logs: %s (%v)", raw, err)
			}
			if row := logs.Rows[0]; row.DownstreamReasoning != downstream || row.UpstreamReasoning != upstream {
				t.Fatalf("unexpected reasoning log: %+v", row)
			}
		}
		call("PUT", path, json.RawMessage(`{"overrides":{"anthropic_messages":{"openai_chat":{"max":"low"}},"openai_chat":{"anthropic_messages":{"xhigh":"low"}}}}`), 200)
		check("/v1/messages", cross, "max", "low", "medium")
		check("/v1/chat/completions", native, "xhigh", "xhigh", "")
		check("/v1/chat/completions", strings.Replace(native, `"reasoning_effort":"xhigh"`, `"thinking":{"type":"enabled"}`, 1), "enabled", "enabled", "")
		check("/v1/messages", strings.Replace(cross, `,"thinking":{"type":"adaptive"},"output_config":{"effort":"max"}`, "", 1), "unspecified", "", "")
		call("DELETE", path, nil, 200)
		check("/v1/messages", cross, "max", "max", "high")
	})
	t.Run("budget conversion reaches OpenAI and persists diagnostics", func(t *testing.T) {
		const body = `{"model":"demo","stream":true,"max_tokens":5000,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":4000}}`
		infer := func() *httptest.ResponseRecorder {
			request := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
			request.Header.Set("x-api-key", key["key"])
			response := httptest.NewRecorder()
			api.ServeHTTP(response, request)
			return response
		}
		if got := infer(); got.Code != 200 {
			t.Fatalf("inference %d: %s", got.Code, got.Body)
		}
		select {
		case got := <-forwardedEfforts:
			if got != "xhigh" {
				t.Fatalf("forwarded effort = %q, want xhigh", got)
			}
		default:
			t.Fatal("forwarded effort missing")
		}
		for _, path := range []string{"/api/admin/logs?limit=1", "/api/admin/logs/export"} {
			raw := call("GET", path, nil, 200)
			for _, field := range []string{`"reasoning_budget":4000`, `"reasoning_ratio":0.8`, `"reasoning_mapped":"xhigh"`} {
				if !bytes.Contains(raw, []byte(field)) {
					t.Fatalf("%s missing %s: %s", path, field, raw)
				}
			}
		}
		policy := protocol.DefaultReasoningBudgetPolicy()
		const settings = "/api/admin/reasoning-budget"
		policy.RatioFloors[3].Ratio = 0.85
		call("PUT", settings, map[string]any{"policy": policy}, 200)
		if got := infer(); got.Code != 200 {
			t.Fatalf("inference after threshold change %d: %s", got.Code, got.Body)
		}
		select {
		case got := <-forwardedEfforts:
			if got != "high" {
				t.Fatalf("forwarded effort after threshold change = %q, want high", got)
			}
		default:
			t.Fatal("forwarded effort missing after threshold change")
		}
		policy.Bands[1].MaxTokens = 4000
		call("PUT", settings, map[string]any{"policy": policy}, 200)
		if got := infer(); got.Code != 200 {
			t.Fatalf("inference after band change %d: %s", got.Code, got.Body)
		}
		select {
		case got := <-forwardedEfforts:
			if got != "low" {
				t.Fatalf("forwarded effort after band change = %q, want low", got)
			}
		default:
			t.Fatal("forwarded effort missing after band change")
		}
		policy.Enabled = false
		call("PUT", settings, map[string]any{"policy": policy}, 200)
		if got := infer(); got.Code != 400 || !strings.Contains(got.Body.String(), "budget") {
			t.Fatalf("disabled conversion %d: %s", got.Code, got.Body)
		}
		select {
		case got := <-forwardedEfforts:
			t.Fatalf("disabled conversion reached upstream with %q", got)
		default:
		}
		raw := call("GET", "/api/admin/logs?limit=1", nil, 200)
		if !bytes.Contains(raw, []byte(`"reasoning_budget":4000`)) || bytes.Contains(raw, []byte(`"reasoning_mapped"`)) {
			t.Fatalf("rejected request should log only the source budget: %s", raw)
		}
		call("PUT", settings, map[string]bool{"reset": true}, 200)
	})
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
	t.Run("unattributed usage follows known models", func(t *testing.T) {
		for _, entry := range []meter.Entry{
			{KeyID: key["id"], TotalTokens: 100, UsageKnown: true},
			{KeyID: key["id"], Model: "another", TotalTokens: 1, UsageKnown: true},
		} {
			if err := ledger.Add(entry); err != nil {
				t.Fatal(err)
			}
		}
		raw := call("GET", "/api/admin/usage?period=today", nil, 200)
		var out struct{ Rows []admin.UsageTotal }
		if err := json.Unmarshal(raw, &out); err != nil || len(out.Rows) != 1 {
			t.Fatalf("unexpected usage: %s (%v)", raw, err)
		}
		models := out.Rows[0].Models
		if len(models) != 3 || models[0].Model != "demo" || models[1].Model != "another" || models[2].Model != "" {
			t.Fatalf("unexpected model usage order: %+v", models)
		}
	})
	setPassword("test-password-rotated")
	call("GET", "/api/admin/config", nil, 401)
}
