package admin

import (
	"net/http"

	"aigateway/internal/config"
	"aigateway/internal/protocol"
)

func (s *Server) reasoningMappings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut, http.MethodDelete:
		var input struct {
			Overrides protocol.ReasoningMappings `json:"overrides"`
		}
		if r.Method == http.MethodPut {
			if !decode(w, r, &input) {
				return
			}
			if input.Overrides == nil {
				s.fail(w, http.StatusBadRequest, "缺少思考等级映射")
				return
			}
		}
		if err := s.store.Update(func(d *config.Data) error {
			d.ReasoningMappings = input.Overrides
			return nil
		}); err != nil {
			s.fail(w, http.StatusBadRequest, err.Error())
			return
		}
	default:
		w.Header().Set("Allow", "GET, PUT, DELETE")
		s.fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	overrides := s.store.Snapshot().ReasoningMappings
	if overrides == nil {
		overrides = protocol.ReasoningMappings{}
	}
	s.json(w, http.StatusOK, map[string]any{
		"protocols": protocol.ReasoningLevelOptions(),
		"defaults":  protocol.DefaultReasoningMappings(),
		"overrides": overrides,
	})
}
