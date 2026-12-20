package protocol

import (
	"fmt"
	"io"
	"strings"
	"time"
)

type streamBlock struct {
	part
	buffer            strings.Builder
	textTail          string
	index, callIndex  int
	announced, closed bool
}

type streamWriter struct {
	target            Protocol
	dst               io.Writer
	id, model, finish string
	created           any
	started, terminal bool
	usage             Usage
	anthropicInput    anthropicInputUsage
	restoreText       func(string) string
	blocks            map[string]*streamBlock
	order             []*streamBlock
	calls, sequence   int
}

func newStreamWriter(target Protocol, dst io.Writer, model string) *streamWriter {
	return &streamWriter{target: target, dst: dst, model: model, created: time.Now().Unix(), blocks: map[string]*streamBlock{}}
}

func (s *streamWriter) metadata(root object, idKey, modelKey, createdKey string) {
	if s.started {
		return
	}
	s.id = nonempty(s.id, text(root[idKey]))
	s.model = nonempty(s.model, text(root[modelKey]))
	if created := root[createdKey]; created != nil {
		s.created = created
	}
}

func (s *streamWriter) send(event string, data object) error {
	prefix := ""
	if event != "" {
		prefix = "event: " + event + "\n"
	}
	if s.target == OpenAIResponses {
		data["type"] = event
		data["sequence_number"] = s.sequence
		s.sequence++
	}
	return writeAndFlush(s.dst, []byte(prefix+"data: "+jsonString(data)+"\n\n"))
}

