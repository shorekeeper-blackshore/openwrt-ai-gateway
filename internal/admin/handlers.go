package admin

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"aigateway/internal/config"
)

func (s *Server) storeResult(w http.ResponseWriter, e error) {
	if e != nil {
		s.fail(w, 400, e.Error())
		return
	}
	s.json(w, 200, map[string]bool{"ok": true})
}
func (s *Server) model(w http.ResponseWriter, r *http.Request, p string) {
	id := strings.TrimPrefix(p, "/models/")
	if id == p {
		if r.Method != http.MethodDelete {
			s.fail(w, 404, "not found")
			return
		}
		var v struct {
			IDs []string `json:"ids"`
		}
		if decode(w, r, &v) {
			s.storeResult(w, s.deleteModels(v.IDs))
		}
		return
	}
	if r.Method == http.MethodDelete {
		s.storeResult(w, s.deleteModels([]string{id}))
		return
	}
	if r.Method == http.MethodPatch {
		s.setEnabled(w, r, "models", id)
		return
	}
	if r.Method != "PUT" {
		s.fail(w, 405, "method not allowed")
		return
	}
	var input struct {
		config.Model
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &input) {
		return
	}
	v := input.Model
	v.ID = id
	e := s.store.Update(func(d *config.Data) error {
		for i, m := range d.Models {
			if m.ID == id {
				v.Enabled = enabledOr(input.Enabled, m.Enabled)
				d.Models[i] = v
				return nil
			}
		}
		v.Enabled = enabledOr(input.Enabled, true)
		d.Models = append(d.Models, v)
		return nil
	})
	s.storeResult(w, e)
}

func (s *Server) deleteModels(ids []string) error {
	if len(ids) == 0 {
		return errors.New("no model IDs provided")
	}
	return s.store.Update(func(d *config.Data) error { return removeModelRoutes(d, ids, "") })
}

func removeModelRoutes(d *config.Data, ids []string, channelID string) error {
	selected := make(map[string]bool, len(ids))
	for _, id := range ids {
		selected[id] = true
	}
	kept := d.Models[:0]
	for _, model := range d.Models {
		if !selected[model.ID] || (channelID != "" && model.ChannelID != channelID) {
			kept = append(kept, model)
		}
	}
	if len(d.Models)-len(kept) != len(selected) {
		return errors.New("not found")
	}
	d.Models = kept
	for i := range d.Keys {
		models := d.Keys[i].Models
		keptIDs := models[:0]
		for _, id := range models {
			if !selected[id] {
				keptIDs = append(keptIDs, id)
			}
		}
		d.Keys[i].Models = keptIDs
	}
	return nil
}

type keyInput struct {
	Name       string         `json:"name"`
	Models     []string       `json:"models"`
	AllModels  bool           `json:"all_models"`
	Enabled    *bool          `json:"enabled"`
	ExpiresAt  *time.Time     `json:"expires_at"`
	TokenLimit int64          `json:"token_limit"`
	IPAccess   *ipAccessInput `json:"ip_access"`
}

