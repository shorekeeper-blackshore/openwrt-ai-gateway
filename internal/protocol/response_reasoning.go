package protocol

import "strings"

// reportedReasoningLevel reads explicit response metadata. Thinking content,
// usage, token budgets and thinking modes cannot establish an effort level.
func reportedReasoningLevel(p Protocol, root object) string {
	switch p {
	case OpenAIChat:
		return namedReasoningLevel(root["reasoning_effort"], obj(root["reasoning"])["effort"])
	case OpenAIResponses:
		// Lifecycle events wrap the original Responses object in `response`.
		if response := obj(root["response"]); response != nil {
			root = response
		}
		return namedReasoningLevel(obj(root["reasoning"])["effort"], root["reasoning_effort"])
	case AnthropicMessages:
		// message_start wraps the original message, and later metadata can
		// appear in a message_delta. Never inspect thinking content blocks.
		return namedReasoningLevel(obj(obj(root["message"])["output_config"])["effort"],
			obj(obj(root["delta"])["output_config"])["effort"], obj(root["output_config"])["effort"])
	case Gemini:
		generation := obj(first(root["generationConfig"], root["generation_config"]))
		thinking := obj(first(generation["thinkingConfig"], generation["thinking_config"]))
		return namedReasoningLevel(thinking["thinkingLevel"], thinking["thinking_level"])
	}
	return ""
}

func namedReasoningLevel(values ...any) string {
	for _, value := range values {
		level := strings.ToLower(text(value))
		if oneOf(level, "none", "disabled", "minimal", "low", "medium", "high", "xhigh", "max") {
			return level
		}
	}
	return ""
}
