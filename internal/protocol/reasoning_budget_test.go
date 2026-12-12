package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
)

func geminiThinkingRequest(config string, max string) []byte {
	if max != "" {
		max = `"maxOutputTokens":` + max + `,`
	}
	return []byte(`{ "contents":[{"role":"user","parts":[{"text":"hi"}]}], "generationConfig":{` + max + `"thinkingConfig":` + config + `} }`)
}

func TestBudgetConversionBandsAndRatio(t *testing.T) {
	for _, tc := range []struct {
		name    string
		from    Protocol
		budget  int
		maximum string
		want    string
		ratio   *float64
	}{
		{"minimal", Gemini, 1024, "", "minimal", nil},
		{"source Anthropic minimum", AnthropicMessages, 1024, "2048", "low", newRatio(.50)},
		{"low ratio gate", Gemini, 2048, "2048", "low", newRatio(1)},
		{"medium", Gemini, 2049, "", "medium", nil},
		{"medium upper bound", Gemini, 8192, "", "medium", nil},
		{"medium ratio promotion", Gemini, 8192, "16384", "high", newRatio(.50)},
		{"highest matching ratio floor", AnthropicMessages, 8192, "9000", "max", newRatio(8192.0 / 9000)},
		{"ratio does not demote", Gemini, 8193, "32768", "high", newRatio(8193.0 / 32768)},
		{"high upper bound", Gemini, 16384, "", "high", nil},
		{"xhigh", Gemini, 16385, "", "xhigh", nil},
		{"xhigh upper bound", Gemini, 32768, "", "xhigh", nil},
		{"source Gemini max", Gemini, 32769, "", "xhigh", nil},
		{"Anthropic max", AnthropicMessages, 32769, "65536", "max", newRatio(32769.0 / 65536)},
	} {
		for _, to := range []Protocol{OpenAIChat, OpenAIResponses} {
			t.Run(tc.name+"/"+string(to), func(t *testing.T) {
				var body []byte
				if tc.from == AnthropicMessages {
					body = []byte(fmt.Sprintf(`{"messages":[{"role":"user","content":"hi"}],"max_tokens":%s,"thinking":{"type":"enabled","budget_tokens":%d}}`, tc.maximum, tc.budget))
				} else {
					body = geminiThinkingRequest(fmt.Sprintf(`{"thinkingBudget":%d}`, tc.budget), tc.maximum)
				}
				var diagnostics []ReasoningBudgetDiagnostic
				got, err := ConvertRequest(tc.from, to, body, RequestOptions{OnReasoningMapped: func(d ReasoningBudgetDiagnostic) { diagnostics = append(diagnostics, d) }})
				if err != nil || !strings.Contains(string(got), `"`+tc.want+`"`) {
					t.Fatalf("request: %s (%v), want %s", got, err, tc.want)
				}
				if len(diagnostics) != 1 {
					t.Fatalf("diagnostics = %+v", diagnostics)
				}
				diagnostic := diagnostics[0]
				if diagnostic.Budget != int64(tc.budget) || diagnostic.Auto || diagnostic.Mapped != tc.want {
					t.Errorf("diagnostic = %+v", diagnostic)
				}
				if (diagnostic.Ratio == nil) != (tc.ratio == nil) || (diagnostic.Ratio != nil && *diagnostic.Ratio != *tc.ratio) {
					t.Errorf("unexpected diagnostic ratio: %v", diagnostic.Ratio)
				}
			})
		}
	}
}

func TestBudgetUsesSourceLevelBeforeResponsesMapping(t *testing.T) {
	opts := RequestOptions{ReasoningMappings: ReasoningMappings{
		AnthropicMessages: {OpenAIResponses: {"low": "high"}},
		Gemini:            {OpenAIResponses: {"xhigh": "medium"}},
	}}
	for _, tc := range []struct {
		from Protocol
		body []byte
		want string
	}{
		{AnthropicMessages, []byte(`{"messages":[{"role":"user","content":"hi"}],"max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":2000}}`), "high"},
		{AnthropicMessages, []byte(`{"messages":[{"role":"user","content":"hi"}],"max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":1024}}`), "high"},
		{Gemini, geminiThinkingRequest(`{"thinkingBudget":40000}`, "65536"), "medium"},
		{Gemini, geminiThinkingRequest(`{"thinkingLevel":"MAX"}`, "65536"), "medium"},
	} {
		got, err := ConvertRequest(tc.from, OpenAIResponses, tc.body, opts)
		if err != nil || !strings.Contains(string(got), `"reasoning":{"effort":"`+tc.want+`"}`) {
			t.Errorf("%s: got %s (%v), want effort %s", tc.body, got, err, tc.want)
		}
	}
}

