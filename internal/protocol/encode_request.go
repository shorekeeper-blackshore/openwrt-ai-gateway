package protocol

import (
	"encoding/json"
	"strings"
)

func parseTools(p Protocol, root object) ([]object, object, error) {
	tools := []object{}
	var choice object
	for _, entry := range array(root["tools"]) {
		raw := obj(entry)
		if p == Gemini {
			for _, entry := range array(raw["functionDeclarations"]) {
				f := obj(entry)
				tools = append(tools, cleanTool(f, first(f["parametersJsonSchema"], f["parameters"])))
			}
			continue
		}
		if p == OpenAIChat {
			raw = obj(raw["function"])
		}
		f := cleanTool(raw, first(raw["parameters"], raw["input_schema"]))
		put(f, "strict", raw["strict"])
		tools = append(tools, f)
	}
	for _, f := range tools {
		if text(f["name"]) == "" {
			return nil, nil, invalid("function tool requires a name")
		}
	}
	mode := text(root["tool_choice"])
	raw := obj(root["tool_choice"])
	name := nonempty(text(raw["name"]), text(obj(raw["function"])["name"]))
	if raw != nil {
		mode = text(raw["type"])
	}
	if p == Gemini {
		raw = obj(obj(root["toolConfig"])["functionCallingConfig"])
		mode = strings.ToLower(text(raw["mode"]))
		if mode == "mode_unspecified" {
			mode = ""
		}
		allowed := array(raw["allowedFunctionNames"])
		if len(allowed) > 1 || (len(allowed) == 1 && mode != "any") {
			return nil, nil, unsupported("allowed function subset")
		}
		if len(allowed) == 1 {
			mode, name = "function", text(allowed[0])
		}
	}
	parallel, explicitParallel := root["parallel_tool_calls"].(bool)
	sequential := (explicitParallel && !parallel) || flag(raw["disable_parallel_tool_use"])
	switch mode {
	case "":
		if !sequential {
			return tools, nil, nil
		}
		mode = "auto"
	case "any":
		mode = "required"
	case "tool":
		mode = "function"
	case "auto", "none", "required", "function":
	default:
		return nil, nil, unsupported("tool choice " + mode)
	}
	if mode == "function" && name == "" {
		return nil, nil, invalid("chosen tool requires a name")
	}
	choice = object{"mode": mode, "name": name}
	if sequential {
		choice["sequential"] = true
	}
	return tools, choice, nil
}

func cleanTool(raw object, schema any) object {
	f := object{"name": raw["name"], "schema": first(schema, object{"type": "object", "properties": object{}})}
	put(f, "description", raw["description"])
	return f
}

func buildRequest(p Protocol, info RequestInfo, req request) (object, error) {
	root := object{}
	if p != Gemini {
		put(root, "model", nonemptyOrNil(info.Model))
		root["stream"] = info.Stream
	}
	messages, system, err := encodeMessages(p, req.messages)
	if err != nil {
		return nil, err
	}
	switch p {
	case OpenAIChat:
		root["messages"] = messages
		put(root, "temperature", req.temperature)
		put(root, "top_p", req.topP)
		put(root, "max_completion_tokens", req.max)
		put(root, "stop", req.stops)
		if f := obj(req.format); f != nil {
			if f["type"] == "json_schema" {
				spec := object{}
				for k, v := range f {
					if k != "type" {
						spec[k] = v
					}
				}
				f = object{"type": "json_schema", "json_schema": spec}
			}
			root["response_format"] = f
		}
		if info.Stream {
			root["stream_options"] = object{"include_usage": true}
		}
	case OpenAIResponses:
		root["input"] = messages
		put(root, "temperature", req.temperature)
		put(root, "top_p", req.topP)
		put(root, "max_output_tokens", req.max)
		if req.stops != nil {
			return nil, unsupported("stop sequences for Responses")
		}
		if req.format != nil {
			root["text"] = object{"format": req.format}
		}
	case AnthropicMessages:
		root["messages"] = messages
		if len(system) > 0 {
			root["system"] = system
		}
		if req.max == nil {
			req.max = 4096
		}
		put(root, "temperature", req.temperature)
		put(root, "top_p", req.topP)
		put(root, "max_tokens", req.max)
		put(root, "stop_sequences", stopArray(req.stops))
		if f := obj(req.format); f != nil {
			if f["type"] != "json_schema" {
				return nil, unsupported("JSON mode without schema for Anthropic")
			}
			root["output_config"] = object{"format": object{"type": "json_schema", "schema": f["schema"]}}
		}
	case Gemini:
		root["contents"] = messages
		if len(system) > 0 {
			root["systemInstruction"] = object{"parts": system}
		}
		gen := object{}
		put(gen, "temperature", req.temperature)
		put(gen, "topP", req.topP)
		put(gen, "maxOutputTokens", req.max)
		put(gen, "stopSequences", stopArray(req.stops))
		if f := obj(req.format); f != nil {
			gen["responseMimeType"] = "application/json"
			if f["type"] == "json_schema" {
				gen["responseJsonSchema"] = f["schema"]
			}
		}
		if len(gen) > 0 {
			root["generationConfig"] = gen
		}
	}
	reasoning, err := encodeReasoning(p, req.reasoning, req)
	if err != nil {
		return nil, err
	}
	mergeReasoning(root, reasoning, p)
	if err := encodeTools(p, root, req.tools, req.choice); err != nil {
		return nil, err
	}
	return root, nil
}

