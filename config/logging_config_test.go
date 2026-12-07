// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zextras/carbonio-preview-ce/v4/logging"
)

func TestRuntimeEnvName(t *testing.T) {
	tests := map[string]string{
		"log.level":                          "PREVIEW_LOG_LEVEL",
		"log.console.format":                 "PREVIEW_LOG_CONSOLE_FORMAT",
		"log.file.enabled":                   "PREVIEW_LOG_FILE_ENABLED",
		"log.file.path":                      "PREVIEW_LOG_FILE_PATH",
		"log.file.format":                    "PREVIEW_LOG_FILE_FORMAT",
		"log.file.rotation.max-file-size":    "PREVIEW_LOG_FILE_ROTATION_MAX_FILE_SIZE",
		"log.file.rotation.max-backup-index": "PREVIEW_LOG_FILE_ROTATION_MAX_BACKUP_INDEX",
	}
	for key, want := range tests {
		if got := RuntimeEnvName(key); got != want {
			t.Errorf("RuntimeEnvName(%q) = %q, want %q", key, got, want)
		}
	}
	if LogLevelEnv != RuntimeEnvName(logLevelKey) {
		t.Errorf("LogLevelEnv = %q", LogLevelEnv)
	}
}

func clearLogEnv(t *testing.T) {
	t.Helper()
	for _, e := range registeredKeys(NamespaceRuntime) {
		t.Setenv(RuntimeEnvName(e.Key), "")
	}
}

func TestLoggingDefaults(t *testing.T) {
	clearLogEnv(t)
	vals := resolveLoggingValues(nil, "/p")
	s, err := buildLogSettings(vals)
	if err != nil {
		t.Fatal(err)
	}
	if s.Level != slog.LevelInfo || s.FileEnabled || s.FilePath != "/var/log/carbonio/preview/preview.log" ||
		s.MaxFileSize != 10<<20 || s.MaxBackupIndex != 5 || s.ConsoleFormat == nil || s.FileFormat == nil {
		t.Errorf("unexpected defaults: %+v", s)
	}
	for k, v := range vals {
		if v.Source != "default "+k {
			t.Errorf("%s source = %q", k, v.Source)
		}
	}
}

func TestLoggingKeyPrecedenceAndErrors(t *testing.T) {
	cases := []struct {
		key, good, bad string
	}{
		{"log.level", "debug", "banana"},
		{"log.console.format", "%p %s", "%t"},
		{"log.file.enabled", "true", "maybe"},
		{"log.file.path", "/tmp/x.log", ""},
		{"log.file.format", "%p %s", "%e"},
		{"log.file.rotation.max-file-size", "1M", "0"},
		{"log.file.rotation.max-backup-index", "0", "-1"},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			clearLogEnv(t)
			env := RuntimeEnvName(tc.key)
			file := map[string]string{tc.key: tc.good}

			v, src := resolveRuntimeValue(tc.key, tc.good, "/p")
			if v != tc.good || src != tc.key+" in /p" {
				t.Errorf("file: %q %q", v, src)
			}
			t.Setenv(env, "env-wins")
			v, src = resolveRuntimeValue(tc.key, tc.good, "/p")
			if v != "env-wins" || src != env {
				t.Errorf("env: %q %q", v, src)
			}
			t.Setenv(env, tc.good)
			if _, err := buildLogSettings(resolveLoggingValues(file, "/p")); err != nil {
				t.Errorf("good value rejected: %v", err)
			}
			if tc.bad == "" {
				return
			}
			t.Setenv(env, "")
			_, err := buildLogSettings(resolveLoggingValues(map[string]string{tc.key: tc.bad}, "/p"))
			if err == nil {
				t.Fatalf("bad file value %q accepted", tc.bad)
			}
			for _, want := range []string{tc.key, `"` + tc.bad + `"`, tc.key + " in /p"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("file error %q lacks %q", err, want)
				}
			}
			t.Setenv(env, tc.bad)
			_, err = buildLogSettings(resolveLoggingValues(file, "/p"))
			if err == nil {
				t.Fatalf("bad env value %q accepted", tc.bad)
			}
			for _, want := range []string{tc.key, `"` + tc.bad + `"`, "from " + env} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("env error %q lacks %q", err, want)
				}
			}
		})
	}
}

func TestResolveFailsOnInvalidLoggingKey(t *testing.T) {
	clearLogEnv(t)
	srv := buildConsulServer(t, nil)
	f := writeProps(t, "log.file.rotation.max-file-size=big\n")
	_, err := resolveWithConsulServer(t, f, srv)
	if err == nil || !strings.Contains(err.Error(), "log.file.rotation.max-file-size") || !strings.Contains(err.Error(), "big") {
		t.Fatalf("expected startup failure naming key and value, got %v", err)
	}
}

func TestInstallLoggingWritesBothSinks(t *testing.T) {
	clearLogEnv(t)
	prev := slog.Default()
	t.Cleanup(func() {
		slog.SetDefault(prev)
		logLevelVar.Set(slog.LevelInfo)
		logFileMu.Lock()
		if logFileSink != nil {
			_ = logFileSink.Close()
			logFileSink = nil
		}
		logFileMu.Unlock()
	})

	path := filepath.Join(t.TempDir(), "sub", "preview.log")
	t.Setenv(RuntimeEnvName(logFileEnabledKey), "true")
	t.Setenv(RuntimeEnvName(logFilePathKey), path)
	t.Setenv(RuntimeEnvName(logFileFormatKey), "F %p [%c] %s%n")
	t.Setenv(RuntimeEnvName(logConsoleFormatKey), "C %p %s%n")
	t.Setenv(RuntimeEnvName(logLevelKey), "debug")
	s, err := buildLogSettings(resolveLoggingValues(nil, "/p"))
	if err != nil {
		t.Fatal(err)
	}

	stderr := os.Stderr
	rd, wr, _ := os.Pipe()
	os.Stderr = wr
	err = installLogging(s)
	os.Stderr = stderr
	if err != nil {
		t.Fatal(err)
	}
	slog.Debug("hello", "a", 1)
	wr.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(rd)
	if buf.String() != "C DEBUG hello a=1\n" {
		t.Errorf("console = %q", buf.String())
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "F DEBUG [config] hello a=1\n" {
		t.Errorf("file = %q, %v", b, err)
	}
}

func TestInstallLoggingFileFailureNamesPath(t *testing.T) {
	clearLogEnv(t)
	blocker := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(blocker, "preview.log")
	t.Setenv(RuntimeEnvName(logFileEnabledKey), "true")
	t.Setenv(RuntimeEnvName(logFilePathKey), path)
	s, err := buildLogSettings(resolveLoggingValues(nil, "/p"))
	if err != nil {
		t.Fatal(err)
	}
	if err := installLogging(s); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("expected an error naming %s, got %v", path, err)
	}
}

func TestLevelAliasesAndQuarkusNames(t *testing.T) {
	for in, want := range map[string]slog.Level{"critical": slog.LevelError, "warning": slog.LevelWarn, "TRACE": logging.LevelTrace} {
		if got, err := parseLogLevel(in); err != nil || got != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
}