func newRatio(ratio float64) *float64 { return &ratio }

func TestBudgetConversionPolicyAndNativePaths(t *testing.T) {
	input := geminiThinkingRequest(`{"thinkingBudget":1024}`, "")
	policy := DefaultReasoningBudgetPolicy()
	policy.Enabled = false
	calls := 0
	opts := RequestOptions{ReasoningBudget: &policy, OnReasoningMapped: func(ReasoningBudgetDiagnostic) { calls++ }}
	if got, err := ConvertRequest(Gemini, Gemini, input, opts); err != nil || string(got) != string(input) {
		t.Fatalf("native Gemini: %s (%v)", got, err)
	}
	if got, err := ConvertRequest(Gemini, AnthropicMessages, input, opts); err != nil || !strings.Contains(string(got), `"budget_tokens":1024`) || !strings.Contains(string(got), `"max_tokens":4096`) {
		t.Fatalf("exact Anthropic: %s (%v)", got, err)
	}
	if _, err := ConvertRequest(Gemini, OpenAIChat, input, opts); err == nil {
		t.Error("disabled policy accepted budget conversion")
	}
	zero := geminiThinkingRequest(`{"thinkingBudget":0}`, "")
	if got, err := ConvertRequest(Gemini, OpenAIChat, zero, opts); err != nil || !strings.Contains(string(got), `"reasoning_effort":"none"`) {
		t.Fatalf("explicit zero budget: %s (%v)", got, err)
	}
	if calls != 1 {
		t.Errorf("expected one diagnostic for the exact cross-protocol budget, got %d", calls)
	}
	policy.Enabled = true
	policy.Bands = []ReasoningBudgetBand{{0, "high"}}
	opts.ReasoningMappings = ReasoningMappings{Gemini: {OpenAIChat: {"high": "low"}}}
	if got, err := ConvertRequest(Gemini, OpenAIChat, input, opts); err != nil || !strings.Contains(string(got), `"reasoning_effort":"low"`) || calls != 2 {
		t.Fatalf("custom band and mapping: %s (%v), diagnostic count %d", got, err, calls)
	}
}

func TestGeminiAutomaticBudgetPolicies(t *testing.T) {
	input := geminiThinkingRequest(`{"thinkingBudget":-1,"includeThoughts":true}`, "4096")
	for _, tc := range []struct {
		policy string
		target Protocol
		field  string
		mapped string
	}{
		{"native", OpenAIChat, `"max_completion_tokens":4096`, ""},
		{"native", OpenAIResponses, `"max_output_tokens":4096`, ""},
		{"native", AnthropicMessages, `"thinking":{"type":"adaptive"}`, "adaptive"},
		{"high", OpenAIResponses, `"effort":"low"`, "low"},
		{"max", AnthropicMessages, `"effort":"medium"`, "medium"},
		{"reject", OpenAIChat, "", ""},
		{"reject", AnthropicMessages, "", ""},
		{"reject", Gemini, "", ""},
	} {
		t.Run(tc.policy+"/"+string(tc.target), func(t *testing.T) {
			policy := DefaultReasoningBudgetPolicy()
			policy.AutoPolicy = tc.policy
			var diagnostics []ReasoningBudgetDiagnostic
			opts := RequestOptions{ReasoningBudget: &policy,
				ReasoningMappings: ReasoningMappings{Gemini: {OpenAIResponses: {"high": "low"}, AnthropicMessages: {"xhigh": "medium"}}},
				OnReasoningMapped: func(d ReasoningBudgetDiagnostic) { diagnostics = append(diagnostics, d) },
			}
			got, err := ConvertRequest(Gemini, tc.target, input, opts)
			switch {
			case tc.target == Gemini:
				if err != nil || string(got) != string(input) || len(diagnostics) != 0 {
					t.Fatalf("native request: %s, %v, %+v", got, err, diagnostics)
				}
			case tc.policy == "reject":
				var apiErr *APIError
				if !errors.As(err, &apiErr) || apiErr.Status != 400 || len(diagnostics) != 0 {
					t.Fatalf("expected rejection: %s, %v, %+v", got, err, diagnostics)
				}
			default:
				if err != nil || !strings.Contains(string(got), tc.field) {
					t.Fatalf("request = %s (%v), want %s", got, err, tc.field)
				}
				if tc.policy == "native" && (strings.Contains(string(got), `"reasoning`) || strings.Contains(string(got), `"output_config"`)) {
					t.Errorf("native auto added effort: %s", got)
				}
				want := ReasoningBudgetDiagnostic{Budget: -1, Auto: true, Mapped: tc.mapped}
				if len(diagnostics) != 1 || diagnostics[0] != want {
					t.Errorf("diagnostics = %+v, want %+v", diagnostics, want)
				}
			}
		})
	}
}

