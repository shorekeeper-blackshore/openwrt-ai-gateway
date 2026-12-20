package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"aigateway/internal/config"
	"aigateway/internal/protocol"
	"aigateway/internal/secret"
)

const maxRequest = 8 << 20
const maxResponse = 8 << 20

type Record struct {
	Time                                   time.Time
	IP, KeyID, KeyName, Model, Protocol    string
	Channel                                string
	CachedInputTokens                      *int64
	DownstreamReasoning, UpstreamReasoning string
	ReasoningBudget                        protocol.ReasoningBudgetDiagnostic
	Status                                 int
	Input, Output, Total                   int64
	Known                                  bool
	Duration                               time.Duration
	UpstreamStatus                         int
	RequestID                              string
	UpstreamFailure                        *UpstreamFailure
}

type Handler struct {
	store                 *config.Store
	record                func(Record) error
	recordRejectedRequest func(Record) error
	slotMu                sync.Mutex
	inFlight              int
	transportMu           sync.Mutex
	transports            map[string]*http.Transport
	reserveQuota          func(string, int64, int64) (func(Record) error, error)
	signatures            *protocol.SignatureCache
	circuits              circuitBook
	vault                 *secret.Vault
}

func New(store *config.Store, record func(Record) error, quota ...func(string, int64, int64) (func(Record) error, error)) *Handler {
	h := &Handler{store: store, record: record, transports: make(map[string]*http.Transport), signatures: protocol.NewSignatureCache(4096, 30*time.Minute)}
	if len(quota) > 0 {
		h.reserveQuota = quota[0]
	}
	return h
}

// SetRejectedRequestRecorder installs an exception-only recorder before serving requests.
func (h *Handler) SetRejectedRequestRecorder(record func(Record) error) {
	h.recordRejectedRequest = record
}

func (h *Handler) acquireSlot() bool {
	h.slotMu.Lock()
	defer h.slotMu.Unlock()
	limit := h.store.MaxConcurrentRequests()
	if limit > 0 && h.inFlight >= limit {
		return false
	}
	h.inFlight++
	return true
}

func (h *Handler) releaseSlot() {
	h.slotMu.Lock()
	h.inFlight--
	h.slotMu.Unlock()
}

