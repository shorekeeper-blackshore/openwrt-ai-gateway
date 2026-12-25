package protocol

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

var protocols = []Protocol{OpenAIChat, OpenAIResponses, AnthropicMessages, Gemini}

func TestConvertRequestAllPairs(t *testing.T) {
	fixtures := map[Protocol]string{
		OpenAIChat:        `{"model":"alias","messages":[{"role":"system","content":"follow"},{"role":"user","content":"question"},{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"x\":1}"}}]},{"role":"tool","tool_call_id":"call_1","content":"result"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]}`,
		OpenAIResponses:   `{"model":"alias","instructions":"follow","input":[{"role":"user","content":"question"},{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"x\":1}"},{"type":"function_call_output","call_id":"call_1","output":"result"}],"tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]}`,
		AnthropicMessages: `{"model":"alias","system":"follow","messages":[{"role":"user","content":"question"},{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"lookup","input":{"x":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"result"}]}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}]}`,
		Gemini:            `{"systemInstruction":{"parts":[{"text":"follow"}]},"contents":[{"role":"user","parts":[{"text":"question"}]},{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{"x":1}}}]},{"role":"user","parts":[{"functionResponse":{"name":"lookup","response":{"data":"result"}}}]}],"tools":[{"functionDeclarations":[{"name":"lookup","parameters":{"type":"object"}}]}]}`,
	}
	for _, from := range protocols {
		for _, to := range protocols {
			t.Run(string(from)+"/"+string(to), func(t *testing.T) {
				stream := true
				body, err := ConvertRequest(from, to, []byte(fixtures[from]), RequestOptions{Model: "upstream", Stream: &stream})
				if err != nil {
					t.Fatal(err)
				}
				info, err := InspectRequest(to, body)
				if err != nil {
					t.Fatal(err)
				}
				if to != Gemini && (info.Model != "upstream" || !info.Stream) {
					t.Fatalf("metadata = %+v", info)
				}
				if to == Gemini && (info.Model != "" || info.Stream) {
					t.Fatalf("metadata = %+v", info)
				}
				root, err := decode(body)
				if err != nil {
					t.Fatal(err)
				}
				req, err := parseRequest(to, root)
				if err != nil {
					t.Fatal(err)
				}
				if len(req.tools) != 1 || req.tools[0]["name"] != "lookup" || len(req.messages) != 4 {
					t.Fatalf("request = %s", body)
				}
				call, result := req.messages[2].parts[0], req.messages[3].parts[0]
				if call.kind != "call" || result.kind != "result" || call.id == "" || call.id != result.id || result.name != "lookup" || !strings.Contains(result.value, "result") {
					t.Fatalf("invalid tool round trip: %+v %+v", call, result)
				}
			})
		}
	}
}

func TestAnthropicNativeOptionsOnlyPassThroughNatively(t *testing.T) {
	base := `{"messages":[{"role":"user","content":"hello"}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}],"output_config":{"effort":"medium"}`
	body := []byte(base + `,"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},"mcp_servers":[{"name":"lookup","type":"url","url":"https://example.test/mcp"}],"container":"session","betas":["test-beta"]}`)
	for _, target := range protocols {
		t.Run(string(target), func(t *testing.T) {
			got, err := ConvertRequest(AnthropicMessages, target, body, RequestOptions{})
			if err != nil {
				t.Fatal(err)
			}
			want := body
			if target != AnthropicMessages {
				want, err = ConvertRequest(AnthropicMessages, target, []byte(base+`}`), RequestOptions{})
				if err != nil {
					t.Fatal(err)
				}
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("got %s, want %s", got, want)
			}
		})
	}
}

func TestResponsesParallelToolHistory(t *testing.T) {
	body := []byte(`{"input":[{"role":"user","content":"both"},{"type":"function_call","call_id":"call_a","name":"lookup","arguments":"{}"},{"type":"function_call","call_id":"call_b","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"call_a","output":"a"},{"type":"function_call_output","call_id":"call_b","output":"b"}]}`)
	for _, target := range []Protocol{Chat, Anthropic, Gemini} {
		t.Run(string(target), func(t *testing.T) {
			converted, err := ConvertRequest(Responses, target, body, RequestOptions{Model: "upstream"})
			if err != nil {
				t.Fatal(err)
			}
			root, err := decode(converted)
			if err != nil {
				t.Fatal(err)
			}
			req, err := parseRequest(target, root)
			if err != nil {
				t.Fatal(err)
			}
			if len(req.messages) < 3 || len(req.messages[1].parts) != 2 || req.messages[1].parts[0].id != "call_a" || req.messages[1].parts[1].id != "call_b" {
				t.Fatalf("parallel calls do not share an assistant turn: %s", converted)
			}
		})
	}
}