func TestStrictBudgetValidationAndAnthropicMax(t *testing.T) {
	for _, thinking := range []string{
		`true`, `null`, `{"thinkingBudget":"-1"}`, `{"thinkingBudget":-2}`, `{"thinkingBudget":-1.0}`, `{"thinkingBudget":1.5}`, `{"thinkingBudget":null}`, `{"thinkingLevel":1}`, `{"thinkingLevel":""}`, `{"thinkingLevel":"LOW","thinkingBudget":0}`, `{"thinkingLevel":"HIGH","thinkingBudget":-1}`, `{"thinkingLevel":"HIGH","thinkingBudget":1024}`, `{"includeThoughts":1}`,
	} {
		t.Run(thinking, func(t *testing.T) {
			input := geminiThinkingRequest(thinking, "")
			_, err := ConvertRequest(Gemini, OpenAIChat, input, RequestOptions{})
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Code != "invalid_request" {
				t.Errorf("cross-protocol validation = %v", err)
			}
			if got, err := ConvertRequest(Gemini, Gemini, input, RequestOptions{}); err != nil || string(got) != string(input) {
				t.Errorf("same protocol request = %s (%v)", got, err)
			}
		})
	}
	for _, tc := range []struct {
		budget  int
		maximum string
		valid   bool
	}{
		{1, "", false}, {4095, "", true}, {4096, "", false}, {4096, "4097", true}, {2048, "2048", false}, {2048, `"4096"`, false},
	} {
		input := geminiThinkingRequest(fmt.Sprintf(`{"thinkingBudget":%d}`, tc.budget), tc.maximum)
		body, err := ConvertRequest(Gemini, AnthropicMessages, input, RequestOptions{})
		if tc.valid != (err == nil) || tc.valid && !strings.Contains(string(body), fmt.Sprintf(`"budget_tokens":%d`, tc.budget)) {
			t.Errorf("budget %d with max %q: %s (%v)", tc.budget, tc.maximum, body, err)
		}
	}
}

func TestAnthropicBudgetSourceValidation(t *testing.T) {
	for _, fields := range []string{
		`"thinking":true`, `"thinking":{}`, `"thinking":{"type":"enabled"}`, `"thinking":{"type":"enabled","budget_tokens":"1024"}`, `"thinking":{"type":"enabled","budget_tokens":1023}`, `"thinking":{"type":"enabled","budget_tokens":4096}`, `"thinking":{"type":"adaptive","budget_tokens":1024}`,
	} {
		t.Run(fields, func(t *testing.T) {
			input := []byte(`{ "messages":[{"role":"user","content":"hi"}],"max_tokens":4096,` + fields + ` }`)
			_, err := ConvertRequest(AnthropicMessages, OpenAIResponses, input, RequestOptions{})
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Code != "invalid_request" {
				t.Errorf("cross-protocol validation = %v", err)
			}
			if body, err := ConvertRequest(AnthropicMessages, AnthropicMessages, input, RequestOptions{}); err != nil || string(body) != string(input) {
				t.Errorf("same-protocol request = %s (%v)", body, err)
			}
		})
	}
}

func TestAnthropicEffortWithOptionalBudgetToOpenAI(t *testing.T) {
	for _, tc := range []struct{ thinking, want string }{
		{`{"type":"adaptive"}`, "low"},
		{`{"type":"enabled"}`, "low"},
		{`{"type":"enabled","budget_tokens":0}`, "low"},
		{`{"type":"enabled","budget_tokens":8192}`, "medium"},
	} {
		input := []byte(fmt.Sprintf(`{"messages":[{"role":"user","content":"hi"}],"max_tokens":32768,"thinking":%s,"output_config":{"effort":"low"}}`, tc.thinking))
		for _, target := range []Protocol{OpenAIChat, OpenAIResponses} {
			field := "reasoning_effort"
			if target == OpenAIResponses {
				field = "effort"
			}
			got, err := ConvertRequest(AnthropicMessages, target, input, RequestOptions{})
			if err != nil || !strings.Contains(string(got), fmt.Sprintf(`%q:%q`, field, tc.want)) || strings.Contains(string(got), `"budget_tokens"`) {
				t.Errorf("%s with %s = %s (%v)", target, tc.thinking, got, err)
			}
		}
	}
}

