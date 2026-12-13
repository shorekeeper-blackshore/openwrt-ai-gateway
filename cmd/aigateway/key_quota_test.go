package main

import (
	"context"
	"encoding/json"
	"io"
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
	"aigateway/internal/gateway"
	"aigateway/internal/meter"
	"aigateway/internal/protocol"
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

func TestLimitedKeyConcurrentReservations(t *testing.T) {
	const token = "aigw_quota_concurrency_test"
	const body = `{"model":"public","stream":true,"max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`
	info, err := protocol.InspectRequest(protocol.AnthropicMessages, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	estimate := info.QuotaEstimate(len(body))
	arrived := make(chan struct{}, 4)
	permits := make(chan struct{}, 4)
	upstreamDone := make(chan struct{}, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { upstreamDone <- struct{}{} }()
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return
		}
		arrived <- struct{}{}
		select {
		case <-permits:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"type":"message_start","message":{"usage":{"input_tokens":2}}}`+"\n\n"+
			`data: {"type":"message_delta","usage":{"output_tokens":2},"delta":{"stop_reason":"end_turn"}}`+"\n\n"+
			`data: {"type":"message_stop"}`+"\n\n")
	}))
	defer func() {
		close(permits)
		upstream.Close()
	}()
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(d *config.Data) error {
		d.Channels = []config.Channel{{ID: "local", Name: "Local", Protocol: "anthropic", BaseURL: upstream.URL}}
		d.Models = []config.Model{{ID: "public", ChannelID: "local", UpstreamModel: "upstream", Enabled: true}}
		d.Keys = []config.Key{{ID: "limited", Name: "Limited", Models: []string{"public"}, Digest: config.Digest(token), Enabled: true, TokenLimit: 2 * estimate}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ledger, err := meter.OpenLedger(filepath.Join(dir, "meter.db"), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	m := newMetrics(ledger, store)
	h := gateway.New(store, m.record, m.reserveQuota)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	call := func(ctx context.Context) int {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", strings.NewReader(body))
		req.Header.Set("x-api-key", token)
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, req)
		return resp.Code
	}
	done := make(chan int, 2)
	go func() { done <- call(ctx) }()
	canceled, cancelRequest := context.WithCancel(ctx)
	defer cancelRequest()
	go func() { done <- call(canceled) }()
	for range 2 {
		select {
		case <-arrived:
		case status := <-done:
			t.Fatalf("request completed before both reached upstream: %d", status)
		case <-ctx.Done():
			t.Fatal("both requests did not reach upstream")
		}
	}
	if status := call(ctx); status != http.StatusTooManyRequests {
		t.Fatalf("third request with no available quota = %d", status)
	}
	cancelRequest()
	<-done
	select {
	case <-upstreamDone:
	case <-ctx.Done():
		t.Fatal("upstream did not observe cancellation")
	}
	permits <- struct{}{}
	if status := <-done; status != http.StatusOK {
		t.Fatalf("first request = %d", status)
	}
	permits <- struct{}{}
	if status := call(ctx); status != http.StatusOK {
		t.Fatalf("request after settlement = %d", status)
	}
	if used, err := ledger.LifetimeTokens("limited"); err != nil || used != 8 {
		t.Fatalf("settled usage = %d, %v; want 8", used, err)
	}
}
