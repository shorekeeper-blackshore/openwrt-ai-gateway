package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"aigateway/internal/config"
	"aigateway/internal/protocol"
	"aigateway/internal/secret"
)

func TestVaultPromptUsesNativeInstructionChannel(t *testing.T) {
	const guide = "gateway guide"
	for _, tc := range []struct {
		p     protocol.Protocol
		input map[string]any
		field string
	}{
		{protocol.OpenAIChat, map[string]any{"messages": []any{map[string]any{"role": "system", "content": "original"}}}, "messages"},
		{protocol.OpenAIResponses, map[string]any{"instructions": "original"}, "instructions"},
		{protocol.AnthropicMessages, map[string]any{"system": []any{map[string]any{"type": "text", "text": "original"}}}, "system"},
		{protocol.Gemini, map[string]any{"system_instruction": map[string]any{"parts": []any{map[string]any{"text": "original"}}}}, "systemInstruction"},
	} {
		t.Run(string(tc.p), func(t *testing.T) {
			b, _ := json.Marshal(tc.input)
			out, err := injectSecretPrompt(tc.p, b, guide)
			if err != nil {
				t.Fatal(err)
			}
			m, err := secretObject(out)
			if err != nil {
				t.Fatal(err)
			}
			field, _ := json.Marshal(m[tc.field])
			guideAt, originalAt := strings.Index(string(field), guide), strings.Index(string(field), "original")
			if guideAt < 0 || originalAt <= guideAt || m["system_instruction"] != nil {
				t.Fatalf("instruction or original content missing: %s", out)
			}
		})
	}
}

func TestVaultRejectsOversizedMarkedCredentialRatherThanForwarding(t *testing.T) {
	v, err := secret.Open(t.TempDir() + "/vault")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	s := &secretRequest{vault: v, key: config.Key{ID: "k"}, byValue: map[string]string{}, allowed: map[string]bool{}}
	body, err := json.Marshal(map[string]string{"input": "<secret>" + strings.Repeat("x", 8193) + "</secret>"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.redactPayload(protocol.OpenAIResponses, body); err == nil || got != nil {
		t.Fatal("oversized secret was not rejected")
	}
}
