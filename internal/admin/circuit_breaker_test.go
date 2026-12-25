package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"aigateway/internal/config"
	"aigateway/internal/gateway"
)

type stubCircuitHistory []gateway.CircuitEvent

func (history stubCircuitHistory) CircuitHistory() []gateway.CircuitEvent { return history }

func TestCircuitBreakerSettings(t *testing.T) {
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	const password = "test-password-long-enough"
	hash, err := HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	passwordFile := filepath.Join(dir, "admin.hash")
	if err := os.WriteFile(passwordFile, []byte(hash), 0600); err != nil {
		t.Fatal(err)
	}
	openedAt := time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC)
	history := stubCircuitHistory{{
		ChannelID: "upstream", Channel: "Example", OpenedAt: openedAt, OpenUntil: openedAt.Add(time.Minute),
		Trigger: "HTTP 503", Requests: 3, Blocked: 1, RoutedModels: map[string]uint64{"first": 2},
	}}
	server := New(store, passwordFile, nil, nil, history)
	const route = "/api/admin/circuit-breaker"
	var cookie *http.Cookie
	request := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.com"+path, strings.NewReader(body))
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if method != http.MethodGet {
			r.Header.Set("Origin", "http://example.com")
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: status %d, want %d: %s", method, path, w.Code, status, w.Body)
		}
		return w
	}
	request(http.MethodGet, route, "", http.StatusUnauthorized)
	login := request(http.MethodPost, "/api/admin/login", `{"password":"`+password+`"}`, http.StatusOK)
	cookie = login.Result().Cookies()[0]
	check := func(w *httptest.ResponseRecorder, want config.CircuitBreakerPolicy, wantHistory []gateway.CircuitEvent) {
		t.Helper()
		var got circuitBreakerSettings
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Policy, want) || !reflect.DeepEqual(got.History, wantHistory) {
			t.Fatalf("unexpected settings: %s", w.Body)
		}
	}
	check(request(http.MethodGet, route, "", http.StatusOK), config.DefaultCircuitBreakerPolicy(), history)
	policy := config.CircuitBreakerPolicy{FailureThreshold: 4, CooldownSeconds: 30, FallbackModels: []string{"second", "first"}}
	check(request(http.MethodPut, route, `{"failure_threshold":4,"cooldown_seconds":30,"fallback_models":["second","first"]}`, http.StatusOK), policy, history)
	for _, invalid := range []string{`null`, `{}`, `{"failure_threshold":4,"cooldown_seconds":30,"fallback_models":["first","first"]}`} {
		request(http.MethodPut, route, invalid, http.StatusBadRequest)
	}
	check(request(http.MethodGet, route, "", http.StatusOK), policy, history)
	reopened, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Snapshot().CircuitBreaker; !reflect.DeepEqual(got, policy) {
		t.Fatalf("persisted policy = %#v, want %#v", got, policy)
	}
	// Reuse the authenticated server with no provider to verify the empty response shape.
	server.(*Server).circuitHistory = nil
	check(request(http.MethodGet, route, "", http.StatusOK), policy, []gateway.CircuitEvent{})
}

func TestRequestSettings(t *testing.T) {
	dir := t.TempDir()
	// An older configuration without the request size field should inherit 16 MiB.
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"max_concurrent_requests":8}`), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	const password = "test-password-long-enough"
	hash, err := HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	passwordFile := filepath.Join(dir, "admin.hash")
	if err := os.WriteFile(passwordFile, []byte(hash), 0600); err != nil {
		t.Fatal(err)
	}
	server := New(store, passwordFile, nil, nil)
	var cookie *http.Cookie
	call := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.com"+path, strings.NewReader(body))
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if method != http.MethodGet {
			r.Header.Set("Origin", "http://example.com")
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: status %d, want %d: %s", method, path, w.Code, status, w.Body)
		}
		if value := w.Result().Cookies(); len(value) > 0 {
			cookie = value[0]
		}
		return w
	}
	call(http.MethodPost, "/api/admin/login", `{"password":"`+password+`"}`, http.StatusOK)

	decoded := func(w *httptest.ResponseRecorder) map[string]string {
		t.Helper()
		var payload map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}
	configOf := func(w *httptest.ResponseRecorder) string {
		t.Helper()
		var payload struct {
			MaxConcurrentRequests string `json:"max_concurrent_requests"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload.MaxConcurrentRequests
	}
	if got := configOf(call(http.MethodGet, "/api/admin/config", "", http.StatusOK)); got != "8" {
		t.Fatalf("saved concurrency is %q, want 8", got)
	}
	if got := configOf(call(http.MethodGet, "/api/admin/concurrency", "", http.StatusOK)); got != "8" {
		t.Fatalf("concurrency snapshot reports limit %q, want 8", got)
	}
	for _, value := range []string{`{"max_concurrent_requests":"64"}`, `{"max_concurrent_requests":0}`, `{"max_concurrent_requests":1000000}`} {
		w := call(http.MethodPut, "/api/admin/concurrency", value, http.StatusOK)
		if store.Snapshot().MaxConcurrentRequests < 0 || decoded(w)["max_concurrent_requests"] == "" {
			t.Fatalf("unexpected response for %s: %s", value, w.Body)
		}
	}
	if got := store.Snapshot().MaxConcurrentRequests; got != 1000000 {
		t.Fatalf("persisted concurrency is %d, want 1000000", got)
	}
	for _, value := range []string{`{"max_concurrent_requests":-1}`, `{"max_concurrent_requests":"abc"}`, `{"max_concurrent_requests":1.5}`, `{}`} {
		call(http.MethodPut, "/api/admin/concurrency", value, http.StatusBadRequest)
	}
	reopened, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Snapshot().MaxConcurrentRequests != 1000000 {
		t.Fatal("concurrency setting did not persist")
	}

	const route = "/api/admin/request-limit"
	readLimit := func(w *httptest.ResponseRecorder, want int64) {
		t.Helper()
		var data struct {
			Limit *int64 `json:"max_request_body_mib"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil || data.Limit == nil || *data.Limit != want {
			t.Fatalf("want limit %d, got %s (%v)", want, w.Body, err)
		}
	}
	readLimit(call(http.MethodGet, "/api/admin/config", "", http.StatusOK), 16)
	readLimit(call(http.MethodPut, route, `{"max_request_body_mib":24}`, http.StatusOK), 24)
	for _, body := range []string{`{}`, `null`, `{"max_request_body_mib":null}`, `{"max_request_body_mib":-1}`,
		`{"max_request_body_mib":1.5}`, `{"max_request_body_mib":"0"}`, `{"max_request_body_mib":8796093022208}`} {
		call(http.MethodPut, route, body, http.StatusBadRequest)
	}
	readLimit(call(http.MethodGet, "/api/admin/config", "", http.StatusOK), 24)
	readLimit(call(http.MethodPut, route, `{"max_request_body_mib":0}`, http.StatusOK), 0)
	reopened, err = config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if d := reopened.Snapshot(); d.MaxRequestBodyMiB != 0 || d.MaxConcurrentRequests != 1000000 {
		t.Fatal("unlimited request size did not persist or modified the concurrency setting")
	}
}
