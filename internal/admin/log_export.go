package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// ExportLogRecord includes request metadata only. Decimal strings preserve
// exact token counts when consumed by JavaScript's JSON parser.
type ExportLogRecord struct {
	LogRecord
	InputTokens       int64  `json:"input_tokens,string"`
	OutputTokens      int64  `json:"output_tokens,string"`
	TotalTokens       int64  `json:"total_tokens,string"`
	CachedInputTokens *int64 `json:"cached_input_tokens,string,omitempty"`
}

type logExportHeader struct {
	Format                  string `json:"format"`
	Version                 int    `json:"version"`
	SourceID                string `json:"source_id"`
	UpstreamReasoningSource string `json:"upstream_reasoning_source,omitempty"`
}

func (s *Server) exportLogs(w http.ResponseWriter, r *http.Request) {
	if s.metrics == nil {
		s.fail(w, http.StatusServiceUnavailable, "logs unavailable")
		return
	}
	serveLogExport(s, w, r, &s.exportingLogs, logExportHeader{Format: "ai-gateway-request-logs", Version: 1, UpstreamReasoningSource: "response"}, "ai-gateway-logs", s.metrics.ExportLogs)
}

func serveLogExport[T any](s *Server, w http.ResponseWriter, r *http.Request, busy *atomic.Bool, header logExportHeader, filename string, export func(context.Context, func(string, []T) error) error) {
	if !busy.CompareAndSwap(false, true) {
		s.fail(w, http.StatusServiceUnavailable, "another log download is in progress")
		return
	}
	defer busy.Store(false)
	controller := http.NewResponseController(w)
	started := false
	var rowCount int
	err := export(r.Context(), func(source string, rows []T) error {
		if err := r.Context().Err(); err != nil {
			return err
		}
		var page bytes.Buffer
		encoder := json.NewEncoder(&page)
		if !started {
			header.SourceID = source
			if err := encoder.Encode(header); err != nil {
				return err
			}
		}
		for _, row := range rows {
			if err := encoder.Encode(row); err != nil {
				return err
			}
		}
		rowCount += len(rows)
		_ = controller.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if !started {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
			w.Header().Set("Content-Disposition", `attachment; filename="`+filename+"-"+time.Now().UTC().Format("20060102T150405Z")+`.ndjson"`)
			started = true
		}
		if _, err := page.WriteTo(w); err != nil {
			return err
		}
		if len(rows) != 0 {
			return controller.Flush()
		}
		return nil
	})
	if err != nil {
		if !started {
			s.fail(w, http.StatusInternalServerError, "unable to export logs")
		} else {
			panic(http.ErrAbortHandler) // Signal a failed download after the response began.
		}
		return
	}
	_ = controller.SetWriteDeadline(time.Now().Add(30 * time.Second))
	_ = json.NewEncoder(w).Encode(struct {
		End  bool `json:"end"`
		Rows int  `json:"rows"`
	}{End: true, Rows: rowCount})
}

func serveAnalysisAsset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	asset, err := webAssets.ReadFile("web/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	contentType := map[string]string{
		"analysis.html": "text/html; charset=utf-8",
		"analysis.css":  "text/css; charset=utf-8",
		"analysis.js":   "application/javascript; charset=utf-8",
	}
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'none'; worker-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.Header().Set("Content-Type", contentType[name])
	if r.Method == http.MethodGet {
		_, _ = w.Write(asset)
	}
}
