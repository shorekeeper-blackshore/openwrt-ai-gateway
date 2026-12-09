package protocol

import (
	"encoding/json"
	"strconv"
	"strings"
)

// reasoningConfig is the common, loss-aware representation of provider reasoning
// controls. An absent mode is distinct from an explicit disabled mode.
type reasoningConfig struct {
	mode   string // named effort or disabled
	budget int64  // explicit token budget; zero means unspecified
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
		thinking := obj(root["thinking"])
		switch text(thinking["type"]) {
		case "", "adaptive":
			if thinking != nil {
				cfg.mode = "high"
			}
		case "disabled":
			cfg.mode = "disabled"
		case "enabled":
			budget, ok := exactPositiveInt(thinking["budget_tokens"])
			if !ok {
				return cfg, invalid("thinking.budget_tokens must be a positive integer")
			}
			cfg.budget = budget
			if cfg.budget <= 0 {
				return cfg, invalid("thinking.budget_tokens must be a positive integer")
			}
			if cfg.budget < 1024 {
				return cfg, invalid("thinking.budget_tokens must be at least 1024")
			}
			if maximum := number(root["max_tokens"]); maximum > 0 && cfg.budget >= maximum {
				return cfg, invalid("thinking.budget_tokens must be less than max_tokens")
			}
		default:
			return cfg, invalid("thinking.type must be enabled or disabled")
		}
		if effort := text(obj(root["output_config"])["effort"]); effort != "" {
			if !oneOf(effort, "low", "medium", "high", "xhigh", "max") {
				return cfg, invalid("output_config.effort must be low, medium, high, xhigh, or max")
			}
			if cfg.budget > 0 {
				return cfg, invalid("thinking budget and output effort cannot be combined")
			}
			cfg.mode = effort
		}
	case Gemini:
		gen := obj(root["generationConfig"])
		think := obj(gen["thinkingConfig"])
		if think == nil {
			return cfg, nil
		}
		if v, present := think["includeThoughts"]; present {
			if _, ok := v.(bool); !ok {
				return cfg, invalid("thinkingConfig.includeThoughts must be a boolean")
			}
		}
		if level := strings.ToLower(text(think["thinkingLevel"])); level != "" {
			if !oneOf(level, "minimal", "low", "medium", "high", "xhigh", "max") {
				return cfg, invalid("invalid thinkingConfig.thinkingLevel")
			}
			cfg.mode = level
		}
		if v, present := think["thinkingBudget"]; present {
			budget, ok := exactPositiveInt(v)
			if !ok {
				return cfg, invalid("thinkingConfig.thinkingBudget must be a non-negative integer")
			}
			if budget == 0 {
				cfg.mode = "disabled"
			} else {
				if cfg.mode != "" {
					return cfg, invalid("thinkingLevel and thinkingBudget cannot be combined")
				}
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
		if p == Gemini && number(budget) == -1 {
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
			max := number(req.max)
			if max > 0 && cfg.budget >= max {
				return nil, invalid("thinking budget must be less than max_tokens")
			}
			out["thinking"] = object{"type": "enabled", "budget_tokens": cfg.budget}
		} else if cfg.mode == "disabled" {
			out["thinking"] = object{"type": "disabled"}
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
	switch n := value.(type) {
	case int:
		return int64(n), n >= 0
	case int64:
		return n, n >= 0
	case float64:
		return int64(n), n >= 0 && float64(int64(n)) == n
	case json.Number:
		parsed, err := n.Int64()
		return parsed, err == nil && parsed >= 0
	}
	return 0, false
}
