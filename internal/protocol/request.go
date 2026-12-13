package protocol

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

type part struct {
	kind, value, id, name string
	native                object
}

type message struct {
	role  string
	parts []part
}

type request struct {
	messages                              []message
	tools                                 []object
	choice                                object
	reasoning                             reasoningConfig
	temperature, topP, max, stops, format any
}

// InspectRequest reports routing hints without changing the provider payload.
func InspectRequest(p Protocol, body []byte) (RequestInfo, error) {
	if !valid(p) {
		return RequestInfo{}, invalid("unknown source protocol")
	}
	root, err := decode(body)
	if err != nil {
		return RequestInfo{}, invalid("invalid JSON request: " + err.Error())
	}
	info, err := inspect(p, root)
	var maxOutput any
	switch p {
	case OpenAIChat:
		maxOutput = first(root["max_completion_tokens"], root["max_tokens"])
	case OpenAIResponses:
		maxOutput = root["max_output_tokens"]
	case AnthropicMessages:
		maxOutput = root["max_tokens"]
	case Gemini:
		maxOutput = obj(root["generationConfig"])["maxOutputTokens"]
	}
	info.maxOutputTokens, _ = exactPositiveInt(maxOutput)
	if err == nil && (p == Gemini || p == AnthropicMessages) {
		if reasoning, reasoningErr := parseReasoning(p, root); reasoningErr == nil {
			if reasoning.auto {
				info.ReasoningBudget = ReasoningBudgetDiagnostic{Budget: -1, Auto: true}
			} else if reasoning.budget > 0 {
				maximum := root["max_tokens"]
				if p == Gemini {
					maximum = obj(root["generationConfig"])["maxOutputTokens"]
				}
				maxTokens, _ := exactPositiveInt(maximum)
				info.ReasoningBudget = ReasoningBudgetDiagnostic{
					Budget: reasoning.budget, Ratio: reasoningBudgetRatio(reasoning.budget, maxTokens),
				}
			}
		}
	}
	return info, err
}

func inspect(p Protocol, root object) (RequestInfo, error) {
	info := RequestInfo{Model: text(root["model"]), Stream: flag(root["stream"]), Reasoning: reasoningLogValue(p, root)}
	if root["model"] != nil {
		if _, ok := root["model"].(string); !ok {
			return info, invalid("model must be a string")
		}
	}
	if root["stream"] != nil {
		if _, ok := root["stream"].(bool); !ok {
			return info, invalid("stream must be a boolean")
		}
	}
	caps := map[string]bool{}
	caps[CapabilityStream] = info.Stream
	generation := obj(root["generationConfig"])
	caps[CapabilityStructuredOutput] = first(root["response_format"], obj(root["text"])["format"], generation["responseSchema"], generation["responseJsonSchema"], obj(root["output_config"])["format"]) != nil || generation["responseMimeType"] == "application/json"
	if root["response_format"] != nil && obj(root["response_format"])["type"] == "text" && p == OpenAIChat {
		caps[CapabilityStructuredOutput] = false
	}
	if obj(obj(root["text"])["format"])["type"] == "text" && p == OpenAIResponses {
		caps[CapabilityStructuredOutput] = false
	}
	caps[CapabilityReasoning] = first(root["reasoning_effort"], root["reasoning"], root["thinking"], generation["thinkingConfig"]) != nil
	if obj(root["thinking"])["type"] == "disabled" {
		caps[CapabilityReasoning] = false
	}
	for _, entry := range array(root["tools"]) {
		tool := obj(entry)
		if p == Gemini {
			caps[CapabilityTools] = caps[CapabilityTools] || len(array(tool["functionDeclarations"])) != 0
			for k := range tool {
				if k != "functionDeclarations" {
					caps[CapabilityNativeTools] = true
				}
			}
		} else if (p == AnthropicMessages && tool["input_schema"] != nil && (tool["type"] == nil || tool["type"] == "custom")) || tool["type"] == "function" {
			caps[CapabilityTools] = true
		} else {
			caps[CapabilityNativeTools] = true
		}
	}
	for _, key := range []string{"messages", "input", "contents", "system", "systemInstruction"} {
		inspectContent(root[key], caps)
	}
	for _, capability := range []string{CapabilityStream, CapabilityTools, CapabilityVision, CapabilityStructuredOutput, CapabilityReasoning, CapabilityMultimodal, CapabilityNativeTools} {
		if caps[capability] {
			info.RequiredCapabilities = append(info.RequiredCapabilities, capability)
		}
	}
	return info, nil
}

