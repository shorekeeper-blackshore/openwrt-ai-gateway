package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReasoningLogValue(t *testing.T) {
	for _, tc := range []struct {
		protocol Protocol
		body     string
		want     string
	}{
		{OpenAIChat, `{}`, "unspecified"},
		{OpenAIChat, `{"thinking":{"type":"enabled"}}`, "enabled"},
		{OpenAIChat, `{"enable_thinking":false,"thinking_budget":2048}`, "disabled"},
		{OpenAIChat, `{"reasoning":{"max_tokens":2048}}`, "2048 tokens"},
		{OpenAIChat, `{"reasoning_effort":"high","thinking":{"type":"enabled"}}`, "high"},
		{OpenAIResponses, `{"reasoning":{"effort":"none"}}`, "none"},
		{OpenAIResponses, `{"reasoning":{"summary":"auto"}}`, "unspecified"},
		{AnthropicMessages, `{"thinking":{"type":"enabled","budget_tokens":2048}}`, "2048 tokens"},
		{Gemini, `{"generation_config":{"thinking_config":{"thinking_level":"HIGH"}}}`, "HIGH"},
		{Gemini, `{"generationConfig":{"thinkingConfig":{"thinkingBudget":-1}}}`, "auto"},
		{Gemini, `{"generationConfig":{"thinkingConfig":{"thinkingBudget":0}}}`, "disabled"},
		{Gemini, `{"generationConfig":{"thinkingConfig":{"thinkingBudget":"invalid"}}}`, "unknown"},
	} {
		info, err := InspectRequest(tc.protocol, []byte(tc.body))
		if err != nil || info.Reasoning != tc.want {
			t.Errorf("%s %s: got %q (%v), want %q", tc.protocol, tc.body, info.Reasoning, err, tc.want)
		}
	}
}

func TestConvertReasoningAllDirections(t *testing.T) {
	fixtures := map[Protocol]string{
		OpenAIChat:        `{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high"}`,
		OpenAIResponses:   `{"model":"m","input":"hi","reasoning":{"effort":"high"}}`,
		AnthropicMessages: `{"model":"m","max_tokens":4096,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive"},"output_config":{"effort":"high"}}`,
		Gemini:            `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH"}}}`,
	}
	for _, from := range protocols {
		for _, to := range protocols {
			for _, effort := range []string{"high", "xhigh", "max"} {
				t.Run(string(from)+"/"+string(to)+"/"+effort, func(t *testing.T) {
					input := strings.NewReplacer(`"high"`, `"`+effort+`"`, `"HIGH"`, `"`+strings.ToUpper(effort)+`"`).Replace(fixtures[from])
					body, err := ConvertRequest(from, to, []byte(input), RequestOptions{})
					if err != nil {
						t.Fatal(err)
					}
					if from == to {
						if string(body) != input {
							t.Fatalf("same-protocol request changed: %s", body)
						}
						return
					}
					if from == Gemini && effort == "max" {
						effort = "xhigh"
					}
					var wantField string
					switch to {
					case OpenAIChat:
						wantField = `"reasoning_effort":"` + effort + `"`
					case OpenAIResponses:
						wantField = `"reasoning":{"effort":"` + effort + `"}`
					case AnthropicMessages:
						wantField = `"output_config":{"effort":"` + effort + `"}`
					case Gemini:
						level := strings.ToUpper(effort)
						if effort == "max" {
							level = "XHIGH"
						}
						wantField = `"thinkingLevel":"` + level + `"`
					}
					if !strings.Contains(string(body), wantField) {
						t.Fatalf("expected %s in %s", wantField, body)
					}
				})
			}
		}
	}
}