func nonemptyOrNil(value string) any {
	if value == "" {
		return nil
	}
	return value
}
func stopArray(value any) any {
	if s, ok := value.(string); ok {
		return []any{s}
	}
	return value
}

func encodeMessages(p Protocol, messages []message) ([]any, []any, error) {
	out := []any{}
	system := []any{}
	for i, msg := range messages {
		if p == OpenAIChat && msg.role == "assistant" {
			// Responses represents each parallel call as its own item. Chat
			// requires one assistant message followed by those calls' results.
			if i > 0 && messages[i-1].role == "assistant" {
				continue
			}
			end := i + 1
			for end < len(messages) && messages[end].role == "assistant" {
				end++
			}
			if end > i+1 {
				msg.parts = append([]part(nil), msg.parts...)
				for _, next := range messages[i+1 : end] {
					msg.parts = append(msg.parts, next.parts...)
				}
			}
		}
		if p == AnthropicMessages || p == Gemini {
			role := msg.role
			if p == Gemini && role == "assistant" {
				role = "model"
			}
			blocks := []any{}
			contentKey := "content"
			if p == Gemini {
				contentKey = "parts"
			}
			for _, part := range msg.parts {
				block, err := encodeBlock(p, part)
				if err != nil {
					return nil, nil, err
				}
				blocks = append(blocks, block)
			}
			if role == "system" || role == "developer" {
				system = append(system, blocks...)
				continue
			}
			if len(blocks) == 0 {
				continue
			}
			if len(out) > 0 && obj(out[len(out)-1])["role"] == role {
				prev := obj(out[len(out)-1])
				prev[contentKey] = append(array(prev[contentKey]), blocks...)
			} else {
				out = append(out, object{"role": role, contentKey: blocks})
			}
			continue
		}
		blocks := []any{}
		calls := []any{}
		flush := func() {
			if len(blocks) == 0 && len(calls) == 0 {
				return
			}
			data := object{"role": msg.role, "content": blocks}
			if p == OpenAIChat {
				if len(blocks) == 1 && obj(blocks[0])["type"] == "text" {
					data["content"] = obj(blocks[0])["text"]
				}
				if len(calls) > 0 {
					data["tool_calls"] = calls
					if len(blocks) == 0 {
						data["content"] = nil
					}
				}
			} else {
				data["type"] = "message"
			}
			out = append(out, data)
			blocks, calls = []any{}, []any{}
		}
		for _, part := range msg.parts {
			switch part.kind {
			case "call":
				if p == OpenAIChat {
					calls = append(calls, chatTool(part))
				} else {
					flush()
					out = append(out, object{"type": "function_call", "call_id": part.id, "name": part.name, "arguments": part.value})
				}
			case "result":
				if part.id == "" {
					return nil, nil, invalid("tool result requires a matching call ID")
				}
				flush()
				if p == OpenAIChat {
					out = append(out, object{"role": "tool", "tool_call_id": part.id, "content": part.value})
				} else {
					out = append(out, object{"type": "function_call_output", "call_id": part.id, "output": part.value})
				}
			case "text", "refusal":
				block := object{"type": "text", "text": part.value}
				if p == OpenAIResponses {
					block["type"] = "input_text"
					if msg.role == "assistant" {
						block["type"] = "output_text"
					}
					if part.kind == "refusal" {
						block = object{"type": "refusal", "refusal": part.value}
					}
				}
				blocks = append(blocks, block)
			case "image":
				block, err := imagePart(p, part)
				if err != nil {
					return nil, nil, err
				}
				blocks = append(blocks, block)
			}
		}
		flush()
	}
	return out, system, nil
}

