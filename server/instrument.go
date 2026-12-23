// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zextras/carbonio-preview-ce/v4/metrics"
)

type opMeta struct{ kind, operation string }

var previewOps = map[string]opMeta{
	"getImagePreview":       {"image", "preview"},
	"getImageThumbnail":     {"image", "thumbnail"},
	"postImagePreview":      {"image", "preview"},
	"postImageThumbnail":    {"image", "thumbnail"},
	"getPdfPreview":         {"pdf", "preview"},
	"getPdfThumbnail":       {"pdf", "thumbnail"},
	"postPdfPreview":        {"pdf", "preview"},
	"postPdfThumbnail":      {"pdf", "thumbnail"},
	"getDocumentPreview":    {"document", "preview"},
	"getDocumentThumbnail":  {"document", "thumbnail"},
	"postDocumentPreview":   {"document", "preview"},
	"postDocumentThumbnail": {"document", "thumbnail"},
	"getVideoPreview":       {"video", "preview"},
	"getVideoThumbnail":     {"video", "thumbnail"},
}

func countCacheRequest(op, result string) {
	if m, ok := previewOps[op]; ok {
		metrics.CacheRequest(m.kind, m.operation, result)
	}
}

func observeRender(op string, start time.Time, ok bool) {
	if m, ok2 := previewOps[op]; ok2 {
		metrics.ObserveRender(m.kind, m.operation, start, ok)
	}
}

func registerOperationCalls(api huma.API) {
	for path, item := range api.OpenAPI().Paths {
		for method, op := range map[string]*huma.Operation{
			http.MethodGet: item.Get, http.MethodPut: item.Put, http.MethodPost: item.Post,
			http.MethodDelete: item.Delete, http.MethodOptions: item.Options, http.MethodHead: item.Head,
			http.MethodPatch: item.Patch, http.MethodTrace: item.Trace,
		} {
			if op != nil {
				metrics.SetOperationCall(op.OperationID, method+" "+path)
			}
		}
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusRecorder) WriteHeader(code int) {
	if !w.wrote && (code >= 200 || code == http.StatusSwitchingProtocols) {
		w.status = code
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	if !w.wrote {
		w.status = http.StatusOK
		w.wrote = true
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusRecorder) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func patternTemplate(r *http.Request) string {
	if r.Method == http.MethodConnect {
		return ""
	}
	pattern := r.Pattern
	if i := strings.IndexByte(pattern, ' '); i >= 0 {
		pattern = pattern[i+1:]
	}
	return pattern
}

func routeTemplate(r *http.Request, status int) string {
	if t := patternTemplate(r); t != "" {
		return t
	}
	switch {
	case status == http.StatusNotFound:
		return "NOT_FOUND"
	case status >= 300 && status < 400:
		return "REDIRECTION"
	}
	return "UNKNOWN"
}

func instrument(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		defer func() {
			if p := recover(); p != nil {
				if err, ok := p.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(p)
				}
				route := routeTemplate(r, http.StatusInternalServerError)
				call := "UNKNOWN"
				if t := patternTemplate(r); t != "" {
					call = metrics.Method(r.Method) + " " + t
				}
				slog.Error("handler panicked",
					"method", r.Method, "route", route, "panic", p, "stack", string(debug.Stack()))
				metrics.RecordUnexpected("rest", call, p)
				if !rec.wrote {
					rec.Header().Set("Content-Type", "application/json")
					rec.WriteHeader(http.StatusInternalServerError)
					_, _ = rec.Write([]byte(`{"detail":"Internal Server Error"}`))
				}
			}
			status := rec.status
			if !rec.wrote {
				status = http.StatusOK
			}
			metrics.ObserveHTTP(r.Method, routeTemplate(r, status), status, time.Since(start))
		}()
		next.ServeHTTP(rec, r)
	})
}
