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
		{Gemini, []string{"disabled", "minimal", "low", "medium", "high", "xhigh", "max"}, []string{"disabled", "minimal", "low", "medium", "high", "xhigh"}},
	}
}

func openAIReasoningLevels() []string {
	return []string{"disabled", "minimal", "low", "medium", "high", "xhigh", "max"}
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
				if !slices.Contains(source.SourceLevels, level) || !slices.Contains(target.TargetLevels, mapped) {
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
				levels[level] = defaultReasoningLevel(target.ID, level)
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
	if mapped := m[from][to][level]; mapped != "" {
		return mapped
	}
	return defaultReasoningLevel(to, level)
}
