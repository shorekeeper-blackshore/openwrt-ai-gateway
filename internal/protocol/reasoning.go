package protocol

import (
	"encoding/json"
	"strconv"
	"strings"
)

// reasoningConfig is the common, loss-aware representation of provider reasoning
// controls. An absent mode is distinct from an explicit disabled mode.
type reasoningConfig struct {
	mode   string // named effort, disabled, or adaptive
	budget int64  // explicit positive token budget
	auto   bool   // explicit Gemini automatic budget
}

func parseReasoning(p Protocol, root object) (reasoningConfig, error) {
	var cfg reasoningConfig
	switch p {
	case OpenAIChat, OpenAIResponses:
		v := root["reasoning_effort"]
		if p == OpenAIResponses {
			if r := root["reasoning"]; r != nil {
				if obj(r) == nil {
					return cfg, invalid("reasoning must be an object")
				}
				v = first(obj(r)["effort"], v)
			}
		}
		if v == nil {
			return cfg, nil
		}
		s, ok := v.(string)
		if !ok {
			return cfg, invalid("reasoning_effort must be a string")
		}
		cfg.mode = strings.ToLower(s)
		if !oneOf(cfg.mode, "none", "minimal", "low", "medium", "high", "xhigh", "max") {
			return cfg, invalid("invalid reasoning_effort")
		}
		if cfg.mode == "none" {
			cfg.mode = "disabled"
		}
	case AnthropicMessages:
		if v, present := root["thinking"]; present {
			thinking := obj(v)
			if thinking == nil {
				return cfg, invalid("thinking must be an object")
			}
			mode := text(thinking["type"])
			if _, hasBudget := thinking["budget_tokens"]; hasBudget && mode != "enabled" {
				return cfg, invalid("thinking.budget_tokens requires thinking.type enabled")
			}
			switch mode {
			case "adaptive":
				cfg.mode = "high"
			case "disabled":
				cfg.mode = "disabled"
			case "enabled":
				rawBudget := thinking["budget_tokens"]
				budget, ok := exactPositiveInt(rawBudget)
				effort := text(obj(root["output_config"])["effort"])
				// Some clients send enabled with an effort and no usable budget.
				if (rawBudget == nil || (ok && budget == 0)) && oneOf(effort, "minimal", "low", "medium", "high", "xhigh", "max") {
					break
				}
				if !ok || budget == 0 {
					return cfg, invalid("thinking.budget_tokens must be a positive integer")
				}
				if budget < 1024 {
					return cfg, invalid("thinking.budget_tokens must be at least 1024")
				}
				if v, present := root["max_tokens"]; present {
					maximum, ok := exactPositiveInt(v)
					if !ok || maximum == 0 {
						return cfg, invalid("max_tokens must be a positive integer")
					}
					if budget >= maximum {
						return cfg, invalid("thinking.budget_tokens must be less than max_tokens")
					}
				}
				cfg.budget = budget
			default:
				return cfg, invalid("thinking.type must be enabled, adaptive, or disabled")
			}
		}
		if v, present := root["output_config"]; present {
			output := obj(v)
			if output == nil {
				return cfg, invalid("output_config must be an object")
			}
			if v, present := output["effort"]; present {
				effort := text(v)
				if !oneOf(effort, "minimal", "low", "medium", "high", "xhigh", "max") {
					return cfg, invalid("output_config.effort must be minimal, low, medium, high, xhigh, or max")
				}
				// An explicit budget takes precedence when a client sends both forms.
				if cfg.budget == 0 {
					cfg.mode = effort
				}
			}
		}
	case Gemini:
		gen := obj(root["generationConfig"])
		v, present := gen["thinkingConfig"]
		if !present {
			return cfg, nil
		}
		think := obj(v)
		if think == nil {
			return cfg, invalid("thinkingConfig must be an object")
		}
		if v, present := think["includeThoughts"]; present {
			if _, ok := v.(bool); !ok {
				return cfg, invalid("thinkingConfig.includeThoughts must be a boolean")
			}
		}
		if v, present := think["thinkingLevel"]; present {
			level := strings.ToLower(text(v))
			if !oneOf(level, "minimal", "low", "medium", "high", "xhigh", "max") {
				return cfg, invalid("invalid thinkingConfig.thinkingLevel")
			}
			cfg.mode = level
		}
		if v, present := think["thinkingBudget"]; present {
			budget, ok := exactInt(v)
			if !ok || budget < -1 {
				return cfg, invalid("thinkingConfig.thinkingBudget must be an integer greater than or equal to -1")
			}
			if cfg.mode != "" {
				return cfg, invalid("thinkingLevel and thinkingBudget cannot be combined")
			}
			switch budget {
			case -1:
				cfg.auto = true
			case 0:
				cfg.mode = "disabled"
			default:
				cfg.budget = budget
			}
		}
	default:
		return cfg, invalid("unknown source protocol")
	}
	return cfg, nil
}