func TestCapabilitiesAndErrors(t *testing.T) {
	body := []byte(`{"stream":true,"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,abc"}}]}],"reasoning_effort":"high"}`)
	info, err := InspectRequest(Chat, body)
	if err != nil || !reflect.DeepEqual(info.RequiredCapabilities, []string{CapabilityStream, CapabilityVision, CapabilityReasoning}) {
		t.Fatalf("%+v %v", info, err)
	}
	var apiErr *APIError
	if err := CheckCapabilities(info, []string{CapabilityStream}); !errors.As(err, &apiErr) || apiErr.Code != "unsupported_capability" {
		t.Fatalf("capabilities error = %v", err)
	}
	if _, err := ConvertRequest(Chat, Gemini, []byte(`{"messages":[{"role":"user","content":"hi"}],"n":2}`), RequestOptions{}); !errors.As(err, &apiErr) || apiErr.Code != "unsupported_feature" {
		t.Fatalf("conversion error = %v", err)
	}
	native, err := ConvertRequest(Chat, Chat, body, RequestOptions{})
	if err != nil || !bytes.Equal(native, body) {
		t.Fatalf("same-protocol request changed: %s %v", native, err)
	}
	normalized := NormalizeError(Gemini, 429, []byte(`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"quota reached"}}`))
	if normalized.Type != "rate_limit_error" || normalized.Message != "quota reached" {
		t.Fatalf("normalized error = %+v", normalized)
	}
	anth, _ := decode(FormatError(Anthropic, normalized))
	if anth["type"] != "error" || obj(anth["error"])["type"] != "rate_limit_error" {
		t.Fatalf("wrong error: %v", anth)
	}
}

func TestConvertResponseAllPairs(t *testing.T) {
	fixtures := map[Protocol]string{
		Chat:      `{"id":"one","model":"upstream","choices":[{"message":{"role":"assistant","content":"hello","tool_calls":[{"type":"function","id":"call_1","function":{"name":"lookup","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":8,"completion_tokens":2,"total_tokens":10,"prompt_tokens_details":{"cached_tokens":3}}}`,
		Responses: `{"id":"one","model":"upstream","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]},{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}],"usage":{"input_tokens":8,"output_tokens":2,"total_tokens":10,"input_tokens_details":{"cached_tokens":3}}}`,
		Anthropic: `{"id":"one","model":"upstream","content":[{"type":"text","text":"hello"},{"type":"tool_use","id":"call_1","name":"lookup","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":4,"cache_creation_input_tokens":1,"cache_read_input_tokens":3,"output_tokens":2}}`,
		Gemini:    `{"responseId":"one","modelVersion":"upstream","candidates":[{"content":{"role":"model","parts":[{"text":"hello"},{"functionCall":{"id":"call_1","name":"lookup","args":{}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":2,"totalTokenCount":10,"cachedContentTokenCount":3}}`,
	}
	for _, from := range protocols {
		for _, to := range protocols {
			t.Run(string(from)+"/"+string(to), func(t *testing.T) {
				body, usage, err := ConvertResponse(from, to, []byte(fixtures[from]), "client-model")
				if err != nil || usage != (Usage{InputTokens: 8, OutputTokens: 2, TotalTokens: 10, CachedInputTokens: 3, CachedInputKnown: true}) {
					t.Fatalf("usage = %+v, error = %v", usage, err)
				}
				if from == to && string(body) != fixtures[from] {
					t.Fatalf("native response changed: %s", body)
				}
				root, err := decode(body)
				if err != nil {
					t.Fatal(err)
				}
				got, err := parseCompletion(to, root)
				if err != nil || len(got.parts) != 2 || got.parts[0].value != "hello" || got.parts[1].id != "call_1" || got.finish != "tool_calls" {
					t.Fatalf("completion = %+v, error = %v\n%s", got, err, body)
				}
				if from != to && got.model != "client-model" {
					t.Fatalf("model = %q", got.model)
				}
			})
		}
	}
}

