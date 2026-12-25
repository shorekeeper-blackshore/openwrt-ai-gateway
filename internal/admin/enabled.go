package admin

import (
	"errors"
	"net/http"

	"aigateway/internal/config"
)

func enabledOr(value *bool, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return *value
}

// setEnabled changes only the state, without replacing credentials or other settings.
func (s *Server) setEnabled(w http.ResponseWriter, r *http.Request, resource, id string) {
	var input struct {
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &input) {
		return
	}
	if input.Enabled == nil {
		s.fail(w, http.StatusBadRequest, "enabled is required")
		return
	}
	notFound := errors.New("not found")
	err := s.store.Update(func(d *config.Data) error {
		switch resource {
		case "channels":
			for i := range d.Channels {
				if d.Channels[i].ID == id {
					d.Channels[i].Disabled = !*input.Enabled
					return nil
				}
			}
		case "models":
			for i := range d.Models {
				if d.Models[i].ID == id {
					d.Models[i].Enabled = *input.Enabled
					return nil
				}
			}
		case "keys":
			for i := range d.Keys {
				if d.Keys[i].ID == id && !d.Keys[i].Deleted {
					d.Keys[i].Enabled = *input.Enabled
					return nil
				}
			}
		}
		return notFound
	})
	if errors.Is(err, notFound) {
		s.fail(w, http.StatusNotFound, err.Error())
		return
	}
	s.storeResult(w, err)
}
