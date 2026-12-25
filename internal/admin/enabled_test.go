package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aigateway/internal/config"
)

func TestEnabledManagement(t *testing.T) {
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{store: store}
	type handler func(http.ResponseWriter, *http.Request, string)
	call := func(fn handler, method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		fn(w, httptest.NewRequest(method, "http://example.com"+path, strings.NewReader(body)), path)
		if w.Code != status {
			t.Fatalf("%s %s: status %d, want %d: %s", method, path, w.Code, status, w.Body)
		}
		return w
	}
	const channel, model = "/channels/up", "/models/main"
	call(s.channel, http.MethodPut, channel, `{"name":"Up","protocol":"chat","base_url":"https://example.com","api_key":"fixture"}`, http.StatusOK)
	call(s.model, http.MethodPut, model, `{"channel_id":"up","upstream_model":"first"}`, http.StatusOK)
	created := call(s.key, http.MethodPost, "/keys", `{"name":"Key","models":["main"]}`, http.StatusCreated)
	var keyResponse struct{ ID string }
	if err := json.Unmarshal(created.Body.Bytes(), &keyResponse); err != nil || keyResponse.ID == "" {
		t.Fatalf("invalid key creation response: %v", err)
	}
	key := "/keys/" + keyResponse.ID
	check := func(enabled bool) {
		t.Helper()
		type state struct{ Enabled *bool }
		var data struct{ Channels, Models, Keys []state }
		w := httptest.NewRecorder()
		s.getConfig(w)
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		for _, items := range [][]state{data.Channels, data.Models, data.Keys} {
			if len(items) != 1 || items[0].Enabled == nil || *items[0].Enabled != enabled {
				t.Fatalf("expected enabled=%t in config: %s", enabled, w.Body)
			}
		}
	}
	routes := []struct {
		fn   handler
		path string
	}{{s.channel, channel}, {s.model, model}, {s.key, key}}
	check(true)
	for _, route := range routes {
		call(route.fn, http.MethodPatch, route.path, `{}`, http.StatusBadRequest)
		call(route.fn, http.MethodPatch, route.path, `{"enabled":false}`, http.StatusOK)
	}
	check(false)
	call(s.channel, http.MethodPut, channel, `{"name":"Updated","protocol":"chat","base_url":"https://example.com"}`, http.StatusOK)
	call(s.model, http.MethodPut, model, `{"channel_id":"up","upstream_model":"second"}`, http.StatusOK)
	call(s.key, http.MethodPut, key, `{"name":"Updated","models":["main"]}`, http.StatusOK)
	check(false)
	for _, route := range routes {
		call(route.fn, http.MethodPatch, route.path, `{"enabled":true}`, http.StatusOK)
	}
	check(true)
	d := store.Snapshot()
	if d.Channels[0].APIKey != "fixture" || d.Channels[0].Name != "Updated" || d.Models[0].UpstreamModel != "second" || d.Keys[0].Name != "Updated" || d.Keys[0].Digest == "" {
		t.Fatal("status updates must preserve other properties")
	}
	call(s.key, http.MethodDelete, key, `{}`, http.StatusOK)
	call(s.key, http.MethodPatch, key, `{"enabled":true}`, http.StatusNotFound)
}
