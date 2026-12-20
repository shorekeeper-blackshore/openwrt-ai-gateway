package protocol

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

const hydrationMarker = "[[AGW_SECRET:01234567-89ab-cdef-0123-456789abcdef]]"

func hydrationFrame(data object) string { return "data: " + jsonString(data) + "\n\n" }

func hydrationSource(p Protocol, fragments []string) string {
	var in strings.Builder
	write := func(data object) { in.WriteString(hydrationFrame(data)) }
	for i, fragment := range fragments {
		switch p {
		case OpenAIChat:
			write(object{"choices": []any{object{"index": 0, "delta": object{"content": fragment}}}})
		case OpenAIResponses:
			write(object{"type": "response.output_text.delta", "output_index": 0, "item_id": "msg_1", "content_index": 0, "sequence_number": i, "delta": fragment})
		case AnthropicMessages:
			write(object{"type": "content_block_delta", "index": 0, "delta": object{"type": "text_delta", "text": fragment}})
		case Gemini:
			write(object{"candidates": []any{object{"index": 0, "content": object{"parts": []any{object{"text": fragment}}}}}})
		}
	}
	switch p {
	case OpenAIChat:
		write(object{"choices": []any{object{"index": 0, "delta": object{}, "finish_reason": "stop"}}, "usage": object{"completion_tokens": 7}})
		in.WriteString("data: [DONE]\n\n")
	case OpenAIResponses:
		value := strings.Join(fragments, "")
		write(object{"type": "response.output_text.done", "sequence_number": len(fragments), "output_index": 0, "content_index": 0, "text": value})
		write(object{"type": "response.completed", "sequence_number": len(fragments) + 1, "response": object{"usage": object{"output_tokens": 7}, "output": []any{object{"type": "message", "content": []any{object{"type": "output_text", "text": value}}}}}})
	case AnthropicMessages:
		write(object{"type": "content_block_stop", "index": 0})
		write(object{"type": "message_delta", "delta": object{"stop_reason": "end_turn"}, "usage": object{"output_tokens": 7}})
		write(object{"type": "message_stop"})
	case Gemini:
		write(object{"candidates": []any{object{"index": 0, "finishReason": "STOP"}}, "usageMetadata": object{"candidatesTokenCount": 7}})
	}
	return in.String()
}

func TestHydrateSSEProtocols(t *testing.T) {
	const original = "quote\" slash\\ line\n\r Ω"
	const dangling = "[[AGW_SECRET:012"
	fragments := []string{"before [", hydrationMarker[1:21], hydrationMarker[21:50], hydrationMarker[50:] + " after " + dangling}
	want := "before " + original + " after " + dangling
	protocols := []Protocol{OpenAIChat, OpenAIResponses, AnthropicMessages, Gemini}
	for _, from := range protocols {
		for _, to := range protocols {
			t.Run(string(from)+"/"+string(to), func(t *testing.T) {
				source := hydrationSource(from, fragments)
				if from == to {
					var raw bytes.Buffer
					if _, err := ConvertStream(from, to, strings.NewReader(source), &raw, "model"); err != nil || raw.String() != source {
						t.Fatalf("disabled hydration changed native stream: %v", err)
					}
				}
				var out bytes.Buffer
				usage, err := ConvertStreamWithOptions(from, to, strings.NewReader(source), &out, "model", ResponseOptions{RestoreText: func(value string) string {
					if value != hydrationMarker {
						t.Fatalf("callback received %q", value)
					}
					return original
				}})
				if err != nil || usage.OutputTokens != 7 {
					t.Fatalf("usage=%+v, err=%v", usage, err)
				}
				reader := bufio.NewReader(&out)
				var got strings.Builder
				var terminal bool
				var sequence int64
				for {
					frame, err := readFrame(reader)
					if errors.Is(err, io.EOF) {
						break
					}
					if err != nil {
						t.Fatal(err)
					}
					if string(frame.data) == "[DONE]" {
						terminal = true
						continue
					}
					data, err := decode(frame.data)
					if err != nil {
						t.Fatal(err)
					}
					if terminal && to != OpenAIChat {
						t.Fatalf("unexpected frame after terminal: %s", frame.data)
					}
					terminal = terminal || nativeStreamComplete(to, frame.event, data)
					switch to {
					case OpenAIChat:
						for _, entry := range array(data["choices"]) {
							got.WriteString(text(obj(obj(entry)["delta"])["content"]))
						}
					case OpenAIResponses:
						if n, ok := tokenCount(data["sequence_number"]); !ok || n != sequence {
							t.Fatalf("wanted sequence %d, frame %s", sequence, frame.data)
						}
						sequence++
						switch data["type"] {
						case "response.output_text.delta":
							got.WriteString(text(data["delta"]))
						case "response.output_text.done":
							if text(data["text"]) != want {
								t.Fatalf("wrong text done snapshot: %s", frame.data)
							}
						case "response.completed":
							response := obj(data["response"])
							output := array(response["output"])
							if len(output) != 1 || text(obj(array(obj(output[0])["content"])[0])["text"]) != want || usageOf(to, response).OutputTokens != 7 {
								t.Fatalf("wrong completed snapshot: %s", frame.data)
							}
						}
					case AnthropicMessages:
						if data["type"] == "content_block_delta" {
							got.WriteString(text(obj(data["delta"])["text"]))
						}
					case Gemini:
						for _, entry := range array(data["candidates"]) {
							for _, part := range array(obj(obj(entry)["content"])["parts"]) {
								got.WriteString(text(obj(part)["text"]))
							}
						}
					}
				}
				if got.String() != want || !terminal {
					t.Fatalf("got %q, terminal=%v, want %q", got.String(), terminal, want)
				}
			})
		}
	}
}