func inspectContent(v any, caps map[string]bool) {
	switch v := v.(type) {
	case []any:
		for _, item := range v {
			inspectContent(item, caps)
		}
	case object:
		switch text(v["type"]) {
		case "image", "image_url", "input_image":
			caps[CapabilityVision] = true
		case "input_audio", "audio", "input_file", "file", "document", "video":
			caps[CapabilityMultimodal] = true
		case "function_call", "function_call_output", "tool_use", "tool_result":
			caps[CapabilityTools] = true
		case "thinking", "redacted_thinking", "reasoning":
			caps[CapabilityReasoning] = true
		}
		if v["role"] == "tool" || v["tool_calls"] != nil || v["functionCall"] != nil || v["functionResponse"] != nil {
			caps[CapabilityTools] = true
		}
		if media := obj(first(v["inlineData"], v["inline_data"], v["fileData"], v["file_data"])); media != nil {
			mime := nonempty(text(media["mimeType"]), text(media["mime_type"]))
			if strings.HasPrefix(mime, "image/") {
				caps[CapabilityVision] = true
			} else {
				caps[CapabilityMultimodal] = true
			}
		}
		for _, key := range []string{"content", "parts"} {
			inspectContent(v[key], caps)
		}
	}
}

// ConvertRequest translates a client payload and applies the upstream model and stream overrides.
// Gemini model and streaming route selection belong to the transport.
func ConvertRequest(from, to Protocol, body []byte, opts RequestOptions) ([]byte, error) {
	if !valid(from) || !valid(to) {
		return nil, invalid("unknown request protocol")
	}
	root, err := decode(body)
	if err != nil {
		return nil, invalid("invalid JSON request: " + err.Error())
	}
	info, err := inspect(from, root)
	if err != nil {
		return nil, err
	}
	if opts.Model != "" {
		info.Model = opts.Model
	}
	if opts.Stream != nil {
		info.Stream = *opts.Stream
	}
	if from == to {
		if to == Gemini {
			if root["model"] == nil && root["stream"] == nil {
				return body, nil
			}
			delete(root, "model")
			delete(root, "stream")
		} else {
			if (opts.Model == "" || opts.Model == text(root["model"])) && (opts.Stream == nil || *opts.Stream == flag(root["stream"])) {
				return body, nil
			}
			if opts.Model != "" {
				root["model"] = opts.Model
			}
			if opts.Stream != nil {
				root["stream"] = *opts.Stream
			}
		}
		return json.Marshal(root)
	}
	for _, capability := range info.RequiredCapabilities {
		switch capability {
		case CapabilityNativeTools, CapabilityMultimodal:
			return nil, unsupported(capability)
		}
	}
	reasoning, err := parseReasoning(from, root)
	if err != nil {
		return nil, err
	}
	if err := checkCrossRequest(from, to, root); err != nil {
		return nil, err
	}
	req, err := parseRequest(from, root)
	if err != nil {
		return nil, err
	}
	reasoning, diagnostic, err := translateReasoning(from, to, reasoning, req.max, opts)
	if err != nil {
		return nil, err
	}
	req.reasoning = reasoning
	if to == Gemini && opts.GeminiSignature != nil {
		for i := range req.messages {
			for j := range req.messages[i].parts {
				block := &req.messages[i].parts[j]
				if block.kind == "call" {
					if signature := opts.GeminiSignature(block.id); signature != "" {
						block.native = object{"thoughtSignature": signature}
					}
				}
			}
		}
	}
	out, err := buildRequest(to, info, req)
	if err != nil {
		return nil, err
	}
	converted, err := json.Marshal(out)
	if err == nil && diagnostic != nil && opts.OnReasoningMapped != nil {
		opts.OnReasoningMapped(*diagnostic)
	}
	return converted, err
}