func (h *Handler) client(proxy string) *http.Client {
	h.transportMu.Lock()
	defer h.transportMu.Unlock()
	t := h.transports[proxy]
	if t == nil {
		if len(h.transports) >= 64 {
			for k, stale := range h.transports {
				stale.CloseIdleConnections()
				delete(h.transports, k)
				break
			}
		}
		t = &http.Transport{
			DialContext:       (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2: true, MaxIdleConns: 16, MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     45 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 75 * time.Second,
			MaxResponseHeaderBytes: 64 << 10,
		}
		if proxy != "" {
			u, _ := url.Parse(proxy)
			t.Proxy = http.ProxyURL(u)
		}
		h.transports[proxy] = t
	}
	return &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func match(r *http.Request) (p protocol.Protocol, model string, stream, listing, ok bool) {
	path := strings.TrimRight(r.URL.Path, "/")
	switch path {
	case "/chat/completions", "/v1/chat/completions":
		return protocol.OpenAIChat, "", false, false, r.Method == http.MethodPost
	case "/responses", "/v1/responses":
		return protocol.OpenAIResponses, "", false, false, r.Method == http.MethodPost
	case "/messages", "/v1/messages":
		return protocol.AnthropicMessages, "", false, false, r.Method == http.MethodPost
	}
	for _, prefix := range []string{"/v1beta/models", "/v1/models", "/models"} {
		if path == prefix && r.Method == http.MethodGet {
			return modelDiscoveryProtocol(r, prefix), "", false, true, true
		}
		if !strings.HasPrefix(path, prefix+"/") {
			continue
		}
		id := strings.TrimPrefix(path, prefix+"/")
		if id == "" || strings.Contains(id, "/") {
			break
		}
		if r.Method == http.MethodGet {
			return modelDiscoveryProtocol(r, prefix), id, false, true, true
		}
		if r.Method != http.MethodPost {
			break
		}
		at := strings.LastIndexByte(id, ':')
		if at < 1 {
			break
		}
		switch id[at+1:] {
		case "generateContent":
			return protocol.Gemini, id[:at], false, false, true
		case "streamGenerateContent":
			return protocol.Gemini, id[:at], true, false, true
		}
	}
	return protocol.OpenAIChat, "", false, false, false
}

func modelDiscoveryProtocol(r *http.Request, prefix string) protocol.Protocol {
	switch {
	case prefix == "/v1beta/models", r.Header.Get("x-goog-api-key") != "", r.URL.Query().Has("key"):
		return protocol.Gemini
	case r.Header.Get("x-api-key") != "", r.Header.Get("anthropic-version") != "":
		return protocol.AnthropicMessages
	default:
		return protocol.OpenAIChat
	}
}

func credential(r *http.Request, p protocol.Protocol) string {
	switch p {
	case protocol.AnthropicMessages:
		if key := strings.TrimSpace(r.Header.Get("x-api-key")); key != "" {
			return key
		}
	case protocol.Gemini:
		if key := strings.TrimSpace(r.Header.Get("x-goog-api-key")); key != "" {
			return key
		}
	}
	if scheme, key, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
		return strings.TrimSpace(key)
	}
	if p == protocol.Gemini {
		return strings.TrimSpace(r.URL.Query().Get("key"))
	}
	return ""
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p, model, stream, list, ok := match(r)
	vaultMCP := r.URL.Path == "/v1/vault/mcp"
	if vaultMCP {
		ok = true // Reuse the normal downstream Key and IP access checks.
		w.Header().Set("Cache-Control", "no-store")
	}
	status := 500
	if list {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	failAPI := func(apiErr *protocol.APIError) {
		status = apiErr.Status
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(protocol.FormatError(p, apiErr))
	}
	fail := func(code int, message string) {
		failAPI(&protocol.APIError{Status: code, Message: message})
	}
	if !ok {
		fail(404, "API endpoint not found")
		return
	}
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	if ip == "" {
		ip = r.RemoteAddr
	}
	peer, _ := netip.ParseAddr(ip)
	start := time.Now()
	var key config.Key
	rejectEarly := func(code int, stage, message string) {
		if h.recordRejectedRequest == nil || r.Context().Err() != nil {
			fail(code, message)
			return
		}
		id := requestID()
		w.Header().Set("X-Request-ID", id)
		fail(code, message)
		if err := h.recordRejectedRequest(Record{
			Time: start, IP: ip, KeyID: key.ID, KeyName: key.Name, Protocol: string(p),
			Status: code, Duration: time.Since(start), RequestID: id,
			UpstreamFailure: downstreamFailure(stage, message, stream),
		}); err != nil {
			log.Printf("request exception: %v", err)
		}
	}
	snapshot, globalAllowedIP := h.store.DownstreamSnapshot(peer)
	token := credential(r, p)
	if len(token) > 512 || (!strings.HasPrefix(token, "sk-") && !strings.HasPrefix(token, "aigw_")) {
		if !globalAllowedIP {
			rejectEarly(http.StatusForbidden, "ip_access", "IP address is not allowed")
		} else {
			rejectEarly(401, "auth", "Invalid API key")
		}
		return
	}
	digest := config.Digest(token)
	for _, candidate := range snapshot.Keys {
		if candidate.Enabled && !candidate.Deleted && candidate.Digest == digest {
			key = candidate
			break
		}
	}
	if key.ID == "" {
		if !globalAllowedIP {
			rejectEarly(http.StatusForbidden, "ip_access", "IP address is not allowed")
		} else {
			rejectEarly(401, "auth", "Invalid API key")
		}
		return
	}
	allowedIP := globalAllowedIP
	if key.IPAccess.Mode != "off" {
		allowedIP = key.IPAccess.Allows(peer)
	}
	if !allowedIP {
		rejectEarly(http.StatusForbidden, "ip_access", "IP address is not allowed")
		return
	}
	start = time.Now()
	if key.ExpiresAt != nil && !start.Before(*key.ExpiresAt) {
		rejectEarly(401, "auth", "API key has expired")
		return
	}
	if vaultMCP {
		h.serveVaultMCP(w, r, key)
		return
	}
	record := h.record
	var usage protocol.Usage
	var downstreamReasoning, upstreamReasoning, channel string
	var reasoningBudget protocol.ReasoningBudgetDiagnostic
	known := false
	var upstreamStatus int
	var upstreamFailure *UpstreamFailure
	captureDownstream := func(stage, summary string) {
		if r.Context().Err() == nil {
			upstreamFailure = downstreamFailure(stage, summary, stream)
		}
	}
	rejectDownstream := func(code int, stage, message string) {
		captureDownstream(stage, message)
		fail(code, message)
	}
	id := requestID()
	w.Header().Set("X-Request-ID", id)
	failUpstream := func(message string) {
		status = http.StatusBadGateway
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(protocol.FormatError(p, &protocol.APIError{Status: status, Code: "upstream_error", Message: message}))
	}
	defer func() {
		if record == nil {
			return
		}
		if upstreamFailure != nil && upstreamFailure.Direction == downstreamDirection {
			// An unknown model can contain arbitrary request data. Keep only configured IDs.
			registeredModel := false
			for _, candidate := range snapshot.Models {
				if candidate.ID == model {
					registeredModel = true
					break
				}
			}
			if !registeredModel {
				model = ""
			}
		}
		if err := record(Record{
			Time: start, IP: ip, KeyID: key.ID, KeyName: key.Name, Model: model, Protocol: string(p),
			Channel: channel, CachedInputTokens: usage.ReportedCachedInput(),
			DownstreamReasoning: downstreamReasoning, UpstreamReasoning: upstreamReasoning,
			ReasoningBudget: reasoningBudget,
			Status:          status, Input: usage.InputTokens, Output: usage.OutputTokens, Total: usage.TotalTokens,
			Known: known, Duration: time.Since(start), UpstreamStatus: upstreamStatus, RequestID: id, UpstreamFailure: upstreamFailure,
		}); err != nil {
			log.Printf("request meter: %v", err)
		}
	}()
	allowed := make(map[string]bool, len(key.Models))
	for _, id := range key.Models {
		allowed[id] = true
	}
	if key.AllModels {
		for _, route := range snapshot.Models {
			allowed[route.ID] = true
		}
	}
	if list {
		status = 200
		if !writeModels(w, p, snapshot, allowed, model) {
			rejectDownstream(404, "model_access", "Model not found")
		}
		return
	}
	if !h.acquireSlot() {
		rejectDownstream(429, "concurrency", "Too many concurrent gateway requests")
		return
	}
	defer h.releaseSlot()
	protected, protectDiagnostics := h.secretPolicy(key)
	if protected == nil && protectDiagnostics {
		rejectDownstream(http.StatusServiceUnavailable, "secret_vault", "Secret vault is unavailable; request was not sent")
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequest))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			rejectDownstream(413, "request_body", "Request exceeds the size limit")
		} else {
			if !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, context.Canceled) {
				captureDownstream("request_body", "Cannot read request")
			}
			fail(400, "Cannot read request")
		}
		return
	}
	info, err := protocol.InspectRequest(p, b)
	if err != nil {
		captureDownstream("request_validation", "Invalid request payload")
		if protected != nil {
			fail(400, "Invalid request payload")
		} else {
			fail(400, err.Error())
		}
		return
	}
	downstreamReasoning = info.Reasoning
	reasoningBudget = info.ReasoningBudget
	if p != protocol.Gemini {
		model, stream = info.Model, info.Stream
	}
	if len(model) > 128 {
		model = ""
		rejectDownstream(400, "request_validation", "Model is missing or invalid")
		return
	}
	var route config.Model
	for _, candidate := range snapshot.Models {
		if candidate.ID == model && candidate.Enabled && allowed[model] {
			route = candidate
			break
		}
	}
	if route.ID == "" {
		rejectDownstream(403, "model_access", "Model is unavailable for this API key")
		return
	}
	if key.TokenLimit > 0 {
		if h.reserveQuota == nil {
			rejectDownstream(503, "quota", "API key quota is temporarily unavailable")
			return
		}
		settle, err := h.reserveQuota(key.ID, key.TokenLimit, info.QuotaEstimate(len(b)))
		if err != nil {
			rejectDownstream(503, "quota", "API key quota is temporarily unavailable")
			return
		}
		if settle == nil {
			rejectDownstream(429, "quota", "Insufficient API key token quota for this request")
			return
		}
		record = settle
	}

	primary := route
	c, _ := routeChannel(snapshot, route.ChannelID)
	attempt, blocked := h.circuits.admit(c.ID, time.Now())
	if blocked != nil {
		var ok bool
		route, c, attempt, ok = h.fallback(snapshot, primary, p, b, info.RequiredCapabilities, stream, key.Digest)
		if !ok {
			h.circuits.track(blocked, "")
			channel = blocked.Channel
			const message = "Upstream circuit is open and no eligible fallback is available"
			if r.Context().Err() == nil {
				upstreamFailure = &UpstreamFailure{Stage: "circuit_open", Summary: message, Stream: stream}
			}
			failAPI(&protocol.APIError{Status: http.StatusServiceUnavailable, Code: "circuit_open", Message: message})
			return
		}
		h.circuits.track(blocked, route.ID)
		w.Header().Set("X-AIGateway-Fallback-Model", route.ID)
	}
	var circuitSuccess bool
	var circuitFailure string
	defer func() {
		h.circuits.finish(attempt, c, snapshot.CircuitBreaker, time.Now(), circuitSuccess, circuitFailure)
	}()
	channel = strings.TrimSpace(c.Name)
	if channel == "" {
		channel = route.ChannelID
	}
	upstream := map[string]protocol.Protocol{"chat": protocol.OpenAIChat, "responses": protocol.OpenAIResponses, "anthropic": protocol.AnthropicMessages, "gemini": protocol.Gemini}[c.Protocol]
	var resp *http.Response
	var upstreamHost string
	var redact *strings.Replacer
	captureFailure := func(stage, summary string, cause error, raw []byte, incomplete bool) {
		if protectDiagnostics {
			upstreamFailure = &UpstreamFailure{Stage: stage, Summary: summary, Protocol: string(upstream), Host: upstreamHost, Stream: stream}
			return
		}
		if redact == nil {
			redact = diagnosticRedactor(token, c.APIKey, c.BaseURL, c.ProxyURL)
		}
		// Avoid processing oversized diagnostics even if the original payload was larger.
		body, truncated := boundedDiagnostic(string(raw[:min(len(raw), maxUpstreamDiagnosticBody+1)]), maxUpstreamDiagnosticBody)
		body, redactedTruncated := boundedDiagnostic(redact.Replace(body), maxUpstreamDiagnosticBody)
		detail, _ := boundedDiagnostic(diagnosticDetail(cause), maxUpstreamDiagnosticBody)
		detail, _ = boundedDiagnostic(redact.Replace(detail), 4096)
		failure := &UpstreamFailure{
			Stage: stage, Summary: summary, Detail: detail, Body: body,
			BodyTruncated: incomplete || truncated || redactedTruncated,
			Protocol:      string(upstream), Model: route.UpstreamModel, Host: upstreamHost, Stream: stream,
		}
		if resp != nil {
			failure.RequestID, _ = boundedDiagnostic(redact.Replace(upstreamRequestID(resp.Header)), 512)
			failure.ContentType, _ = boundedDiagnostic(redact.Replace(resp.Header.Get("Content-Type")), 512)
		}
		upstreamFailure = failure
	}
	rejectUpstream := func(stage, summary string, cause error, raw []byte, incomplete bool) {
		switch stage {
		case "transport", "content_type", "stream", "read_body", "response":
			circuitFailure = summary
		}
		captureFailure(stage, summary, cause, raw, incomplete)
		failUpstream(summary)
	}
	if upstream == "" {
		rejectUpstream("channel", "Upstream channel unavailable", nil, nil, false)
		return
	}
	if len(route.Capabilities) > 0 {
		capabilities := make(map[string]bool, len(route.Capabilities))
		for _, cap := range route.Capabilities {
			capabilities[cap] = true
		}
		required := append([]string{}, info.RequiredCapabilities...)
		if stream {
			required = append(required, "stream")
		}
		for _, cap := range required {
			if !capabilities[cap] {
				rejectDownstream(400, "capability", "Model does not expose capability: "+cap)
				return
			}
		}
	}
	if protected != nil {
		var redactErr error
		b, redactErr = protected.redactPayload(p, b)
		if redactErr != nil {
			rejectDownstream(http.StatusBadRequest, "secret_vault", "Request could not be protected and was not sent")
			return
		}
	}
	scope := key.Digest + "\x00" + c.ID + "\x00" + route.ID + "\x00" + route.UpstreamModel
	options := protocol.RequestOptions{
		Model: route.UpstreamModel, Stream: &stream,
		GeminiSignature:   func(id string) string { return h.signatures.Get(scope, id) },
		ReasoningMappings: snapshot.ReasoningMappings,
		ReasoningBudget:   snapshot.ReasoningBudget,
		OnReasoningMapped: func(diag protocol.ReasoningBudgetDiagnostic) { reasoningBudget = diag },
	}
	b, err = protocol.ConvertRequest(p, upstream, b, options)
	if err != nil {
		if protected != nil {
			rejectDownstream(http.StatusBadRequest, "request_conversion", "Protected request could not be converted and was not sent")
			return
		}
		captureDownstream("request_conversion", "Request could not be converted for the upstream protocol")
		var apiErr *protocol.APIError
		if errors.As(err, &apiErr) {
			failAPI(apiErr)
		} else {
			fail(400, err.Error())
		}
		return
	}
	if protected != nil && len(protected.allowed) > 0 {
		b, err = injectSecretPrompt(upstream, b, protected.prompt)
		if err != nil {
			rejectDownstream(http.StatusBadRequest, "secret_prompt", "Vault guidance could not be applied and request was not sent")
			return
		}
	}
	if stream && upstream == protocol.OpenAIChat && strings.Contains(c.BaseURL, "api.openai.com") {
		b = enableChatUsage(b)
	}
	target, err := endpoint(c, route.UpstreamModel, stream)
	if err != nil {
		rejectUpstream("endpoint", "Invalid upstream endpoint", nil, nil, false)
		return
	}
	lifetime, stopLifetime := context.WithTimeout(r.Context(), 6*time.Minute)
	defer stopLifetime()
	ctx, abort := context.WithCancelCause(lifetime)
	defer abort(nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(b))
	if err != nil {
		rejectUpstream("request", "Invalid upstream request", nil, nil, false)
		return
	}
	upstreamHost = req.URL.Host
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	switch upstream {
	case protocol.OpenAIChat, protocol.OpenAIResponses:
		if c.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+c.APIKey)
		}
	case protocol.AnthropicMessages:
		if c.APIKey != "" {
			req.Header.Set("x-api-key", c.APIKey)
		}
		version := "2023-06-01"
		if p == upstream && r.Header.Get("anthropic-version") != "" {
			version = r.Header.Get("anthropic-version")
		}
		req.Header.Set("anthropic-version", version)
		if p == upstream && r.Header.Get("anthropic-beta") != "" {
			req.Header.Set("anthropic-beta", r.Header.Get("anthropic-beta"))
		}
	case protocol.Gemini:
		if c.APIKey != "" {
			req.Header.Set("x-goog-api-key", c.APIKey)
		}
	}
	if protected != nil {
		protected.touchReferences(h.store)
	}
	stopHeaders := watchdog(upstreamHeadersLimit, func() { abort(errUpstreamHeaders) })
	resp, err = h.client(c.ProxyURL).Do(req)
	stopHeaders()
	if err != nil {
		var timeout net.Error
		switch {
		case r.Context().Err() != nil:
			status = 499
		case errors.Is(context.Cause(ctx), errUpstreamHeaders):
			rejectUpstream("transport", "Upstream timed out", context.Cause(ctx), nil, false)
		case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()):
			rejectUpstream("transport", "Upstream timed out", err, nil, false)
		default:
			rejectUpstream("transport", "Upstream connection failed", err, nil, false)
		}
		return
	}
	defer resp.Body.Close()
	upstreamStatus = resp.StatusCode
	if upstreamStatus < 200 || upstreamStatus >= 300 {
		if upstreamStatus >= 500 || upstreamStatus == 429 || upstreamStatus == 408 {
			circuitFailure = upstreamHTTPMessage(upstreamStatus)
		} else if upstreamStatus >= 400 {
			circuitSuccess = true // HTTP client errors establish channel connectivity.
		}
		raw, readErr := readDiagnosticBody(resp.Body, func() { abort(nil) })
		rejectUpstream("http_status", upstreamHTTPMessage(upstreamStatus), readErr, raw, readErr != nil)
		return
	}
	responseOptions := protocol.ResponseOptions{
		Signatures: h.signatures, Scope: scope,
		ObserveReasoning: func(level string) { upstreamReasoning = level },
	}
	if protected != nil && len(protected.allowed) > 0 {
		responseOptions.RestoreText = protected.restorer(h.store)
	}
	if stream {
		if !strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
			raw, readErr := readDiagnosticBody(resp.Body, func() { abort(nil) })
			rejectUpstream("content_type", "Upstream did not return an event stream", readErr, raw, readErr != nil)
			return
		}
		stopFirst := watchdog(upstreamFirstFrameLimit, func() { abort(errUpstreamFirstFrame) })
		defer stopFirst()
		sse := &streamResponse{ResponseWriter: w, status: resp.StatusCode, onStart: stopFirst}
		responseOptions.ReturnStreamErrors = true
		var failedFrame []byte
		var incompleteFrame bool
		responseOptions.ObserveStreamFailure = func(frame []byte, incomplete bool) {
			failedFrame = frame[:min(len(frame), maxUpstreamDiagnosticBody+1)]
			incompleteFrame = incomplete
		}
		usage, err = protocol.ConvertStreamWithOptions(upstream, p, idleReader{resp.Body, abort}, sse, model, responseOptions)
		if err != nil && context.Cause(ctx) != nil {
			err = context.Cause(ctx)
		}
		known = usage.TotalTokens > 0 || usage.InputTokens > 0 || usage.OutputTokens > 0
		if r.Context().Err() != nil || sse.writeFailed {
			status = 499
			return
		}
		if err == nil && sse.started {
			circuitSuccess = true
			status = resp.StatusCode
			return
		}
		message := "Upstream event stream was interrupted or invalid"
		var providerError *protocol.APIError
		switch {
		case errors.Is(context.Cause(ctx), errUpstreamFirstFrame):
			message = "Upstream timed out before the first event"
		case errors.Is(context.Cause(ctx), errUpstreamReadIdle):
			message = "Upstream event stream stalled"
		case errors.As(err, &providerError) && providerError.Code != "invalid_upstream_response":
			message = "Upstream reported an error in the event stream"
		}
		if !sse.started {
			rejectUpstream("stream", message, err, failedFrame, incompleteFrame)
			return
		}
		status = resp.StatusCode
		circuitFailure = message
		captureFailure("stream", message, err, failedFrame, incompleteFrame)
		_, _ = sse.Write(protocol.FormatStreamError(p, &protocol.APIError{
			Status: http.StatusBadGateway, Code: "upstream_error", Message: message,
		}))
		_ = sse.Flush()
		return
	}
	raw, err := io.ReadAll(io.LimitReader(idleReader{resp.Body, abort}, maxResponse+1))
	if err != nil || len(raw) > maxResponse {
		if r.Context().Err() != nil {
			status = 499
			return
		}
		if err != nil && context.Cause(ctx) != nil {
			err = context.Cause(ctx)
		}
		rejectUpstream("read_body", "Upstream response exceeds the size limit or was interrupted", err, raw, true)
		return
	}
	converted, u, err := protocol.ConvertResponseWithOptions(upstream, p, raw, model, responseOptions)
	if err != nil {
		message := "Invalid or unsupported upstream response"
		var providerError *protocol.APIError
		if errors.As(err, &providerError) && providerError.Code != "invalid_upstream_response" {
			message = "Upstream reported an error in the response"
		}
		rejectUpstream("response", message, err, raw, false)
		return
	}
	if responseOptions.RestoreText != nil {
		converted, err = restoreSecretResponse(p, converted, responseOptions.RestoreText)
		if err != nil || len(converted) > maxResponse {
			rejectUpstream("response", "Protected response exceeds limits or is invalid", nil, nil, false)
			return
		}
	}
	usage = u
	circuitSuccess = true
	known = usage.TotalTokens > 0 || usage.InputTokens > 0 || usage.OutputTokens > 0 || hasUsage(upstream, raw)
	w.Header().Set("Content-Type", "application/json")
	status = resp.StatusCode
	w.WriteHeader(status)
	_, _ = w.Write(converted)
}