func chatTool(part part) object {
	return object{"id": part.id, "type": "function", "function": object{"name": part.name, "arguments": part.value}}
}

func encodeBlock(p Protocol, part part) (object, error) {
	switch part.kind {
	case "text", "refusal":
		if p == Gemini {
			return object{"text": part.value}, nil
		}
		return object{"type": "text", "text": part.value}, nil
	case "image":
		return imagePart(p, part)
	case "call":
		args, err := decode([]byte(argsString(part.value)))
		if err != nil {
			return nil, invalid("tool arguments must be a JSON object")
		}
		if p == Gemini {
			call := object{"name": part.name, "args": args}
			put(call, "id", nonemptyOrNil(part.id))
			block := object{"functionCall": call}
			put(block, "thoughtSignature", part.native["thoughtSignature"])
			return block, nil
		}
		return object{"type": "tool_use", "id": part.id, "name": part.name, "input": args}, nil
	case "result":
		if p == Gemini {
			if part.name == "" {
				return nil, invalid("tool result requires a matching call name")
			}
			response, err := decode([]byte(part.value))
			if err != nil {
				response = object{"result": part.value}
			}
			if flag(part.native["is_error"]) {
				response = object{"error": part.value}
			}
			result := object{"name": part.name, "response": response}
			put(result, "id", nonemptyOrNil(part.id))
			return object{"functionResponse": result}, nil
		}
		if part.id == "" {
			return nil, invalid("tool result requires a matching call ID")
		}
		return object{"type": "tool_result", "tool_use_id": part.id, "content": part.value}, nil
	default:
		return nil, unsupported("content type " + part.kind)
	}
}

func encodeTools(p Protocol, root object, tools []object, choice object) error {
	encoded := []any{}
	for _, f := range tools {
		native := object{"name": f["name"]}
		put(native, "description", f["description"])
		switch p {
		case OpenAIChat, OpenAIResponses:
			native["parameters"] = f["schema"]
			put(native, "strict", f["strict"])
			if p == OpenAIChat {
				native = object{"type": "function", "function": native}
			} else {
				native["type"] = "function"
			}
		case AnthropicMessages:
			native["input_schema"] = f["schema"]
			put(native, "strict", f["strict"])
		case Gemini:
			native["parametersJsonSchema"] = f["schema"]
		}
		encoded = append(encoded, native)
	}
	if len(encoded) > 0 {
		if p == Gemini {
			root["tools"] = []any{object{"functionDeclarations": encoded}}
		} else {
			root["tools"] = encoded
		}
	}
	mode, name := text(choice["mode"]), text(choice["name"])
	if mode == "" {
		return nil
	}
	switch p {
	case OpenAIChat, OpenAIResponses:
		if mode == "function" {
			tc := object{"type": "function"}
			if p == OpenAIChat {
				tc["function"] = object{"name": name}
			} else {
				tc["name"] = name
			}
			root["tool_choice"] = tc
		} else {
			root["tool_choice"] = mode
		}
		if flag(choice["sequential"]) {
			root["parallel_tool_calls"] = false
		}
	case AnthropicMessages:
		tc := object{"type": mode}
		if mode == "required" {
			tc["type"] = "any"
		}
		if mode == "function" {
			tc["type"] = "tool"
			tc["name"] = name
		}
		if flag(choice["sequential"]) && mode != "none" {
			tc["disable_parallel_tool_use"] = true
		}
		root["tool_choice"] = tc
	case Gemini:
		cfg := object{"mode": strings.ToUpper(mode)}
		if mode == "required" || mode == "function" {
			cfg["mode"] = "ANY"
		}
		if mode == "function" {
			cfg["allowedFunctionNames"] = []string{name}
		}
		if flag(choice["sequential"]) && mode != "none" {
			return unsupported("sequential tool calls for Gemini")
		}
		root["toolConfig"] = object{"functionCallingConfig": cfg}
	}
	return nil
}

func jsonString(value any) string { data, _ := json.Marshal(value); return string(data) }
