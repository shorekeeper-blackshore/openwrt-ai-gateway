package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"aigateway/internal/config"
	"aigateway/internal/protocol"
)

func TestReasoningBudgetSettings(t *testing.T) {
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	password := "test-password-long-enough"
	passwordHash, err := HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	passwordFile := filepath.Join(dir, "admin.hash")
	if err := os.WriteFile(passwordFile, []byte(passwordHash), 0600); err != nil {
		t.Fatal(err)
	}
	server := New(store, passwordFile, time.UTC, nil)
	const route = "/api/admin/reasoning-budget"
	var cookie *http.Cookie
	request := func(method, path string, input any) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, "http://example.com"+path, bytes.NewReader(body))
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if method != http.MethodGet {
			r.Header.Set("Origin", "http://example.com")
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		return w
	}
	check := func(w *httptest.ResponseRecorder, status int) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("status = %d, want %d: %s", w.Code, status, w.Body)
		}
	}
	check(request(http.MethodGet, route, nil), http.StatusUnauthorized)
	login := request(http.MethodPost, "/api/admin/login", map[string]string{"password": password})
	check(login, http.StatusOK)
	cookie = login.Result().Cookies()[0]

	defaults := protocol.DefaultReasoningBudgetPolicy()
	checkPolicy := func(w *httptest.ResponseRecorder, policy protocol.ReasoningBudgetPolicy, overridden bool) {
		t.Helper()
		check(w, http.StatusOK)
		var got reasoningBudgetSettings
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Policy, policy) || !reflect.DeepEqual(got.Defaults, defaults) || got.Overridden != overridden {
			t.Fatalf("unexpected settings: %s", w.Body)
		}
	}
	checkPolicy(request(http.MethodGet, route, nil), defaults, false)
	policy := defaults.Clone()
	policy.Enabled = !defaults.Enabled
	checkPolicy(request(http.MethodPut, route, map[string]any{"policy": policy}), policy, true)
	checkPolicy(request(http.MethodGet, route, nil), policy, true)
	for _, input := range []any{
		nil,
		map[string]any{},
		map[string]any{"policy": nil},
		map[string]any{"policy": policy, "reset": true},
		map[string]any{"policy": map[string]any{"unknown": 0}},
		map[string]any{"policy": protocol.ReasoningBudgetPolicy{}},
	} {
		check(request(http.MethodPut, route, input), http.StatusBadRequest)
	}
	checkPolicy(request(http.MethodGet, route, nil), policy, true)
	checkPolicy(request(http.MethodPut, route, map[string]bool{"reset": true}), defaults, false)
	checkPolicy(request(http.MethodGet, route, nil), defaults, false)
	if got := store.Snapshot().ReasoningBudget; got != nil {
		t.Fatalf("reset retained an override: %+v", got)
	}
	check(request(http.MethodDelete, route, nil), http.StatusMethodNotAllowed)
}
