package gateway

import (
	"encoding/json"

	"aigateway/internal/protocol"
)

// Apply gateway guidance to the upstream protocol's instruction channel after
// converting the already-redacted request. Never substitute it for user content.
func injectSecretPrompt(p protocol.Protocol, body []byte, prompt string) ([]byte, error) {
	root, err := secretObject(body)
	if err != nil || prompt == "" {
		return nil, errSecretPayload
	}
	prepend := func(key string) bool {
		switch v := root[key].(type) {
		case nil:
			root[key] = prompt
		case string:
			root[key] = prompt + "\n\n" + v
		default:
			return false
		}
		return true
	}
	switch p {
	case protocol.OpenAIChat:
		messages, ok := root["messages"].([]any)
		if !ok {
			return nil, errSecretPayload
		}
		root["messages"] = append([]any{map[string]any{"role": "system", "content": prompt}}, messages...)
	case protocol.OpenAIResponses:
		if !prepend("instructions") {
			return nil, errSecretPayload
		}
	case protocol.AnthropicMessages:
		if blocks, ok := root["system"].([]any); ok {
			root["system"] = append([]any{map[string]any{"type": "text", "text": prompt}}, blocks...)
		} else if !prepend("system") {
			return nil, errSecretPayload
		}
	case protocol.Gemini:
		value := root["systemInstruction"]
		if alias := root["system_instruction"]; alias != nil {
			if value != nil {
				return nil, errSecretPayload
			}
			value = alias
			delete(root, "system_instruction")
		}
		system := map[string]any{}
		var parts []any
		if value != nil {
			var ok bool
			system, ok = value.(map[string]any)
			if !ok {
				return nil, errSecretPayload
			}
			if system["parts"] != nil {
				if parts, ok = system["parts"].([]any); !ok {
					return nil, errSecretPayload
				}
			}
		}
		system["parts"] = append([]any{map[string]any{"text": prompt}}, parts...)
		root["systemInstruction"] = system
	default:
		return nil, errSecretPayload
	}
	encoded, err := json.Marshal(root)
	if err != nil || len(encoded) > maxRequest {
		return nil, errSecretPayload
	}
	return encoded, nil
}
