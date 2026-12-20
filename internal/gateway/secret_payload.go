package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"aigateway/internal/config"
	"aigateway/internal/protocol"
	"aigateway/internal/secret"
)

var errSecretPayload = errors.New("invalid secret payload")

type secretRequest struct {
	vault    *secret.Vault
	key      config.Key
	allowed  map[string]bool
	byValue  map[string]string
	prompt   string
	toolRefs map[string]bool
	failed   bool
	textOnly bool
}

func (h *Handler) SetSecretVault(v *secret.Vault) { h.vault = v }

// The boolean also protects diagnostics if we cannot read the vault policy.
func (h *Handler) secretPolicy(key config.Key) (*secretRequest, bool) {
	if h.vault == nil {
		return nil, false
	}
	cfg, err := h.vault.Settings()
	if err != nil {
		return nil, true
	}
	if !cfg.Enabled || cfg.Modes[key.ID] == "off" {
		return nil, false
	}
	toolRefs := make(map[string]bool)
	for _, grant := range cfg.ToolGrants {
		if grant.KeyID == key.ID {
			toolRefs[grant.Token] = true
		}
	}
	return &secretRequest{vault: h.vault, key: key, allowed: map[string]bool{}, byValue: map[string]string{}, prompt: cfg.EffectivePrompt(), toolRefs: toolRefs}, true
}

func (s *secretRequest) active(store *config.Store) bool {
	for _, k := range store.Snapshot().Keys {
		if k.ID == s.key.ID && k.Enabled && !k.Deleted && k.Digest == s.key.Digest && (k.ExpiresAt == nil || time.Now().Before(*k.ExpiresAt)) {
			set, e := s.vault.Settings()
			return e == nil && set.Enabled && set.Modes[k.ID] != "off"
		}
	}
	return false
}

func (s *secretRequest) touchReferences(store *config.Store) {
	if len(s.allowed) == 0 || !s.active(store) {
		return
	}
	for t := range s.allowed {
		if ok, err := s.vault.Touch(s.key.ID, t); err != nil || !ok {
			delete(s.allowed, t)
		}
	}
}

func (s *secretRequest) restorer(store *config.Store) func(string) string {
	budget := maxResponse / 8 // Bound expansion, including JSON escaping, on the router.
	return func(value string) string {
		return secretToken.ReplaceAllStringFunc(value, func(t string) string {
			// Tool-bound credentials must not enter the agent's transcript through text restoration.
			if !s.textOnly || s.toolRefs[t] || !s.allowed[t] || budget <= 0 || !s.active(store) {
				return t
			}
			raw, ok, e := s.vault.Lookup(s.key.ID, t)
			if e != nil || !ok || len(raw) > budget {
				return t
			}
			if ok, e = s.vault.Touch(s.key.ID, t); e != nil || !ok {
				return t
			}
			budget -= len(raw)
			return raw
		})
	}
}

func (s *secretRequest) save(value string) string {
	if t := s.byValue[value]; t != "" {
		return t
	}
	if len(s.allowed) >= 64 || len(value) > 8<<10 {
		s.failed = true
		return ""
	}
	if value == "" {
		return ""
	}
	t, err := s.vault.Put(s.key.ID, value)
	if err != nil {
		s.failed = true
		return ""
	}
	s.allowed[t] = true
	s.byValue[value] = t
	return t
}

func (s *secretRequest) reference(t string) {
	if s.allowed[t] || len(s.allowed) >= 64 {
		return
	}
	if _, ok, err := s.vault.Lookup(s.key.ID, t); err == nil && ok {
		s.allowed[t] = true
	}
}

func (s *secretRequest) redactText(value string, depth int) (string, error) {
	// When the whole message is JSON, use its decoded fields (including escaped values).
	if depth < 8 && strings.HasPrefix(strings.TrimSpace(value), "{") {
		if root, err := secretObject([]byte(value)); err == nil {
			if s.redactEmbedded(root, depth+1) {
				if b, err := json.Marshal(root); err == nil {
					return string(b), nil
				}
			}
			return value, nil
		}
	}
	var out strings.Builder
	prev := 0
	for _, hit := range findSecrets(value) {
		raw := value[hit.valueStart:hit.valueEnd]
		if hit.reference {
			s.reference(raw)
			continue
		}
		if t := s.save(raw); t != "" {
			out.WriteString(value[prev:hit.start])
			out.WriteString(t)
			prev = hit.end
		}
	}
	if prev == 0 {
		return value, nil
	}
	out.WriteString(value[prev:])
	return out.String(), nil
}

func (s *secretRequest) redactEmbedded(v any, depth int) bool {
	if depth > 32 {
		s.failed = true
		return false
	}
	changed := false
	visit := func(v any) (any, bool) {
		if x, ok := v.(string); ok {
			r, _ := s.redactText(x, depth+1)
			return r, r != x
		}
		return v, s.redactEmbedded(v, depth+1)
	}
	switch x := v.(type) {
	case map[string]any:
		for k, v := range x {
			if secretField(k) && v != nil {
				if txt, ok := v.(string); ok && secretToken.FindString(txt) == txt && txt != "" {
					s.reference(txt)
					continue
				}
				var raw string
				switch t := v.(type) {
				case string:
					raw = t
				case json.Number:
					raw = string(t)
				}
				if raw != "" {
					if t := s.save(raw); t != "" {
						x[k] = t
						changed = true
					}
					continue
				}
			}
			r, c := visit(v)
			x[k] = r
			changed = changed || c
		}
	case []any:
		for i, v := range x {
			r, c := visit(v)
			x[i] = r
			changed = changed || c
		}
	}
	return changed
}

func secretObject(body []byte) (map[string]any, error) {
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	var root map[string]any
	if err := d.Decode(&root); err != nil || root == nil || d.Decode(new(any)) != io.EOF {
		return nil, errSecretPayload
	}
	return root, nil
}
func secretMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func secretArray(v any) []any        { a, _ := v.([]any); return a }

func (s *secretRequest) redactPayload(p protocol.Protocol, body []byte) ([]byte, error) {
	root, err := secretObject(body)
	if err != nil {
		return nil, errSecretPayload
	}
	s.textOnly = pureSecretRequest(p, root)
	changed := s.redactEmbedded(root, 0)
	if s.failed {
		return nil, errSecretPayload
	}
	if !changed {
		return body, nil
	}
	if b, err := json.Marshal(root); err == nil && len(b) <= maxRequest {
		return b, nil
	}
	return nil, errSecretPayload
}