func checkCrossRequest(from, to Protocol, root object) error {
	switch from {
	case OpenAIChat:
		if n := number(root["n"]); n > 1 {
			return unsupported("multiple choices")
		}
		if first(root["functions"], root["function_call"], root["prediction"], root["audio"]) != nil || flag(root["logprobs"]) {
			return unsupported("chat request options")
		}
		if modalities := array(root["modalities"]); len(modalities) > 0 && (len(modalities) != 1 || modalities[0] != "text") {
			return unsupported("output modalities")
		}
	case OpenAIResponses:
		if first(root["previous_response_id"], root["conversation"], root["prompt"]) != nil || flag(root["background"]) {
			return unsupported("server-side response state")
		}
	case AnthropicMessages:
		// These native options are omitted when rebuilding a cross-protocol
		// request. Native Anthropic requests bypass this check.
		for _, key := range []string{"mcp_servers", "context_management", "container", "betas"} {
			delete(root, key)
		}
	case Gemini:
		generation := obj(root["generationConfig"])
		if number(generation["candidateCount"]) > 1 {
			return unsupported("multiple candidates")
		}
		if first(root["cachedContent"], root["safetySettings"], generation["speechConfig"]) != nil || len(array(generation["responseModalities"])) > 0 {
			return unsupported("Gemini request options")
		}
	}
	_ = to
	return nil
}

func parseRequest(p Protocol, root object) (request, error) {
	req := request{temperature: root["temperature"], topP: root["top_p"]}
	var input any
	switch p {
	case OpenAIChat:
		input = root["messages"]
		req.max = first(root["max_completion_tokens"], root["max_tokens"])
		req.stops = root["stop"]
		req.format = chatFormat(obj(root["response_format"]))
	case OpenAIResponses:
		input = root["input"]
		if instructions := text(root["instructions"]); instructions != "" {
			req.messages = append(req.messages, message{"system", []part{{kind: "text", value: instructions}}})
		}
		req.max = root["max_output_tokens"]
		req.format = obj(root["text"])["format"]
		if obj(req.format)["type"] == "text" {
			req.format = nil
		}
	case AnthropicMessages:
		input = root["messages"]
		if system := root["system"]; system != nil {
			parts, err := parseParts(p, system)
			if err != nil {
				return req, err
			}
			req.messages = append(req.messages, message{"system", parts})
		}
		req.max = root["max_tokens"]
		req.stops = root["stop_sequences"]
		if f := obj(obj(root["output_config"])["format"]); f != nil {
			req.format = object{"type": "json_schema", "name": "response", "schema": f["schema"]}
		}
	case Gemini:
		input = root["contents"]
		if system := obj(root["systemInstruction"]); system != nil {
			parts, err := parseParts(p, system["parts"])
			if err != nil {
				return req, err
			}
			req.messages = append(req.messages, message{"system", parts})
		}
		gen := obj(root["generationConfig"])
		req.temperature, req.topP, req.max, req.stops = gen["temperature"], gen["topP"], gen["maxOutputTokens"], gen["stopSequences"]
		if schema := first(gen["responseJsonSchema"], gen["responseSchema"]); schema != nil {
			req.format = object{"type": "json_schema", "name": "response", "schema": schema}
		} else if gen["responseMimeType"] == "application/json" {
			req.format = object{"type": "json_object"}
		}
	}
	if s, ok := input.(string); ok && p == OpenAIResponses {
		input = []any{object{"role": "user", "content": s}}
	}
	if _, ok := input.([]any); !ok {
		return req, invalid("request requires a conversation or input string")
	}
	calls := map[string]string{}
	pending := map[string][]string{}
	callCount := 0
	for _, entry := range array(input) {
		raw := obj(entry)
		if raw == nil {
			return req, invalid("conversation item must be an object")
		}
		if p == AnthropicMessages && raw["role"] == "assistant" {
			if content, ok := raw["content"].([]any); ok {
				// Signed Anthropic thinking is provider-specific. Keep the visible
				// conversation and tool calls when converting to another protocol.
				filtered := make([]any, 0, len(content))
				for _, block := range content {
					switch text(obj(block)["type"]) {
					case "thinking", "redacted_thinking":
					default:
						filtered = append(filtered, block)
					}
				}
				if len(filtered) < len(content) {
					if len(filtered) == 0 {
						continue
					}
					raw = object{"role": "assistant", "content": filtered}
				}
			}
		}
		msg, err := parseMessage(p, raw)
		if err != nil {
			return req, err
		}
		for i := range msg.parts {
			block := &msg.parts[i]
			switch block.kind {
			case "call":
				if block.name == "" {
					return req, invalid("tool call requires a name")
				}
				if block.id == "" {
					if p != Gemini {
						return req, invalid("tool call requires an ID")
					}
					block.id = fmt.Sprintf("call_%d", callCount)
				}
				callCount++
				calls[block.id] = block.name
				pending[block.name] = append(pending[block.name], block.id)
			case "result":
				if block.name == "" {
					block.name = calls[block.id]
				}
				if block.id == "" && len(pending[block.name]) > 0 {
					block.id = pending[block.name][0]
				}
				queue := pending[block.name]
				for i, id := range queue {
					if id == block.id {
						pending[block.name] = append(queue[:i], queue[i+1:]...)
						break
					}
				}
			}
		}
		req.messages = append(req.messages, msg)
	}
	var err error
	req.tools, req.choice, err = parseTools(p, root)
	return req, err
}

