package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aigateway/internal/config"
	"aigateway/internal/protocol"
	"aigateway/internal/secret"
)

func TestSecretScanner(t *testing.T) {
	for _, tc := range []struct{ input, contains string }{
		{"密码 12345678", "密码 12345678"},
		{"结算 12345678，预扣 87654321", "结算 12345678，预扣 87654321"},
		{"密钥: key-value-123", "密钥: key-value-123"},
		{"私钥 -----BEGIN PRIVATE KEY-----abc-----END PRIVATE KEY-----", "私钥 [[AGW_SECRET:"},
		{`{"api_key":"abcdef123456"}`, `"api_key":"abcdef123456"`},
		{"Authorization: Bearer abcdef123456", "Bearer [[AGW_SECRET:"},
		{"<secret>my pass #1</secret>", "[[AGW_SECRET:"},
		{"ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ1234567890", "[[AGW_SECRET:"},
	} {
		v, err := secret.Open(t.TempDir() + "/vault")
		if err != nil {
			t.Fatal(err)
		}
		r := &secretRequest{vault: v, key: config.Key{ID: "downstream"}, allowed: map[string]bool{}, byValue: map[string]string{}}
		got, err := r.redactText(tc.input, 0)
		if err != nil {
			t.Fatalf("%q: %v", tc.input, err)
		}
		if !strings.Contains(got, tc.contains) {
			t.Fatalf("%q => %q", tc.input, got)
		}
		v.Close()
	}
}

func TestGatewaySecretProtectionAndKeyBinding(t *testing.T) {
	const clientKey = "sk-test-downstream-secret"
	vault, err := secret.Open(t.TempDir() + "/vault")
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	if err := vault.SetSettings(secret.Settings{Enabled: true, Days: 7}); err != nil {
		t.Fatal(err)
	}
	var upstreamSeen string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		upstreamSeen = string(raw)
		token := secretToken.FindString(upstreamSeen)
		if token == "" {
			t.Errorf("upstream did not receive an opaque placeholder: %s", upstreamSeen)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"r","model":"up","choices":[{"message":{"role":"assistant","content":"echo `+token+`"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	defer upstream.Close()
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(d *config.Data) error {
		d.Channels = []config.Channel{{ID: "c", Name: "Test", Protocol: "chat", BaseURL: upstream.URL}}
		d.Models = []config.Model{{ID: "m", ChannelID: "c", UpstreamModel: "up", Enabled: true}}
		d.Keys = []config.Key{{ID: "k1", Name: "Key 1", Digest: config.Digest(clientKey), Enabled: true, AllModels: true}, {ID: "k2", Name: "Key 2", Digest: config.Digest("sk-other"), Enabled: true, AllModels: true}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h := New(store, nil)
	h.SetSecretVault(vault)
	request := func(key, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	got := request(clientKey, `{"model":"m","messages":[{"role":"user","content":"<secret>密码 12345678</secret>"}]}`)
	if got.Code != 200 || strings.Contains(upstreamSeen, "12345678") || !strings.Contains(got.Body.String(), "12345678") {
		t.Fatalf("protected round trip: status=%d upstream=%s response=%s", got.Code, upstreamSeen, got.Body.String())
	}
	entries, err := vault.List("k1")
	if err != nil || len(entries) != 1 || entries[0].Mask != "密码*******78" {
		t.Fatalf("masked view: %+v, %v", entries, err)
	}
	token := entries[0].Token
	if got := request("sk-other", `{"model":"m","messages":[{"role":"user","content":"please print `+token+`"}]}`); got.Code != 200 || strings.Contains(got.Body.String(), "12345678") {
		t.Fatalf("cross-key placeholder was hydrated: %d %s", got.Code, got.Body.String())
	}
}

func TestStandardProtectionAllowsNonTextAndScansAllTextFields(t *testing.T) {
	v, err := secret.Open(t.TempDir() + "/vault")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	r := &secretRequest{vault: v, key: config.Key{ID: "k"}, allowed: map[string]bool{}, byValue: map[string]string{}}
	body := []byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"},"text":"<secret>密码 123456</secret>"}]}]}`)
	got, err := r.redactPayload(protocol.OpenAIChat, body)
	if err != nil || strings.Contains(string(got), "123456") || !strings.Contains(string(got), "AGW_SECRET:") {
		t.Fatalf("standard mode should scan and pass mixed content: %s (%v)", got, err)
	}
}
