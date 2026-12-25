package admin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"aigateway/internal/config"
	"aigateway/internal/gateway"
	"aigateway/internal/meter"
)

//go:embed web/*
var webAssets embed.FS

// Metrics is the narrow management-plane contract. Implementations may be nil; usage/log methods
// return already aggregated, newest-first records and must bound their own storage work.
type Metrics interface {
	KeyQuotaTotals(keyIDs []string) map[string]int64
	ResetKeyQuota(keyID string) error
	Usage(keyID string, from, to time.Time) []UsageTotal
	UsageWithTimeline(keyID string, from, to time.Time) ([]UsageTotal, UsageTimeline)
	Logs(ctx context.Context, query LogQuery) LogPage
	ExportLogs(context.Context, func(string, []ExportLogRecord) error) error
	UpstreamErrors(context.Context, UpstreamErrorQuery) (UpstreamErrorPage, error)
	ExportUpstreamErrors(context.Context, string, func(string, []ExportUpstreamErrorRecord) error) error
	DeleteLogs(before time.Time) (int, error)
	DeleteUsage() (int, error)
	SetRetention(config.Retention) error
}
type UsageTotal struct {
	KeyID           string       `json:"key_id"`
	KeyName         string       `json:"key_name"`
	Requests        int64        `json:"requests"`
	InputTokens     int64        `json:"input_tokens"`
	OutputTokens    int64        `json:"output_tokens"`
	TotalTokens     int64        `json:"total_tokens"`
	UnknownRequests int64        `json:"unknown_requests"`
	Models          []ModelUsage `json:"models,omitempty"`
	CacheUsage
}

type CacheUsage struct {
	CachedInputTokens        *int64 `json:"cached_input_tokens,omitempty"`
	CacheEligibleInputTokens *int64 `json:"cache_eligible_input_tokens,omitempty"`
}

