package main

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

	"aigateway/internal/admin"
	"aigateway/internal/config"
	"aigateway/internal/meter"
)

func TestKeyQuotaReset(t *testing.T) {
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ledgerPath := filepath.Join(dir, "meter.db")
	ledger, err := meter.OpenLedger(ledgerPath, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	passwordFile := filepath.Join(dir, "admin.hash")
	const password = "quota-test-password"
	hash, err := admin.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(passwordFile, []byte(hash), 0600); err != nil {
		t.Fatal(err)
	}
	management := admin.New(store, passwordFile, time.UTC, newMetrics(ledger, store))
	var session *http.Cookie
	call := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://admin.test/api/admin"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://admin.test")
		if session != nil {
			req.AddCookie(session)
		}
		resp := httptest.NewRecorder()
		management.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("%s %s: got %d (%s), want %d", method, path, resp.Code, resp.Body, want)
		}
		return resp
	}
	call(http.MethodPost, "/keys/missing/reset-quota", `{}`, http.StatusUnauthorized)
	login := call(http.MethodPost, "/login", `{"password":"`+password+`"}`, http.StatusOK)
	session = login.Result().Cookies()[0]
	create := func(body string) string {
		t.Helper()
		resp := call(http.MethodPost, "/keys", body, http.StatusCreated)
		var key struct{ ID string }
		if err := json.Unmarshal(resp.Body.Bytes(), &key); err != nil || key.ID == "" {
			t.Fatalf("invalid key creation response %s: %v", resp.Body, err)
		}
		return key.ID
	}
	const limit int64 = 9_007_199_254_740_993
	id := create(`{"name":"Limited","enabled":true,"token_limit":9007199254740993}`)
	otherID := create(`{"name":"Other","enabled":true,"token_limit":10}`)
	at := time.Now().UTC()
	add := func(l *meter.Ledger, id string, tokens int64) {
		t.Helper()
		if err := l.Add(meter.Entry{Time: at, KeyID: id, Model: "demo", TotalTokens: tokens, UsageKnown: true}); err != nil {
			t.Fatal(err)
		}
	}
	add(ledger, id, limit)
	add(ledger, otherID, 7)
	logsBefore, err := ledger.QueryLogs("", 0, 10)
	if err != nil || len(logsBefore) != 2 {
		t.Fatalf("initial logs = %v, %v", logsBefore, err)
	}
	usageBefore, modelsBefore := ledger.QueryUsageWithModels(at, at)
	if len(usageBefore) != 2 || len(modelsBefore) != 2 {
		t.Fatalf("initial history = %v, %v", usageBefore, modelsBefore)
	}

	checkConfigQuota := func(want string) {
		t.Helper()
		resp := call(http.MethodGet, "/config", "", http.StatusOK)
		var data struct {
			Keys []struct {
				ID             string `json:"id"`
				TokenLimit     int64  `json:"token_limit"`
				TokensConsumed string `json:"tokens_consumed"`
			} `json:"keys"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &data); err != nil || len(data.Keys) != 2 {
			t.Fatalf("invalid config response %s: %v", resp.Body, err)
		}
		if a, b := data.Keys[0], data.Keys[1]; a.ID != id || a.TokenLimit != limit || a.TokensConsumed != want || b.ID != otherID || b.TokensConsumed != "7" {
			t.Fatalf("unexpected quota snapshot: %+v, want consumed %s / 7", data.Keys, want)
		}
	}
	checkConfigQuota("9007199254740993")
	reset := "/keys/" + id + "/reset-quota"
	call(http.MethodGet, reset, "", http.StatusMethodNotAllowed)
	call(http.MethodPost, "/keys/missing/reset-quota", `{}`, http.StatusNotFound)
	call(http.MethodPost, reset, `{}`, http.StatusOK)
	checkConfigQuota("0")
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := meter.OpenLedger(ledgerPath, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	checkQuota := func(id string, want int64) {
		t.Helper()
		if got, err := reopened.LifetimeTokens(id); err != nil || got != want {
			t.Fatalf("quota for %s = %d, %v, want %d", id, got, err, want)
		}
	}
	checkQuota(id, 0)
	checkQuota(otherID, 7)
	logsAfter, err := reopened.QueryLogs("", 0, 10)
	if err != nil || !reflect.DeepEqual(logsBefore, logsAfter) {
		t.Fatalf("logs changed after quota reset: %v, %v", logsAfter, err)
	}
	usageAfter, modelsAfter := reopened.QueryUsageWithModels(at, at)
	if !reflect.DeepEqual(usageBefore, usageAfter) || !reflect.DeepEqual(modelsBefore, modelsAfter) {
		t.Fatalf("usage changed after quota reset: %v, %v", usageAfter, modelsAfter)
	}
	persisted, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if key := persisted.Snapshot().Keys[0]; key.ID != id || key.TokenLimit != limit {
		t.Fatalf("persisted key %s has limit %d, want %d", key.ID, key.TokenLimit, limit)
	}
	// The management view must show only the new period, even after reopening
	// the database with the old daily aggregates and logs still present.
	management = admin.New(persisted, passwordFile, time.UTC, newMetrics(reopened, persisted))
	session = nil
	login = call(http.MethodPost, "/login", `{"password":"`+password+`"}`, http.StatusOK)
	session = login.Result().Cookies()[0]
	add(reopened, id, 3)
	checkQuota(id, 3)
	checkConfigQuota("3")
}
