// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package logging

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"sync"
)

func callerPackage(pc uintptr) string {
	if pc == 0 {
		return ""
	}
	frame, _ := runtime.CallersFrames([]uintptr{pc}).Next()
	fn := frame.Function
	if i := strings.LastIndexByte(fn, '/'); i >= 0 {
		fn = fn[i+1:]
	}
	if i := strings.IndexByte(fn, '.'); i >= 0 {
		fn = fn[:i]
	}
	return fn
}

// Sink is a destination with its own line pattern.
type Sink struct {
	Pattern *Pattern
	Writer  io.Writer
}

type attrRenderer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (a *attrRenderer) Write(p []byte) (int, error) { return a.buf.Write(p) }

// Handler is a slog.Handler writing each record to every sink with the sink's pattern.
type Handler struct {
	level slog.Leveler
	sinks []Sink
	attrs *attrRenderer
	inner slog.Handler
}

// NewHandler builds a Handler whose Enabled follows level.
func NewHandler(level slog.Leveler, sinks ...Sink) *Handler {
	return newHandler(level, sinks, &attrRenderer{})
}

func newHandler(level slog.Leveler, sinks []Sink, ar *attrRenderer) *Handler {
	inner := slog.NewTextHandler(ar, &slog.HandlerOptions{
		Level: slog.Level(-1000),
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 {
				switch a.Key {
				case slog.TimeKey, slog.LevelKey, slog.MessageKey, slog.SourceKey:
					return slog.Attr{}
				}
			}
			return a
		},
	})
	return &Handler{level: level, sinks: sinks, attrs: ar, inner: inner}
}

func (h *Handler) Enabled(_ context.Context, l slog.Level) bool {
	return l >= h.level.Level()
}

func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	attrs := h.renderAttrs(ctx, r)
	var firstErr error
	for _, s := range h.sinks {
		if _, err := io.WriteString(s.Writer, s.Pattern.Format(r, attrs)); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (h *Handler) renderAttrs(ctx context.Context, r slog.Record) string {
	h.attrs.mu.Lock()
	defer h.attrs.mu.Unlock()
	h.attrs.buf.Reset()
	r2 := slog.NewRecord(r.Time, r.Level, r.Message, 0)
	r.Attrs(func(a slog.Attr) bool {
		r2.AddAttrs(a)
		return true
	})
	if err := h.inner.Handle(ctx, r2); err != nil {
		return ""
	}
	s := strings.TrimRight(h.attrs.buf.String(), "\n")
	if s == "" {
		return ""
	}
	return " " + s
}

func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	c := *h
	c.inner = h.inner.WithAttrs(attrs)
	return &c
}

func (h *Handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	c := *h
	c.inner = h.inner.WithGroup(name)
	return &c
}
