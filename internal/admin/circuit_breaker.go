package admin

import (
	"net/http"

	"aigateway/internal/config"
	"aigateway/internal/gateway"
)

// CircuitHistoryProvider exposes the live gateway's circuit breaker history.
type CircuitHistoryProvider interface {
	CircuitHistory() []gateway.CircuitEvent
}

type circuitBreakerSettings struct {
	Policy  config.CircuitBreakerPolicy `json:"policy"`
	History []gateway.CircuitEvent      `json:"history"`
}

func (s *Server) circuitBreaker(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		var policy *config.CircuitBreakerPolicy
		if !decode(w, r, &policy) {
			return
		}
		if policy == nil {
			s.fail(w, http.StatusBadRequest, "circuit breaker policy required")
			return
		}
		if err := s.store.Update(func(d *config.Data) error {
			d.CircuitBreaker = *policy
			return nil
		}); err != nil {
			s.storeResult(w, err)
			return
		}
	default:
		w.Header().Set("Allow", "GET, PUT")
		s.fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	result := circuitBreakerSettings{Policy: s.store.Snapshot().CircuitBreaker, History: []gateway.CircuitEvent{}}
	if result.Policy.FallbackModels == nil {
		result.Policy.FallbackModels = []string{}
	}
	if s.circuitHistory != nil {
		if history := s.circuitHistory.CircuitHistory(); history != nil {
			result.History = history
		}
	}
	s.json(w, http.StatusOK, result)
}
