package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aigateway/internal/config"
)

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
					if len(records) != 1 || records[0].Total != 5 || !records[0].Known || records[0].KeyName != "Test" || records[0].Channel != "Test" || records[0].CachedInputTokens != nil {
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