func parseMessage(p Protocol, raw object) (message, error) {
	msg := message{role: text(raw["role"])}
	switch p {
	case OpenAIChat:
		if msg.role == "tool" {
			msg.role = "user"
			msg.parts = []part{{kind: "result", id: text(raw["tool_call_id"]), value: asString(raw["content"])}}
			return msg, nil
		}
	case OpenAIResponses:
		switch text(raw["type"]) {
		case "function_call":
			return message{"assistant", []part{{kind: "call", id: text(raw["call_id"]), name: text(raw["name"]), value: asString(raw["arguments"])}}}, nil
		case "function_call_output":
			return message{"user", []part{{kind: "result", id: text(raw["call_id"]), value: asString(raw["output"])}}}, nil
		case "", "message":
		default:
			return msg, unsupported("Responses input item " + text(raw["type"]))
		}
	case Gemini:
		if msg.role == "model" {
			msg.role = "assistant"
		}
		if msg.role == "" {
			msg.role = "user"
		}
	}
	if msg.role != "user" && msg.role != "assistant" && msg.role != "system" && msg.role != "developer" {
		return msg, invalid("invalid conversation role")
	}
	content := raw["content"]
	if p == Gemini {
		content = raw["parts"]
	}
	parts, err := parseParts(p, content)
	if err != nil {
		return msg, err
	}
	if p == OpenAIChat {
		for _, entry := range array(raw["tool_calls"]) {
			tc := obj(entry)
			f := obj(tc["function"])
			if tc["type"] != "function" || f == nil {
				return msg, unsupported("non-function tool call")
			}
			parts = append(parts, part{kind: "call", id: text(tc["id"]), name: text(f["name"]), value: asString(f["arguments"])})
		}
	}
	msg.parts = parts
	return msg, nil
}

