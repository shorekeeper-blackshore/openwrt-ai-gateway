package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"aigateway/internal/config"
	"aigateway/internal/secret"
)

func vaultMCPTestJSON(method string, id, params any) string {
	m := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != nil {
		m["id"] = id
	}
	if params != nil {
		m["params"] = params
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func vaultMCPTestRequest(h *Handler, key, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/v1/vault/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Authorization", "Bearer synthetic-downstream-key")
	w := httptest.NewRecorder()
	h.serveVaultMCP(w, r, config.Key{ID: key})
	return w
}

func TestVaultMCPTransport(t *testing.T) {
	h := New(nil, nil)
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{"initialize", vaultMCPTestJSON("initialize", "init", map[string]string{"protocolVersion": "2025-06-18"}), `"protocolVersion":"2025-06-18"`, 200},
		{"initialized", vaultMCPTestJSON("notifications/initialized", nil, nil), "", 202},
		{"ping", vaultMCPTestJSON("ping", json.Number("12345678901234567890"), nil), `"id":12345678901234567890,"result":{}`, 200},
		{"unknown", vaultMCPTestJSON("unknown", "x", nil), `"id":"x","error":{"code":-32601`, 200},
		{"malformed", `{"jsonrpc":`, `"id":null,"error":{"code":-32700`, 400},
		{"trailing JSON", vaultMCPTestJSON("ping", 1, nil) + `{}`, `"code":-32700`, 400},
		{"batch", `[{}]`, `"code":-32600`, 400},
		{"null ID", vaultMCPTestJSON("ping", json.RawMessage("null"), nil), `"code":-32600`, 400},
		{"object ID", vaultMCPTestJSON("ping", map[string]string{"data": "not-echoed"}, nil), `"id":null`, 400},
		{"fractional ID", vaultMCPTestJSON("ping", .1, nil), `"code":-32600`, 400},
		{"duplicate ID", `{"jsonrpc":"2.0","method":"ping","id":1,"\u0069d":2}`, `"code":-32600`, 400},
		{"oversized", strings.Repeat(" ", vaultMCPMaxBody+1), "", 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := vaultMCPTestRequest(h, "a", tc.body)
			if w.Code != tc.status || (tc.want == "" && w.Body.Len() != 0) || !strings.Contains(w.Body.String(), tc.want) ||
				strings.Contains(w.Body.String(), "not-echoed") || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Mcp-Session-Id") != "" {
				t.Fatalf("status=%d, body=%s, headers=%v", w.Code, w.Body, w.Header())
			}
		})
	}
	for _, tc := range []struct {
		method, contentType, origin, version string
		status                               int
	}{
		{http.MethodGet, "", "", "", 405},
		{http.MethodPost, "application/json", "https://cross-origin.invalid", "", 403},
		{http.MethodPost, "text/plain", "", "", 415},
		{http.MethodPost, "application/json", "", "2099-01-01", 400},
	} {
		r := httptest.NewRequest(tc.method, "/v1/vault/mcp", strings.NewReader(vaultMCPTestJSON("ping", 1, nil)))
		r.Header.Set("Content-Type", tc.contentType)
		r.Header.Set("Origin", tc.origin)
		if tc.version != "" {
			r.Header.Set("MCP-Protocol-Version", tc.version)
		}
		w := httptest.NewRecorder()
		h.serveVaultMCP(w, r, config.Key{ID: "a"})
		if w.Code != tc.status || (w.Code == 405 && w.Header().Get("Allow") != http.MethodPost) {
			t.Fatalf("%+v: status=%d headers=%v", tc, w.Code, w.Header())
		}
	}
}

