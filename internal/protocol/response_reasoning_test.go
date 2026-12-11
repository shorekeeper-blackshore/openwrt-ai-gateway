package protocol

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestObserveResponseReasoning(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    Protocol
		body string
		want string
	}{
		{"responses", OpenAIResponses, `{"reasoning":{"effort":"xhigh"}}`, "xhigh"},
		{"anthropic", AnthropicMessages, `{"output_config":{"effort":"max"}}`, "max"},
		{"gemini", Gemini, `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"MINIMAL"}}}`, "minimal"},
		{"chat", OpenAIChat, `{"reasoning_effort":"low"}`, "low"},
		{"no inference from content or tokens", AnthropicMessages, `{"thinking":{"type":"adaptive"},"content":[{"type":"thinking","thinking":"text"}],"usage":{"output_tokens":20}}`, ""},
		{"unknown effort", OpenAIChat, `{"reasoning_effort":"arbitrary"}`, ""},
		{"error", OpenAIChat, `{"error":{"message":"failed"},"reasoning_effort":"max"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			opts := ResponseOptions{ObserveReasoning: func(level string) { got = level }}
			out, _, err := ConvertResponseWithOptions(tc.p, tc.p, []byte(tc.body), "model", opts)
			if tc.name != "error" && (err != nil || !bytes.Equal(out, []byte(tc.body))) {
				t.Fatalf("passthrough body %s, error %v", out, err)
			}
			if got != tc.want {
				t.Fatalf("reported level %q, want %q", got, tc.want)
			}
		})
	}
}

func TestObserveStreamReasoningUsesLatestExplicitLevel(t *testing.T) {
	input := `data: {"type":"response.created","response":{"reasoning":{"effort":"max"}}}` + "\n\n" +
		`data: {"type":"response.completed","response":{"reasoning":{"effort":"medium"}}}` + "\n\n" +
		`data: {"type":"response.output_text.delta","delta":"hi"}` + "\n\n"
	var got string
	opts := ResponseOptions{ObserveReasoning: func(level string) { got = level }}
	if _, err := ConvertStreamWithOptions(OpenAIResponses, OpenAIResponses, strings.NewReader(input), io.Discard, "model", opts); err != nil || got != "medium" {
		t.Fatalf("reported level %q, error %v", got, err)
	}
}
