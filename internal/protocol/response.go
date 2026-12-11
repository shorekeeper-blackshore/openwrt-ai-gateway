package protocol

import (
	"encoding/json"
	"fmt"
	"strings"
)

type completion struct {
	id, model, finish string
	created           any
	parts             []part
	usage             Usage
}

// ConvertResponse translates a successful provider response. model overrides the
// visible model on converted responses. Native responses retain their bytes.
func ConvertResponse(from, to Protocol, body []byte, model string) ([]byte, Usage, error) {
	return ConvertResponseWithOptions(from, to, body, model, ResponseOptions{})
}

// ConvertResponseWithOptions observes the upstream payload and remembers Gemini tool signatures.
func ConvertResponseWithOptions(from, to Protocol, body []byte, model string, opts ResponseOptions) ([]byte, Usage, error) {
	if !valid(from) || !valid(to) {
		return nil, Usage{}, invalid("unknown response protocol")
	}
	root, err := decode(body)
	if err != nil {
		return nil, Usage{}, upstreamPayload("invalid JSON provider response: " + err.Error())
	}
	usage := usageOf(from, root)
	if root["error"] != nil || (from == OpenAIResponses && (root["status"] == "failed" || root["status"] == "cancelled")) {
		return nil, usage, NormalizeError(from, 0, body)
	}
	opts.observeReasoning(from, root)
	if from == to {
		return body, usage, nil
	}
	c, err := parseCompletion(from, root)
	if err != nil {
		return nil, usage, err
	}
	c.usage = usage
	if model != "" {
		c.model = model
	}
	out, err := buildCompletion(to, c)
	if err != nil {
		return nil, usage, err
	}
	encoded, err := json.Marshal(out)
	if err == nil && from == Gemini {
		for _, block := range c.parts {
			if block.kind == "call" {
				opts.Signatures.Put(opts.Scope, block.id, text(block.native["thoughtSignature"]))
			}
		}
	}
	return encoded, usage, err
}

func upstreamPayload(message string) *APIError {
	return &APIError{Status: 502, Type: "api_error", Code: "invalid_upstream_response", Message: message}
}

func parseCompletion(p Protocol, root object) (completion, error) {
	c := completion{id: text(root["id"]), model: text(root["model"]), created: first(root["created"], root["created_at"], int64(0)), finish: "stop"}
	var err error
	switch p {
	case OpenAIChat:
		choices := array(root["choices"])
		if len(choices) != 1 {
			return c, upstreamPayload("cross-protocol conversion requires one Chat choice")
		}
		choice := obj(choices[0])
		raw := obj(choice["message"])
		if raw == nil {
			return c, upstreamPayload("Chat response has no message")
		}
		msg, e := parseMessage(p, raw)
		if e != nil {
			err = e
		} else {
			c.parts = msg.parts
		}
		if refusal := text(raw["refusal"]); refusal != "" {
			c.parts = append(c.parts, part{kind: "refusal", value: refusal})
		}
		c.finish = nonempty(text(choice["finish_reason"]), "stop")
	case OpenAIResponses:
		switch root["status"] {
		case "incomplete":
			if obj(root["incomplete_details"])["reason"] == "content_filter" {
				c.finish = "content_filter"
			} else {
				c.finish = "length"
			}
		case "failed", "cancelled", "queued", "in_progress":
			return c, upstreamPayload("Responses object was not completed")
		}
		if _, ok := root["output"].([]any); !ok {
			return c, upstreamPayload("Responses object has no output array")
		}
		for _, entry := range array(root["output"]) {
			raw := obj(entry)
			switch raw["type"] {
			case "reasoning":
				continue
			case "message", "function_call":
				msg, e := parseMessage(p, raw)
				if e != nil {
					return c, upstreamPayload(e.Error())
				}
				c.parts = append(c.parts, msg.parts...)
			default:
				return c, upstreamPayload("unsupported Responses output item " + text(raw["type"]))
			}
		}
	case AnthropicMessages:
		if _, ok := root["content"].([]any); !ok {
			return c, upstreamPayload("Anthropic response has no content array")
		}
		content := []any{}
		for _, entry := range array(root["content"]) {
			switch obj(entry)["type"] {
			case "thinking", "redacted_thinking":
				continue
			}
			content = append(content, entry)
		}
		c.parts, err = parseParts(p, content)
		c.finish = anthropicFinish(text(root["stop_reason"]))
	case Gemini:
		c.id = text(root["responseId"])
		c.model = text(root["modelVersion"])
		candidates := array(root["candidates"])
		if len(candidates) == 0 && obj(root["promptFeedback"])["blockReason"] != nil {
			c.finish = "content_filter"
			break
		}
		if len(candidates) != 1 {
			return c, upstreamPayload("cross-protocol conversion requires one Gemini candidate")
		}
		candidate := obj(candidates[0])
		content := []any{}
		for _, entry := range array(obj(candidate["content"])["parts"]) {
			if !flag(obj(entry)["thought"]) {
				content = append(content, entry)
			}
		}
		c.parts, err = parseParts(p, content)
		// Keep signatures attached to their own calls, rather than relying on
		// position/ID synthesis later in the conversion pipeline.
		callIndex := 0
		for _, entry := range content {
			raw := obj(entry)
			if obj(raw["functionCall"]) == nil {
				continue
			}
			for callIndex < len(c.parts) && c.parts[callIndex].kind != "call" {
				callIndex++
			}
			if callIndex < len(c.parts) {
				c.parts[callIndex].native = object{"thoughtSignature": text(raw["thoughtSignature"])}
				callIndex++
			}
		}
		c.finish = geminiFinish(text(candidate["finishReason"]))
	}
	if err != nil {
		return c, upstreamPayload(err.Error())
	}
	for i := range c.parts {
		block := &c.parts[i]
		if block.kind == "call" {
			if block.id == "" {
				block.id = fmt.Sprintf("call_%s_%d", strings.TrimPrefix(c.id, "resp_"), i)
			}
			if c.finish == "stop" {
				c.finish = "tool_calls"
			}
		}
	}
	return c, nil
}

