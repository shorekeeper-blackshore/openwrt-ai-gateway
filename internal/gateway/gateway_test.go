package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aigateway/internal/config"
)

func TestGatewayWrapsUpstreamErrors(t *testing.T) {
	const token = "sk-test-downstream"
	const upstreamKey = "upstream-test-secret"
	const providerError = `{"error":{"message":"private upstream diagnostic upstream-test-secret sk-test-downstream","code":"rate_limit_exceeded"}}`
	const chunk = "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"
	for _, tc := range []struct {
		name, upstreamBody, upstreamType string
		stream                           bool
		upstreamStatus, downstreamStatus int
		stage                            string
		truncated                        bool
	}{
		{"rate limit", providerError, "application/json", false, 429, 502, "http_status", false},
		{"provider failure", providerError, "application/json", false, 503, 502, "http_status", false},
		{"error in success response", providerError, "application/json", false, 200, 502, "response", false},
		{"wrong stream content type", providerError, "application/json", true, 200, 502, "content_type", false},
		{"stream first error", "data: " + providerError + "\n\n", "text/event-stream", true, 200, 502, "stream", false},
		{"stream after output", chunk + "data: " + providerError + "\n\n", "text/event-stream", true, 200, 200, "stream", false},
		{"stream ended early", chunk, "text/event-stream", true, 200, 200, "stream", true},
		{"stream succeeds", chunk + "data: [DONE]\n\n", "text/event-stream", true, 200, 200, "", false},
		{"oversized diagnostic", providerError + strings.Repeat("a", maxUpstreamDiagnosticBody), "application/json", false, 503, 502, "http_status", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.upstreamType)
				w.Header().Set("X-Request-ID", "provider-id")
				w.WriteHeader(tc.upstreamStatus)
				_, _ = io.WriteString(w, tc.upstreamBody)
			}))
			defer upstream.Close()
			store, err := config.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Update(func(d *config.Data) error {
				d.Channels = []config.Channel{{ID: "test", Name: "Test", Protocol: "chat", BaseURL: upstream.URL, APIKey: upstreamKey}}
				d.Models = []config.Model{{ID: "public", ChannelID: "test", UpstreamModel: "upstream", Enabled: true}}
				d.Keys = []config.Key{{ID: "test", Name: "Test", Models: []string{"public"}, Digest: config.Digest(token), Enabled: true}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			var record Record
			handler := New(store, func(r Record) error { record = r; return nil })
			body := `{"model":"public","messages":[{"role":"user","content":"hi"}]`
			if tc.stream {
				body += `,"stream":true`
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body+"}"))
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.downstreamStatus || strings.Contains(rec.Body.String(), `"code":"upstream_error"`) != (tc.stage != "") || strings.Contains(rec.Body.String(), "private upstream diagnostic") {
				t.Fatalf("unexpected response %d: %s", rec.Code, rec.Body.String())
			}
			if tc.downstreamStatus == 200 && tc.stage != "" && !strings.HasPrefix(rec.Body.String(), chunk+`data: {"error":`) {
				t.Fatalf("expected SSE error after the content frame: %s", rec.Body.String())
			}
			if record.Status != tc.downstreamStatus || record.UpstreamStatus != tc.upstreamStatus || record.Channel != "Test" || record.RequestID == "" || rec.Header().Get("X-Request-ID") != record.RequestID {
				t.Fatalf("unexpected request record: %+v", record)
			}
			failure := record.UpstreamFailure
			if tc.stage == "" {
				if failure != nil || rec.Body.String() != tc.upstreamBody {
					t.Fatalf("successful stream was altered or reported as a failure: %+v", failure)
				}
				return
			}
			if failure == nil || failure.Stage != tc.stage || failure.BodyTruncated != tc.truncated || failure.RequestID != "provider-id" || failure.Model != "upstream" || failure.Stream != tc.stream {
				t.Fatalf("unexpected upstream failure: %+v", failure)
			}
			if strings.Contains(tc.upstreamBody, providerError) && (!strings.Contains(failure.Body, "private upstream diagnostic [REDACTED] [REDACTED]") || !strings.Contains(failure.Body, "rate_limit_exceeded") || strings.Contains(failure.Body, "partial")) {
				t.Fatalf("diagnostic should contain only the failing payload with known secrets redacted: %.512s", failure.Body)
			}
			if strings.Contains(failure.Detail, upstreamKey) || strings.Contains(failure.Detail, token) || len(failure.Body) > maxUpstreamDiagnosticBody {
				t.Fatalf("diagnostic exceeds size or contains a known credential: %.512s", failure.Detail)
			}
		})
	}
}

