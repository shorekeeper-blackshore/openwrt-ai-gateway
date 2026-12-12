package admin

import (
	"net/http"

	"aigateway/internal/config"
	"aigateway/internal/protocol"
)

type reasoningBudgetSettings struct {
	Policy     protocol.ReasoningBudgetPolicy `json:"policy"`
	Defaults   protocol.ReasoningBudgetPolicy `json:"defaults"`
	Overridden bool                           `json:"overridden"`
	Levels     []string                       `json:"levels"`
	Protocols  []protocol.ReasoningLevels     `json:"protocols"`
}

func (s *Server) reasoningBudget(w http.ResponseWriter, r *http.Request) {
	var override *protocol.ReasoningBudgetPolicy
	switch r.Method {
	case http.MethodGet:
		override = s.store.Snapshot().ReasoningBudget
	case http.MethodPut:
		var input struct {
			Policy *protocol.ReasoningBudgetPolicy `json:"policy"`
			Reset  bool                            `json:"reset"`
		}
		if !decode(w, r, &input) {
			return
		}
		if input.Reset == (input.Policy != nil) {
			s.fail(w, http.StatusBadRequest, "请提供思考预算策略，或选择恢复默认")
			return
		}
		override = input.Policy
		if override != nil {
			if err := override.Validate(); err != nil {
				s.fail(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		if err := s.store.Update(func(d *config.Data) error {
			d.ReasoningBudget = override
			return nil
		}); err != nil {
			s.fail(w, http.StatusInternalServerError, "无法保存思考预算策略")
			return
		}
	default:
		w.Header().Set("Allow", "GET, PUT")
		s.fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	defaults := protocol.DefaultReasoningBudgetPolicy()
	result := reasoningBudgetSettings{
		Policy: defaults, Defaults: defaults, Overridden: override != nil,
		Levels:    protocol.ReasoningBudgetLevels(),
		Protocols: protocol.ReasoningLevelOptions(),
	}
	if override != nil {
		result.Policy = *override
	}
	s.json(w, http.StatusOK, result)
}