func parseParts(p Protocol, value any) ([]part, error) {
	if value == nil {
		return nil, nil
	}
	if s, ok := value.(string); ok {
		return []part{{kind: "text", value: s}}, nil
	}
	inputs, ok := value.([]any)
	if !ok {
		return nil, invalid("message content must be text or an array")
	}
	parts := make([]part, 0, len(inputs))
	for _, entry := range inputs {
		raw := obj(entry)
		if raw == nil {
			return nil, invalid("content part must be an object")
		}
		if p == Gemini {
			switch {
			case raw["text"] != nil && !flag(raw["thought"]):
				parts = append(parts, part{kind: "text", value: text(raw["text"])})
			case raw["functionCall"] != nil:
				call := obj(raw["functionCall"])
				parts = append(parts, part{kind: "call", id: text(call["id"]), name: text(call["name"]), value: argsString(call["args"])})
			case raw["functionResponse"] != nil:
				result := obj(raw["functionResponse"])
				parts = append(parts, part{kind: "result", id: text(result["id"]), name: text(result["name"]), value: asString(result["response"])})
			case first(raw["inlineData"], raw["inline_data"]) != nil:
				data := obj(first(raw["inlineData"], raw["inline_data"]))
				mime := nonempty(text(data["mimeType"]), text(data["mime_type"]))
				parts = append(parts, part{kind: "image", value: "data:" + mime + ";base64," + text(data["data"])})
			case first(raw["fileData"], raw["file_data"]) != nil:
				data := obj(first(raw["fileData"], raw["file_data"]))
				parts = append(parts, part{kind: "image", value: nonempty(text(data["fileUri"]), text(data["file_uri"])), name: nonempty(text(data["mimeType"]), text(data["mime_type"]))})
			default:
				return nil, unsupported("Gemini content part")
			}
			continue
		}
		switch kind := text(raw["type"]); kind {
		case "text", "input_text", "output_text":
			parts = append(parts, part{kind: "text", value: text(raw["text"])})
		case "refusal":
			parts = append(parts, part{kind: "refusal", value: text(raw["refusal"])})
		case "image_url", "input_image":
			image := obj(raw["image_url"])
			uri := nonempty(text(raw["image_url"]), text(image["url"]))
			if uri == "" {
				return nil, unsupported("image file reference")
			}
			parts = append(parts, part{kind: "image", value: uri, name: text(first(image["detail"], raw["detail"]))})
		case "image":
			src := obj(raw["source"])
			uri := text(src["url"])
			if src["type"] == "base64" {
				uri = "data:" + text(src["media_type"]) + ";base64," + text(src["data"])
			}
			if uri == "" {
				return nil, unsupported("image source")
			}
			parts = append(parts, part{kind: "image", value: uri})
		case "tool_use":
			parts = append(parts, part{kind: "call", id: text(raw["id"]), name: text(raw["name"]), value: argsString(raw["input"])})
		case "tool_result":
			parts = append(parts, part{kind: "result", id: text(raw["tool_use_id"]), value: asString(raw["content"]), native: raw})
		default:
			return nil, unsupported("content type " + kind)
		}
	}
	return parts, nil
}

func asString(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	data, _ := json.Marshal(value)
	return string(data)
}

func argsString(value any) string {
	if value == nil {
		return "{}"
	}
	return asString(value)
}

func chatFormat(format object) any {
	switch format["type"] {
	case "json_object":
		return format
	case "json_schema":
		result := object{"type": "json_schema"}
		for k, v := range obj(format["json_schema"]) {
			result[k] = v
		}
		return result
	}
	return nil
}

func imagePart(to Protocol, block part) (object, error) {
	switch to {
	case OpenAIChat:
		image := object{"url": block.value}
		if block.name == "high" || block.name == "low" || block.name == "auto" {
			image["detail"] = block.name
		}
		return object{"type": "image_url", "image_url": image}, nil
	case OpenAIResponses:
		detail := "auto"
		if block.name == "high" || block.name == "low" {
			detail = block.name
		}
		return object{"type": "input_image", "image_url": block.value, "detail": detail}, nil
	}
	if strings.HasPrefix(block.value, "data:") {
		header, data, ok := strings.Cut(strings.TrimPrefix(block.value, "data:"), ",")
		mime, base64 := strings.CutSuffix(header, ";base64")
		if !ok || !base64 || !strings.HasPrefix(mime, "image/") || data == "" {
			return nil, invalid("invalid image data URL")
		}
		if to == AnthropicMessages {
			return object{"type": "image", "source": object{"type": "base64", "media_type": mime, "data": data}}, nil
		}
		return object{"inlineData": object{"mimeType": mime, "data": data}}, nil
	}
	uri, err := url.Parse(block.value)
	if err != nil || uri.Host == "" || (uri.Scheme != "https" && uri.Scheme != "http" && uri.Scheme != "gs") {
		return nil, unsupported("image URL")
	}
	if to == AnthropicMessages {
		if uri.Scheme == "gs" {
			return nil, unsupported("Google Storage image URL")
		}
		return object{"type": "image", "source": object{"type": "url", "url": block.value}}, nil
	}
	file := object{"fileUri": block.value}
	if strings.HasPrefix(block.name, "image/") {
		file["mimeType"] = block.name
	}
	return object{"fileData": file}, nil
}
