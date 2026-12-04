// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
)

// logLevelVar is the package-level dynamic level used by the default slog handler.
// It defaults to Info so that any log emitted before Load() runs is visible.
var logLevelVar = &slog.LevelVar{} // zero value = Info

func init() {
	// Install the default slog handler at startup so every package that calls
	// slog.Info/Debug/… before Load() uses the TextHandler on stderr.
	installHandler()
}

// installHandler sets slog.Default to a TextHandler on stderr driven by logLevelVar.
func installHandler() {
	h := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLevelVar})
	slog.SetDefault(slog.New(h))
}

// parseLogLevel converts the log level string (PREVIEW_LOG_LEVEL or log.level) (case-insensitive) to an
// slog.Level.  Python-logging parity:
//
//	debug    → slog.LevelDebug  (-4)
//	info     → slog.LevelInfo   (0)
//	warning  → slog.LevelWarn   (4)
//	warn     → slog.LevelWarn   (4)   — alias accepted by Python logging
//	error    → slog.LevelError  (8)
//	critical → slog.LevelError  (8)   — Python CRITICAL has no slog equivalent; map to Error
//
// An empty string returns (Info, nil).
// Any other value returns an error naming the rejected value.
// Use checkLogLevel to also name where the value came from.
func parseLogLevel(raw string) (slog.Level, error) {
	if raw == "" {
		return slog.LevelInfo, nil
	}
	switch strings.ToLower(raw) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warning", "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	case "critical":
		// Python CRITICAL (50) has no slog equivalent; map to slog.LevelError (8).
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf(
			"config: invalid log level %q; accepted: debug, info, warning, warn, error, critical",
			raw,
		)
	}
}

// LogLevelEnv is the environment variable that overrides the log.level key of
// config.properties.
const LogLevelEnv = "PREVIEW_LOG_LEVEL"

// logLevelKey is the registry key of the log level in config.properties.
const logLevelKey = "log.level"

// resolveLogLevel returns the raw log level string and a description of where
// it came from: env LogLevelEnv, then the config.properties value, then the
// registry default.
func resolveLogLevel(fileValue, propPath string) (value, source string) {
	if v := os.Getenv(LogLevelEnv); v != "" {
		return v, LogLevelEnv
	}
	if fileValue != "" {
		return fileValue, logLevelKey + " in " + propPath
	}
	return registeredKeyMap(NamespaceRuntime)[logLevelKey].Default, "default " + logLevelKey
}

// checkLogLevel parses the winning log level value; an invalid one is an error
// that names its source.
func checkLogLevel(value, source string) (slog.Level, error) {
	level, err := parseLogLevel(value)
	if err != nil {
		return level, fmt.Errorf("%w (from %s)", err, source)
	}
	return level, nil
}
