package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aigateway/internal/config"
)

func TestDownstreamDiscoveryOnlyShowsAuthorizedModels(t *testing.T) {
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const token = "sk-test-only"
	err = store.Update(func(d *config.Data) error {
		d.Channels = []config.Channel{{ID: "test", Name: "test", Protocol: "responses", BaseURL: "http://127.0.0.1"}}
		d.Models = []config.Model{
			{ID: "visible", ChannelID: "test", UpstreamModel: "private-internal", Enabled: true},
			{ID: "other", ChannelID: "test", UpstreamModel: "private-internal", Enabled: true},
			{ID: "disabled", ChannelID: "test", UpstreamModel: "private-internal"},
		}
		d.Keys = []config.Key{{ID: "demo", Name: "demo", Digest: config.Digest(token), Models: []string{"visible", "disabled"}, Enabled: true}, {ID: "empty", Name: "empty", Digest: config.Digest("sk-empty"), Enabled: true}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	h := New(store, nil)
	cases := []struct {
		path, header, value, mustContain string
		code                             int
	}{
		{"/models", "Authorization", "Bearer " + token, `"object":"list"`, 200},
		{"/v1/models/", "Authorization", "Bearer " + token, `"object":"list"`, 200},
		{"/v1/models/visible", "Authorization", "Bearer " + token, `"object":"model"`, 200},
		{"/v1/models/other", "Authorization", "Bearer " + token, `Model not found`, 404},
		{"/v1/models/disabled", "Authorization", "Bearer " + token, `Model not found`, 404},
		{"/v1/models", "x-api-key", token, `"display_name":"visible"`, 200},
		{"/v1/models", "x-goog-api-key", token, `"name":"models/visible"`, 200},
		{"/v1beta/models/visible?key=" + token, "", "", `"name":"models/visible"`, 200},
		{"/v1/models", "Authorization", "Bearer sk-empty", `"data":[]`, 200},
		{"/v1/models", "Authorization", "Bearer sk-invalid", `Invalid API key`, 401},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.header != "" {
			req.Header.Set(tc.header, tc.value)
		}
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		body := res.Body.String()
		if res.Code != tc.code || !strings.Contains(body, tc.mustContain) || strings.Contains(body, "private-internal") || strings.Contains(body, `"other"`) || strings.Contains(body, `"disabled"`) || res.Header().Get("Cache-Control") != "private, no-store" {
			t.Errorf("GET %s (%s) returned %d %s", req.URL.Path, tc.header, res.Code, body)
		}
	}
}