func (s *Server) key(w http.ResponseWriter, r *http.Request, p string) {
	id := strings.TrimPrefix(p, "/keys/")
	if id == p {
		if r.Method != "POST" {
			s.fail(w, 405, "method not allowed")
			return
		}
		var v keyInput
		if !decode(w, r, &v) {
			return
		}
		id, e := newID()
		if e != nil {
			s.fail(w, 500, "internal error")
			return
		}
		token, e := config.RandomToken(32)
		if e != nil {
			s.fail(w, 500, "internal error")
			return
		}
		token = "sk-" + token
		policy, policyErr := parseIPAccess(v.IPAccess)
		if policyErr != nil {
			s.fail(w, http.StatusBadRequest, policyErr.Error())
			return
		}
		if v.IPAccess == nil {
			policy = config.IPAccess{Mode: "off", Blacklist: []config.IPAccessEntry{}, Whitelist: []config.IPAccessEntry{}}
		}
		k := config.Key{ID: id, Name: v.Name, Models: v.Models, AllModels: v.AllModels, Enabled: enabledOr(v.Enabled, true), Digest: config.Digest(token), ExpiresAt: v.ExpiresAt, TokenLimit: v.TokenLimit, IPAccess: policy}
		e = s.store.Update(func(d *config.Data) error { d.Keys = append(d.Keys, k); return nil })
		if e != nil {
			s.fail(w, 400, e.Error())
			return
		}
		s.json(w, 201, map[string]string{"key": token, "id": id})
		return
	}
	if keyID, ok := strings.CutSuffix(id, "/reset-quota"); ok {
		s.resetKeyQuota(w, r, keyID)
		return
	}
	if strings.HasSuffix(id, "/rotate") {
		id = strings.TrimSuffix(id, "/rotate")
		if r.Method != "POST" {
			s.fail(w, 405, "method not allowed")
			return
		}
		token, e := config.RandomToken(32)
		if e != nil {
			s.fail(w, 500, "internal error")
			return
		}
		token = "sk-" + token
		e = s.store.Update(func(d *config.Data) error {
			for i := range d.Keys {
				if d.Keys[i].ID == id && !d.Keys[i].Deleted {
					d.Keys[i].Digest = config.Digest(token)
					return nil
				}
			}
			return errors.New("not found")
		})
		if e != nil {
			s.fail(w, 404, "not found")
			return
		}
		s.json(w, 200, map[string]string{"key": token, "id": id})
		return
	}
	if r.Method == http.MethodPatch {
		s.setEnabled(w, r, "keys", id)
		return
	}
	if r.Method == "DELETE" {
		e := s.store.Update(func(d *config.Data) error {
			for i := range d.Keys {
				if d.Keys[i].ID == id && !d.Keys[i].Deleted {
					copy(d.Keys[i:], d.Keys[i+1:])
					d.Keys[len(d.Keys)-1] = config.Key{}
					d.Keys = d.Keys[:len(d.Keys)-1]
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
	var v keyInput
	if !decode(w, r, &v) {
		return
	}
	policy, policyErr := parseIPAccess(v.IPAccess)
	if policyErr != nil {
		s.fail(w, http.StatusBadRequest, policyErr.Error())
		return
	}
	e := s.store.Update(func(d *config.Data) error {
		for i := range d.Keys {
			if d.Keys[i].ID == id && !d.Keys[i].Deleted {
				d.Keys[i].Name = v.Name
				d.Keys[i].Models = v.Models
				d.Keys[i].AllModels = v.AllModels
				d.Keys[i].Enabled = enabledOr(v.Enabled, d.Keys[i].Enabled)
				d.Keys[i].ExpiresAt = v.ExpiresAt
				d.Keys[i].TokenLimit = v.TokenLimit
				if v.IPAccess != nil {
					d.Keys[i].IPAccess = policy
				}
				return nil
			}
		}
		return errors.New("not found")
	})
	s.storeResult(w, e)
}
func (s *Server) resetKeyQuota(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		s.fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	for _, key := range s.store.Snapshot().Keys {
		if key.ID != id || key.Deleted {
			continue
		}
		if s.metrics == nil {
			s.fail(w, http.StatusServiceUnavailable, "额度计数不可用")
			return
		}
		if err := s.metrics.ResetKeyQuota(id); err != nil {
			s.fail(w, http.StatusInternalServerError, "重置密钥额度失败")
			return
		}
		s.json(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	s.fail(w, http.StatusNotFound, "not found")
}

func removeString(a []string, x string) []string {
	out := a[:0]
	for _, v := range a {
		if v != x {
			out = append(out, v)
		}
	}
	return out
}
func (s *Server) usage(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	withTimeline := query.Get("timeline") == "1"
	if s.metrics == nil {
		response := map[string]any{"rows": []any{}, "from": "", "to": ""}
		if withTimeline {
			response["timeline"] = UsageTimeline{Granularity: "day", Buckets: []string{}, Rows: []UsageTimelineRow{}}
		}
		s.json(w, 200, response)
		return
	}
	now := time.Now().In(s.location)
	// Usage queries are inclusive calendar dates. Use noon as the local
	// anchor so a DST transition that skips midnight cannot change the date.
	today := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, s.location)
	period := query.Get("period")
	from, to := today, today
	switch period {
	case "today", "":
	case "yesterday":
		from = today.AddDate(0, 0, -1)
		to = from
	case "7d":
		from = today.AddDate(0, 0, -6)
	case "30d":
		from = today.AddDate(0, 0, -29)
	case "custom":
		var e error
		from, e = time.ParseInLocation("2006-01-02T15", query.Get("from")+"T12", s.location)
		if e != nil {
			s.fail(w, 400, "invalid date")
			return
		}
		to, e = time.ParseInLocation("2006-01-02T15", query.Get("to")+"T12", s.location)
		if e != nil || to.Before(from) || to.Sub(from) > 366*24*time.Hour {
			s.fail(w, 400, "invalid date range")
			return
		}
	default:
		s.fail(w, 400, "invalid period")
		return
	}
	keyID := query.Get("key_id")
	response := map[string]any{"from": from.Format("2006-01-02"), "to": to.Format("2006-01-02")}
	if withTimeline {
		rows, timeline := s.metrics.UsageWithTimeline(keyID, from, to)
		response["rows"], response["timeline"] = rows, timeline
	} else {
		response["rows"] = s.metrics.Usage(keyID, from, to)
	}
	s.json(w, 200, response)
}
func (s *Server) deleteUsage(w http.ResponseWriter) {
	if s.metrics == nil {
		s.fail(w, http.StatusServiceUnavailable, "用量统计不可用")
		return
	}
	deleted, err := s.metrics.DeleteUsage()
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "清理用量统计失败")
		return
	}
	s.json(w, http.StatusOK, map[string]any{"ok": true, "deleted": deleted})
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	if s.metrics == nil {
		s.json(w, 200, LogPage{Rows: []LogRecord{}})
		return
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		n, e := strconv.Atoi(v)
		if e != nil || n < 1 || n > 500 {
			s.fail(w, 400, "invalid limit")
			return
		}
		limit = n
	}
	query := r.URL.Query()
	s.json(w, 200, s.metrics.Logs(r.Context(), LogQuery{
		KeyID: query.Get("key_id"), Model: query.Get("model"), Channel: query.Get("channel"),
		Limit: limit, Before: query.Get("before"), IncludeFilters: query.Get("include_filters") == "1",
	}))
}
func (s *Server) deleteLogs(w http.ResponseWriter, r *http.Request) {
	if s.metrics == nil {
		s.fail(w, 503, "logs unavailable")
		return
	}
	var before time.Time
	if v := r.URL.Query().Get("before"); v != "" {
		var e error
		before, e = time.Parse(time.RFC3339, v)
		if e != nil {
			s.fail(w, 400, "invalid before timestamp")
			return
		}
	}
	n, e := s.metrics.DeleteLogs(before)
	if e != nil {
		s.fail(w, 500, "operation failed")
		return
	}
	s.json(w, 200, map[string]int{"deleted": n})
}
func (s *Server) retention(w http.ResponseWriter, r *http.Request) {
	var input config.RetentionInput
	if !decode(w, r, &input) {
		return
	}
	var apply func(config.Retention) error
	if s.metrics != nil {
		apply = s.metrics.SetRetention
	}
	if e := s.store.UpdateRetention(input, apply); e != nil {
		s.fail(w, 400, e.Error())
		return
	}
	s.json(w, 200, map[string]bool{"ok": true})
}

// scrubProxyURL can be reused by callers that need a display-safe proxy URL.
func scrubProxyURL(raw string) string {
	u, e := url.Parse(raw)
	if e != nil {
		return ""
	}
	if u.User != nil {
		u.User = nil
	}
	return u.String()
}