// reasoningLogValue reports what the payload requests without validating or changing
// native requests. Only recognized levels and numeric budgets are logged.
func reasoningLogValue(p Protocol, root object) string {
	var effort, budget any
	switch p {
	case OpenAIChat:
		// Chat-compatible providers also expose native reasoning objects and switches.
		reasoning, thinking := obj(root["reasoning"]), obj(root["thinking"])
		effort = first(root["reasoning_effort"], reasoning["effort"], thinking["type"])
		budget = first(reasoning["max_tokens"], thinking["budget_tokens"], root["thinking_budget"])
		if enabled, ok := first(reasoning["enabled"], root["enable_thinking"]).(bool); ok && effort == nil {
			effort = "enabled"
			if !enabled {
				effort = "disabled"
			}
		}
	case OpenAIResponses:
		effort = first(obj(root["reasoning"])["effort"], root["reasoning_effort"])
	case AnthropicMessages:
		thinking := obj(root["thinking"])
		effort = first(obj(root["output_config"])["effort"], thinking["type"])
		budget = thinking["budget_tokens"]
	case Gemini:
		generation := obj(first(root["generationConfig"], root["generation_config"]))
		thinking := obj(first(generation["thinkingConfig"], generation["thinking_config"]))
		effort = first(thinking["thinkingLevel"], thinking["thinking_level"])
		budget = first(thinking["thinkingBudget"], thinking["thinking_budget"])
	}
	level := text(effort)
	if budget != nil && (effort == nil || level == "enabled") {
		if n, ok := exactPositiveInt(budget); ok {
			if n == 0 && p == Gemini {
				return "disabled"
			}
			return strconv.FormatInt(n, 10) + " tokens"
		}
		if n, ok := exactInt(budget); p == Gemini && ok && n == -1 {
			return "auto"
		}
		return "unknown"
	}
	if effort == nil {
		return "unspecified"
	}
	switch strings.ToLower(level) {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max", "adaptive", "enabled", "disabled":
		return level
	default:
		return "unknown"
	}
}

func mergeReasoning(root, reasoning object, p Protocol) {
	for key, value := range reasoning {
		if key == "generationConfig" && p == Gemini {
			generation := obj(root[key])
			if generation == nil {
				generation = object{}
			}
			generation["thinkingConfig"] = obj(obj(value)["thinkingConfig"])
			root[key] = generation
		} else if key == "output_config" && p == AnthropicMessages && obj(root[key]) != nil {
			for k, v := range obj(value) {
				obj(root[key])[k] = v
			}
		} else {
			root[key] = value
		}
	}
}

func encodeReasoning(p Protocol, cfg reasoningConfig, req request) (object, error) {
	out := object{}
	if cfg.mode == "" && cfg.budget == 0 {
		return out, nil
	}
	switch p {
	case OpenAIChat, OpenAIResponses:
		if cfg.budget != 0 {
			return nil, unsupported("token-budget reasoning for OpenAI")
		}
		mode := cfg.mode
		if mode == "disabled" {
			mode = "none"
		}
		if mode != "" {
			if p == OpenAIResponses {
				out["reasoning"] = object{"effort": mode}
			} else {
				out["reasoning_effort"] = mode
			}
		}
	case AnthropicMessages:
		if cfg.budget > 0 {
			if cfg.budget < 1024 {
				return nil, invalid("thinking budget must be at least 1024 for Anthropic")
			}
			maximum, ok := exactPositiveInt(req.max)
			if !ok || maximum == 0 {
				return nil, invalid("max_tokens must be a positive integer")
			}
			if cfg.budget >= maximum {
				return nil, invalid("thinking budget must be less than max_tokens")
			}
			out["thinking"] = object{"type": "enabled", "budget_tokens": cfg.budget}
		} else if cfg.mode == "disabled" {
			out["thinking"] = object{"type": "disabled"}
		} else if cfg.mode == "adaptive" {
			out["thinking"] = object{"type": "adaptive"}
		} else {
			mode := cfg.mode
			if mode != "" {
				out["thinking"] = object{"type": "adaptive"}
				out["output_config"] = object{"effort": mode}
			}
		}
	case Gemini:
		thinking := object{}
		if cfg.budget > 0 {
			thinking["thinkingBudget"] = cfg.budget
		} else if cfg.mode == "disabled" {
			thinking["thinkingBudget"] = int64(0)
		} else {
			mode := cfg.mode
			if mode != "" {
				thinking["thinkingLevel"] = strings.ToUpper(mode)
			}
		}
		out["generationConfig"] = object{"thinkingConfig": thinking}
	}
	return out, nil
}

func oneOf(value string, choices ...string) bool {
	for _, choice := range choices {
		if value == choice {
			return true
		}
	}
	return false
}

func exactPositiveInt(value any) (int64, bool) {
	n, ok := exactInt(value)
	return n, ok && n >= 0
}

func exactInt(value any) (int64, bool) {
	switch n := value.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case json.Number:
		parsed, err := n.Int64()
		return parsed, err == nil
	}
	return 0, false
}