func TestAnthropicThinkingHistoryToOpenAI(t *testing.T) {
	input := []byte(`{"model":"m","max_tokens":4096,"thinking":{"type":"enabled"},"output_config":{"effort":"low"},"messages":[
		{"role":"user","content":"first question"},
		{"role":"assistant","content":[{"type":"thinking","thinking":"private thought","signature":"native-signature"},{"type":"redacted_thinking","data":"native-data"}]},
		{"role":"assistant","content":[{"type":"thinking","thinking":"private thought"},{"type":"text","text":"visible reply"},{"type":"tool_use","id":"call_test","name":"lookup","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_test","content":"tool result"},{"type":"text","text":"follow-up"}]}
	]}`)
	for _, target := range []Protocol{OpenAIChat, OpenAIResponses} {
		t.Run(string(target), func(t *testing.T) {
			got, err := ConvertRequest(AnthropicMessages, target, input, RequestOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for _, marker := range []string{"visible reply", "call_test", "tool result", "follow-up"} {
				if !strings.Contains(string(got), marker) {
					t.Errorf("missing %q in %s", marker, got)
				}
			}
			for _, marker := range []string{"private thought", "native-signature", "native-data"} {
				if strings.Contains(string(got), marker) {
					t.Errorf("unexpected %q in %s", marker, got)
				}
			}
		})
	}
	if got, err := ConvertRequest(AnthropicMessages, AnthropicMessages, input, RequestOptions{}); err != nil || string(got) != string(input) {
		t.Errorf("native request changed: %s (%v)", got, err)
	}
}

func TestGeminiTargetCapsCustomMappedMax(t *testing.T) {
	input := []byte(`{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high"}`)
	opts := RequestOptions{ReasoningMappings: ReasoningMappings{OpenAIChat: {Gemini: {"high": "max"}}}}
	got, err := ConvertRequest(OpenAIChat, Gemini, input, opts)
	if err != nil || !strings.Contains(string(got), `"thinkingLevel":"XHIGH"`) {
		t.Errorf("Gemini target = %s (%v)", got, err)
	}
}

func TestBudgetPolicyValidateAndClone(t *testing.T) {
	policy := DefaultReasoningBudgetPolicy()
	if err := policy.Validate(); err != nil {
		t.Fatal(err)
	}
	cloned := policy.Clone()
	cloned.Bands[0].MaxTokens = 12
	cloned.RatioFloors[0].Ratio = .05
	if policy.Bands[0].MaxTokens != 1024 || policy.RatioFloors[0].Ratio != .10 {
		t.Fatal("cloning aliased mutable data")
	}
	for _, tc := range []struct {
		name   string
		change func(*ReasoningBudgetPolicy)
	}{
		{"missing bands", func(p *ReasoningBudgetPolicy) { p.Bands = nil }},
		{"missing infinity", func(p *ReasoningBudgetPolicy) { p.Bands[5].MaxTokens = 65536 }},
		{"invalid order", func(p *ReasoningBudgetPolicy) { p.Bands[2].MaxTokens = 1024 }},
		{"invalid band level", func(p *ReasoningBudgetPolicy) { p.Bands[1].Level = "unknown" }},
		{"invalid ratio", func(p *ReasoningBudgetPolicy) { p.RatioFloors[4].Ratio = math.NaN() }},
		{"invalid floor level", func(p *ReasoningBudgetPolicy) { p.RatioFloors[0].Level = "unknown" }},
		{"invalid gate", func(p *ReasoningBudgetPolicy) { p.RatioMinBase = "unknown" }},
		{"invalid auto policy", func(p *ReasoningBudgetPolicy) { p.AutoPolicy = "ignore" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := policy.Clone()
			tc.change(&changed)
			if err := changed.Validate(); err == nil {
				t.Error("expected validation error")
			}
		})
	}
	encoded, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"enabled":true`, `"max_tokens":1024`, `"level":"minimal"`, `"ratio_floors":`, `"ratio_min_base":"medium"`, `"auto_policy":"native"`} {
		if !strings.Contains(string(encoded), field) {
			t.Errorf("missing %s in %s", field, encoded)
		}
	}
}