// Delay committing SSE headers so failures before the first emitted frame can be JSON 502s.
type streamResponse struct {
	http.ResponseWriter
	status               int
	started, writeFailed bool
	onStart              func()
}

func (s *streamResponse) Write(data []byte) (int, error) {
	if !s.started {
		if s.onStart != nil {
			s.onStart()
		}
		s.started = true
		s.Header().Set("Content-Type", "text/event-stream")
		s.Header().Set("Cache-Control", "no-cache")
		s.Header().Set("X-Accel-Buffering", "no")
		s.WriteHeader(s.status)
	}
	n, err := s.ResponseWriter.Write(data)
	s.writeFailed = err != nil || n != len(data)
	return n, err
}

func (s *streamResponse) Flush() error {
	err := http.NewResponseController(s.ResponseWriter).Flush()
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	s.writeFailed = s.writeFailed || err != nil
	return err
}

func hasUsage(p protocol.Protocol, raw []byte) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	name := "usage"
	if p == protocol.Gemini {
		name = "usageMetadata"
	}
	return len(fields[name]) > 2 && !bytes.Equal(fields[name], []byte("null"))
}

func enableChatUsage(b []byte) []byte {
	var fields map[string]json.RawMessage
	if json.Unmarshal(b, &fields) != nil {
		return b
	}
	var options map[string]json.RawMessage
	_ = json.Unmarshal(fields["stream_options"], &options)
	if options == nil {
		options = make(map[string]json.RawMessage)
	}
	options["include_usage"] = json.RawMessage("true")
	fields["stream_options"], _ = json.Marshal(options)
	out, err := json.Marshal(fields)
	if err != nil {
		return b
	}
	return out
}

