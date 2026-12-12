package protocol

import (
	"fmt"
	"maps"
	"slices"
)

// ReasoningMappings stores overrides as source protocol → target protocol → source level → target level.
// Missing cells use the built-in conversion rules.
type ReasoningMappings map[Protocol]map[Protocol]map[string]string

type ReasoningLevels struct {
	ID           Protocol `json:"id"`
	SourceLevels []string `json:"source_levels"`
	TargetLevels []string `json:"target_levels"`
}

func ReasoningLevelOptions() []ReasoningLevels {
	return []ReasoningLevels{
		{OpenAIChat, openAIReasoningLevels(), openAIReasoningLevels()},
		{OpenAIResponses, openAIReasoningLevels(), openAIReasoningLevels()},
		{AnthropicMessages, []string{"disabled", "low", "medium", "high", "xhigh", "max"}, []string{"disabled", "low", "medium", "high", "xhigh", "max"}},
		{Gemini, geminiReasoningLevels(), geminiReasoningLevels()},
	}
}

func openAIReasoningLevels() []string {
	return []string{"disabled", "minimal", "low", "medium", "high", "xhigh", "max"}
}

func geminiReasoningLevels() []string {
	return []string{"disabled", "minimal", "low", "medium", "high", "xhigh"}
}

// MigrateLegacyGeminiMax folds old Gemini source MAX rules into XHIGH.
// An explicit XHIGH rule takes precedence when both were saved.
func (m ReasoningMappings) MigrateLegacyGeminiMax() {
	for _, levels := range m[Gemini] {
		if legacy, ok := levels["max"]; ok {
			if _, exists := levels["xhigh"]; !exists {
				levels["xhigh"] = legacy
			}
			delete(levels, "max")
		}
		for source, mapped := range levels {
			if mapped == "max" {
				levels[source] = "xhigh"
			}
		}
	}
}

func (m ReasoningMappings) Validate() error {
	options := make(map[Protocol]ReasoningLevels)
	for _, option := range ReasoningLevelOptions() {
		options[option.ID] = option
	}
	for from, targets := range m {
		source, ok := options[from]
		if !ok {
			return fmt.Errorf("无效的思考等级入口协议 %q", from)
		}
		for to, levels := range targets {
			target, ok := options[to]
			if !ok || from == to {
				return fmt.Errorf("无效的思考等级映射方向 %q → %q", from, to)
			}
			for level, mapped := range levels {
				if !slices.Contains(source.SourceLevels, level) || !slices.Contains(target.TargetLevels, mapped) || (from == Gemini && mapped == "max") {
					return fmt.Errorf("无效的思考等级映射 %s %q → %s %q", from, level, to, mapped)
				}
			}
		}
	}
	return nil
}

func (m ReasoningMappings) Clone() ReasoningMappings {
	if m == nil {
		return nil
	}
	out := make(ReasoningMappings, len(m))
	for from, targets := range m {
		out[from] = make(map[Protocol]map[string]string, len(targets))
		for to, levels := range targets {
			out[from][to] = maps.Clone(levels)
		}
	}
	return out
}

func normalizeSourceReasoningLevel(from Protocol, level string) string {
	switch {
	case from == AnthropicMessages && level == "minimal":
		return "low"
	case from == Gemini && level == "max":
		return "xhigh"
	default:
		return level
	}
}

func defaultReasoningLevel(to Protocol, level string) string {
	switch level {
	case "max":
		if to == Gemini {
			return "xhigh"
		}
	case "minimal":
		if to == AnthropicMessages {
			return "low"
		}
	}
	return level
}

func DefaultReasoningMappings() ReasoningMappings {
	defaults := make(ReasoningMappings)
	options := ReasoningLevelOptions()
	for _, source := range options {
		defaults[source.ID] = make(map[Protocol]map[string]string)
		for _, target := range options {
			if source.ID == target.ID {
				continue
			}
			levels := make(map[string]string)
			for _, level := range source.SourceLevels {
				levels[level] = defaultReasoningLevel(target.ID, normalizeSourceReasoningLevel(source.ID, level))
			}
			defaults[source.ID][target.ID] = levels
		}
	}
	return defaults
}

func (m ReasoningMappings) resolve(from, to Protocol, level string) string {
	if level == "" {
		return ""
	}
	level = normalizeSourceReasoningLevel(from, level)
	if mapped := m[from][to][level]; mapped != "" {
		if from == Gemini && mapped == "max" {
			mapped = "xhigh"
		}
		return defaultReasoningLevel(to, mapped)
	}
	return defaultReasoningLevel(to, level)
}
