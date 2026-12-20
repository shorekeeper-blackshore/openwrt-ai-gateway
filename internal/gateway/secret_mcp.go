package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"aigateway/internal/config"
	"aigateway/internal/secret"
)

const (
	vaultMCPMaxBody = 32 << 10
	vaultMCPVersion = "2025-11-25"
	vaultMCPTimeout = 5 * time.Second
)

var (
	vaultMCPSlots     = make(chan struct{}, 8)
	vaultMCPIntegerID = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
	vaultMCPBearer    = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
)

type vaultMCPError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type vaultMCPReply struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *vaultMCPError  `json:"error,omitempty"`
}

func vaultMCPRespond(w http.ResponseWriter, status int, id json.RawMessage, result any, rpcErr *vaultMCPError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(vaultMCPReply{"2.0", id, result, rpcErr})
}

// vaultMCPObject rejects duplicate keys, including equivalent escaped names.
// Its callers use exact member names rather than case-insensitive struct decoding.
func vaultMCPObject(raw []byte) map[string]json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return nil
	}
	object := make(map[string]json.RawMessage)
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil
		}
		name := key.(string)
		if _, exists := object[name]; exists {
			return nil
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil
		}
		object[name] = value
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return nil
	}
	return object
}

func vaultMCPString(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

func vaultMCPSupported(version string) bool {
	switch version {
	case "2025-03-26", "2025-06-18", vaultMCPVersion:
		return true
	default:
		return false
	}
}

// serveVaultMCP is invoked only after downstream-key authentication. It does
// not share LLM request parsing, diagnostics, or upstream routing.
func (h *Handler) serveVaultMCP(w http.ResponseWriter, r *http.Request, key config.Key) {
	w.Header().Set("Cache-Control", "no-store")
	for _, origin := range r.Header.Values("Origin") {
		if origin != "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if version := r.Header.Values("MCP-Protocol-Version"); len(version) != 0 && (len(version) != 1 || !vaultMCPSupported(version[0])) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, vaultMCPMaxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		} else {
			w.WriteHeader(http.StatusBadRequest)
		}
		return
	}
	if !utf8.Valid(raw) || !json.Valid(raw) {
		vaultMCPRespond(w, 400, nil, nil, &vaultMCPError{-32700, "Parse error"})
		return
	}
	msg := vaultMCPObject(raw)
	for field := range msg {
		switch field {
		case "jsonrpc", "method", "id", "params":
		default:
			vaultMCPRespond(w, http.StatusBadRequest, nil, nil, &vaultMCPError{-32600, "Invalid request"})
			return
		}
	}
	method := vaultMCPString(msg["method"])
	id := msg["id"]
	if vaultMCPString(msg["jsonrpc"]) != "2.0" || method == "" ||
		(id != nil && id[0] != '"' && !vaultMCPIntegerID.Match(id)) {
		vaultMCPRespond(w, 400, nil, nil, &vaultMCPError{-32600, "Invalid request"})
		return
	}
	if id == nil {
		// A notification (including notifications/initialized) never runs tools
		// or returns a JSON-RPC response. No session state is maintained.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	rawParams := msg["params"]
	params := vaultMCPObject(rawParams)
	invalidParams := &vaultMCPError{-32602, "Invalid params"}
	if rawParams != nil && params == nil {
		vaultMCPRespond(w, 200, id, nil, invalidParams)
		return
	}
	var result any
	var rpcErr *vaultMCPError
	switch method {
	case "initialize":
		version := vaultMCPString(params["protocolVersion"])
		if version == "" {
			rpcErr = invalidParams
			break
		}
		if !vaultMCPSupported(version) {
			version = vaultMCPVersion
		}
		result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": struct{}{}},
			"serverInfo":      map[string]string{"name": "aigateway-vault", "version": "1.0.0"},
		}
	case "ping":
		result = struct{}{}
	case "tools/list":
		result = h.vaultMCPList(key.ID)
	case "tools/call":
		result, rpcErr = h.vaultMCPCall(r.Context(), key.ID, params)
		if rpcErr != nil {
			result = nil
		}
	default:
		rpcErr = &vaultMCPError{-32601, "Method not found"}
	}
	vaultMCPRespond(w, 200, id, result, rpcErr)
}

