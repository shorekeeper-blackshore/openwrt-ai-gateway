package protocol

import (
	"fmt"
	"math"
	"slices"
)

// ReasoningBudgetPolicy controls numeric budget conversion for OpenAI targets
// and how Gemini's dynamic budget is translated across protocols.
type ReasoningBudgetPolicy struct {
	Enabled      bool                        `json:"enabled"`
	Bands        []ReasoningBudgetBand       `json:"bands"`
	RatioFloors  []ReasoningBudgetRatioFloor `json:"ratio_floors"`
	RatioMinBase string                      `json:"ratio_min_base"`
	AutoPolicy   string                      `json:"auto_policy"`
}

// ReasoningBudgetBand has an inclusive upper token limit. Zero ends the table.
type ReasoningBudgetBand struct {
	MaxTokens int    `json:"max_tokens"`
	Level     string `json:"level"`
}

type ReasoningBudgetRatioFloor struct {
	Ratio float64 `json:"ratio"`
	Level string  `json:"level"`
}

// ReasoningBudgetDiagnostic records the source budget and any resulting effort.
type ReasoningBudgetDiagnostic struct {
	Budget int64
	Ratio  *float64
	Mapped string
	Auto   bool
}

func ReasoningBudgetLevels() []string { return openAIReasoningLevels() }

func DefaultReasoningBudgetPolicy() ReasoningBudgetPolicy {
	return ReasoningBudgetPolicy{
		Enabled: true,
		Bands: []ReasoningBudgetBand{
			{1024, "minimal"}, {2048, "low"}, {8192, "medium"},
			{16384, "high"}, {32768, "xhigh"}, {0, "max"},
		},
		RatioFloors: []ReasoningBudgetRatioFloor{
			{.10, "low"}, {.25, "medium"}, {.50, "high"}, {.75, "xhigh"}, {.90, "max"},
		},
		RatioMinBase: "medium",
		AutoPolicy:   "native",
	}
}

func (p ReasoningBudgetPolicy) Clone() ReasoningBudgetPolicy {
	p.Bands = slices.Clone(p.Bands)
	p.RatioFloors = slices.Clone(p.RatioFloors)
	return p
}

func (p ReasoningBudgetPolicy) Validate() error {
	levels := ReasoningBudgetLevels()
	if len(p.Bands) == 0 || p.Bands[len(p.Bands)-1].MaxTokens != 0 {
		return fmt.Errorf("预算分段的最后一档上限必须为 0")
	}
	previousLimit := 0
	for i, band := range p.Bands {
		if i < len(p.Bands)-1 && band.MaxTokens <= previousLimit {
			return fmt.Errorf("预算分段第 %d 行的上限必须大于前一档，且大于 0", i+1)
		}
		if !slices.Contains(levels, band.Level) {
			return fmt.Errorf("预算分段第 %d 行的等级无效：%q", i+1, band.Level)
		}
		previousLimit = band.MaxTokens
	}
	previousRatio := 0.0
	for i, floor := range p.RatioFloors {
		if math.IsNaN(floor.Ratio) || floor.Ratio <= previousRatio || floor.Ratio >= 1 {
			return fmt.Errorf("比例下限第 %d 行必须严格递增，且大于 0、小于 1", i+1)
		}
		if !slices.Contains(levels, floor.Level) {
			return fmt.Errorf("比例下限第 %d 行的等级无效：%q", i+1, floor.Level)
		}
		previousRatio = floor.Ratio
	}
	if !slices.Contains(levels, p.RatioMinBase) {
		return fmt.Errorf("比例生效基准等级无效：%q", p.RatioMinBase)
	}
	if !oneOf(p.AutoPolicy, "native", "reject") && !slices.Contains(levels, p.AutoPolicy) {
		return fmt.Errorf("动态预算策略无效：%q", p.AutoPolicy)
	}
	return nil
}

func reasoningBudgetRatio(budget, maximum int64) *float64 {
	if maximum <= 0 {
		return nil
	}
	ratio := float64(budget) / float64(maximum)
	return &ratio
}

func (p ReasoningBudgetPolicy) infer(budget, maximum int64) (string, *float64) {
	var level string
	for _, band := range p.Bands {
		if band.MaxTokens == 0 || budget <= int64(band.MaxTokens) {
			level = band.Level
			break
		}
	}
	ratio := reasoningBudgetRatio(budget, maximum)
	levels := ReasoningBudgetLevels()
	rank := slices.Index(levels, level)
	if ratio == nil || rank < slices.Index(levels, p.RatioMinBase) {
		return level, ratio
	}
	for _, floor := range p.RatioFloors {
		if *ratio < floor.Ratio {
			break
		}
		if floorRank := slices.Index(levels, floor.Level); floorRank > rank {
			rank, level = floorRank, floor.Level
		}
	}
	return level, ratio
}

func translateReasoning(from, to Protocol, cfg reasoningConfig, maximum any, opts RequestOptions) (reasoningConfig, *ReasoningBudgetDiagnostic, error) {
	openAI := to == OpenAIChat || to == OpenAIResponses
	if !cfg.auto && cfg.budget == 0 {
		cfg.mode = opts.ReasoningMappings.resolve(from, to, cfg.mode)
		return cfg, nil, nil
	}
	maxTokens, _ := exactPositiveInt(maximum)
	if !cfg.auto && !openAI {
		return cfg, &ReasoningBudgetDiagnostic{Budget: cfg.budget, Ratio: reasoningBudgetRatio(cfg.budget, maxTokens)}, nil
	}
	policy := opts.ReasoningBudget
	if policy == nil {
		defaults := DefaultReasoningBudgetPolicy()
		policy = &defaults
	}
	if openAI && !policy.Enabled {
		return cfg, nil, &APIError{Status: 400, Code: "unsupported_feature", Message: "numeric reasoning budget cannot be sent to OpenAI; enable budget conversion or use a named reasoning level"}
	}
	if err := policy.Validate(); err != nil {
		return cfg, nil, invalid(err.Error())
	}
	if cfg.auto {
		diagnostic := &ReasoningBudgetDiagnostic{Budget: -1, Auto: true}
		switch policy.AutoPolicy {
		case "reject":
			return cfg, nil, unsupported("dynamic thinkingBudget -1")
		case "native":
			if to == AnthropicMessages {
				diagnostic.Mapped = "adaptive"
			}
		default:
			diagnostic.Mapped = opts.ReasoningMappings.resolve(from, to, policy.AutoPolicy)
		}
		return reasoningConfig{mode: diagnostic.Mapped}, diagnostic, nil
	}
	level, ratio := policy.infer(cfg.budget, maxTokens)
	// resolve normalizes the inferred level to the source protocol before lookup.
	mapped := opts.ReasoningMappings.resolve(from, to, level)
	return reasoningConfig{mode: mapped}, &ReasoningBudgetDiagnostic{Budget: cfg.budget, Ratio: ratio, Mapped: mapped}, nil
}
