package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"aigateway/internal/config"
)

func TestRequestBodyLimitChangesLive(t *testing.T) {
	const token = "sk-test-request-limit"
	const mib = 1 << 20
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Errorf("read upstream request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"main","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer upstream.Close()
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(d *config.Data) error {
		d.Channels = []config.Channel{{ID: "up", Name: "Up", Protocol: "chat", BaseURL: upstream.URL}}
		d.Models = []config.Model{{ID: "main", ChannelID: "up", UpstreamModel: "main", Enabled: true}}
		d.Keys = []config.Key{{ID: "key", Name: "Key", Models: []string{"main"}, Digest: config.Digest(token), Enabled: true}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h := New(store, nil)
	set := func(limit int64) {
		t.Helper()
		if err := store.Update(func(d *config.Data) error { d.MaxRequestBodyMiB = limit; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	check := func(size int, unknownLength bool, status int, detail string, wantHits int32) {
		t.Helper()
		const body = `{"model":"main","messages":[{"role":"user","content":"hi"}]}`
		// Trailing JSON whitespace lets the wire size vary without adding model data.
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.MultiReader(strings.NewReader(body), strings.NewReader(strings.Repeat(" ", size-len(body)))))
		if !unknownLength {
			r.ContentLength = int64(size)
		}
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status || !strings.Contains(w.Body.String(), detail) || hits.Load() != wantHits {
			t.Fatalf("%d-byte request: got status %d and %d upstream calls, want %d and %d: %s", size, w.Code, hits.Load(), status, wantHits, w.Body)
		}
	}
	check(9*mib, false, http.StatusOK, "ok", 1)
	check(16*mib+1, false, http.StatusRequestEntityTooLarge, "16 MiB", 1)
	set(1)
	check(mib, false, http.StatusOK, "ok", 2)
	check(mib+1, true, http.StatusRequestEntityTooLarge, "1 MiB", 2)
	set(0)
	check(16*mib+1, true, http.StatusOK, "ok", 3)
}
