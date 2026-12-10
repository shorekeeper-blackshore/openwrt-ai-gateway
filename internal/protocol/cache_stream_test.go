package protocol

import (
	"bytes"
	"strings"
	"testing"
)

func TestCachedUsageInNativeStreamFrames(t *testing.T) {
	fixtures := []struct {
		protocol        Protocol
		usage, omission string
	}{
		{Chat, `{"usage":{"prompt_tokens":8,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":%s}}}`, `{"choices":[]}`},
		{Responses, `{"type":"response.completed","response":{"usage":{"input_tokens":8,"output_tokens":2,"input_tokens_details":{"cached_tokens":%s}}}}`, `{"type":"response.completed","response":{"usage":null}}`},
		{Gemini, `{"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":2,"cachedContentTokenCount":%s}}`, `{"candidates":[]}`},
	}
	for _, fixture := range fixtures {
		t.Run(string(fixture.protocol), func(t *testing.T) {
			for _, count := range []string{"0", "3"} {
				stream := "data: " + strings.Replace(fixture.usage, "%s", count, 1) + "\n\ndata: " + fixture.omission + "\n\n"
				var out bytes.Buffer
				u, err := ConvertStream(fixture.protocol, fixture.protocol, strings.NewReader(stream), &out, "")
				cached := u.ReportedCachedInput()
				if want := int64(count[0] - '0'); err != nil || cached == nil || *cached != want || u.InputTokens != 8 || u.TotalTokens != 10 || out.String() != stream {
					t.Fatalf("with cache count %d, got usage %+v, err %v, output %q", want, u, err, &out)
				}
			}
		})
	}
}
