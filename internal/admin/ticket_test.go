package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"aigateway/internal/config"
)

func TestLuCITicketCreatesOneUseAdminSession(t *testing.T) {
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	passwordHash, err := HashPassword("test-password-long-enough")
	if err != nil {
		t.Fatal(err)
	}
	passwordFile := filepath.Join(dir, "admin.hash")
	if err := os.WriteFile(passwordFile, []byte(passwordHash), 0600); err != nil {
		t.Fatal(err)
	}
	ticket, err := IssueLuCITicket(filepath.Join(dir, "luci-tickets"))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(New(store, passwordFile, time.UTC, nil))
	defer server.Close()

	body, _ := json.Marshal(map[string]string{"ticket": ticket})
	request, _ := http.NewRequest(http.MethodPost, server.URL+"/api/admin/luci-login", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", server.URL)
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("ticket exchange returned %d", response.StatusCode)
	}
	cookies := response.Cookies()
	if len(cookies) != 1 || cookies[0].Name != "aigateway_admin" || !cookies[0].HttpOnly {
		t.Fatalf("expected secure admin session cookie, got %#v", cookies)
	}

	request, _ = http.NewRequest(http.MethodGet, server.URL+"/api/admin/config", nil)
	request.AddCookie(cookies[0])
	response, err = server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("LuCI session could not access admin API: %d", response.StatusCode)
	}

	request, _ = http.NewRequest(http.MethodPost, server.URL+"/api/admin/luci-login", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", server.URL)
	response, err = server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("replayed ticket returned %d; want 401", response.StatusCode)
	}
}
