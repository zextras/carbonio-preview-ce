// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// Package logging implements the Quarkus-style logging of the service: level
// names, a JBoss pattern subset, size-rotated files and a slog.Handler.
package logging

import (
	"fmt"
	"log/slog"
	"strings"
)

const (
	LevelAll   = slog.LevelDebug - 8
	LevelTrace = slog.LevelDebug - 4
	LevelFatal = slog.LevelError + 4
	LevelOff   = slog.LevelError + 8
)

const LevelNames = "OFF, FATAL, ERROR, WARN, INFO, DEBUG, TRACE, ALL"

// ParseLevel accepts the Quarkus level names case-insensitively plus the legacy
// aliases "warning" and "critical" (= ERROR).
func ParseLevel(raw string) (slog.Level, error) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "OFF":
		return LevelOff, nil
	case "FATAL":
		return LevelFatal, nil
	case "ERROR", "CRITICAL":
		return slog.LevelError, nil
	case "WARN", "WARNING":
		return slog.LevelWarn, nil
	case "INFO":
		return slog.LevelInfo, nil
	case "DEBUG":
		return slog.LevelDebug, nil
	case "TRACE":
		return LevelTrace, nil
	case "ALL":
		return LevelAll, nil
	}
	return slog.LevelInfo, fmt.Errorf("invalid log level %q; accepted: %s", raw, LevelNames)
}

// LevelName returns the Quarkus name of a level, as printed by %p and logged
// at startup; levels between two names take the name below them.
func LevelName(l slog.Level) string {
	switch {
	case l >= LevelOff:
		return "OFF"
	case l >= LevelFatal:
		return "FATAL"
	case l >= slog.LevelError:
		return "ERROR"
	case l >= slog.LevelWarn:
		return "WARN"
	case l >= slog.LevelInfo:
		return "INFO"
	case l >= slog.LevelDebug:
		return "DEBUG"
	case l > LevelAll:
		return "TRACE"
	}
	return "ALL"
}
