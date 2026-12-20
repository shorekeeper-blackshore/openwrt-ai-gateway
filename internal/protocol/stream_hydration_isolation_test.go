package protocol

import (
	"bytes"
	"strings"
	"testing"
)

func TestHydrateSSEKeepsGeminiPartsIndependent(t *testing.T) {
	const split = 20
	parts := []any{
		object{"text": hydrationMarker[:split]},
		object{"text": hydrationMarker[split:]},
		object{"text": hydrationMarker, "thought": true},
	}
	source := hydrationFrame(object{"candidates": []any{object{"index": 0, "content": object{"parts": parts}}}}) + hydrationSource(Gemini, nil)
	for _, to := range []Protocol{Gemini, OpenAIResponses} {
		var out bytes.Buffer
		_, err := ConvertStreamWithOptions(Gemini, to, strings.NewReader(source), &out, "model", ResponseOptions{RestoreText: func(value string) string {
			t.Fatalf("mixed part boundaries or hydrated reasoning: %q", value)
			return ""
		}})
		if err != nil || !strings.Contains(out.String(), hydrationMarker[:split]+`"`) || !strings.Contains(out.String(), `"`+hydrationMarker[split:]) {
			t.Fatalf("%s: out=%s err=%v", to, out.String(), err)
		}
	}
}

func TestHydrateSSENeverRestoresToolsOrErrors(t *testing.T) {
	call := object{"index": 0, "id": "c", "function": object{"name": "f", "arguments": jsonString(object{"arg": hydrationMarker})}}
	chat := func(delta object) string {
		return hydrationFrame(object{"choices": []any{object{"index": 0, "delta": delta}}})
	}
	tool := chat(object{"tool_calls": []any{call}})
	reasoning := chat(object{"reasoning_content": hydrationMarker, "refusal": hydrationMarker})
	errFrame := "event: error\r\n" + strings.ReplaceAll(hydrationFrame(object{"error": object{"message": hydrationMarker}}), "\n", "\r\n")
	opts := ResponseOptions{RestoreText: func(value string) string {
		t.Fatalf("hydrated non-text field: %q", value)
		return ""
	}}
	var out bytes.Buffer
	source := tool + reasoning + errFrame
	if _, err := ConvertStreamWithOptions(OpenAIChat, OpenAIChat, strings.NewReader(source), &out, "model", opts); err == nil || out.String() != source {
		t.Fatalf("native error/non-text relaying changed: %v %s", err, &out)
	}
	out.Reset()
	if _, err := ConvertStreamWithOptions(OpenAIChat, OpenAIResponses, strings.NewReader(tool+reasoning+hydrationSource(OpenAIChat, nil)), &out, "model", opts); err != nil || strings.Count(out.String(), hydrationMarker) < 2 {
		t.Fatalf("cross-protocol non-text relaying changed: %v %s", err, &out)
	}
}

func TestHydrateStreamMarkerMatchesExactLowercaseUUID(t *testing.T) {
	nearMatches := []string{
		strings.Replace(hydrationMarker, "89ab", "89AB", 1),
		strings.Replace(hydrationMarker, "-", "f", 1),
		strings.Replace(hydrationMarker, "789a", "789g", 1),
		strings.TrimSuffix(hydrationMarker, "]"),
	}
	for _, value := range nearMatches {
		got, tail := hydrateStreamText(func(string) string { t.Fatal("hydrated invalid marker"); return "" }, "", value, true)
		if got != value || tail != "" {
			t.Fatalf("got (%q, %q), want %q", got, tail, value)
		}
	}
	for i := 1; i < len(hydrationMarker); i++ {
		restore := func(string) string { return "replacement" }
		first, tail := hydrateStreamText(restore, "", "ordinary "+hydrationMarker[:i], false)
		last, remainder := hydrateStreamText(restore, tail, hydrationMarker[i:]+"!", false)
		if first != "ordinary " || len(tail) != i || last != "replacement!" || remainder != "" {
			t.Fatalf("split %d: got safe fragments %q %q, tails %q %q", i, first, last, tail, remainder)
		}
	}
}
