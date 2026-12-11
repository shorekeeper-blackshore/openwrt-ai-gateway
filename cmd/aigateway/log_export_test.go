package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aigateway/internal/admin"
	"aigateway/internal/config"
	"aigateway/internal/meter"
)

func TestLogExportAndAnonymousAnalysis(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := meter.OpenLedger(filepath.Join(dir, "meter.db"), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	const password = "export-test-password"
	hash, err := admin.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	passwordFile := filepath.Join(dir, "admin.hash")
	if err := os.WriteFile(passwordFile, []byte(hash), 0600); err != nil {
		t.Fatal(err)
	}
	const count = 520
	day := time.Now().UTC().Format("2006-01-02")
	at, err := time.Parse("2006-01-02", day)
	if err != nil {
		t.Fatal(err)
	}
	for i := range count {
		row := meter.Entry{
			Time: at, KeyID: "log-key-id", KeyName: "log-key-name", Model: "demo", IP: "192.0.2.1",
			Protocol: "chat", Status: 200, UsageKnown: i%2 == 0, InputTokens: 9007199254740993,
			OutputTokens: 2, Duration: 125 * time.Millisecond,
		}
		switch i {
		case 0, 2:
			cached := int64(i/2) * row.InputTokens
			row.CachedInputTokens, row.Channel, row.Model = &cached, "历史 渠道", "alpha"
		case 3:
			row.Channel = "历史 渠道"
		}
		if err := ledger.Add(row); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(admin.New(cfg, passwordFile, time.UTC, newMetrics(ledger, cfg)))
	defer srv.Close()
	client := srv.Client()
	client.Jar, err = cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) *http.Response {
		t.Helper()
		resp, err := client.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}
	const export = "/api/admin/logs/export"
	unauthenticated := get(export)
	deniedBody, err := io.ReadAll(unauthenticated.Body)
	if err != nil || unauthenticated.StatusCode != http.StatusUnauthorized || unauthenticated.Header.Get("Content-Disposition") != "" || strings.Contains(string(deniedBody), "log-key-id") {
		t.Fatalf("unexpected anonymous download: %d %q (%v)", unauthenticated.StatusCode, deniedBody, err)
	}
	for _, path := range []string{"/analysis.html", "/analysis.js", "/analysis.css"} {
		resp := get(path)
		if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "connect-src 'none'") || resp.Header.Get("Set-Cookie") != "" {
			t.Fatalf("unexpected anonymous asset response %s: %d %v", path, resp.StatusCode, resp.Header)
		}
	}
	for path, contentType := range map[string]string{
		"/favicon.svg": "image/svg+xml", "/usage-shared.js": "application/javascript", "/usage-shared.css": "text/css",
	} {
		resp := get(path)
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), contentType) {
			t.Fatalf("unexpected shared asset response %s: %d %v", path, resp.StatusCode, resp.Header)
		}
	}
	login, err := http.NewRequest(http.MethodPost, srv.URL+"/api/admin/login", strings.NewReader(fmt.Sprintf(`{"password":%q}`, password)))
	if err != nil {
		t.Fatal(err)
	}
	login.Header.Set("Content-Type", "application/json")
	login.Header.Set("Origin", srv.URL)
	response, err := client.Do(login)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("login status %d", response.StatusCode)
	}
	getPage := func(path string) admin.LogPage {
		t.Helper()
		resp := get(path)
		var page admin.LogPage
		if err := json.NewDecoder(resp.Body).Decode(&page); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("logs response %d: %v", resp.StatusCode, err)
		}
		return page
	}
	const filtered = "/api/admin/logs?limit=1&key_id=log-key-id&model=alpha&channel=%E5%8E%86%E5%8F%B2+%E6%B8%A0%E9%81%93"
	page := getPage(filtered + "&include_filters=1")
	if len(page.Rows) != 1 || page.Rows[0].ID != "3" || page.NextBefore != "3" || strings.Join(page.Models, ",") != "alpha,demo" || strings.Join(page.Channels, ",") != "历史 渠道" {
		t.Fatalf("wrong first filtered page: %+v", page)
	}
	page = getPage(filtered + "&before=" + page.NextBefore)
	if len(page.Rows) != 1 || page.Rows[0].ID != "1" || page.NextBefore != "" || page.Rows[0].CachedInputTokens == nil || *page.Rows[0].CachedInputTokens != 0 {
		t.Fatalf("wrong second filtered page: %+v", page)
	}
	usageResp := get("/api/admin/usage?period=custom&from=" + day + "&to=" + day)
	var usage struct {
		Rows []admin.UsageTotal `json:"rows"`
	}
	if err := json.NewDecoder(usageResp.Body).Decode(&usage); err != nil || usageResp.StatusCode != http.StatusOK || len(usage.Rows) != 1 {
		t.Fatalf("wrong usage response: %d %+v (%v)", usageResp.StatusCode, usage, err)
	}
	assertCache := func(cache admin.CacheUsage) {
		t.Helper()
		if cache.CachedInputTokens == nil || *cache.CachedInputTokens != 9007199254740993 || cache.CacheEligibleInputTokens == nil || *cache.CacheEligibleInputTokens != 18014398509481986 {
			t.Fatalf("wrong cache totals: %+v", cache)
		}
	}
	assertCache(usage.Rows[0].CacheUsage)
	for _, model := range usage.Rows[0].Models {
		if model.Model == "alpha" {
			assertCache(model.CacheUsage)
		} else if model.CachedInputTokens != nil || model.CacheEligibleInputTokens != nil {
			t.Fatalf("unexpected cache totals: %+v", model)
		}
	}
	var sourceID string
	for _, expectedRows := range []int{count, 0} {
		resp := get(export)
		disposition, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
		if err != nil || resp.StatusCode != http.StatusOK || disposition != "attachment" || !strings.HasSuffix(params["filename"], ".ndjson") || resp.Header.Get("Cache-Control") != "no-store" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/x-ndjson") {
			t.Fatalf("unexpected attachment response: %d %v (%v)", resp.StatusCode, resp.Header, err)
		}
		scanner := bufio.NewScanner(resp.Body)
		next := func(dst any) {
			t.Helper()
			if !scanner.Scan() {
				t.Fatalf("missing export line: %v", scanner.Err())
			}
			if err := json.Unmarshal(scanner.Bytes(), dst); err != nil {
				t.Fatal(err)
			}
		}
		var header struct {
			Format                  string `json:"format"`
			Version                 int    `json:"version"`
			SourceID                string `json:"source_id"`
			UpstreamReasoningSource string `json:"upstream_reasoning_source"`
		}
		next(&header)
		if header.Format != "ai-gateway-request-logs" || header.Version != 1 || len(header.SourceID) != 32 || (sourceID != "" && sourceID != header.SourceID) || header.UpstreamReasoningSource != "response" {
			t.Fatalf("wrong manifest: %+v", header)
		}
		sourceID = header.SourceID
		for i := range expectedRows {
			var row admin.ExportLogRecord
			next(&row)
			model := "demo"
			if i == 0 || i == 2 {
				model = "alpha"
				if row.CachedInputTokens == nil || *row.CachedInputTokens != int64(i/2)*row.InputTokens || row.Channel != "历史 渠道" {
					t.Fatalf("wrong cache or channel on row %d: %+v", i, row)
				}
			} else if row.CachedInputTokens != nil || strings.Contains(string(scanner.Bytes()), `"cached_input_tokens"`) {
				t.Fatalf("unexpected cache on row %d: %s", i, scanner.Bytes())
			}
			if row.ID != fmt.Sprint(i+1) || row.KeyID != "log-key-id" || row.KeyName != "log-key-name" || row.Model != model || row.IP != "192.0.2.1" || row.UsageKnown != (i%2 == 0) || row.InputTokens != 9007199254740993 || row.TotalTokens != 9007199254740995 || row.DurationMS != 125 {
				t.Fatalf("wrong row %d: %+v", i, row)
			}
			if strings.Contains(string(scanner.Bytes()), password) || strings.Contains(string(scanner.Bytes()), hash) {
				t.Fatal("unexpected credential in export")
			}
		}
		var trailer struct {
			End  bool `json:"end"`
			Rows int  `json:"rows"`
		}
		next(&trailer)
		if !trailer.End || trailer.Rows != expectedRows || scanner.Scan() || scanner.Err() != nil {
			t.Fatalf("wrong trailer: %+v (%v)", trailer, scanner.Err())
		}
		if _, err := ledger.ClearLogs(time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
}
