// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIgnoredFileKeyWarning(t *testing.T) {
	tests := []struct {
		name, key, value, want string
	}{
		{"blank value", "carbonio.service.port", "", "'carbonio.service.port' in config.properties has a blank value and is ignored"},
		{"blank beats unknown", "foo.bar", "", "'foo.bar' in config.properties has a blank value and is ignored"},
		{"declared networking", "carbonio.service.port", "10001", ""},
		{"declared runtime", "log.level", "debug", ""},
		{"networking prefix", "networking-config.carbonio.service.port", "1", "'networking-config.carbonio.service.port' in config.properties is ignored: write declared networking keys without the networking-config. prefix"},
		{"application prefix", "application-config.cache-max-mb", "1", "'application-config.cache-max-mb' in config.properties is ignored: application keys belong to Consul KV (carbonio-preview/...)"},
		{"registered application key", "cache-max-mb", "1", "'cache-max-mb' in config.properties is ignored: application keys belong to Consul KV (carbonio-preview/...)"},
		{"application kv path", "carbonio-preview/cache-max-mb", "1", "'carbonio-preview/cache-max-mb' in config.properties is ignored: application keys belong to Consul KV (carbonio-preview/...)"},
		{"unknown", "carbonio.service.prot", "1", "'carbonio.service.prot' in config.properties is ignored: it is not a declared key of carbonio-preview; check the spelling against docs/configs.md"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ignoredFileKeyWarning(tt.key, tt.value); got != tt.want {
				t.Errorf("ignoredFileKeyWarning(%q, %q)\n got: %q\nwant: %q", tt.key, tt.value, got, tt.want)
			}
		})
	}
}

func TestSplitFileValues(t *testing.T) {
	net, rt := splitFileValues(map[string]string{
		"carbonio.service.port": "10001",
		"log.level":             "debug",
		"cache-max-mb":          "1",
		"networking-config.carbonio.service.host": "x",
		"foo":                    "bar",
		"carbonio.storages.host": "",
	})
	if len(net) != 1 || net["carbonio.service.port"] != "10001" {
		t.Errorf("networking = %v, want only carbonio.service.port", net)
	}
	if len(rt) != 1 || rt["log.level"] != "debug" {
		t.Errorf("runtime = %v, want only log.level", rt)
	}
}

func TestFileLoadedMessage(t *testing.T) {
	got := fileLoadedMessage("/etc/carbonio/preview/config.properties", 3, 1)
	want := "config.properties loaded from /etc/carbonio/preview/config.properties (3 networking keys, 1 other keys)"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func writeProps(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.properties")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestResolve_UnregisteredFileKeysNotInNetworkingMap(t *testing.T) {
	srv := buildConsulServer(t, nil)
	f := writeProps(t, "carbonio.service.port=10001\nfoo.bar=baz\ncache-max-mb=5\nnetworking-config.carbonio.service.host=x\n")
	r, err := resolveWithConsulServer(t, f, srv)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := r.Networking.Get("carbonio.service.port"); v != "10001" {
		t.Errorf("carbonio.service.port = %q, want 10001", v)
	}
	for _, k := range []string{"foo.bar", "cache-max-mb", "networking-config.carbonio.service.host", "log.level"} {
		if _, ok := r.Networking.Get(k); ok {
			t.Errorf("%q must not be in the networking map", k)
		}
	}
	if v, _ := r.Networking.Get("carbonio.service.host"); v != "127.78.0.6" {
		t.Errorf("carbonio.service.host = %q, want default", v)
	}
}

func TestResolve_LogLevelPrecedence(t *testing.T) {
	srv := buildConsulServer(t, nil)
	withFile := writeProps(t, "log.level=warn\n")

	t.Run("default", func(t *testing.T) {
		t.Setenv(LogLevelEnv, "")
		r, err := resolveWithConsulServer(t, "", srv)
		if err != nil {
			t.Fatal(err)
		}
		if lvl, err := parseLogLevel(r.LogLevel); err != nil || lvl != slog.LevelInfo {
			t.Errorf("level = %v, %v; want Info", lvl, err)
		}
	})
	t.Run("file beats default", func(t *testing.T) {
		t.Setenv(LogLevelEnv, "")
		r, err := resolveWithConsulServer(t, withFile, srv)
		if err != nil {
			t.Fatal(err)
		}
		if lvl, err := parseLogLevel(r.LogLevel); err != nil || lvl != slog.LevelWarn {
			t.Errorf("level = %v, %v; want Warn", lvl, err)
		}
	})
	t.Run("env beats file", func(t *testing.T) {
		t.Setenv(LogLevelEnv, "debug")
		r, err := resolveWithConsulServer(t, withFile, srv)
		if err != nil {
			t.Fatal(err)
		}
		if lvl, err := parseLogLevel(r.LogLevel); err != nil || lvl != slog.LevelDebug {
			t.Errorf("level = %v, %v; want Debug", lvl, err)
		}
	})
	t.Run("blank file value is ignored", func(t *testing.T) {
		t.Setenv(LogLevelEnv, "")
		r, err := resolveWithConsulServer(t, writeProps(t, "log.level=\n"), srv)
		if err != nil {
			t.Fatal(err)
		}
		if lvl, err := parseLogLevel(r.LogLevel); err != nil || lvl != slog.LevelInfo {
			t.Errorf("level = %v, %v; want Info", lvl, err)
		}
	})
	t.Run("invalid file value fails startup naming config.properties", func(t *testing.T) {
		t.Setenv(LogLevelEnv, "")
		f := writeProps(t, "log.level=banana\n")
		_, err := resolveWithConsulServer(t, f, srv)
		if err == nil {
			t.Fatal("expected an error for an invalid log.level in config.properties")
		}
		for _, want := range []string{`"banana"`, "log.level in " + f} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q should contain %q", err, want)
			}
		}
	})
	t.Run("invalid env value fails startup naming the env var", func(t *testing.T) {
		t.Setenv(LogLevelEnv, "banana")
		_, err := resolveWithConsulServer(t, withFile, srv)
		if err == nil {
			t.Fatal("expected an error for an invalid PREVIEW_LOG_LEVEL")
		}
		for _, want := range []string{`"banana"`, "from " + LogLevelEnv} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q should contain %q", err, want)
			}
		}
	})
	t.Run("valid env wins over an invalid file value, which is not validated", func(t *testing.T) {
		t.Setenv(LogLevelEnv, "debug")
		r, err := resolveWithConsulServer(t, writeProps(t, "log.level=banana\n"), srv)
		if err != nil {
			t.Fatal(err)
		}
		if lvl, err := parseLogLevel(r.LogLevel); err != nil || lvl != slog.LevelDebug {
			t.Errorf("level = %v, %v; want Debug", lvl, err)
		}
	})
}
