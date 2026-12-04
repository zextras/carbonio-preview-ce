// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/zextras/carbonio-preview-ce/v4/logging"
)

// logLevelVar is the package-level dynamic level used by the installed handler.
// It defaults to Info so that any log emitted before Load() runs is visible.
var logLevelVar = &slog.LevelVar{}

const (
	// LogLevelEnv is the environment variable that overrides the log.level key of
	// config.properties.
	LogLevelEnv = "PREVIEW_LOG_LEVEL"

	logLevelKey          = "log.level"
	logConsoleFormatKey  = "log.console.format"
	logFileEnabledKey    = "log.file.enabled"
	logFilePathKey       = "log.file.path"
	logFileFormatKey     = "log.file.format"
	logFileMaxSizeKey    = "log.file.rotation.max-file-size"
	logFileMaxBackupsKey = "log.file.rotation.max-backup-index"

	defaultLogConsoleFormat = "%d{yyyy-MM-dd HH:mm:ss,SSS} %-5p [%c] %s%n"
	defaultLogFileFormat    = "%d{yyyy-MM-dd HH:mm:ss,SSS} %h %N[%i] %-5p [%c] %s%n"
)

var (
	logFileMu   sync.Mutex
	logFileSink *logging.RotatingFile
)

func init() {
	// Install the default slog handler at startup so every package that calls
	// slog.Info/Debug/… before Load() uses the default console format on stderr.
	pattern, err := logging.ParsePattern(defaultLogConsoleFormat)
	if err != nil {
		panic(err)
	}
	slog.SetDefault(slog.New(logging.NewHandler(logLevelVar, logging.Sink{Pattern: pattern, Writer: os.Stderr})))
}

// LogSettings is the validated logging configuration.
type LogSettings struct {
	Level          slog.Level
	ConsoleFormat  *logging.Pattern
	FileEnabled    bool
	FilePath       string
	FileFormat     *logging.Pattern
	MaxFileSize    int64
	MaxBackupIndex int
}

// parseLogLevel converts the log level string (PREVIEW_LOG_LEVEL or log.level)
// to an slog.Level, case-insensitively: the Quarkus names plus the legacy
// aliases warning and critical (= ERROR). An empty string returns (Info, nil);
// any other value returns an error naming the rejected value.
// Use checkLogLevel to also name where the value came from.
func parseLogLevel(raw string) (slog.Level, error) {
	if raw == "" {
		return slog.LevelInfo, nil
	}
	level, err := logging.ParseLevel(raw)
	if err != nil {
		return slog.LevelInfo, fmt.Errorf("config: invalid %s %q; accepted: %s", logLevelKey, raw, logging.LevelNames)
	}
	return level, nil
}

// resolveRuntimeValue returns the winning value of a runtime key and where it
// came from: the environment variable, the config.properties value or the
// registry default.
func resolveRuntimeValue(key, fileValue, propPath string) (value, source string) {
	env := RuntimeEnvName(key)
	if v := os.Getenv(env); v != "" {
		return v, env
	}
	if fileValue != "" {
		return fileValue, key + " in " + propPath
	}
	return registeredKeyMap(NamespaceRuntime)[key].Default, "default " + key
}

// resolveLogLevel returns the raw log level string and a description of where
// it came from: env LogLevelEnv, then the config.properties value, then the
// registry default.
func resolveLogLevel(fileValue, propPath string) (value, source string) {
	return resolveRuntimeValue(logLevelKey, fileValue, propPath)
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

func resolveLoggingValues(runtimeValues map[string]string, propPath string) map[string]ResolvedValue {
	out := map[string]ResolvedValue{}
	for _, e := range registeredKeys(NamespaceRuntime) {
		v, src := resolveRuntimeValue(e.Key, runtimeValues[e.Key], propPath)
		out[e.Key] = ResolvedValue{Value: v, Source: src}
	}
	return out
}

func invalidLogValue(key string, rv ResolvedValue, reason error) error {
	return fmt.Errorf("config: invalid %s %q: %w (from %s)", key, rv.Value, reason, rv.Source)
}

// buildLogSettings validates every logging value; it does not touch the file system.
func buildLogSettings(vals map[string]ResolvedValue) (LogSettings, error) {
	var s LogSettings
	var err error

	if s.Level, err = checkLogLevel(vals[logLevelKey].Value, vals[logLevelKey].Source); err != nil {
		return s, err
	}

	rv := vals[logConsoleFormatKey]
	if s.ConsoleFormat, err = logging.ParsePattern(rv.Value); err != nil {
		return s, invalidLogValue(logConsoleFormatKey, rv, err)
	}

	rv = vals[logFileEnabledKey]
	switch strings.ToLower(rv.Value) {
	case "true":
		s.FileEnabled = true
	case "false":
	default:
		return s, invalidLogValue(logFileEnabledKey, rv, fmt.Errorf("must be true or false"))
	}

	s.FilePath = vals[logFilePathKey].Value

	rv = vals[logFileFormatKey]
	if s.FileFormat, err = logging.ParsePattern(rv.Value); err != nil {
		return s, invalidLogValue(logFileFormatKey, rv, err)
	}

	rv = vals[logFileMaxSizeKey]
	if s.MaxFileSize, err = logging.ParseSize(rv.Value); err != nil {
		return s, invalidLogValue(logFileMaxSizeKey, rv, err)
	}

	rv = vals[logFileMaxBackupsKey]
	n, convErr := strconv.Atoi(rv.Value)
	if convErr != nil || n < 0 {
		return s, invalidLogValue(logFileMaxBackupsKey, rv, fmt.Errorf("must be an integer >= 0"))
	}
	s.MaxBackupIndex = n
	return s, nil
}

// installLogging opens the log file when enabled and replaces the default slog
// handler. A failure to open the file leaves the current handler untouched.
func installLogging(s LogSettings) error {
	sinks := []logging.Sink{{Pattern: s.ConsoleFormat, Writer: os.Stderr}}
	var file *logging.RotatingFile
	if s.FileEnabled {
		var err error
		file, err = logging.OpenRotatingFile(s.FilePath, s.MaxFileSize, s.MaxBackupIndex)
		if err != nil {
			return fmt.Errorf("config: %w", err)
		}
		sinks = append(sinks, logging.Sink{Pattern: s.FileFormat, Writer: file})
	}
	logLevelVar.Set(s.Level)
	slog.SetDefault(slog.New(logging.NewHandler(logLevelVar, sinks...)))

	logFileMu.Lock()
	old := logFileSink
	logFileSink = file
	logFileMu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	return nil
}