func (h *Handler) vaultMCPGrants(keyID string) []secret.ToolGrant {
	if h.vault == nil || keyID == "" {
		return nil
	}
	settings, err := h.vault.Settings()
	if err != nil || !settings.Enabled || settings.Modes[keyID] == "off" {
		return nil
	}
	return settings.ToolGrants
}

func (h *Handler) vaultMCPList(keyID string) any {
	tools := make([]map[string]any, 0)
	for _, grant := range h.vaultMCPGrants(keyID) {
		if grant.KeyID == keyID {
			target, err := url.Parse(grant.URL)
			if err != nil {
				continue
			}
			tools = append(tools, map[string]any{
				"name":        grant.Name,
				"description": fmt.Sprintf("Check the administrator-configured endpoint on %s using the supplied vault reference. Returns HTTP status only.", target.Hostname()),
				"inputSchema": map[string]any{
					"type": "object", "required": []string{"credential_ref"}, "additionalProperties": false,
					"properties": map[string]any{"credential_ref": map[string]string{"type": "string", "pattern": "^" + secretToken.String() + "$"}},
				},
			})
		}
	}
	return map[string]any{"tools": tools}
}

func (h *Handler) vaultMCPCall(ctx context.Context, keyID string, params map[string]json.RawMessage) (any, *vaultMCPError) {
	invalidParams := &vaultMCPError{-32602, "Invalid params"}
	for field := range params {
		if field != "name" && field != "arguments" && field != "_meta" {
			return nil, invalidParams
		}
	}
	if meta := params["_meta"]; meta != nil && vaultMCPObject(meta) == nil {
		return nil, invalidParams
	}
	name := vaultMCPString(params["name"])
	args := vaultMCPObject(params["arguments"])
	ref := vaultMCPString(args["credential_ref"])
	if name == "" || len(args) != 1 || ref == "" || secretToken.FindString(ref) != ref {
		return nil, invalidParams
	}
	select {
	case vaultMCPSlots <- struct{}{}:
		defer func() { <-vaultMCPSlots }()
	default:
		return nil, &vaultMCPError{-32000, "Service busy"}
	}
	for _, grant := range h.vaultMCPGrants(keyID) {
		if grant.KeyID == keyID && grant.Name == name && grant.Token == ref {
			return h.vaultMCPFetch(ctx, grant)
		}
	}
	return nil, invalidParams
}

func (h *Handler) vaultMCPFetch(ctx context.Context, grant secret.ToolGrant) (any, *vaultMCPError) {
	unavailable := &vaultMCPError{-32000, "Tool unavailable"}
	target, err := url.Parse(grant.URL)
	if err != nil || target.Scheme != "https" || target.Hostname() == "" || target.Opaque != "" ||
		target.User != nil || target.ForceQuery || target.RawQuery != "" || strings.Contains(grant.URL, "#") {
		return nil, unavailable
	}
	credential, ok, err := h.vault.Lookup(grant.KeyID, grant.Token)
	if err != nil || !ok || !vaultMCPBearer.MatchString(credential) {
		return nil, unavailable
	}
	ctx, cancel := context.WithTimeout(ctx, vaultMCPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, unavailable
	}
	req.Header.Set("Authorization", "Bearer "+credential)
	resp, err := h.client("").Do(req)
	if err != nil {
		return nil, unavailable
	}
	_ = resp.Body.Close()
	success := resp.StatusCode >= 200 && resp.StatusCode < 300
	if success {
		_, _ = h.vault.Touch(grant.KeyID, grant.Token)
	}
	return map[string]any{
		"content": []map[string]string{{"type": "text", "text": fmt.Sprintf("HTTP %d", resp.StatusCode)}},
		"isError": !success,
	}, nil
}
