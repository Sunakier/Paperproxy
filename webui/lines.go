package webui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/layou233/zbproxy/v3/lines"
)

type LineController interface {
	Lines() lines.View
	SaveLines(revision string, plan lines.Plan) (lines.View, error)
	LineRuntime() *lines.Runtime
}

func (s *Server) canManageLines(w http.ResponseWriter, r *http.Request) bool {
	if !s.requireAuth(w, r) {
		return false
	}
	if s.config.Lines == nil {
		writeError(w, http.StatusNotImplemented, "线路管理未启用")
		return false
	}
	return true
}

func decodeAdminRequest(w http.ResponseWriter, r *http.Request, body any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if decoder.Decode(body) != nil || decoder.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, "请检查请求格式和字段类型")
		return false
	}
	return true
}

func (s *Server) handleLines(w http.ResponseWriter, r *http.Request) {
	if !s.canManageLines(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.config.Lines.Lines())
	case http.MethodPut:
		var input lines.View
		if !decodeAdminRequest(w, r, &input) {
			return
		}
		view, err := s.config.Lines.SaveLines(input.Revision, input.Plan)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, lines.ErrStale) {
				status = http.StatusConflict
			}
			writeError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, view)
	default:
		w.Header().Set("Allow", "GET, PUT")
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	if !s.canManageLines(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req lines.Request
	if !decodeAdminRequest(w, r, &req) {
		return
	}
	runtime := s.config.Lines.LineRuntime()
	ctx, cancel := context.WithTimeout(r.Context(), 36*time.Second)
	defer cancel()
	switch r.URL.Path {
	case "/api/lines/dns":
		start := time.Now()
		ips, err := runtime.DNS(ctx, req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ips": ips, "durationMs": float64(time.Since(start)) / float64(time.Millisecond)})
	case "/api/lines/probe":
		results, err := runtime.Probe(ctx, req, true)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": results})
	case "/api/lines/mtr":
		report, err := runtime.Trace(ctx, req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, report)
	}
}
