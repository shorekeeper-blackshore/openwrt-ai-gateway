package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aigateway/internal/config"
)

func TestGatewayRecordsUpstreamStreamCacheUsage(t *testing.T) {
	const token = "aigw_cache_test_gateway_token"
	for _, test := range []struct {
		name, cacheField string
		want             *int64
	}{
		{name: "unknown"},
		{name: "zero", cacheField: `,"cache_read_input_tokens":0`, want: cacheCount(0)},
		{name: "hit", cacheField: `,"cache_read_input_tokens":3`, want: cacheCount(3)},
	} {
		t.Run(test.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, `data: {"type":"message_start","message":{"usage":{"input_tokens":4,"cache_creation_input_tokens":2`+test.cacheField+`}}}`+"\n\n"+
					`data: {"type":"message_delta","usage":{"output_tokens":2},"delta":{"stop_reason":"end_turn"}}`+"\n\n"+
					`data: {"type":"message_stop"}`+"\n\n")
			}))
			defer upstream.Close()
			store, err := config.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Update(func(d *config.Data) error {
				d.Channels = []config.Channel{{ID: "channel", Name: "Upstream label", Protocol: "anthropic", BaseURL: upstream.URL}}
				d.Models = []config.Model{{ID: "public", ChannelID: "channel", UpstreamModel: "upstream", Enabled: true}}
				d.Keys = []config.Key{{ID: "key", Name: "Key", Models: []string{"public"}, Digest: config.Digest(token), Enabled: true}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			var record Record
			h := New(store, func(r Record) error { record = r; return nil })
			req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
			req.Header.Set("Authorization", "Bearer "+token)
			resp := httptest.NewRecorder()
			h.ServeHTTP(resp, req)
			if resp.Code != 200 || !strings.Contains(resp.Body.String(), "[DONE]") {
				t.Fatalf("SSE response: %d %s", resp.Code, resp.Body.String())
			}
			wantInput := int64(6)
			if test.want == nil {
				if record.CachedInputTokens != nil {
					t.Fatalf("unexpected cache count %d", *record.CachedInputTokens)
				}
			} else {
				wantInput += *test.want
				if record.CachedInputTokens == nil || *record.CachedInputTokens != *test.want {
					t.Fatalf("cache count %v; want %d", record.CachedInputTokens, *test.want)
				}
			}
			if record.Status != 200 || record.Channel != "Upstream label" || record.Input != wantInput || record.Total != wantInput+2 || !record.Known {
				t.Fatalf("unexpected gateway telemetry: %+v", record)
			}
		})
	}
}

func cacheCount(n int64) *int64 { return &n }