func TestGatewayProtocolMatrix(t *testing.T) {
	const token = "aigw_test_gateway_token"
	fixtures := []struct{ protocol, path, request, response, header, expectedAuth string }{
		{"chat", "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`, `{"id":"x","model":"upstream","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`, "Authorization", "Bearer upstream-test"},
		{"responses", "/v1/responses", `{"model":"public","input":"hi"}`, `{"id":"x","model":"upstream","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}`, "Authorization", "Bearer upstream-test"},
		{"anthropic", "/v1/messages", `{"model":"public","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`, `{"id":"x","model":"upstream","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":3}}`, "x-api-key", "upstream-test"},
		{"gemini", "/v1beta/models/public:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":3,"totalTokenCount":5}}`, "x-goog-api-key", "upstream-test"},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.protocol, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get(fixture.header); got != fixture.expectedAuth {
					t.Errorf("upstream auth = %q", got)
				}
				if fixture.protocol == "gemini" {
					if !strings.Contains(r.URL.Path, "/models/upstream:") {
						t.Errorf("upstream path %s", r.URL.Path)
					}
					if r.URL.Query().Has("key") {
						t.Error("downstream key leaked into upstream query")
					}
				} else {
					raw, _ := io.ReadAll(r.Body)
					if !strings.Contains(string(raw), `"model":"upstream"`) {
						t.Errorf("upstream request %s", raw)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, fixture.response)
			}))
			defer upstream.Close()
			s, err := config.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err = s.Update(func(d *config.Data) error {
				d.Channels = []config.Channel{{ID: "test", Name: "Test", Protocol: fixture.protocol, BaseURL: upstream.URL, APIKey: "upstream-test"}}
				d.Models = []config.Model{{ID: "public", ChannelID: "test", UpstreamModel: "upstream", Enabled: true}, {ID: "hidden", ChannelID: "test", UpstreamModel: "upstream", Enabled: true}}
				d.Keys = []config.Key{{ID: "test", Name: "Test", Models: []string{"public"}, Digest: config.Digest(token), Enabled: true}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			var records []Record
			handler := New(s, func(r Record) error { records = append(records, r); return nil })
			for _, downstream := range fixtures {
				t.Run(downstream.protocol, func(t *testing.T) {
					records = nil
					req := httptest.NewRequest("POST", downstream.path, strings.NewReader(downstream.request))
					if downstream.protocol == "gemini" {
						q := req.URL.Query()
						q.Set("key", token)
						req.URL.RawQuery = q.Encode()
					} else {
						req.Header.Set("Authorization", "Bearer "+token)
					}
					rec := httptest.NewRecorder()
					handler.ServeHTTP(rec, req)
					if rec.Code != 200 || !strings.Contains(rec.Body.String(), "ok") {
						t.Fatalf("gateway response %d: %s", rec.Code, rec.Body.String())
					}
					if len(records) != 1 || records[0].Total != 5 || !records[0].Known || records[0].KeyName != "Test" || records[0].Channel != "Test" || records[0].CachedInputTokens != nil || records[0].UpstreamStatus != http.StatusOK || records[0].UpstreamFailure != nil {
						t.Fatalf("usage %#v", records)
					}
					denied := httptest.NewRequest("POST", strings.ReplaceAll(downstream.path, "public", "hidden"), strings.NewReader(strings.ReplaceAll(downstream.request, "public", "hidden")))
					denied.Header.Set("Authorization", "Bearer "+token)
					denyRec := httptest.NewRecorder()
					handler.ServeHTTP(denyRec, denied)
					if denyRec.Code != http.StatusForbidden {
						t.Fatalf("hidden model returned %d", denyRec.Code)
					}
					if len(records) != 2 || records[1].Channel != "" || records[1].CachedInputTokens != nil {
						t.Fatalf("local rejection logged upstream metadata: %#v", records)
					}
				})
			}
		})
	}
}