func endpoint(c config.Channel, model string, stream bool) (string, error) {
	u, err := url.Parse(c.BaseURL)
	if err != nil {
		return "", err
	}
	base := strings.TrimRight(u.Path, "/")
	join := func(version, suffix string) string {
		if strings.HasSuffix(base, "/"+version) {
			return base + suffix
		}
		return base + "/" + version + suffix
	}
	switch c.Protocol {
	case "chat":
		if !strings.HasSuffix(base, "/chat/completions") {
			base = join("v1", "/chat/completions")
		}
	case "responses":
		if !strings.HasSuffix(base, "/responses") {
			base = join("v1", "/responses")
		}
	case "anthropic":
		if !strings.HasSuffix(base, "/messages") {
			base = join("v1", "/messages")
		}
	case "gemini":
		model = strings.TrimPrefix(model, "models/")
		if model == "" || strings.ContainsAny(model, "/:") {
			return "", errors.New("invalid Gemini model ID")
		}
		action := ":generateContent"
		if stream {
			action = ":streamGenerateContent"
			u.RawQuery = "alt=sse"
		}
		if strings.HasSuffix(base, "/v1") || strings.HasSuffix(base, "/v1beta") {
			base += "/models/" + model + action
		} else {
			base = join("v1beta", "/models/"+model+action)
		}
	default:
		return "", errors.New("unknown upstream protocol")
	}
	u.Path, u.RawPath = base, ""
	return u.String(), nil
}