func TestReasoningBudgetsAndLimits(t *testing.T) {
	body, err := ConvertRequest(AnthropicMessages, Gemini, []byte(`{"model":"m","max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"hi"}]}`), RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	root, _ := decode(body)
	if got := number(obj(obj(root["generationConfig"])["thinkingConfig"])["thinkingBudget"]); got != 2048 {
		t.Fatalf("budget = %d: %s", got, body)
	}
	bad := []string{
		`{"model":"m","max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":512},"messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"m","max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":7}`,
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":1.5}}}`,
	}
	from := []Protocol{AnthropicMessages, AnthropicMessages, OpenAIChat, Gemini}
	to := []Protocol{OpenAIChat, OpenAIChat, Gemini, OpenAIChat}
	for i := range bad {
		if _, err := ConvertRequest(from[i], to[i], []byte(bad[i]), RequestOptions{}); err == nil {
			t.Errorf("expected semantic validation error for %s", bad[i])
		}
	}
}

func TestSameProtocolReasoningPreserved(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high"}`)
	// Even an invalid same-protocol entry supplied directly by a caller must
	// never affect passthrough. The config API separately rejects such entries.
	opts := RequestOptions{ReasoningMappings: ReasoningMappings{
		OpenAIChat: {OpenAIChat: {"high": "low"}, Gemini: {"high": "medium"}},
	}}
	got, err := ConvertRequest(OpenAIChat, OpenAIChat, body, opts)
	if err != nil || string(got) != string(body) {
		t.Fatalf("same-protocol request changed: %s, %v", got, err)
	}
	opts.Model = "upstream"
	got, err = ConvertRequest(OpenAIChat, OpenAIChat, body, opts)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(got, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["model"] != "upstream" || parsed["reasoning_effort"] != "high" {
		t.Fatalf("model rewrite changed effort: %s", got)
	}
}

func TestConvertMinimalReasoningDefaults(t *testing.T) {
	const chat = `{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"minimal"}`
	const responses = `{"model":"m","input":"hi","reasoning":{"effort":"minimal"}}`
	const gemini = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"MINIMAL"}}}`
	const claudeLow = `"output_config":{"effort":"low"}`
	const geminiMinimal = `"thinkingLevel":"MINIMAL"`
	defaults := DefaultReasoningMappings()
	for _, tc := range []struct {
		from, to    Protocol
		body, level string
		wantField   string
	}{
		{OpenAIChat, AnthropicMessages, chat, "low", claudeLow},
		{OpenAIResponses, AnthropicMessages, responses, "low", claudeLow},
		{OpenAIChat, Gemini, chat, "minimal", geminiMinimal},
		{OpenAIResponses, Gemini, responses, "minimal", geminiMinimal},
		{Gemini, AnthropicMessages, gemini, "low", claudeLow},
		{Gemini, OpenAIChat, gemini, "minimal", `"reasoning_effort":"minimal"`},
		{OpenAIChat, OpenAIResponses, chat, "minimal", `"reasoning":{"effort":"minimal"}`},
	} {
		t.Run(string(tc.from)+"/"+string(tc.to), func(t *testing.T) {
			if got := defaults[tc.from][tc.to]["minimal"]; got != tc.level {
				t.Errorf("default level = %q, want %q", got, tc.level)
			}
			got, err := ConvertRequest(tc.from, tc.to, []byte(tc.body), RequestOptions{})
			if err != nil || !strings.Contains(string(got), tc.wantField) {
				t.Errorf("got %s (%v), want %s", got, err, tc.wantField)
			}
		})
	}
}

func TestConvertReasoningWithOverrides(t *testing.T) {
	const chat = `{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"max"}`
	const responses = `{"model":"m","input":"hi","reasoning":{"effort":"max"}}`
	opts := RequestOptions{ReasoningMappings: ReasoningMappings{
		OpenAIChat:      {Gemini: {"max": "low", "minimal": "minimal"}, AnthropicMessages: {"max": "xhigh"}},
		OpenAIResponses: {Gemini: {"max": "medium"}},
	}}
	for _, tc := range []struct {
		from, to   Protocol
		body, want string
	}{
		{OpenAIChat, Gemini, chat, `"thinkingLevel":"LOW"`},
		{OpenAIResponses, Gemini, responses, `"thinkingLevel":"MEDIUM"`},
		{OpenAIChat, AnthropicMessages, chat, `"output_config":{"effort":"xhigh"}`},
		{OpenAIChat, OpenAIResponses, chat, `"reasoning":{"effort":"max"}`},
		{OpenAIChat, Gemini, strings.Replace(chat, `"max"`, `"minimal"`, 1), `"thinkingLevel":"MINIMAL"`},
	} {
		got, err := ConvertRequest(tc.from, tc.to, []byte(tc.body), opts)
		if err != nil || !strings.Contains(string(got), tc.want) {
			t.Errorf("%s to %s: got %s (%v), want %s", tc.from, tc.to, got, err, tc.want)
		}
	}
}
