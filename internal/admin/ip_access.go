package admin

import (
	"errors"
	"fmt"
	"net/http"

	"aigateway/internal/config"
)

type ipAccessInput struct {
	Mode      string               `json:"mode"`
	Blacklist []ipAccessEntryInput `json:"blacklist"`
	Whitelist []ipAccessEntryInput `json:"whitelist"`
}

type ipAccessEntryInput struct {
	Entry   string `json:"entry"`
	Enabled *bool  `json:"enabled"`
	Range   string `json:"range"` // Accepted for round-tripping a response. Always derived by the server.
}

func parseIPAccessList(name string, input []ipAccessEntryInput) ([]config.IPAccessEntry, error) {
	if input == nil {
		return nil, fmt.Errorf("%s must be an array", name)
	}
	entries := make([]config.IPAccessEntry, 0, len(input))
	for i, entry := range input {
		if entry.Enabled == nil {
			return nil, fmt.Errorf("%s entry %d must specify enabled as a boolean", name, i+1)
		}
		entries = append(entries, config.IPAccessEntry{Entry: entry.Entry, Enabled: *entry.Enabled})
	}
	return entries, nil
}

func parseIPAccess(input *ipAccessInput) (config.IPAccess, error) {
	if input == nil {
		return config.IPAccess{}, nil
	}
	blacklist, err := parseIPAccessList("blacklist", input.Blacklist)
	if err != nil {
		return config.IPAccess{}, err
	}
	whitelist, err := parseIPAccessList("whitelist", input.Whitelist)
	if err != nil {
		return config.IPAccess{}, err
	}
	return config.IPAccess{Mode: input.Mode, Blacklist: blacklist, Whitelist: whitelist}, nil
}

type ipAccessResponseEntry struct {
	config.IPAccessEntry
	Range string `json:"range"`
}

func ipAccessResponsePolicy(policy config.IPAccess) any {
	withRanges := func(entries []config.IPAccessEntry) []ipAccessResponseEntry {
		response := make([]ipAccessResponseEntry, 0, len(entries))
		for _, entry := range entries {
			response = append(response, ipAccessResponseEntry{IPAccessEntry: entry, Range: entry.Range()})
		}
		return response
	}
	return struct {
		Mode      string                  `json:"mode"`
		Blacklist []ipAccessResponseEntry `json:"blacklist"`
		Whitelist []ipAccessResponseEntry `json:"whitelist"`
	}{Mode: policy.Mode, Blacklist: withRanges(policy.Blacklist), Whitelist: withRanges(policy.Whitelist)}
}

func (s *Server) ipAccessResponse(w http.ResponseWriter, policy config.IPAccess) {
	s.json(w, http.StatusOK, ipAccessResponsePolicy(policy))
}

func (s *Server) ipAccess(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.ipAccessResponse(w, s.store.IPAccessPolicy())
	case http.MethodPut:
		var input struct {
			Mode      string               `json:"mode"`
			Blacklist []ipAccessEntryInput `json:"blacklist"`
			Whitelist []ipAccessEntryInput `json:"whitelist"`
		}
		if !decode(w, r, &input) {
			return
		}
		blacklist, err := parseIPAccessList("blacklist", input.Blacklist)
		if err != nil {
			s.fail(w, http.StatusBadRequest, err.Error())
			return
		}
		whitelist, err := parseIPAccessList("whitelist", input.Whitelist)
		if err != nil {
			s.fail(w, http.StatusBadRequest, err.Error())
			return
		}
		policy, err := s.store.SetIPAccess(config.IPAccess{Mode: input.Mode, Blacklist: blacklist, Whitelist: whitelist})
		switch {
		case errors.Is(err, config.ErrInvalidIPAccess):
			s.fail(w, http.StatusBadRequest, err.Error())
		case err != nil:
			s.fail(w, http.StatusInternalServerError, "failed to save IP access policy")
		default:
			s.ipAccessResponse(w, policy)
		}
	default:
		w.Header().Set("Allow", "GET, PUT")
		s.fail(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