func writeModels(w http.ResponseWriter, p protocol.Protocol, s config.Data, allowed map[string]bool, modelID string) bool {
	rows := []map[string]any{}
	for _, m := range s.Models {
		if !m.Enabled || !allowed[m.ID] || (modelID != "" && modelID != m.ID) {
			continue
		}
		switch p {
		case protocol.AnthropicMessages:
			rows = append(rows, map[string]any{"id": m.ID, "type": "model", "display_name": m.ID, "created_at": "1970-01-01T00:00:00Z"})
		case protocol.Gemini:
			rows = append(rows, map[string]any{"name": "models/" + m.ID, "displayName": m.ID, "supportedGenerationMethods": []string{"generateContent", "streamGenerateContent"}})
		default:
			rows = append(rows, map[string]any{"id": m.ID, "object": "model", "owned_by": "aigateway", "created": 0})
		}
	}
	if modelID != "" && len(rows) == 0 {
		return false
	}

	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	if modelID != "" {
		_ = enc.Encode(rows[0])
		return true
	}

	switch p {
	case protocol.AnthropicMessages:
		var first, last any
		if len(rows) > 0 {
			first = rows[0]["id"]
			last = rows[len(rows)-1]["id"]
		}
		_ = enc.Encode(map[string]any{"data": rows, "has_more": false, "first_id": first, "last_id": last})
	case protocol.Gemini:
		_ = enc.Encode(map[string]any{"models": rows})
	default:
		_ = enc.Encode(map[string]any{"object": "list", "data": rows})
	}
	return true
}