func TestVaultMCPScopedHTTPSCall(t *testing.T) {
	const credential = "synthetic-upstream-token"
	const hiddenBody = "upstream-body-marker"
	const hiddenHeader = "upstream-header-marker"
	var calls atomic.Int32
	var redirect atomic.Bool
	redirect.Store(true)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/fixed" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer "+credential {
			t.Error("upstream request did not use the exact configured method, path, and credentials")
		}
		w.Header().Set("X-Private", hiddenHeader)
		if redirect.Load() {
			w.Header().Set("Location", "/redirect-target")
			w.WriteHeader(http.StatusTemporaryRedirect)
		} else {
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = io.WriteString(w, hiddenBody)
	}))
	defer upstream.Close()
	v, err := secret.Open(t.TempDir() + "/vault")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	put := func(key, value string) string {
		token, err := v.Put(key, value)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	ref := put("a", credential)
	other := put("b", "synthetic-other-token")
	ungranted := put("a", "synthetic-ungranted-token")
	settings := secret.Settings{Enabled: true, ToolGrants: []secret.ToolGrant{
		{KeyID: "a", Name: "status_a", Token: ref, URL: upstream.URL + "/fixed"},
		{KeyID: "b", Name: "status_b", Token: other, URL: upstream.URL + "/fixed"},
	}}
	set := func() {
		if err := v.SetSettings(settings); err != nil {
			t.Fatal(err)
		}
	}
	set()
	h := New(nil, nil)
	h.SetSecretVault(v)
	// Trust only the local test TLS server, retaining h.client's redirect policy.
	h.transports[""] = upstream.Client().Transport.(*http.Transport)
	req := func(key, body, want string) {
		t.Helper()
		w := vaultMCPTestRequest(h, key, body)
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("status=%d, wanted %q in %s", w.Code, want, w.Body)
		}
		for _, forbidden := range []string{credential, hiddenBody, hiddenHeader, upstream.URL, ref, other, ungranted, "/redirect-target"} {
			if strings.Contains(w.Body.String(), forbidden) || strings.Contains(fmt.Sprint(w.Header()), forbidden) {
				t.Fatal("response leaked private data")
			}
		}
	}
	list := vaultMCPTestJSON("tools/list", 1, nil)
	req("a", list, `"name":"status_a"`)
	req("b", list, `"name":"status_b"`)
	req("c", list, `"tools":[]`)
	if strings.Contains(vaultMCPTestRequest(h, "a", list).Body.String(), "status_b") {
		t.Fatal("tools/list exposed another key's tool")
	}
	call := func(args any) string {
		return vaultMCPTestJSON("tools/call", 2, map[string]any{"name": "status_a", "arguments": args})
	}
	args := func(ref string) map[string]string { return map[string]string{"credential_ref": ref} }
	const invalid = `"code":-32602`
	noID := vaultMCPTestJSON("tools/call", nil, map[string]any{"name": "status_a", "arguments": args(ref)})
	if w := vaultMCPTestRequest(h, "a", noID); w.Code != 202 || w.Body.Len() != 0 {
		t.Fatalf("notification did not return an empty 202: status=%d", w.Code)
	}
	req("b", call(args(ref)), invalid)
	req("a", call(args(other)), invalid)
	req("a", call(args(ungranted)), invalid)
	req("a", call(args(ref+" ")), invalid)
	req("a", call(json.RawMessage(fmt.Sprintf(`{"credential_ref":%q,"\u0063redential_ref":%q}`, ref, ref))), invalid)
	req("a", call(map[string]string{"credential_ref": ref, "url": "https://example.invalid"}), invalid)
	settings.Modes = map[string]string{"a": "off"}
	set()
	req("a", list, `"tools":[]`)
	req("a", call(args(ref)), invalid)
	settings.Modes = nil
	settings.Enabled = false
	set()
	req("a", list, `"tools":[]`)
	req("a", call(args(ref)), invalid)
	if calls.Load() != 0 {
		t.Fatalf("unauthorized calls reached upstream: %d", calls.Load())
	}
	settings.Enabled = true
	set()
	lastUsed := func() int64 {
		t.Helper()
		entries, err := v.List("a")
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.Token == ref {
				return entry.LastUsedAt.UnixNano()
			}
		}
		t.Fatal("test credential disappeared")
		return 0
	}
	before := lastUsed()
	req("a", call(args(ref)), `"text":"HTTP 307"`)
	if got := lastUsed(); calls.Load() != 1 || got != before {
		t.Fatalf("redirect was followed or refreshed the credential; calls=%d", calls.Load())
	}
	redirect.Store(false)
	req("a", call(args(ref)), `"text":"HTTP 201"`)
	lastSuccess := lastUsed()
	if calls.Load() != 2 || lastSuccess <= before {
		t.Fatalf("successful GET did not refresh the credential; calls=%d", calls.Load())
	}
	upstream.Close()
	req("a", call(args(ref)), `"code":-32000,"message":"Tool unavailable"`)
	if lastUsed() != lastSuccess {
		t.Fatal("transport failure refreshed the credential")
	}
}
