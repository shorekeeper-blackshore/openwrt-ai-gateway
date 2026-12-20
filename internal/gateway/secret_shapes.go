package gateway

import (
	"encoding/json"

	"aigateway/internal/protocol"
)

func pureSecretRequest(p protocol.Protocol, root map[string]any) bool {
	// Disallow modes that fetch upstream-side inputs or invoke tools outside the text path.
	for _, key := range []string{"tools", "functions", "tool_choice", "function_call", "toolConfig", "previous_response_id", "conversation", "prompt", "background", "prediction", "audio", "modalities", "mcp_servers", "context_management", "container", "cachedContent", "cached_content"} {
		if v, ok := root[key]; ok && v != nil && v != false {
			return false
		}
	}
	if p == protocol.Gemini && secretMap(root["generationConfig"])["responseModalities"] != nil {
		return false
	}
	content := func(v any, types ...string) bool {
		if _, ok := v.(string); ok {
			return true
		}
		a, ok := v.([]any)
		if !ok {
			return false
		}
		for _, b := range a {
			o := secretMap(b)
			if _, ok := o["text"].(string); !ok {
				return false
			}
			allowed := false
			for _, t := range types {
				if o["type"] == t {
					allowed = true
				}
			}
			if len(types) > 0 && !allowed {
				return false
			}
			if len(types) == 0 && len(o) != 1 {
				return false
			}
		}
		return true
	}
	messages := func(v any, types ...string) bool {
		a, ok := v.([]any)
		if !ok {
			return false
		}
		for _, b := range a {
			o := secretMap(b)
			if o["role"] == "tool" || o["role"] == "function" || o["tool_calls"] != nil || o["function_call"] != nil {
				return false
			}
			if p == protocol.OpenAIResponses && o["type"] != nil && o["type"] != "message" {
				return false
			}
			if !content(o["content"], types...) {
				return false
			}
		}
		return true
	}
	switch p {
	case protocol.OpenAIChat:
		return messages(root["messages"], "text")
	case protocol.OpenAIResponses:
		if _, ok := root["input"].(string); ok {
			return true
		}
		return messages(root["input"], "input_text", "output_text")
	case protocol.AnthropicMessages:
		return (root["system"] == nil || content(root["system"], "text")) && messages(root["messages"], "text")
	case protocol.Gemini:
		if v := root["systemInstruction"]; v != nil {
			if !content(secretMap(v)["parts"]) {
				return false
			}
		}
		a, ok := root["contents"].([]any)
		if !ok {
			return false
		}
		for _, v := range a {
			if !content(secretMap(v)["parts"]) {
				return false
			}
		}
		return true
	}
	return false
}

func restoreSecretResponse(p protocol.Protocol, body []byte, restore func(string) string) ([]byte, error) {
	root, e := secretObject(body)
	if e != nil {
		return nil, e
	}
	changed := false
	field := func(o map[string]any, k string) {
		if v, ok := o[k].(string); ok {
			if r := restore(v); r != v {
				o[k] = r
				changed = true
			}
		}
	}
	parts := func(v any, typ string) {
		for _, b := range secretArray(v) {
			m := secretMap(b)
			if (typ == "" && m["thought"] != true) || m["type"] == typ {
				field(m, "text")
			}
		}
	}
	switch p {
	case protocol.OpenAIChat:
		for _, v := range secretArray(root["choices"]) {
			m := secretMap(secretMap(v)["message"])
			field(m, "content")
			parts(m["content"], "text")
		}
	case protocol.OpenAIResponses:
		field(root, "output_text")
		for _, v := range secretArray(root["output"]) {
			m := secretMap(v)
			if m["type"] == "message" {
				parts(m["content"], "output_text")
			}
		}
	case protocol.AnthropicMessages:
		parts(root["content"], "text")
	case protocol.Gemini:
		for _, v := range secretArray(root["candidates"]) {
			parts(secretMap(secretMap(v)["content"])["parts"], "")
		}
	}
	if !changed {
		return body, nil
	}
	return json.Marshal(root)
}
