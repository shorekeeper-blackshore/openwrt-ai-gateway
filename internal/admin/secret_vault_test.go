package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aigateway/internal/config"
	"aigateway/internal/secret"
)

func TestAdminSecretVault(t *testing.T) {
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	passwordFile := filepath.Join(dir, "admin.hash")
	const password = "test-vault-admin-password"
	hash, err := HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(passwordFile, []byte(hash), 0600); err != nil {
		t.Fatal(err)
	}
	server := New(store, passwordFile, nil, nil).(*Server)
	const settings = "/api/admin/secret-vault"
	const entries = settings + "/entries"
	const origin = "http://example.com"
	var cookie *http.Cookie
	request := func(method, path, body, requestOrigin string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if method != http.MethodGet {
			r.Header.Set("Origin", requestOrigin)
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: got %d with Cache-Control=%q, want %d/no-store: %s", method, path, w.Code, w.Header().Get("Cache-Control"), status, w.Body)
		}
		return w
	}
	request("GET", settings, "", origin, 401)
	request("GET", entries, "", origin, 401)
	request("DELETE", entries, `{}`, origin, 401)
	cookie = request("POST", "/api/admin/login", `{"password":"`+password+`"}`, origin, 200).Result().Cookies()[0]
	request("GET", settings, "", origin, 503)
	vault, err := secret.Open(filepath.Join(dir, "vault"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vault.Close() })
	server.SetSecretVault(vault)
	newKey := func(name string) string {
		t.Helper()
		var key struct{ ID string }
		w := request("POST", "/api/admin/keys", `{"name":"`+name+`","enabled":true,"all_models":true}`, origin, 201)
		if err := json.Unmarshal(w.Body.Bytes(), &key); err != nil || key.ID == "" {
			t.Fatalf("key ID missing: %v", err)
		}
		return key.ID
	}
	first, second := newKey("first"), newKey("second")
	checkSettings := func(w *httptest.ResponseRecorder, enabled bool, days int, mode string) {
		t.Helper()
		var got secret.Settings
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Enabled != enabled || got.Days != days || got.Modes[first] != mode {
			t.Fatalf("unexpected settings: %s", w.Body)
		}
	}
	checkSettings(request("GET", settings, "", origin, 200), false, 7, "")
	request("PUT", settings, `{"enabled":true}`, "http://elsewhere.com", 403)
	for _, invalid := range []string{`{`, `{}`, `{"days":0}`, `{"days":3651}`, `{"mode":"invalid","key_id":"` + first + `"}`} {
		request("PUT", settings, invalid, origin, 400)
	}
	request("PUT", settings, `{"mode":"on","key_id":"missing"}`, origin, 404)
	checkSettings(request("PUT", settings, `{"mode":"on","key_id":"`+first+`"}`, origin, 200), false, 7, "on")
	checkSettings(request("PUT", settings, `{"enabled":true,"days":10}`, origin, 200), true, 10, "on")
	checkSettings(request("PUT", settings, `{"mode":"inherit","key_id":"`+first+`"}`, origin, 200), true, 10, "")

	const privateValue = "secret-admin-must-never-return"
	put := func(key string) string {
		t.Helper()
		token, err := vault.Put(key, privateValue)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	token, other := put(first), put(second)
	checkPrompt := func(w *httptest.ResponseRecorder, want string, isDefault bool, grantCount int) {
		t.Helper()
		var data struct {
			Prompt    string             `json:"prompt"`
			IsDefault bool               `json:"prompt_is_default"`
			Grants    []secret.ToolGrant `json:"tool_grants"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil || data.Prompt != want || data.IsDefault != isDefault || len(data.Grants) != grantCount {
			t.Fatal("unexpected prompt or tool grant settings")
		}
	}
	checkPrompt(request("GET", settings, "", origin, 200), secret.DefaultPrompt, true, 0)
	checkPrompt(request("PUT", settings, `{"prompt":"Custom guidance"}`, origin, 200), "Custom guidance", false, 0)
	request("PUT", settings, `{"prompt":" "}`, origin, 400)
	request("PUT", settings, `{"restore_prompt":true,"days":3}`, origin, 400)
	grantBody := func(ref, url string) string {
		body, err := json.Marshal(map[string]any{"tool_grants": []secret.ToolGrant{{KeyID: first, Token: ref, Name: "check_status", URL: url}}})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	request("PUT", settings, grantBody(other, "https://api.example.com/status"), origin, 400)
	request("PUT", settings, grantBody(token, "https://api.example.com/status?x=y"), origin, 400)
	checkPrompt(request("PUT", settings, grantBody(token, "https://api.example.com/status"), origin, 200), "Custom guidance", false, 1)
	checkPrompt(request("PUT", settings, `{"restore_prompt":true}`, origin, 200), secret.DefaultPrompt, true, 1)
	checkSettings(request("GET", settings, "", origin, 200), true, 10, "")
	listPath := entries + "?key_id=" + first
	var result struct{ Entries []secret.Entry }
	all := request("GET", entries, "", origin, 200)
	if err := json.Unmarshal(all.Body.Bytes(), &result); err != nil || len(result.Entries) != 2 || strings.Contains(all.Body.String(), privateValue) {
		t.Fatalf("expected two masked entries: %v", err)
	}
	want := map[string]string{first: token, second: other}
	for _, row := range result.Entries {
		if want[row.KeyID] != row.Token || row.Mask == "" {
			t.Fatal("unexpected entry in all-keys view")
		}
		delete(want, row.KeyID)
	}
	request("DELETE", entries, `{"clear":true}`, origin, 400)
	w := request("GET", listPath, "", origin, 200)
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Entries) != 1 {
		t.Fatalf("expected one entry: %v", err)
	}
	entry := result.Entries[0]
	if entry.Token != token || entry.KeyID != first || entry.Mask == "" || entry.LastUsedAt.IsZero() || entry.ExpiresAt.IsZero() ||
		strings.Contains(w.Body.String(), privateValue) || strings.Contains(w.Body.String(), other) {
		t.Fatal("missing masked metadata or returned forbidden vault data")
	}
	request("GET", entries+"/export", "", origin, 404)
	request("DELETE", entries, `{"key_id":"`+first+`"}`, origin, 400)
	request("DELETE", entries, `{"key_id":"`+first+`","clear":true,"token":"`+token+`"}`, origin, 400)
	request("DELETE", entries, `{"key_id":"`+first+`","token":"`+token+`"}`, origin, 200)
	if got := request("GET", listPath, "", origin, 200).Body.String(); !strings.Contains(got, `"entries":[]`) {
		t.Fatal("selected entry was not deleted")
	}
	put(first)
	put(first)
	request("DELETE", entries, `{"key_id":"`+first+`","clear":true}`, origin, 200)
	if got := request("GET", listPath, "", origin, 200).Body.String(); !strings.Contains(got, `"entries":[]`) {
		t.Fatal("selected Key was not cleared")
	}
	if rows, err := vault.List(second); err != nil || len(rows) != 1 {
		t.Fatalf("unrelated Key was modified: %v", err)
	}
	request("DELETE", "/api/admin/keys/"+second, `{}`, origin, 200)
	request("GET", entries+"?key_id="+second, "", origin, 404)
	if got := request("GET", entries, "", origin, 200).Body.String(); !strings.Contains(got, `"entries":[]`) {
		t.Fatal("all-keys view retained deleted records")
	}
	if rows, err := vault.List(second); err != nil || len(rows) != 0 {
		t.Fatalf("revoked Key was not wiped: %v", err)
	}
}
