package admin

import (
	"net/http"
	"strings"
	"time"

	"aigateway/internal/secret"
)

// SetSecretVault attaches the optional conversation secret vault.
func (s *Server) SetSecretVault(vault *secret.Vault) { s.secretVault.Store(vault) }

func (s *Server) secretVaultHasKey(id string) bool {
	if id == "" {
		return false
	}
	for _, key := range s.store.Snapshot().Keys {
		if key.ID == id && !key.Deleted {
			return true
		}
	}
	return false
}

func (s *Server) secretVaultSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		w.Header().Set("Allow", "GET, PUT")
		s.fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	vault := s.secretVault.Load()
	if vault == nil {
		s.fail(w, http.StatusServiceUnavailable, "会话密钥保险库不可用")
		return
	}
	var input struct {
		Enabled *bool  `json:"enabled"`
		Days    *int   `json:"days"`
		KeyID   string `json:"key_id"`
		Mode    string `json:"mode"`
	}
	if r.Method == http.MethodPut {
		if !decode(w, r, &input) {
			return
		}
		if input.Days != nil && (*input.Days < 1 || *input.Days > 3650) {
			s.fail(w, http.StatusBadRequest, "保留天数必须为 1–3650 的整数")
			return
		}
		switch input.Mode {
		case "":
			if input.KeyID != "" || (input.Enabled == nil && input.Days == nil) {
				s.fail(w, http.StatusBadRequest, "缺少保险库设置或 Key 模式")
				return
			}
		case "inherit", "on", "off":
			if input.KeyID == "" {
				s.fail(w, http.StatusBadRequest, "请选择下游 Key")
				return
			}
		default:
			s.fail(w, http.StatusBadRequest, "无效的 Key 模式")
			return
		}
		s.secretVaultSettingsMu.Lock()
		defer s.secretVaultSettingsMu.Unlock()
		if input.KeyID != "" && !s.secretVaultHasKey(input.KeyID) {
			s.fail(w, http.StatusNotFound, "下游 Key 不存在")
			return
		}
	}
	settings, err := vault.Settings()
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "无法读取保险库设置")
		return
	}
	if r.Method == http.MethodPut {
		if input.Enabled != nil {
			settings.Enabled = *input.Enabled
		}
		if input.Days != nil {
			settings.Days = *input.Days
		}
		if input.Mode == "inherit" {
			delete(settings.Modes, input.KeyID)
		} else if input.Mode != "" {
			if settings.Modes == nil {
				settings.Modes = make(map[string]string)
			}
			settings.Modes[input.KeyID] = input.Mode
		}
		if err := vault.SetSettings(settings); err != nil {
			s.fail(w, http.StatusInternalServerError, "无法保存保险库设置")
			return
		}
	}
	modes := make(map[string]string)
	for _, key := range s.store.Snapshot().Keys {
		if !key.Deleted {
			if mode := settings.Modes[key.ID]; mode == "on" || mode == "off" {
				modes[key.ID] = mode
			}
		}
	}
	s.json(w, http.StatusOK, map[string]any{"enabled": settings.Enabled, "days": settings.Days, "modes": modes})
}

func (s *Server) secretVaultEntries(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodDelete {
		w.Header().Set("Allow", "GET, DELETE")
		s.fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	vault := s.secretVault.Load()
	if vault == nil {
		s.fail(w, http.StatusServiceUnavailable, "会话密钥保险库不可用")
		return
	}
	keyID := r.URL.Query().Get("key_id")
	var input struct {
		KeyID string `json:"key_id"`
		Token string `json:"token"`
		Clear bool   `json:"clear"`
	}
	if r.Method == http.MethodDelete {
		if !decode(w, r, &input) {
			return
		}
		if (input.Token == "") != input.Clear || (input.Token != "" && strings.TrimSpace(input.Token) != input.Token) {
			s.fail(w, http.StatusBadRequest, "请提供占位符或明确确认清空")
			return
		}
		keyID = input.KeyID
	}
	if keyID == "" {
		s.fail(w, http.StatusBadRequest, "请选择下游 Key")
		return
	}
	if !s.secretVaultHasKey(keyID) {
		s.fail(w, http.StatusNotFound, "下游 Key 不存在")
		return
	}
	if r.Method == http.MethodDelete {
		if err := vault.Delete(keyID, input.Token); err != nil {
			s.fail(w, http.StatusInternalServerError, "无法删除保险库记录")
			return
		}
		s.json(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	entries, err := vault.List(keyID)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "无法读取保险库记录")
		return
	}
	// Explicitly allowlist the public fields even if the vault entry grows later.
	type entryResponse struct {
		Token      string    `json:"token"`
		KeyID      string    `json:"key_id"`
		Mask       string    `json:"mask"`
		LastUsedAt time.Time `json:"last_used_at"`
		ExpiresAt  time.Time `json:"expires_at"`
	}
	rows := make([]entryResponse, 0, len(entries))
	for _, entry := range entries {
		rows = append(rows, entryResponse{
			Token: entry.Token, KeyID: entry.KeyID, Mask: entry.Mask,
			LastUsedAt: entry.LastUsedAt, ExpiresAt: entry.ExpiresAt,
		})
	}
	s.json(w, http.StatusOK, map[string]any{"entries": rows})
}
