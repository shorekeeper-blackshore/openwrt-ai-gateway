package admin

import (
	"context"
	"net/http"
	"strconv"
)

type UpstreamErrorQuery struct {
	LogQuery
	Direction string
	Stage     string
	Status    *int
}

type UpstreamErrorDetails struct {
	Direction         string `json:"direction"`
	Stage             string `json:"stage"`
	Summary           string `json:"upstream_error"`
	Detail            string `json:"detail,omitempty"`
	Body              string `json:"upstream_body,omitempty"`
	BodyTruncated     bool   `json:"upstream_body_truncated"`
	UpstreamRequestID string `json:"upstream_request_id,omitempty"`
	ContentType       string `json:"upstream_content_type,omitempty"`
	UpstreamProtocol  string `json:"upstream_protocol,omitempty"`
	UpstreamModel     string `json:"upstream_model,omitempty"`
	Host              string `json:"upstream_host,omitempty"`
	Stream            bool   `json:"stream"`
}

type UpstreamErrorRecord struct {
	LogRecord
	UpstreamErrorDetails
}

type ExportUpstreamErrorRecord struct {
	ExportLogRecord
	UpstreamErrorDetails
}

type UpstreamErrorPage struct {
	Rows       []UpstreamErrorRecord `json:"rows"`
	NextBefore string                `json:"next_before"`
	Bytes      int64                 `json:"bytes"`
	Models     []string              `json:"models,omitempty"`
	Channels   []string              `json:"channels,omitempty"`
	Stages     []string              `json:"stages,omitempty"`
	Statuses   []int                 `json:"upstream_statuses,omitempty"`
}

func validExceptionDirection(direction string) bool {
	return direction == "" || direction == "upstream" || direction == "downstream"
}

func (s *Server) upstreamErrors(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	direction := q.Get("direction")
	if !validExceptionDirection(direction) {
		s.fail(w, http.StatusBadRequest, "invalid direction")
		return
	}
	if s.metrics == nil {
		s.json(w, http.StatusOK, UpstreamErrorPage{Rows: []UpstreamErrorRecord{}})
		return
	}
	query := UpstreamErrorQuery{LogQuery: LogQuery{
		KeyID: q.Get("key_id"), Model: q.Get("model"), Channel: q.Get("channel"),
		Limit: 100, Before: q.Get("before"), IncludeFilters: q.Get("include_filters") == "1",
	}, Stage: q.Get("stage"), Direction: direction}
	if value := q.Get("limit"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil || limit < 1 || limit > 500 {
			s.fail(w, http.StatusBadRequest, "invalid limit")
			return
		}
		query.Limit = limit
	}
	if query.Before != "" {
		id, err := strconv.ParseUint(query.Before, 10, 64)
		if err != nil || id == 0 {
			s.fail(w, http.StatusBadRequest, "invalid before cursor")
			return
		}
	}
	if value := q.Get("upstream_status"); value != "" {
		status, err := strconv.Atoi(value)
		if err != nil || (status != 0 && (status < 100 || status > 999)) {
			s.fail(w, http.StatusBadRequest, "invalid upstream status")
			return
		}
		query.Status = &status
	}
	page, err := s.metrics.UpstreamErrors(r.Context(), query)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "unable to query upstream errors")
		return
	}
	s.json(w, http.StatusOK, page)
}

func (s *Server) exportUpstreamErrors(w http.ResponseWriter, r *http.Request) {
	direction := r.URL.Query().Get("direction")
	if !validExceptionDirection(direction) {
		s.fail(w, http.StatusBadRequest, "invalid direction")
		return
	}
	if s.metrics == nil {
		s.fail(w, http.StatusServiceUnavailable, "upstream errors unavailable")
		return
	}
	serveLogExport(s, w, r, &s.exportingUpstreamErrors, logExportHeader{Format: "ai-gateway-upstream-errors", Version: 1}, "ai-gateway-upstream-errors", func(ctx context.Context, write func(string, []ExportUpstreamErrorRecord) error) error {
		return s.metrics.ExportUpstreamErrors(ctx, direction, write)
	})
}