func TestStreamRoundTripUsageAndTools(t *testing.T) {
	frames := `data: {"id":"one","choices":[{"index":0,"delta":{"role":"assistant","content":"hello"}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"lookup","arguments":"{\"x\":"}}]}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"prompt_tokens":8,"completion_tokens":2,"total_tokens":10}}

data: [DONE]

`
	wantUsage := Usage{InputTokens: 8, OutputTokens: 2, TotalTokens: 10}
	for _, target := range protocols {
		t.Run(string(target), func(t *testing.T) {
			var out, back bytes.Buffer
			usage, err := ConvertStream(Chat, target, strings.NewReader(frames), &out, "client-model")
			if err != nil || usage != wantUsage {
				t.Fatalf("usage = %+v, error = %v", usage, err)
			}
			if target == Chat && out.String() != frames {
				t.Fatal("native stream changed bytes")
			}
			usage, err = ConvertStream(target, Chat, &out, &back, "client-model")
			roundTripUsage := wantUsage
			// Existing translations emit an explicit zero for cache usage.
			roundTripUsage.CachedInputKnown = target != Chat
			if err != nil || usage != roundTripUsage {
				t.Fatalf("round trip usage = %+v, error = %v", usage, err)
			}
			var arguments strings.Builder
			var name string
			reader := bufio.NewReader(&back)
			for {
				frame, err := readFrame(reader)
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				root, _ := decode(frame.data)
				for _, entry := range array(root["choices"]) {
					for _, call := range array(obj(obj(entry)["delta"])["tool_calls"]) {
						f := obj(obj(call)["function"])
						name = nonempty(text(f["name"]), name)
						arguments.WriteString(text(f["arguments"]))
					}
				}
			}
			if name != "lookup" || arguments.String() != `{"x":1}` {
				t.Fatalf("call = %s(%s)", name, arguments.String())
			}
		})
	}
}

func TestAnthropicStreamUsageAndCRLF(t *testing.T) {
	stream := "event: message_start\r\ndata: {\"type\":\"message_start\",\r\ndata: \"message\":{\"usage\":{\"input_tokens\":4,\"cache_read_input_tokens\":3,\"output_tokens\":1}}}\r\n\r\n" +
		"event: message_delta\r\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\r\n\r\n" +
		"event: message_stop\r\ndata: {\"type\":\"message_stop\"}\r\n\r\n"
	var out bytes.Buffer
	usage, err := ConvertStream(Anthropic, Anthropic, strings.NewReader(stream), &out, "")
	if err != nil || out.String() != stream || usage != (Usage{InputTokens: 7, OutputTokens: 5, TotalTokens: 12, CachedInputTokens: 3, CachedInputKnown: true}) {
		t.Fatalf("usage=%+v err=%v stream=%q", usage, err, out.String())
	}
}

func TestNativeStreamFailurePreservesRawFrame(t *testing.T) {
	first := "event: update\r\ndata: {\"choices\":[]}\r\n\r\n"
	failure := "event: error\r\ndata: {\"error\":{\"message\":\"busy\"}}\r\n\r\n"
	var out bytes.Buffer
	var observed []byte
	var incomplete bool
	_, err := ConvertStreamWithOptions(Chat, Chat, strings.NewReader(first+failure), &out, "", ResponseOptions{
		ReturnStreamErrors: true,
		ObserveStreamFailure: func(frame []byte, gotIncomplete bool) {
			observed = append(observed[:0], frame...)
			incomplete = gotIncomplete
		},
	})
	if err == nil || incomplete || string(observed) != failure || out.String() != first {
		t.Fatalf("err=%v incomplete=%v observed=%q output=%q", err, incomplete, observed, out.String())
	}
}

func TestReadFrameJoinsEmptyAndFragmentedDataLines(t *testing.T) {
	long := strings.Repeat("x", 5000)
	stream := "event: update\n" + "data: " + long + "\n" + "data:\n" + "data: tail\n\n"
	reader := bufio.NewReaderSize(strings.NewReader(stream), 16)
	frame, err := readFrame(reader)
	want := long + "\n\ntail"
	if err != nil || string(frame.data) != want || string(frame.raw) != stream {
		t.Fatalf("err=%v data length=%d want=%d raw preserved=%v", err, len(frame.data), len(want), string(frame.raw) == stream)
	}
}

type flushNotifier struct {
	io.Writer
	flushed chan struct{}
}

func (w flushNotifier) Flush() {
	select {
	case w.flushed <- struct{}{}:
	default:
	}
}

func TestCrossStreamFlushesBeforeUpstreamFinishes(t *testing.T) {
	source, upstream := io.Pipe()
	defer source.Close()
	defer upstream.Close()
	dst := flushNotifier{Writer: io.Discard, flushed: make(chan struct{}, 1)}
	finished := make(chan error, 1)
	go func() {
		_, err := ConvertStream(Chat, Gemini, source, dst, "model")
		finished <- err
	}()
	if _, err := io.WriteString(upstream, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-dst.flushed:
	case <-time.After(2 * time.Second):
		t.Fatal("converted SSE delta was not flushed before completion")
	}
	if _, err := io.WriteString(upstream, "data: [DONE]\n\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stream did not finish on the Chat terminal event")
	}
}

func TestCrossStreamError(t *testing.T) {
	var out bytes.Buffer
	_, err := ConvertStream(Anthropic, Chat, strings.NewReader("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"busy\"}}\n\n"), &out, "")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 503 || out.Len() != 0 {
		t.Fatalf("error=%v bytes=%q", err, out.String())
	}
}
