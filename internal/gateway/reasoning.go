package gateway

import (
	"encoding/json"
	"fmt"
	"strings"

	"aigateway/internal/protocol"
)

func applyReasoningDefault(body []byte, target protocol.Protocol, model, effort string) ([]byte, error) {
	if effort == "" {
		return body, nil
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, err
	}
	if root == nil {
		return nil, fmt.Errorf("invalid request object")
	}
	switch target {
	case protocol.OpenAIChat:
		if hasReasoningField(root, "reasoning_effort", "reasoning") {
			return body, nil
		}
		root["reasoning_effort"], _ = json.Marshal(effort)
	case protocol.OpenAIResponses:
		options, err := reasoningObject(root["reasoning"])
		if err != nil {
			return nil, err
		}
		if hasReasoningField(options, "effort") {
			return body, nil
		}
		options["effort"], _ = json.Marshal(effort)
		root["reasoning"], _ = json.Marshal(options)
	case protocol.AnthropicMessages:
		if hasReasoningField(root, "thinking") {
			return body, nil
		}
		options, err := reasoningObject(root["output_config"])
		if err != nil {
			return nil, err
		}
		if hasReasoningField(options, "effort") {
			return body, nil
		}
		switch effort {
		case "low", "medium", "high":
		default:
			return nil, fmt.Errorf("Anthropic 支持低、中、高三级默认思考")
		}
		options["effort"], _ = json.Marshal(effort)
		root["output_config"], _ = json.Marshal(options)
		root["thinking"] = json.RawMessage(`{"type":"adaptive"}`)
	case protocol.Gemini:
		options, err := reasoningObject(root["generationConfig"])
		if err != nil {
			return nil, err
		}
		thinking, err := reasoningObject(options["thinkingConfig"])
		if err != nil {
			return nil, err
		}
		if hasReasoningField(thinking, "thinkingLevel", "thinkingBudget", "thinking_level", "thinking_budget") {
			return body, nil
		}
		switch effort {
		case "minimal", "low", "medium", "high":
		default:
			return nil, fmt.Errorf("Gemini 默认思考等级须为极低、低、中或高")
		}
		model = strings.ToLower(strings.TrimPrefix(model, "models/"))
		if strings.HasPrefix(model, "gemini-2.5-") {
			budget := map[string]int{"minimal": 512, "low": 1024, "medium": 4096, "high": 16384}[effort]
			if effort == "minimal" && strings.HasPrefix(model, "gemini-2.5-flash") && !strings.HasPrefix(model, "gemini-2.5-flash-lite") {
				budget = 0
			}
			thinking["thinkingBudget"], _ = json.Marshal(budget)
		} else {
			if strings.HasPrefix(model, "gemini-3-pro") && (effort == "minimal" || effort == "medium") {
				return nil, fmt.Errorf("此 Gemini 3 Pro 模型支持低、高思考等级")
			}
			thinking["thinkingLevel"], _ = json.Marshal(strings.ToUpper(effort))
		}
		options["thinkingConfig"], _ = json.Marshal(thinking)
		root["generationConfig"], _ = json.Marshal(options)
	}
	return json.Marshal(root)
}

func reasoningObject(data json.RawMessage) (map[string]json.RawMessage, error) {
	var entries map[string]json.RawMessage
	if len(data) > 0 {
		if err := json.Unmarshal(data, &entries); err != nil {
			return nil, fmt.Errorf("invalid reasoning options")
		}
	}
	if entries == nil {
		entries = make(map[string]json.RawMessage)
	}
	return entries, nil
}

func hasReasoningField(options map[string]json.RawMessage, names ...string) bool {
	for _, name := range names {
		if value := options[name]; len(value) > 0 && string(value) != "null" {
			return true
		}
	}
	return false
}
