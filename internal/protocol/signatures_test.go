package protocol

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSignatureCacheBoundedAndScoped(t *testing.T) {
	cache := NewSignatureCache(1, time.Minute)
	cache.Put("key/route", "call-a", "sig-a")
	if got := cache.Get("other/route", "call-a"); got != "" {
		t.Fatalf("signature leaked across scopes: %q", got)
	}
	cache.Put("key/route", "call-b", "sig-b")
	if got := cache.Get("key/route", "call-a"); got != "" {
		t.Fatalf("capacity did not evict oldest signature: %q", got)
	}
	if got := cache.Get("key/route", "call-b"); got != "sig-b" {
		t.Fatalf("signature = %q", got)
	}
}

func TestConvertResponseCapturesGeminiSignatureByVisibleCallID(t *testing.T) {
	cache := NewSignatureCache(10, time.Minute)
	body := []byte(`{"responseId":"r","candidates":[{"content":{"parts":[{"functionCall":{"name":"lookup","args":{}},"thoughtSignature":"opaque-sig"}]},"finishReason":"STOP"}]}`)
	out, _, err := ConvertResponseWithOptions(Gemini, OpenAIChat, body, "model", ResponseOptions{Signatures: cache, Scope: "key/route"})
	if err != nil {
		t.Fatal(err)
	}
	var converted map[string]any
	if err := json.Unmarshal(out, &converted); err != nil {
		t.Fatal(err)
	}
	call := converted["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
	id := call["id"].(string)
	if got := cache.Get("key/route", id); got != "opaque-sig" {
		t.Fatalf("cached signature = %q for id %q", got, id)
	}
	if got := cache.Get("key/route", "call_r_0"); got != "opaque-sig" {
		t.Fatalf("fallback synthesized id cache = %q", got)
	}
}

func TestConvertStreamCapturesGeminiSignature(t *testing.T) {
	cache := NewSignatureCache(10, time.Minute)
	stream := `data: {"responseId":"stream-r","candidates":[{"content":{"parts":[{"functionCall":{"name":"lookup","args":{}},"thoughtSignature":"stream-sig"}]}}]}` + "\n\n" +
		`data: {"candidates":[{"finishReason":"STOP"}]}` + "\n\n"
	var out strings.Builder
	if _, err := ConvertStreamWithOptions(Gemini, OpenAIChat, strings.NewReader(stream), &out, "model", ResponseOptions{Signatures: cache, Scope: "key/route"}); err != nil {
		t.Fatal(err)
	}
	if got := cache.Get("key/route", "call_stream-r_0"); got != "stream-sig" {
		t.Fatalf("stream signature = %q", got)
	}
}
