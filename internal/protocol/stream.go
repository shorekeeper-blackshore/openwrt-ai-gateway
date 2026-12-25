package protocol

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
)

const maxEventBytes = 16 << 20

// Keep the common frame buffer reusable without pinning a large allocation after
// an unusually large event. Frames larger than this are intentionally dropped
// from the reuse pool by ConvertStreamWithOptions.
const maxReusableFrameBytes = 64 << 10

type sseFrame struct {
	raw, data []byte
	event     string
}

func readFrame(reader *bufio.Reader) (sseFrame, error) {
	return readFrameWithBuffer(reader, nil)
}

// readFrameWithBuffer parses one event into reuse. A single data line aliases
// raw; multi-line data gets its own compact buffer because SSE joins lines with
// a newline. The alias is safe while the returned frame is being processed and
// avoids copying the overwhelmingly common one-line event twice.
func readFrameWithBuffer(reader *bufio.Reader, reuse []byte) (sseFrame, error) {
	frame := sseFrame{raw: reuse[:0]}
	lineStart := 0
	var firstData []byte
	hasData, multiData := false, false
	for {
		chunk, err := reader.ReadSlice('\n')
		if len(frame.raw)+len(chunk) > maxEventBytes {
			return frame, upstreamPayload("provider SSE event exceeds size limit")
		}
		frame.raw = append(frame.raw, chunk...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil && err != io.EOF {
			return frame, err
		}
		line := bytes.TrimRight(frame.raw[lineStart:], "\r\n")
		lineStart = len(frame.raw)
		if len(line) == 0 {
			if len(frame.raw) == 0 {
				return frame, err
			}
			break
		}
		name, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		if bytes.Equal(name, []byte("event")) {
			frame.event = string(value)
		} else if bytes.Equal(name, []byte("data")) {
			if !hasData {
				firstData = value
				hasData = true
			} else {
				if !multiData {
					// Reserve enough for the first two lines. Later lines grow
					// normally, while keeping single-line frames allocation-free.
					frame.data = make([]byte, 0, len(firstData)+1+len(value))
					frame.data = append(frame.data, firstData...)
					multiData = true
				}
				frame.data = append(frame.data, '\n')
				frame.data = append(frame.data, value...)
			}
		}
		if err == io.EOF {
			break
		}
	}
	if !hasData {
		return frame, nil
	}
	if !multiData {
		frame.data = firstData
	}
	return frame, nil
}

// ConvertStream relays or translates provider SSE and reports cumulative usage.
// A cross-protocol error is returned for the caller to render in its chosen envelope.
func ConvertStream(from, to Protocol, src io.Reader, dst io.Writer, model string) (Usage, error) {
	return ConvertStreamWithOptions(from, to, src, dst, model, ResponseOptions{})
}

// ConvertStreamWithOptions observes provider SSE frames and remembers Gemini tool signatures.
func ConvertStreamWithOptions(from, to Protocol, src io.Reader, dst io.Writer, model string, opts ResponseOptions) (Usage, error) {
	if !valid(from) || !valid(to) {
		return Usage{}, invalid("unknown stream protocol")
	}
	reader := bufio.NewReader(src)
	state := newStreamWriter(to, dst, model)
	native := from == to
	var frameBuffer []byte
	var streamErr error
	failFrame := func(frame sseFrame, incomplete bool, err error) (Usage, error) {
		if opts.ObserveStreamFailure != nil {
			opts.ObserveStreamFailure(frame.raw, incomplete)
		}
		return state.usage, err
	}
	reuseFrame := func(frame sseFrame) {
		if cap(frame.raw) <= maxReusableFrameBytes {
			frameBuffer = frame.raw[:0]
		} else {
			// Do not retain a near-limit allocation just because one event was
			// unusually large. The next frame starts with a fresh small buffer.
			frameBuffer = nil
		}
	}
	for {
		frame, err := readFrameWithBuffer(reader, frameBuffer)
		if err == io.EOF {
			break
		}
		if err != nil {
			return failFrame(frame, true, err)
		}
		done := bytes.Equal(bytes.TrimSpace(frame.data), []byte("[DONE]"))
		var data object
		if !done && (len(frame.data) > 0 || isErrorEvent(frame.event)) {
			data, err = decode(frame.data)
			if err != nil && (!native || opts.ReturnStreamErrors) {
				return failFrame(frame, false, upstreamPayload("invalid provider SSE JSON: "+err.Error()))
			}
		}
		if data != nil {
			state.updateUsage(from, data)
			if err := streamError(from, frame.event, data); err != nil {
				if !native || opts.ReturnStreamErrors {
					return failFrame(frame, false, err)
				}
				streamErr = err
			} else {
				opts.observeReasoning(from, data)
			}
		}
		if native {
			state.terminal = state.terminal || done || nativeStreamComplete(from, frame.event, data)
			if err := writeAndFlush(dst, frame.raw); err != nil {
				return state.usage, err
			}
			reuseFrame(frame)
			continue
		}
		if done {
			state.terminal = true
			break
		}
		if data == nil {
			reuseFrame(frame)
			continue
		}
		if err := state.consume(from, frame.event, data); err != nil {
			return failFrame(frame, false, err)
		}
		if state.terminal {
			break
		}
		reuseFrame(frame)
	}
	if native {
		if opts.ReturnStreamErrors && !state.terminal {
			return failFrame(sseFrame{}, true, upstreamPayload("provider SSE ended before its terminal event"))
		}
		return state.usage, streamErr
	}
	if !state.terminal && state.finish == "" {
		return failFrame(sseFrame{}, true, upstreamPayload("provider SSE ended before its terminal event"))
	}
	if from == Gemini && to != Gemini {
		for _, block := range state.order {
			if block.kind == "call" {
				opts.Signatures.Put(opts.Scope, block.id, text(block.native["thoughtSignature"]))
			}
		}
	}
	return state.usage, state.finalize()
}

func isErrorEvent(event string) bool {
	return event == "error" || event == "response.failed" || event == "response.cancelled"
}

func nativeStreamComplete(p Protocol, event string, data object) bool {
	event = nonempty(text(data["type"]), event)
	switch p {
	case OpenAIResponses:
		return event == "response.completed" || event == "response.incomplete"
	case AnthropicMessages:
		return event == "message_stop"
	case OpenAIChat:
		for _, choice := range array(data["choices"]) {
			if text(obj(choice)["finish_reason"]) != "" {
				return true
			}
		}
	case Gemini:
		if obj(data["promptFeedback"])["blockReason"] != nil {
			return true
		}
		for _, candidate := range array(data["candidates"]) {
			if text(obj(candidate)["finishReason"]) != "" {
				return true
			}
		}
	}
	return false
}

func streamError(p Protocol, event string, root object) error {
	if root["error"] != nil || isErrorEvent(event) || isErrorEvent(text(root["type"])) {
		data := root
		if nested := obj(root["response"]); nested != nil {
			data = nested
		}
		return NormalizeError(p, 0, []byte(jsonString(data)))
	}
	return nil
}

func (s *streamWriter) updateUsage(p Protocol, data object) {
	if p == AnthropicMessages {
		s.usage = s.anthropicInput.merge(data, s.usage)
		return
	}
	u := usageOf(p, data)
	if u.InputTokens != 0 {
		s.usage.InputTokens = u.InputTokens
	}
	if u.OutputTokens != 0 {
		s.usage.OutputTokens = u.OutputTokens
	}
	if u.CachedInputKnown {
		s.usage.CachedInputTokens = u.CachedInputTokens
		s.usage.CachedInputKnown = true
	}
	if u.ReasoningTokens != 0 {
		s.usage.ReasoningTokens = u.ReasoningTokens
	}
	if u.TotalTokens != 0 {
		if u.InputTokens == 0 && s.usage.InputTokens != 0 {
			s.usage.TotalTokens = s.usage.InputTokens + s.usage.OutputTokens
		} else {
			s.usage.TotalTokens = u.TotalTokens
		}
	}
}

func (s *streamWriter) consume(p Protocol, event string, data object) error {
	event = nonempty(text(data["type"]), event)
	switch p {
	case OpenAIChat:
		s.metadata(data, "id", "model", "created")
		choices := array(data["choices"])
		if len(choices) > 1 {
			return upstreamPayload("stream contains multiple Chat choices")
		}
		for _, entry := range choices {
			choice := obj(entry)
			if number(choice["index"]) != 0 {
				return upstreamPayload("stream contains multiple Chat choices")
			}
			if finish := text(choice["finish_reason"]); finish != "" {
				s.finish = finish
			}
			delta := obj(choice["delta"])
			if delta["role"] == "assistant" {
				if err := s.start(); err != nil {
					return err
				}
			}
			for _, kind := range []string{"content", "refusal"} {
				if value := text(delta[kind]); value != "" {
					blockKind := "text"
					if kind == "refusal" {
						blockKind = "refusal"
					}
					if err := s.append(kind, part{kind: blockKind, value: value}); err != nil {
						return err
					}
				}
			}
			for _, entry := range array(delta["tool_calls"]) {
				call := obj(entry)
				f := obj(call["function"])
				if err := s.append(fmt.Sprintf("call.%d", number(call["index"])), part{kind: "call", id: text(call["id"]), name: text(f["name"]), value: text(f["arguments"])}); err != nil {
					return err
				}
			}
		}
	case OpenAIResponses:
		if r := obj(data["response"]); r != nil {
			s.metadata(r, "id", "model", "created_at")
		}
		key := fmt.Sprintf("item.%d", number(data["output_index"]))
		contentKey := fmt.Sprintf("%s.%d", key, number(data["content_index"]))
		switch event {
		case "response.created", "response.in_progress":
			return s.start()
		case "response.output_item.added":
			item := obj(data["item"])
			switch item["type"] {
			case "function_call":
				return s.append(key, part{kind: "call", id: text(item["call_id"]), name: text(item["name"]), value: text(item["arguments"])})
			case "message", "reasoning":
			default:
				return upstreamPayload("unsupported Responses stream output item " + text(item["type"]))
			}
		case "response.output_text.delta":
			return s.append(contentKey, part{kind: "text", value: text(data["delta"])})
		case "response.refusal.delta":
			return s.append(contentKey, part{kind: "refusal", value: text(data["delta"])})
		case "response.function_call_arguments.delta":
			return s.append(key, part{kind: "call", value: text(data["delta"])})
		case "response.content_part.done":
			block := obj(data["part"])
			if s.blocks[contentKey] == nil {
				switch block["type"] {
				case "output_text":
					if err := s.append(contentKey, part{kind: "text", value: text(block["text"])}); err != nil {
						return err
					}
				case "refusal":
					if err := s.append(contentKey, part{kind: "refusal", value: text(block["refusal"])}); err != nil {
						return err
					}
				}
			}
			return s.close(contentKey)
		case "response.output_item.done":
			item := obj(data["item"])
			if item["type"] == "function_call" {
				current := s.blocks[key]
				if current == nil || current.buffer.Len() == 0 {
					if err := s.append(key, part{kind: "call", id: text(item["call_id"]), name: text(item["name"]), value: text(item["arguments"])}); err != nil {
						return err
					}
				}
				return s.close(key)
			}
		case "response.completed", "response.incomplete":
			s.finish = "stop"
			if event == "response.incomplete" {
				s.finish = "length"
				if obj(obj(data["response"])["incomplete_details"])["reason"] == "content_filter" {
					s.finish = "content_filter"
				}
			}
			if len(s.order) == 0 {
				r := obj(data["response"])
				if r != nil {
					c, err := parseCompletion(p, r)
					if err != nil {
						return err
					}
					for i, block := range c.parts {
						if err := s.append(fmt.Sprintf("full.%d", i), block); err != nil {
							return err
						}
					}
				}
			}
			s.terminal = true
		}
	case AnthropicMessages:
		key := fmt.Sprintf("block.%d", number(data["index"]))
		switch event {
		case "message_start":
			s.metadata(obj(data["message"]), "id", "model", "created_at")
			return s.start()
		case "content_block_start":
			block := obj(data["content_block"])
			switch block["type"] {
			case "text":
				return s.append(key, part{kind: "text", value: text(block["text"])})
			case "tool_use":
				value := ""
				if len(obj(block["input"])) > 0 {
					value = asString(block["input"])
				}
				return s.append(key, part{kind: "call", id: text(block["id"]), name: text(block["name"]), value: value})
			case "thinking", "redacted_thinking":
			default:
				return upstreamPayload("unsupported Anthropic stream content block " + text(block["type"]))
			}
		case "content_block_delta":
			delta := obj(data["delta"])
			switch delta["type"] {
			case "text_delta":
				return s.append(key, part{kind: "text", value: text(delta["text"])})
			case "input_json_delta":
				return s.append(key, part{kind: "call", value: text(delta["partial_json"])})
			}
		case "content_block_stop":
			return s.close(key)
		case "message_delta":
			if reason := text(obj(data["delta"])["stop_reason"]); reason != "" {
				s.finish = anthropicFinish(reason)
			}
		case "message_stop":
			s.terminal = true
		}
	case Gemini:
		s.metadata(data, "responseId", "modelVersion", "")
		if obj(data["promptFeedback"])["blockReason"] != nil {
			s.finish = "content_filter"
		}
		candidates := array(data["candidates"])
		if len(candidates) > 1 {
			return upstreamPayload("stream contains multiple Gemini candidates")
		}
		for _, entry := range candidates {
			candidate := obj(entry)
			if number(candidate["index"]) != 0 {
				return upstreamPayload("stream contains multiple Gemini candidates")
			}
			if reason := text(candidate["finishReason"]); reason != "" {
				s.finish = geminiFinish(reason)
			}
			for _, entry := range array(obj(candidate["content"])["parts"]) {
				raw := obj(entry)
				if flag(raw["thought"]) {
					continue
				}
				parts, err := parseParts(p, []any{raw})
				if err != nil {
					return upstreamPayload(err.Error())
				}
				for _, block := range parts {
					if block.kind == "call" {
						block.native = object{"thoughtSignature": text(raw["thoughtSignature"])}
					}
					key := "text"
					if block.kind == "call" {
						key = fmt.Sprintf("call.%d", len(s.order))
					}
					if err := s.append(key, block); err != nil {
						return err
					}
					if block.kind == "call" {
						if err := s.close(key); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	return nil
}

func writeAndFlush(dst io.Writer, raw []byte) error {
	n, err := dst.Write(raw)
	if err != nil {
		return err
	}
	if n != len(raw) {
		return io.ErrShortWrite
	}
	if f, ok := dst.(interface{ Flush() error }); ok {
		return f.Flush()
	}
	if f, ok := dst.(interface{ Flush() }); ok {
		f.Flush()
	}
	return nil
}
