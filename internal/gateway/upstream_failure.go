package gateway

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Keep diagnostic records bounded on small routers. SSE capture is limited to the failed frame.
const maxUpstreamDiagnosticBody = 64 << 10

const downstreamDirection = "downstream"

// UpstreamFailure contains admin-only diagnostics. An empty direction denotes an upstream failure.
type UpstreamFailure struct {
	Direction                                                                   string
	Stage, Summary, Detail, Body, RequestID, ContentType, Protocol, Model, Host string
	BodyTruncated, Stream                                                       bool
}

func downstreamFailure(stage, summary string, stream bool) *UpstreamFailure {
	return &UpstreamFailure{Direction: downstreamDirection, Stage: stage, Summary: summary, Stream: stream}
}

func requestID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func upstreamRequestID(h http.Header) string {
	for _, name := range []string{"X-Request-Id", "Request-Id", "X-Goog-Request-Id", "X-Amzn-RequestId", "X-Ms-Request-Id", "Cf-Ray"} {
		if id := h.Get(name); id != "" {
			return id
		}
	}
	return ""
}

func readDiagnosticBody(r io.Reader, cancel func()) ([]byte, error) {
	// An upstream can send error headers immediately and then stall its body.
	timer := time.AfterFunc(3*time.Second, cancel)
	defer timer.Stop()
	return io.ReadAll(io.LimitReader(r, maxUpstreamDiagnosticBody+1))
}

func diagnosticDetail(err error) string {
	if err == nil {
		return ""
	}
	// Client.Do wraps transport errors in a URL that can include query data.
	var urlError *url.Error
	for errors.As(err, &urlError) {
		err = urlError.Err
	}
	return err.Error()
}

func diagnosticRedactor(token, upstreamKey string, urls ...string) *strings.Replacer {
	secrets := []string{upstreamKey, token}
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil || u == nil {
			continue
		}
		if u.User != nil {
			if password, ok := u.User.Password(); ok {
				secrets = append(secrets, password)
			}
		}
		for key, values := range u.Query() {
			key = strings.ToLower(key)
			if strings.Contains(key, "key") || strings.Contains(key, "token") || strings.Contains(key, "secret") || strings.Contains(key, "password") {
				secrets = append(secrets, values...)
			}
		}
	}
	pairs := make([]string, 0, len(secrets)*4)
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		pairs = append(pairs, secret, "[REDACTED]")
		if escaped := url.QueryEscape(secret); escaped != secret {
			pairs = append(pairs, escaped, "[REDACTED]")
		}
	}
	return strings.NewReplacer(pairs...)
}

func boundedDiagnostic(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	return s[:limit], true // encoding/json replaces any partial UTF-8 sequence.
}

func upstreamHTTPMessage(status int) string {
	message := fmt.Sprintf("Upstream returned HTTP %d", status)
	if reason := http.StatusText(status); reason != "" {
		message += " " + reason
	}
	return message
}