func anthropicFinish(reason string) string {
	switch reason {
	case "max_tokens", "model_context_window_exceeded":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "refusal":
		return "content_filter"
	default:
		return "stop"
	}
}

func geminiFinish(reason string) string {
	switch reason {
	case "MAX_TOKENS":
		return "length"
	case "STOP", "FINISH_REASON_UNSPECIFIED", "":
		return "stop"
	default:
		return "content_filter"
	}
}

func finishFor(p Protocol, finish string) string {
	switch p {
	case AnthropicMessages:
		switch finish {
		case "length":
			return "max_tokens"
		case "tool_calls", "function_call":
			return "tool_use"
		case "content_filter":
			return "refusal"
		default:
			return "end_turn"
		}
	case Gemini:
		switch finish {
		case "length":
			return "MAX_TOKENS"
		case "content_filter":
			return "SAFETY"
		default:
			return "STOP"
		}
	default:
		return finish
	}
}

func responseID(p Protocol, id string) string {
	prefix := "resp_"
	switch p {
	case OpenAIChat:
		prefix = "chatcmpl-"
	case AnthropicMessages:
		prefix = "msg_"
	case Gemini:
		return nonempty(id, "gateway")
	}
	if strings.HasPrefix(id, prefix) {
		return id
	}
	return prefix + nonempty(id, "gateway")
}

func responseStatus(finish string) (string, any) {
	switch finish {
	case "length":
		return "incomplete", object{"reason": "max_output_tokens"}
	case "content_filter":
		return "incomplete", object{"reason": "content_filter"}
	default:
		return "completed", nil
	}
}

func buildCompletion(p Protocol, c completion) (object, error) {
	id := responseID(p, c.id)
	switch p {
	case OpenAIChat:
		message := object{"role": "assistant", "content": nil}
		var content, refusal strings.Builder
		tools := []any{}
		for _, block := range c.parts {
			switch block.kind {
			case "text":
				content.WriteString(block.value)
			case "refusal":
				refusal.WriteString(block.value)
			case "call":
				tools = append(tools, chatTool(block))
			default:
				return nil, upstreamPayload("cannot translate output content type " + block.kind + " to Chat")
			}
		}
		if content.Len() > 0 || len(tools) == 0 {
			message["content"] = content.String()
		}
		if refusal.Len() > 0 {
			message["refusal"] = refusal.String()
		}
		if len(tools) > 0 {
			message["tool_calls"] = tools
		}
		return object{"id": id, "object": "chat.completion", "created": c.created, "model": c.model, "choices": []any{object{"index": 0, "message": message, "finish_reason": c.finish}}, "usage": usageFields(p, c.usage)}, nil
	case OpenAIResponses:
		status, details := responseStatus(c.finish)
		out := []any{}
		blocks := []any{}
		flush := func() {
			if len(blocks) == 0 {
				return
			}
			out = append(out, object{"type": "message", "id": fmt.Sprintf("msg_%s_%d", c.id, len(out)), "status": status, "role": "assistant", "content": blocks})
			blocks = []any{}
		}
		for _, block := range c.parts {
			switch block.kind {
			case "text", "refusal":
				blocks = append(blocks, responsePart(block.kind, block.value))
			case "call":
				flush()
				out = append(out, object{"type": "function_call", "id": fmt.Sprintf("fc_%s_%d", c.id, len(out)), "call_id": block.id, "name": block.name, "arguments": block.value, "status": status})
			default:
				return nil, upstreamPayload("cannot translate output content type " + block.kind + " to Responses")
			}
		}
		flush()
		return object{"id": id, "object": "response", "created_at": c.created, "model": c.model, "status": status, "incomplete_details": details, "error": nil, "output": out, "usage": usageFields(p, c.usage)}, nil
	case AnthropicMessages, Gemini:
		blocks := []any{}
		for _, part := range c.parts {
			block, err := encodeBlock(p, part)
			if err != nil {
				return nil, upstreamPayload(err.Error())
			}
			blocks = append(blocks, block)
		}
		stop := finishFor(p, c.finish)
		if p == AnthropicMessages {
			return object{"id": id, "type": "message", "role": "assistant", "model": c.model, "content": blocks, "stop_reason": stop, "stop_sequence": nil, "usage": usageFields(p, c.usage)}, nil
		}
		return object{"responseId": id, "modelVersion": c.model, "candidates": []any{object{"index": 0, "content": object{"role": "model", "parts": blocks}, "finishReason": stop}}, "usageMetadata": usageFields(p, c.usage)}, nil
	}
	return nil, invalid("unknown response protocol")
}

func responsePart(kind, value string) object {
	if kind == "refusal" {
		return object{"type": "refusal", "refusal": value}
	}
	return object{"type": "output_text", "text": value, "annotations": []any{}}
}
