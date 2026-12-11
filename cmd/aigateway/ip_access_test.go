package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aigateway/internal/admin"
	"aigateway/internal/config"
	"aigateway/internal/gateway"
)

func TestGlobalDownstreamIPAccess(t *testing.T) {
	dir := t.TempDir()
	// Existing configurations have no ip_access field.
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"keys":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	passwordFile := filepath.Join(dir, "admin.hash")
	hash, err := admin.HashPassword("test-only-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(passwordFile, []byte(hash), 0600); err != nil {
		t.Fatal(err)
	}
	const key = "sk-test-only"
	if err := store.Update(func(d *config.Data) error {
		d.Keys = append(d.Keys, config.Key{ID: "test", Name: "Test", Digest: config.Digest(key), Enabled: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	const adminPath = "/api/admin/ip-access"
	const origin = "http://example.com"
	management := admin.New(store, passwordFile, time.UTC, nil)
	var cookie *http.Cookie
	adminCall := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		r.RemoteAddr = "192.0.2.10:1234"
		if method != http.MethodGet {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", origin)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		management.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s = %d (%s), want %d", method, path, w.Code, w.Body, want)
		}
		return w
	}
	checkPolicy := func(method, body, want string) {
		t.Helper()
		w := adminCall(method, adminPath, body, http.StatusOK)
		if got := strings.TrimSpace(w.Body.String()); got != want {
			t.Fatalf("%s policy = %s, want %s", method, got, want)
		}
	}
	const off = `{"mode":"off","blacklist":[],"whitelist":[]}`
	adminCall(http.MethodGet, adminPath, "", http.StatusUnauthorized)
	adminCall(http.MethodPut, adminPath, off, http.StatusUnauthorized)
	login := adminCall(http.MethodPost, "/api/admin/login", `{"password":"test-only-password"}`, http.StatusOK)
	cookies := login.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("login cookies = %v", cookies)
	}
	cookie = cookies[0]
	checkPolicy(http.MethodGet, "", off)

	created := adminCall(http.MethodPost, "/api/admin/keys", `{"name":"Per key","enabled":true,"models":[],"ip_access":{"mode":"whitelist","blacklist":[{"entry":"198.51.100.0/24","enabled":false}],"whitelist":[{"entry":"192.0.2.0/24","enabled":true}]}}`, http.StatusCreated)
	var createdKey struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &createdKey); err != nil || createdKey.ID == "" {
		t.Fatalf("created key response = %s (%v)", created.Body, err)
	}
	configResponse := adminCall(http.MethodGet, "/api/admin/config", "", http.StatusOK)
	var keyConfig struct {
		Keys []struct {
			ID     string `json:"id"`
			Policy struct {
				Mode      string `json:"mode"`
				Whitelist []struct {
					Range string `json:"range"`
				} `json:"whitelist"`
			} `json:"ip_access"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(configResponse.Body.Bytes(), &keyConfig); err != nil {
		t.Fatal(err)
	}
	foundKey := false
	for _, item := range keyConfig.Keys {
		if item.ID == createdKey.ID {
			foundKey = true
			if item.Policy.Mode != "whitelist" || len(item.Policy.Whitelist) != 1 || item.Policy.Whitelist[0].Range != "192.0.2.1 - 192.0.2.255" {
				t.Fatalf("key config policy/range = %+v", item.Policy)
			}
		}
	}
	if !foundKey {
		t.Fatalf("created key %s absent from config response", createdKey.ID)
	}
	defaultCreated := adminCall(http.MethodPost, "/api/admin/keys", `{"name":"Default policy","enabled":true,"models":[]}`, http.StatusCreated)
	var defaultKey struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(defaultCreated.Body.Bytes(), &defaultKey); err != nil || defaultKey.ID == "" {
		t.Fatalf("default key response = %s (%v)", defaultCreated.Body, err)
	}
	defaultPolicy := store.Snapshot().Keys[2].IPAccess
	if defaultPolicy.Mode != "off" || defaultPolicy.Blacklist == nil || defaultPolicy.Whitelist == nil {
		t.Fatalf("omitted create policy did not default off: %+v", defaultPolicy)
	}
	adminCall(http.MethodPut, "/api/admin/keys/"+createdKey.ID, `{"name":"Per key edited","enabled":true,"models":[]}`, http.StatusOK)
	if got := store.Snapshot().Keys[1].IPAccess; got.Mode != "whitelist" || len(got.Whitelist) != 1 {
		t.Fatalf("omitted edit policy did not preserve prior policy: %+v", got)
	}
	adminCall(http.MethodPut, "/api/admin/keys/"+createdKey.ID, `{"name":"Per key edited","enabled":true,"models":[],"ip_access":{"mode":"blacklist","blacklist":[{"entry":"203.0.113.1","enabled":true}],"whitelist":[]}}`, http.StatusOK)
	if got := store.Snapshot().Keys[1].IPAccess; got.Mode != "blacklist" || len(got.Blacklist) != 1 || got.Blacklist[0].Entry != "203.0.113.1" {
		t.Fatalf("included edit policy was not saved: %+v", got)
	}

	records := 0
	api := gateway.New(store, func(gateway.Record) error {
		records++
		return nil
	})
	gatewayCall := func(handler http.Handler, method, path, remote, token, forwarded string, want int, wantText string) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = remote
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if forwarded != "" {
			r.Header.Set("X-Forwarded-For", forwarded)
			r.Header.Set("X-Real-IP", forwarded)
			r.Header.Set("Forwarded", "for="+forwarded)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want || !strings.Contains(w.Body.String(), wantText) {
			t.Fatalf("%s %s from %q = %d (%s), want %d containing %q", method, path, remote, w.Code, w.Body, want, wantText)
		}
	}

	const models = "/v1/models"
	const blocked = "IP address is not allowed"
	gatewayCall(api, http.MethodGet, models, "192.0.2.10:1234", key, "", 200, `"object":"list"`)
	const blackInput = `[{"entry":" 192.0.2.10 ","enabled":true,"range":"ignored"},` +
		`{"entry":"2001:0DB8:1234::f/48","enabled":true},{"entry":"::ffff:198.51.100.61/120","enabled":true},` +
		`{"entry":"192.0.2.10/32","enabled":true},{"entry":"2001:DB8::5","enabled":true},{"entry":"203.0.113.1","enabled":false}]`
	const blackOutput = `[{"entry":"192.0.2.10","enabled":true,"range":"192.0.2.10"},` +
		`{"entry":"2001:db8:1234::/48","enabled":true,"range":"2001:db8:1234:: - 2001:db8:1234:ffff:ffff:ffff:ffff:ffff"},` +
		`{"entry":"198.51.100.0/24","enabled":true,"range":"198.51.100.1 - 198.51.100.255"},` +
		`{"entry":"2001:db8::5","enabled":true,"range":"2001:db8::5"},{"entry":"203.0.113.1","enabled":false,"range":"203.0.113.1"}]`
	const whiteInput = `[{"entry":"192.0.2.0/24","enabled":true},{"entry":"2001:db8::/32","enabled":true},{"entry":"203.0.113.1","enabled":false}]`
	const whiteOutput = `[{"entry":"192.0.2.0/24","enabled":true,"range":"192.0.2.1 - 192.0.2.255"},` +
		`{"entry":"2001:db8::/32","enabled":true,"range":"2001:db8:: - 2001:db8:ffff:ffff:ffff:ffff:ffff:ffff"},` +
		`{"entry":"203.0.113.1","enabled":false,"range":"203.0.113.1"}]`
	const blacklist = `{"mode":"blacklist","blacklist":` + blackOutput + `,"whitelist":` + whiteOutput + `}`
	checkPolicy(http.MethodPut, `{"mode":"blacklist","blacklist":`+blackInput+`,"whitelist":`+whiteInput+`}`, blacklist)
	before := records
	gatewayCall(api, http.MethodGet, models, "192.0.2.10:1234", key, "203.0.113.1", 403, blocked)
	gatewayCall(api, http.MethodGet, models, "[::ffff:192.0.2.10]:1234", "", "203.0.113.1", 403, blocked)
	gatewayCall(api, http.MethodGet, models+"/model", "198.51.100.61", key, "", 403, blocked)
	gatewayCall(api, http.MethodGet, models, "198.51.100.0:1234", key, "", 403, blocked)
	gatewayCall(api, http.MethodGet, models, "198.51.100.255:1234", key, "", 403, blocked)
	gatewayCall(api, http.MethodPost, "/v1/messages", "[2001:db8:1234::1%eth0]:1234", key, "", 403, `"type":"permission_error"`)
	gatewayCall(api, http.MethodPost, "/v1beta/models/model:streamGenerateContent", "[2001:db8::5]:1234", key, "", 403, `"status":"PERMISSION_DENIED"`)
	gatewayCall(api, http.MethodGet, models, "invalid-peer", key, "203.0.113.1", 403, blocked)
	if records != before {
		t.Fatal("IP denied requests should not reach key metering")
	}
	gatewayCall(api, http.MethodGet, models, "203.0.113.1:1234", key, "192.0.2.10", 200, `"object":"list"`)
	gatewayCall(api, http.MethodGet, models, "203.0.113.1:1234", "", "", 401, "Invalid API key")
	gatewayCall(api, http.MethodGet, "/health", "192.0.2.10:1234", key, "", 404, "API endpoint not found")
	checkPolicy(http.MethodGet, "", blacklist)

	for _, body := range []string{
		`{"mode":"both","blacklist":[],"whitelist":[]}`,
		`{"blacklist":[],"whitelist":[]}`,
		`{"mode":"off","whitelist":[]}`,
		`{"mode":"off","blacklist":[],"whitelist":null}`,
		`{"mode":"off","blacklist":[],"whitelist":[],"entries":[]}`,
		`{"mode":"off","blacklist":[],"whitelist":[],"extra":true}`,
	} {
		adminCall(http.MethodPut, adminPath, body, http.StatusBadRequest)
	}
	for _, list := range []string{
		`[null]`,
		`[{"entry":"192.0.2.10"}]`,
		`[{"entry":"192.0.2.10","enabled":null}]`,
		`[{"entry":"192.0.2.10","enabled":"true"}]`,
		`[{"entry":"192.0.2.10","enabled":true},{"entry":"192.0.2.10/32","enabled":false}]`,
	} {
		adminCall(http.MethodPut, adminPath, `{"mode":"off","blacklist":`+list+`,"whitelist":[]}`, http.StatusBadRequest)
	}
	for _, entry := range []string{"example.com", "192.0.2.10:1234", "192.0.2.0/33", "2001:db8::/129", "fe80::1%eth0"} {
		adminCall(http.MethodPut, adminPath, `{"mode":"off","blacklist":[],"whitelist":[{"entry":"`+entry+`","enabled":true}]}`, http.StatusBadRequest)
	}
	checkPolicy(http.MethodGet, "", blacklist)

	const whitelist = `{"mode":"whitelist","blacklist":` + blackOutput + `,"whitelist":` + whiteOutput + `}`
	checkPolicy(http.MethodPut, whitelist, whitelist)
	gatewayCall(api, http.MethodGet, models, "[::ffff:192.0.2.10]:1234", key, "", 200, `"object":"list"`)
	gatewayCall(api, http.MethodGet, models, "[2001:db8::42]:1234", key, "", 200, `"object":"list"`)
	gatewayCall(api, http.MethodGet, models, "203.0.113.1:1234", key, "192.0.2.10", 403, blocked)
	reopened, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if policy := reopened.IPAccessPolicy(); policy.Mode != "whitelist" || len(policy.Blacklist) != 5 || len(policy.Whitelist) != 3 ||
		policy.Blacklist[0].Entry != "192.0.2.10" || !policy.Blacklist[0].Enabled || policy.Blacklist[4].Enabled ||
		policy.Whitelist[0].Entry != "192.0.2.0/24" || !policy.Whitelist[0].Enabled || policy.Whitelist[2].Enabled {
		t.Fatalf("policy after reopen = %+v", policy)
	}
	restartedAPI := gateway.New(reopened, nil)
	gatewayCall(restartedAPI, http.MethodGet, models, "[2001:db8::42]:1234", key, "", 200, `"object":"list"`)
	gatewayCall(restartedAPI, http.MethodGet, models, "203.0.113.1:1234", key, "", 403, blocked)

	const disabledWhitelistInput = `{"mode":"whitelist","blacklist":` + blackOutput + `,"whitelist":[{"entry":"192.0.2.10","enabled":false}]}`
	const disabledWhitelist = `{"mode":"whitelist","blacklist":` + blackOutput + `,"whitelist":[{"entry":"192.0.2.10","enabled":false,"range":"192.0.2.10"}]}`
	checkPolicy(http.MethodPut, disabledWhitelistInput, disabledWhitelist)
	gatewayCall(api, http.MethodGet, models, "192.0.2.10:1234", key, "", 403, blocked)
	const emptyWhitelist = `{"mode":"whitelist","blacklist":` + blackOutput + `,"whitelist":[]}`
	checkPolicy(http.MethodPut, emptyWhitelist, emptyWhitelist)
	gatewayCall(api, http.MethodGet, models, "192.0.2.10:1234", key, "", 403, blocked)
	checkPolicy(http.MethodGet, "", emptyWhitelist)
	const emptyBlacklist = `{"mode":"blacklist","blacklist":[],"whitelist":` + whiteOutput + `}`
	checkPolicy(http.MethodPut, emptyBlacklist, emptyBlacklist)
	gatewayCall(api, http.MethodGet, models, "192.0.2.10:1234", key, "", 200, `"object":"list"`)
	const offWithEntries = `{"mode":"off","blacklist":` + blackOutput + `,"whitelist":` + whiteOutput + `}`
	checkPolicy(http.MethodPut, offWithEntries, offWithEntries)
	gatewayCall(api, http.MethodGet, models, "192.0.2.10:1234", key, "", 200, `"object":"list"`)
	gatewayCall(api, http.MethodGet, models, "invalid-peer", key, "", 200, `"object":"list"`)

	// An active per-key policy replaces global policy in either direction.
	if _, err := store.SetIPAccess(config.IPAccess{Mode: "whitelist", Blacklist: []config.IPAccessEntry{}, Whitelist: []config.IPAccessEntry{{Entry: "192.0.2.10", Enabled: true}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(d *config.Data) error {
		d.Keys[0].IPAccess = config.IPAccess{Mode: "blacklist", Blacklist: []config.IPAccessEntry{{Entry: "192.0.2.10", Enabled: true}}, Whitelist: []config.IPAccessEntry{{Entry: "203.0.113.1", Enabled: true}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before = records
	gatewayCall(api, http.MethodGet, models, "192.0.2.10:1234", key, "", 403, blocked)            // key blacklist beats global whitelist
	gatewayCall(api, http.MethodGet, models, "203.0.113.1:1234", key, "", 200, `"object":"list"`) // active blacklist mode ignores whitelist
	if records != before+1 {
		t.Fatalf("denied key policy request was metered: records=%d before=%d", records, before)
	}
	if err := store.Update(func(d *config.Data) error {
		d.Keys[0].IPAccess = config.IPAccess{Mode: "whitelist", Blacklist: []config.IPAccessEntry{{Entry: "192.0.2.10", Enabled: true}}, Whitelist: []config.IPAccessEntry{{Entry: "203.0.113.1", Enabled: true}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	gatewayCall(api, http.MethodGet, models, "203.0.113.1:1234", key, "", 200, `"object":"list"`) // key whitelist beats global denial
	if err := store.Update(func(d *config.Data) error {
		d.Keys[0].IPAccess.Mode = "off"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	gatewayCall(api, http.MethodGet, models, "203.0.113.1:1234", key, "", 403, blocked) // off inherits global whitelist

	reopenedKeyStore, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	gotPolicy := reopenedKeyStore.Snapshot().Keys[0].IPAccess
	if gotPolicy.Mode != "off" || len(gotPolicy.Blacklist) != 1 || len(gotPolicy.Whitelist) != 1 {
		t.Fatalf("per-key policy lists were not retained independently: %+v", gotPolicy)
	}
}
