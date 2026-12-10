package protocol

import (
	"io"
	"strings"
	"testing"
)

func TestCachedInputUsagePresence(t *testing.T) {
	fixtures := []struct {
		protocol    Protocol
		base, count string
	}{
		{Chat, `{"usage":{"prompt_tokens":8%s,"completion_tokens":2}}`, `,"prompt_tokens_details":{"cached_tokens":%s}`},
		{Responses, `{"usage":{"input_tokens":8%s,"output_tokens":2}}`, `,"input_tokens_details":{"cached_tokens":%s}`},
		{Anthropic, `{"usage":{"input_tokens":7,"cache_creation_input_tokens":1%s,"output_tokens":2}}`, `,"cache_read_input_tokens":%s`},
		{Gemini, `{"usageMetadata":{"promptTokenCount":8%s,"candidatesTokenCount":2}}`, `,"cachedContentTokenCount":%s`},
	}
	for _, fixture := range fixtures {
		t.Run(string(fixture.protocol), func(t *testing.T) {
			for _, value := range []string{"", "null", "-1", "1.5", `"3"`, "0", "3"} {
				field := ""
				if value != "" {
					field = strings.Replace(fixture.count, "%s", value, 1)
				}
				body := strings.Replace(fixture.base, "%s", field, 1)
				u := ExtractUsage(fixture.protocol, []byte(body))
				cached := u.ReportedCachedInput()
				switch value {
				case "0", "3":
					want := int64(value[0] - '0')
					if cached == nil || *cached != want {
						t.Fatalf("%s: usage %+v; want cache count %d", value, u, want)
					}
				default:
					if cached != nil {
						t.Fatalf("%q: cache count=%d; expected unknown", value, *cached)
					}
				}
				wantInput := int64(8)
				if fixture.protocol == Anthropic && value == "3" {
					wantInput += 3
				}
				if u.InputTokens != wantInput || u.TotalTokens != wantInput+2 {
					t.Fatalf("%q: usage %+v; want input %d and total %d", value, u, wantInput, wantInput+2)
				}
			}
		})
	}
}

func TestAnthropicStreamMergesPartialCacheUsage(t *testing.T) {
	stream := `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":4,"cache_creation_input_tokens":2}}}

event: message_delta
data: {"type":"message_delta","usage":{"cache_read_input_tokens":3,"output_tokens":2}}

event: message_delta
data: {"type":"message_delta","usage":{"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

`
	for _, count := range []int64{0, 3} {
		fixture := stream
		if count == 0 {
			fixture = strings.Replace(fixture, `"cache_read_input_tokens":3`, `"cache_read_input_tokens":0`, 1)
		}
		u, err := ConvertStream(Anthropic, Anthropic, strings.NewReader(fixture), io.Discard, "")
		cached := u.ReportedCachedInput()
		if err != nil || cached == nil || *cached != count || u.InputTokens != 6+count || u.TotalTokens != 11+count {
			t.Fatalf("for %d cached tokens, got usage %+v, %v", count, u, err)
		}
	}
}