func (s *streamWriter) start() error {
	if s.started {
		return nil
	}
	s.started = true
	if s.id == "" {
		s.id = fmt.Sprintf("gateway-%d", time.Now().UnixNano())
	}
	switch s.target {
	case OpenAIChat:
		return s.chat(object{"role": "assistant", "content": ""}, nil)
	case AnthropicMessages:
		return s.send("message_start", object{"type": "message_start", "message": object{"id": responseID(s.target, s.id), "type": "message", "role": "assistant", "model": s.model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": usageFields(s.target, s.usage)}})
	case OpenAIResponses:
		if err := s.send("response.created", object{"response": s.response("in_progress", nil, []any{}, nil)}); err != nil {
			return err
		}
		return s.send("response.in_progress", object{"response": s.response("in_progress", nil, []any{}, nil)})
	}
	return nil
}

func (s *streamWriter) chat(delta object, finish any) error {
	return s.send("", object{"id": responseID(s.target, s.id), "object": "chat.completion.chunk", "created": s.created, "model": s.model, "choices": []any{object{"index": 0, "delta": delta, "finish_reason": finish}}})
}

func (s *streamWriter) response(status string, details any, output []any, usage any) object {
	return object{"id": responseID(s.target, s.id), "object": "response", "created_at": s.created, "model": s.model, "status": status, "error": nil, "incomplete_details": details, "output": output, "usage": usage}
}

func (s *streamWriter) append(key string, delta part) error {
	switch delta.kind {
	case "text", "refusal", "call":
	default:
		return upstreamPayload("unsupported streamed output content type " + delta.kind)
	}
	if err := s.start(); err != nil {
		return err
	}
	block := s.blocks[key]
	if block == nil {
		block = &streamBlock{part: part{kind: delta.kind}, index: len(s.order)}
		if delta.kind == "call" {
			block.callIndex = s.calls
			s.calls++
		}
		s.blocks[key] = block
		s.order = append(s.order, block)
	}
	if block.closed {
		return upstreamPayload("provider sent data after closing an output block")
	}
	if block.kind != delta.kind {
		return upstreamPayload("provider changed output block type")
	}
	block.id = nonempty(block.id, delta.id)
	block.name = nonempty(block.name, delta.name)
	if signature := text(delta.native["thoughtSignature"]); signature != "" {
		if block.native == nil {
			block.native = object{}
		}
		block.native["thoughtSignature"] = signature
	}
	if block.kind == "text" && s.restoreText != nil {
		delta.value, block.textTail = hydrateStreamText(s.restoreText, block.textTail, delta.value, false)
		if s.target != OpenAIResponses {
			if !block.announced {
				block.announced = true
				if err := s.announce(block); err != nil {
					return err
				}
			}
			return s.emitDelta(block, delta.value)
		}
	}
	previous := block.buffer.Len()
	block.buffer.WriteString(delta.value)
	if block.kind == "call" && block.name == "" {
		return nil
	}
	if block.kind == "call" && block.id == "" {
		block.id = fmt.Sprintf("call_%s_%d", s.id, block.callIndex)
	}
	if !block.announced {
		block.announced = true
		if err := s.announce(block); err != nil {
			return err
		}
		previous = 0
	}
	return s.emitDelta(block, block.buffer.String()[previous:])
}

func (s *streamWriter) emitDelta(block *streamBlock, value string) error {
	if value == "" {
		return nil
	}
	switch s.target {
	case OpenAIChat:
		if block.kind == "call" {
			return s.chat(object{"tool_calls": []any{object{"index": block.callIndex, "function": object{"arguments": value}}}}, nil)
		}
		key := "content"
		if block.kind == "refusal" {
			key = "refusal"
		}
		return s.chat(object{key: value}, nil)
	case AnthropicMessages:
		delta := object{"type": "text_delta", "text": value}
		if block.kind == "call" {
			delta = object{"type": "input_json_delta", "partial_json": value}
		}
		return s.send("content_block_delta", object{"type": "content_block_delta", "index": block.index, "delta": delta})
	case OpenAIResponses:
		event := "response.output_text.delta"
		data := object{"output_index": block.index, "item_id": s.itemID(block), "content_index": 0, "delta": value}
		switch block.kind {
		case "call":
			event = "response.function_call_arguments.delta"
			delete(data, "content_index")
		case "refusal":
			event = "response.refusal.delta"
		}
		return s.send(event, data)
	case Gemini:
		if block.kind != "call" {
			return s.gemini([]any{object{"text": value}}, "", false)
		}
	}
	return nil
}

func (s *streamWriter) announce(block *streamBlock) error {
	switch s.target {
	case OpenAIChat:
		if block.kind == "call" {
			call := chatTool(part{kind: "call", id: block.id, name: block.name})
			call["index"] = block.callIndex
			return s.chat(object{"tool_calls": []any{call}}, nil)
		}
	case AnthropicMessages:
		data := object{"type": "text", "text": ""}
		if block.kind == "call" {
			data = object{"type": "tool_use", "id": block.id, "name": block.name, "input": object{}}
		}
		return s.send("content_block_start", object{"type": "content_block_start", "index": block.index, "content_block": data})
	case OpenAIResponses:
		item := s.item(block, "in_progress", false)
		if err := s.send("response.output_item.added", object{"output_index": block.index, "item": item}); err != nil {
			return err
		}
		if block.kind != "call" {
			return s.send("response.content_part.added", object{"output_index": block.index, "item_id": s.itemID(block), "content_index": 0, "part": responsePart(block.kind, "")})
		}
	}
	return nil
}

func (s *streamWriter) itemID(block *streamBlock) string {
	prefix := "msg"
	if block.kind == "call" {
		prefix = "fc"
	}
	return fmt.Sprintf("%s_%s_%d", prefix, s.id, block.index)
}

func (s *streamWriter) item(block *streamBlock, status string, includeContent bool) object {
	id := s.itemID(block)
	if block.kind == "call" {
		arguments := ""
		if includeContent {
			arguments = block.buffer.String()
		}
		return object{"type": "function_call", "id": id, "status": status, "call_id": block.id, "name": block.name, "arguments": arguments}
	}
	blocks := []any{}
	if includeContent {
		blocks = append(blocks, responsePart(block.kind, block.buffer.String()))
	}
	return object{"type": "message", "id": id, "status": status, "role": "assistant", "content": blocks}
}

func (s *streamWriter) close(key string) error {
	block := s.blocks[key]
	if block == nil {
		return nil
	}
	return s.closeBlock(block)
}

func (s *streamWriter) closeBlock(block *streamBlock) error {
	if block.closed {
		return nil
	}
	if !block.announced {
		return upstreamPayload("provider tool call did not include a function name")
	}
	if tail := block.textTail; tail != "" {
		block.textTail = ""
		if s.target == OpenAIResponses {
			block.buffer.WriteString(tail)
		}
		if err := s.emitDelta(block, tail); err != nil {
			return err
		}
	}
	block.closed = true
	if block.kind == "call" && block.buffer.Len() == 0 {
		if s.target == Gemini {
			block.buffer.WriteString("{}")
		} else {
			// Give destinations the complete empty argument object when upstream omits a delta.
			block.closed = false
			for key, current := range s.blocks {
				if current == block {
					if err := s.append(key, part{kind: "call", value: "{}"}); err != nil {
						return err
					}
					break
				}
			}
			block.closed = true
		}
	}
	switch s.target {
	case AnthropicMessages:
		return s.send("content_block_stop", object{"type": "content_block_stop", "index": block.index})
	case OpenAIResponses:
		base := object{"output_index": block.index, "item_id": s.itemID(block)}
		if block.kind == "call" {
			base["arguments"] = block.buffer.String()
			base["name"] = block.name
			if err := s.send("response.function_call_arguments.done", base); err != nil {
				return err
			}
		} else {
			base["content_index"] = 0
			event := "response.output_text.done"
			base["text"] = block.buffer.String()
			if block.kind == "refusal" {
				event = "response.refusal.done"
				delete(base, "text")
				base["refusal"] = block.buffer.String()
			}
			if err := s.send(event, base); err != nil {
				return err
			}
			if err := s.send("response.content_part.done", object{"output_index": block.index, "item_id": s.itemID(block), "content_index": 0, "part": responsePart(block.kind, block.buffer.String())}); err != nil {
				return err
			}
		}
		return s.send("response.output_item.done", object{"output_index": block.index, "item": s.item(block, "completed", true)})
	case Gemini:
		if block.kind == "call" {
			call := block.part
			call.value = block.buffer.String()
			data, err := encodeBlock(s.target, call)
			if err != nil {
				return upstreamPayload(err.Error())
			}
			return s.gemini([]any{data}, "", false)
		}
	}
	return nil
}

func (s *streamWriter) gemini(parts []any, finish string, includeUsage bool) error {
	candidate := object{"index": 0}
	if len(parts) > 0 {
		candidate["content"] = object{"role": "model", "parts": parts}
	}
	if finish != "" {
		candidate["finishReason"] = finish
	}
	data := object{"responseId": responseID(s.target, s.id), "modelVersion": s.model, "candidates": []any{candidate}}
	if includeUsage {
		data["usageMetadata"] = usageFields(s.target, s.usage)
	}
	return s.send("", data)
}

func (s *streamWriter) finalize() error {
	if err := s.start(); err != nil {
		return err
	}
	for _, block := range s.order {
		if err := s.closeBlock(block); err != nil {
			return err
		}
	}
	s.finish = nonempty(s.finish, "stop")
	if s.finish == "stop" && s.calls > 0 {
		s.finish = "tool_calls"
	}
	switch s.target {
	case OpenAIChat:
		if err := s.chat(object{}, s.finish); err != nil {
			return err
		}
		counts := s.usage
		counts.CachedInputKnown = false // Preserve the existing wire behavior for all-zero usage.
		if counts != (Usage{}) {
			if err := s.send("", object{"id": responseID(s.target, s.id), "object": "chat.completion.chunk", "created": s.created, "model": s.model, "choices": []any{}, "usage": usageFields(s.target, s.usage)}); err != nil {
				return err
			}
		}
		return writeAndFlush(s.dst, []byte("data: [DONE]\n\n"))
	case AnthropicMessages:
		if err := s.send("message_delta", object{"type": "message_delta", "delta": object{"stop_reason": finishFor(s.target, s.finish), "stop_sequence": nil}, "usage": usageFields(s.target, s.usage)}); err != nil {
			return err
		}
		return s.send("message_stop", object{"type": "message_stop"})
	case OpenAIResponses:
		status, details := responseStatus(s.finish)
		out := []any{}
		for _, block := range s.order {
			out = append(out, s.item(block, "completed", true))
		}
		return s.send("response."+status, object{"response": s.response(status, details, out, usageFields(s.target, s.usage))})
	case Gemini:
		return s.gemini(nil, finishFor(s.target, s.finish), true)
	}
	return nil
}