type ModelUsage struct {
	Model           string `json:"model"`
	Requests        int64  `json:"requests"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	TotalTokens     int64  `json:"total_tokens"`
	UnknownRequests int64  `json:"unknown_requests"`
	CacheUsage
}

type LogQuery struct {
	KeyID          string
	Model          string
	Channel        string
	Limit          int
	Before         string
	IncludeFilters bool
}
type LogRecord struct {
	ID                  string    `json:"id"`
	RequestID           string    `json:"request_id,omitempty"`
	Time                time.Time `json:"time"`
	IP                  string    `json:"ip"`
	KeyID               string    `json:"key_id"`
	KeyName             string    `json:"key_name"`
	Model               string    `json:"model"`
	Channel             string    `json:"channel,omitempty"`
	CachedInputTokens   *int64    `json:"cached_input_tokens,omitempty"`
	Status              int       `json:"status"`
	UpstreamStatus      int       `json:"upstream_status,omitempty"`
	InputTokens         int64     `json:"input_tokens"`
	OutputTokens        int64     `json:"output_tokens"`
	TotalTokens         int64     `json:"total_tokens"`
	UsageKnown          bool      `json:"usage_known"`
	DurationMS          int64     `json:"duration_ms"`
	Protocol            string    `json:"protocol"`
	DownstreamReasoning string    `json:"downstream_reasoning,omitempty"`
	ReasoningBudget     int64     `json:"reasoning_budget,omitempty"`
	ReasoningRatio      *float64  `json:"reasoning_ratio,omitempty"`
	ReasoningMapped     string    `json:"reasoning_mapped,omitempty"`
	ReasoningAuto       bool      `json:"reasoning_auto,omitempty"`
	UpstreamReasoning   string    `json:"upstream_reasoning,omitempty"`
}
type LogPage struct {
	Rows       []LogRecord `json:"rows"`
	NextBefore string      `json:"next_before"`
	Bytes      int64       `json:"bytes"`
	Models     []string    `json:"models,omitempty"`
	Channels   []string    `json:"channels,omitempty"`
}

type session struct {
	expires      time.Time
	passwordHash [32]byte
}

type Server struct {
	store                   *config.Store
	modelScanner            *gateway.Handler
	passwordFile            string
	ticketDir               string
	location                *time.Location
	metrics                 Metrics
	circuitHistory          CircuitHistoryProvider
	exportingLogs           atomic.Bool
	exportingUpstreamErrors atomic.Bool
	mu                      sync.Mutex
	sessions                map[string]session
	attempts                map[string][]time.Time
	global                  []time.Time
}

func New(store *config.Store, passwordFile string, location *time.Location, metrics Metrics, history ...CircuitHistoryProvider) http.Handler {
	if location == nil {
		location = time.UTC
	}
	s := &Server{store: store, modelScanner: gateway.New(store, nil), passwordFile: passwordFile, ticketDir: filepath.Join(filepath.Dir(passwordFile), "luci-tickets"), location: location, metrics: metrics, sessions: map[string]session{}, attempts: map[string][]time.Time{}}
	if len(history) > 0 {
		s.circuitHistory = history[0]
		if handler, ok := history[0].(*gateway.Handler); ok {
			s.modelScanner = handler
		}
	}
	return s
}
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	switch r.URL.Path {
	case "/analysis.html", "/analysis.css", "/analysis.js":
		serveAnalysisAsset(w, r)
		return
	case "/", "/style.css", "/app.js", "/favicon.svg", "/usage-shared.css", "/usage-shared.js", "/usage-trends.js":
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}
		data, err := webAssets.ReadFile("web/" + name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		switch name {
		case "index.html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		case "style.css", "usage-shared.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		case "app.js", "usage-shared.js", "usage-trends.js":
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		case "favicon.svg":
			w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
		}
		_, _ = w.Write(data)
		return
	}
	if r.URL.Path == "/api/admin/login" && r.Method == http.MethodPost {
		s.login(w, r)
		return
	}
	if r.URL.Path == "/api/admin/luci-login" && r.Method == http.MethodPost {
		s.luciLogin(w, r)
		return
	}
	if r.URL.Path == "/api/admin/logout" && r.Method == http.MethodPost {
		if !s.allowed(w, r, true) {
			return
		}
		s.mu.Lock()
		delete(s.sessions, cookieToken(r))
		s.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "aigateway_admin", Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
		s.json(w, 200, map[string]any{"ok": true})
		return
	}
	if !s.allowed(w, r, r.Method != "GET") {
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/api/admin")
	switch {
	case p == "/config" && r.Method == "GET":
		s.getConfig(w)
	case p == "/channels" || strings.HasPrefix(p, "/channels/"):
		if !s.channelDiscovery(w, r, p) {
			s.channel(w, r, p)
		}
	case p == "/models" || strings.HasPrefix(p, "/models/"):
		s.model(w, r, p)
	case p == "/keys" || strings.HasPrefix(p, "/keys/"):
		s.key(w, r, p)
	case p == "/usage" && r.Method == "GET":
		s.usage(w, r)
	case p == "/usage" && r.Method == "DELETE":
		s.deleteUsage(w)
	case r.URL.Path == "/api/admin/logs/export" && r.Method == http.MethodGet:
		s.exportLogs(w, r)
	case r.URL.Path == "/api/admin/upstream-errors/export" && r.Method == http.MethodGet:
		s.exportUpstreamErrors(w, r)
	case r.URL.Path == "/api/admin/upstream-errors" && r.Method == http.MethodGet:
		s.upstreamErrors(w, r)
	case p == "/logs" && r.Method == "GET":
		s.logs(w, r)
	case p == "/logs" && r.Method == "DELETE":
		s.deleteLogs(w, r)
	case p == "/reasoning-mappings":
		s.reasoningMappings(w, r)
	case p == "/reasoning-budget":
		s.reasoningBudget(w, r)
	case r.URL.Path == "/api/admin/circuit-breaker":
		s.circuitBreaker(w, r)
	case r.URL.Path == "/api/admin/ip-access":
		s.ipAccess(w, r)
	case p == "/retention" && r.Method == "PUT":
		s.retention(w, r)
	case p == "/concurrency" && r.Method == http.MethodGet:
		s.getConcurrency(w)
	case p == "/concurrency" && r.Method == "PUT":
		s.setConcurrency(w, r)
	case p == "/request-limit" && r.Method == http.MethodPut:
		s.setRequestLimit(w, r)
	default:
		s.fail(w, 404, "not found")
	}
}
func (s *Server) json(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func (s *Server) fail(w http.ResponseWriter, status int, msg string) {
	s.json(w, status, map[string]string{"error": msg})
}
func (s *Server) allowed(w http.ResponseWriter, r *http.Request, mutation bool) bool {
	if mutation && !s.mutation(w, r) {
		return false
	}
	tok := cookieToken(r)
	s.mu.Lock()
	exp, ok := s.sessions[tok]
	if ok && time.Now().After(exp.expires) {
		delete(s.sessions, tok)
		ok = false
	}
	s.mu.Unlock()
	b, err := os.ReadFile(s.passwordFile)
	if !ok || err != nil || sha256.Sum256(b) != exp.passwordHash {
		s.fail(w, 401, "unauthorized")
		return false
	}
	return true
}
func (s *Server) mutation(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Content-Type") == "" || !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		s.fail(w, 415, "application/json required")
		return false
	}
	origin, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || origin.Host == "" || !strings.EqualFold(origin.Host, r.Host) || !(origin.Scheme == "http" || origin.Scheme == "https") {
		s.fail(w, 403, "origin rejected")
		return false
	}

	return true
}
func cookieToken(r *http.Request) string {
	c, e := r.Cookie("aigateway_admin")
	if e != nil {
		return ""
	}
	return c.Value
}
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.mutation(w, r) {
		return
	}
	if !s.rate(w, r) {
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	b, e := os.ReadFile(s.passwordFile)
	if e != nil || !verifyPassword(in.Password, string(b)) {
		s.fail(w, 401, "invalid credentials")
		return
	}
	s.createSession(w, r, sha256.Sum256(b))
}
func (s *Server) luciLogin(w http.ResponseWriter, r *http.Request) {
	if !s.mutation(w, r) {
		return
	}
	var in struct {
		Ticket string `json:"ticket"`
	}
	if !decode(w, r, &in) {
		return
	}
	raw, err := base64.RawURLEncoding.DecodeString(in.Ticket)
	if err != nil || len(raw) != 32 {
		s.fail(w, 401, "invalid or expired LuCI authorization")
		return
	}
	passwordHash, err := os.ReadFile(s.passwordFile)
	if err != nil {
		s.fail(w, 403, "management password has not been configured")
		return
	}
	// A ticket is a random, one-use filename under the root-owned private state directory.
	s.mu.Lock()
	ticketPath := filepath.Join(s.ticketDir, in.Ticket)
	value, readErr := os.ReadFile(ticketPath)
	expires, parseErr := strconv.ParseInt(strings.TrimSpace(string(value)), 10, 64)
	if readErr != nil || parseErr != nil || time.Now().Unix() >= expires {
		if readErr == nil {
			_ = os.Remove(ticketPath)
		}
		s.mu.Unlock()
		s.fail(w, 401, "invalid or expired LuCI authorization")
		return
	}
	if err := os.Remove(ticketPath); err != nil {
		s.mu.Unlock()
		s.fail(w, 401, "invalid or expired LuCI authorization")
		return
	}
	s.mu.Unlock()
	s.createSession(w, r, sha256.Sum256(passwordHash))
}
func (s *Server) createSession(w http.ResponseWriter, r *http.Request, hash [32]byte) {
	token, err := config.RandomToken(32)
	if err != nil {
		s.fail(w, 500, "internal error")
		return
	}
	s.mu.Lock()
	now := time.Now()
	for id, entry := range s.sessions {
		if now.After(entry.expires) || entry.passwordHash != hash {
			delete(s.sessions, id)
		}
	}
	if len(s.sessions) >= 128 {
		for id := range s.sessions {
			delete(s.sessions, id)
			break
		}
	}
	s.sessions[token] = session{expires: now.Add(12 * time.Hour), passwordHash: hash}
	s.mu.Unlock()
	expires := time.Now().Add(12 * time.Hour)
	http.SetCookie(w, &http.Cookie{Name: "aigateway_admin", Value: token, Path: "/", HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode, Expires: expires})
	s.json(w, 200, map[string]bool{"ok": true})
}
func (s *Server) rate(w http.ResponseWriter, r *http.Request) bool {
	now := time.Now()
	ip := clientIP(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	trim := func(a []time.Time) []time.Time {
		j := 0
		for _, t := range a {
			if now.Sub(t) < time.Minute {
				a[j] = t
				j++
			}
		}
		return a[:j]
	}
	for addr, attempts := range s.attempts {
		if len(trim(attempts)) == 0 {
			delete(s.attempts, addr)
		}
	}
	a := trim(s.attempts[ip])
	g := trim(s.global)
	if len(a) >= 5 || len(g) >= 30 {
		if len(a) > 0 {
			s.attempts[ip] = a
		}
		s.global = g
		w.Header().Set("Retry-After", "60")
		s.fail(w, 429, "too many login attempts")
		return false
	}
	a = append(a, now)
	g = append(g, now)
	s.attempts[ip] = a
	s.global = g
	return true
}
func clientIP(r *http.Request) string {
	host, _, e := net.SplitHostPort(r.RemoteAddr)
	if e == nil {
		return host
	}
	return r.RemoteAddr
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	defer r.Body.Close()
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		s := "invalid JSON"
		var me *http.MaxBytesError
		if errors.As(e, &me) {
			s = "request body too large"
		}
		writeErr(w, s)
		return false
	}
	if e := d.Decode(&struct{}{}); e != io.EOF {
		writeErr(w, "invalid JSON")
		return false
	}
	return true
}
func writeErr(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(400)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
func (s *Server) getConfig(w http.ResponseWriter) {
	d := s.store.Snapshot()
	type channelOut struct {
		config.Channel
		APIKeySet bool `json:"api_key_set"`
		Enabled   bool `json:"enabled"`
	}
	cs := make([]channelOut, 0, len(d.Channels))
	for _, c := range d.Channels {
		set := c.APIKey != ""
		c.APIKey = ""
		if c.ProxyURL != "" {
			u, e := url.Parse(c.ProxyURL)
			if e == nil && u.User != nil {
				u.User = nil
				c.ProxyURL = u.String()
			}
		}
		cs = append(cs, channelOut{Channel: c, APIKeySet: set, Enabled: !c.Disabled})
	}
	type keyOut struct {
		config.Key
		IPAccess       any    `json:"ip_access"`
		TokensConsumed string `json:"tokens_consumed,omitempty"`
	}
	keys := make([]keyOut, 0, len(d.Keys))
	ids := make([]string, 0, len(d.Keys))
	for _, k := range d.Keys {
		if !k.Deleted {
			k.Digest = ""
			keys = append(keys, keyOut{Key: k, IPAccess: ipAccessResponsePolicy(k.IPAccess)})
			ids = append(ids, k.ID)
		}
	}
	if s.metrics != nil && len(ids) != 0 {
		totals := s.metrics.KeyQuotaTotals(ids)
		for i := range keys {
			if total, ok := totals[keys[i].ID]; ok {
				keys[i].TokensConsumed = strconv.FormatInt(total, 10)
			}
		}
	}
	s.json(w, 200, map[string]any{"channels": cs, "models": d.Models, "keys": keys, "retention": d.Retention,
		"max_concurrent_requests": strconv.Itoa(d.MaxConcurrentRequests),
		"max_request_body_mib":    d.MaxRequestBodyMiB})
}

func (s *Server) getConcurrency(w http.ResponseWriter) {
	data := struct {
		Limit string `json:"max_concurrent_requests"`
		gateway.ConcurrencyStats
		Meter *meter.PerformanceStats `json:"meter,omitempty"`
	}{Limit: strconv.Itoa(s.store.MaxConcurrentRequests()), ConcurrencyStats: s.modelScanner.ConcurrencyStats()}
	if provider, ok := s.metrics.(interface{ Performance() meter.PerformanceStats }); ok {
		stats := provider.Performance()
		data.Meter = &stats
	}
	s.json(w, http.StatusOK, data)
}

func (s *Server) setConcurrency(w http.ResponseWriter, r *http.Request) {
	var input struct {
		MaxConcurrentRequests json.RawMessage `json:"max_concurrent_requests"`
	}
	if !decode(w, r, &input) {
		return
	}
	limit, err := strconv.Atoi(strings.Trim(string(input.MaxConcurrentRequests), `"`))
	if err != nil || limit < 0 {
		s.fail(w, 400, "请输入非负整数，0 表示不限")
		return
	}
	if err := s.store.Update(func(d *config.Data) error {
		d.MaxConcurrentRequests = limit
		return nil
	}); err != nil {
		s.fail(w, 500, "无法保存并发设置")
		return
	}
	s.json(w, 200, map[string]string{"max_concurrent_requests": strconv.Itoa(limit)})
}

