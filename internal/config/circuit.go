package config

import "errors"

type CircuitBreakerPolicy struct {
	FailureThreshold int      `json:"failure_threshold"`
	CooldownSeconds  int      `json:"cooldown_seconds"`
	FallbackModels   []string `json:"fallback_models"`
}

func DefaultCircuitBreakerPolicy() CircuitBreakerPolicy {
	return CircuitBreakerPolicy{3, 60, []string{}}
}

func (p CircuitBreakerPolicy) Validate() error {
	if p.FailureThreshold < 1 || p.FailureThreshold > 100 || p.CooldownSeconds < 1 || p.CooldownSeconds > 86400 {
		return errors.New("熔断失败次数须为 1–100，熔断时长须为 1–86400 秒")
	}
	if len(p.FallbackModels) > 256 {
		return errors.New("备选模型数量超过上限")
	}
	seen := make(map[string]bool, len(p.FallbackModels))
	for _, id := range p.FallbackModels {
		if !idPattern.MatchString(id) || seen[id] {
			return errors.New("无效或重复的备选模型 ID")
		}
		seen[id] = true
	}
	return nil
}