func (s *Server) setRequestLimit(w http.ResponseWriter, r *http.Request) {
	var input struct {
		MaxRequestBodyMiB *int64 `json:"max_request_body_mib"`
	}
	if !decode(w, r, &input) {
		return
	}
	if input.MaxRequestBodyMiB == nil {
		s.fail(w, http.StatusBadRequest, "请输入请求体大小上限，0 表示不设上限")
		return
	}
	limit := *input.MaxRequestBodyMiB
	if err := config.ValidateRequestBodyMiB(limit); err != nil {
		s.fail(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.store.Update(func(d *config.Data) error {
		d.MaxRequestBodyMiB = limit
		return nil
	}); err != nil {
		s.fail(w, http.StatusInternalServerError, "无法保存请求体大小上限")
		return
	}
	s.json(w, http.StatusOK, map[string]int64{"max_request_body_mib": limit})
}

func newID() (string, error) {
	b := make([]byte, 12)
	if _, e := rand.Read(b); e != nil {
		return "", e
	}
	return hex.EncodeToString(b), nil
}
func (s *Server) channel(w http.ResponseWriter, r *http.Request, p string) {
	id := strings.TrimPrefix(p, "/channels/")
	if id == p {
		if r.Method == "GET" {
			s.fail(w, 405, "method not allowed")
		} else {
			s.fail(w, 404, "not found")
		}
		return
	}
	if r.Method == http.MethodPatch {
		s.setEnabled(w, r, "channels", id)
		return
	}
	if r.Method == "DELETE" {
		e := s.store.Update(func(d *config.Data) error {
			for i, c := range d.Channels {
				if c.ID == id {
					for _, m := range d.Models {
						if m.ChannelID == id {
							return errors.New("channel has models")
						}
					}
					d.Channels = append(d.Channels[:i], d.Channels[i+1:]...)
					return nil
				}
			}
			return errors.New("not found")
		})
		s.storeResult(w, e)
		return
	}
	if r.Method != "PUT" {
		s.fail(w, 405, "method not allowed")
		return
	}
	var input struct {
		config.Channel
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &input) {
		return
	}
	v := input.Channel
	v.ID = id
	e := s.store.Update(func(d *config.Data) error {
		for i, c := range d.Channels {
			if c.ID == id {
				if v.APIKey == "" {
					v.APIKey = c.APIKey
				}
				v.Disabled = !enabledOr(input.Enabled, !c.Disabled)
				d.Channels[i] = v
				return nil
			}
		}
		v.Disabled = !enabledOr(input.Enabled, true)
		d.Channels = append(d.Channels, v)
		return nil
	})
	s.storeResult(w, e)
}
