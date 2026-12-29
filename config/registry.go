// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// Package config provides the configuration chain and key registry.
//
//go:generate go run ../cmd/configdocs
package config

import (
	"fmt"
	"sort"
	"sync"
)

// Namespace distinguishes which configuration layer a key belongs to.
type Namespace string

const (
	// NamespaceNetworking identifies networking-layer keys (loaded from the
	// properties file).
	NamespaceNetworking Namespace = "networking"

	// NamespaceApplication identifies application-layer keys (loaded from
	// Consul KV).
	NamespaceApplication Namespace = "application"

	// NamespaceRuntime identifies process-level keys read from the properties
	// file that belong to neither the networking nor the application layer
	// (e.g. log.level).
	NamespaceRuntime Namespace = "runtime"
)

// KeyEntry describes a single configuration key in the registry.
type KeyEntry struct {
	// Key is the dot-notation property name (e.g. "storages.download-api").
	Key string

	// Namespace is the layer this key belongs to.
	Namespace Namespace

	// Default is the hard-coded fallback value used when no env, file, or KV
	// value is present. An empty string means "absent by default".
	Default string

	// IfNotPresent is a human-readable note describing what the runtime
	// behaviour is when no value is configured (used for keys whose effective
	// default is computed at runtime, e.g. "Defaults to the number of CPUs").
	IfNotPresent string

	// Description is a short human-readable explanation of the key's purpose.
	Description string

	// HiddenFromDocs, when true, causes the key to be excluded from the
	// generated docs/configs.md documentation.
	// Use for operator-facing keys that are intentionally undocumented
	// (e.g. internal tuning knobs not intended for general use).
	HiddenFromDocs bool
}

// registry holds all registered keys, guarded by a mutex so that advanced
// modules can safely call RegisterKey from their own init() functions.
var (
	registryMu sync.RWMutex
	registry   []KeyEntry
)

func init() {
	registerCEKeys()
}

// RegisterKey adds a new entry to the global key registry.
// It returns an error if a key with the same Key and Namespace combination is
// already registered, or if the new key's env-var name (EnvName) collides with
// an already-registered entry in the same namespace.
func RegisterKey(e KeyEntry) error {
	registryMu.Lock()
	defer registryMu.Unlock()

	prefix := namespacePrefix(e.Namespace)
	newEnv := EnvName(prefix, e.Key)

	for _, existing := range registry {
		if existing.Namespace != e.Namespace {
			continue
		}
		if existing.Key == e.Key {
			return fmt.Errorf("config: key %q (namespace %s) is already registered", e.Key, e.Namespace)
		}
		if EnvName(prefix, existing.Key) == newEnv {
			return fmt.Errorf("config: key %q and existing key %q (namespace %s) both map to env var %s", e.Key, existing.Key, e.Namespace, newEnv)
		}
	}
	registry = append(registry, e)
	return nil
}

// namespacePrefix returns the config key prefix string for the given namespace,
// matching the constants used by the resolver.
func namespacePrefix(ns Namespace) string {
	switch ns {
	case NamespaceNetworking:
		return NetworkingPrefix
	case NamespaceRuntime:
		return ""
	default:
		return ApplicationPrefix
	}
}

// RegisteredKeys returns a sorted snapshot of all registered keys.
// Keys are sorted alphabetically by Key within the networking and application
// namespaces; runtime keys keep their declaration order. Namespaces come in
// the order networking, runtime, application.  A copy is returned so callers
// cannot mutate the registry.
func RegisteredKeys() []KeyEntry {
	registryMu.RLock()
	defer registryMu.RUnlock()

	out := make([]KeyEntry, len(registry))
	copy(out, registry)

	sort.SliceStable(out, func(i, j int) bool {
		ni, nj := out[i].Namespace, out[j].Namespace
		if ni != nj {
			return namespaceRank(ni) < namespaceRank(nj)
		}
		if ni == NamespaceRuntime {
			return false
		}
		return out[i].Key < out[j].Key
	})

	return out
}

func namespaceRank(ns Namespace) int {
	switch ns {
	case NamespaceNetworking:
		return 0
	case NamespaceRuntime:
		return 1
	default:
		return 2
	}
}

// registeredKeys returns a snapshot of all registered keys for the given namespace.
func registeredKeys(ns Namespace) []KeyEntry {
	registryMu.RLock()
	defer registryMu.RUnlock()

	out := make([]KeyEntry, 0, len(registry))
	for _, e := range registry {
		if e.Namespace == ns {
			out = append(out, e)
		}
	}
	return out
}

// registeredKeyMap returns a map of key→KeyEntry for the given namespace.
func registeredKeyMap(ns Namespace) map[string]KeyEntry {
	keys := registeredKeys(ns)
	m := make(map[string]KeyEntry, len(keys))
	for _, e := range keys {
		m[e.Key] = e
	}
	return m
}

// registerCEKeys adds all CE (Community Edition) configuration keys to the
// registry. Called from init().
func registerCEKeys() {
	networking := []KeyEntry{
		{
			Key:         "carbonio.service.host",
			Namespace:   NamespaceNetworking,
			Default:     "127.78.0.6",
			Description: "Address the HTTP server of the service binds to",
		},
		{
			Key:         "carbonio.service.port",
			Namespace:   NamespaceNetworking,
			Default:     "10000",
			Description: "Port the HTTP server of the service listens on",
		},
		{
			Key:         "carbonio.service-discover.host",
			Namespace:   NamespaceNetworking,
			Default:     "127.0.0.1",
			Description: "Host of the local Consul agent",
		},
		{
			Key:         "carbonio.service-discover.port",
			Namespace:   NamespaceNetworking,
			Default:     "8500",
			Description: "HTTP port of the local Consul agent",
		},
		{
			Key:         "carbonio.storages.host",
			Namespace:   NamespaceNetworking,
			Default:     "127.78.0.6",
			Description: "Host of the carbonio-storages upstream (sidecar)",
		},
		{
			Key:         "carbonio.storages.port",
			Namespace:   NamespaceNetworking,
			Default:     "20000",
			Description: "Port of the carbonio-storages upstream (sidecar)",
		},
		{
			Key:         "carbonio.storages.protocol",
			Namespace:   NamespaceNetworking,
			Default:     "http",
			Description: "Protocol of the carbonio-storages upstream (sidecar): http or https",
		},
		{
			Key:         "carbonio.docs-editor.host",
			Namespace:   NamespaceNetworking,
			Default:     "127.78.0.6",
			Description: "Host of the carbonio-docs-editor upstream (sidecar)",
		},
		{
			Key:         "carbonio.docs-editor.port",
			Namespace:   NamespaceNetworking,
			Default:     "20001",
			Description: "Port of the carbonio-docs-editor upstream (sidecar)",
		},
		{
			Key:         "carbonio.docs-editor.protocol",
			Namespace:   NamespaceNetworking,
			Default:     "http",
			Description: "Protocol of the carbonio-docs-editor upstream (sidecar): http or https",
		},
		{
			Key:         "carbonio.postgresql.host",
			Namespace:   NamespaceNetworking,
			Default:     "127.78.0.6",
			Description: "Host of the PostgreSQL upstream (sidecar)",
		},
		{
			Key:         "carbonio.postgresql.port",
			Namespace:   NamespaceNetworking,
			Default:     "20003",
			Description: "Port of the PostgreSQL upstream (sidecar)",
		},
		{
			Key:         "carbonio.metrics.usage.refresh-interval",
			Namespace:   NamespaceNetworking,
			Default:     "1h",
			Description: "Interval between two refreshes of the usage gauges (carbonio_usage_preview_*), which query the video-preview database. A Go duration such as 1h, 30m or 90s, at least 1s",
		},
	}

	runtime := []KeyEntry{
		{
			Key:         "log.level",
			Namespace:   NamespaceRuntime,
			Default:     "INFO",
			Description: "Root log level: OFF, FATAL, ERROR, WARN, INFO, DEBUG, TRACE or ALL",
		},
		{
			Key:         "log.console.format",
			Namespace:   NamespaceRuntime,
			Default:     defaultLogConsoleFormat,
			Description: "Format of the console lines (journald); %d{...} sets the date and time; supported: %d, %p, %c, %s, %m, %h, %H, %N, %i, %n, %%",
		},
		{
			Key:         "log.file.enabled",
			Namespace:   NamespaceRuntime,
			Default:     "false",
			Description: "Enables the log file",
		},
		{
			Key:         "log.file.path",
			Namespace:   NamespaceRuntime,
			Default:     "/var/log/carbonio/preview/preview.log",
			Description: "Path of the log file; must be writable by the user the service runs as",
		},
		{
			Key:         "log.file.format",
			Namespace:   NamespaceRuntime,
			Default:     defaultLogFileFormat,
			Description: "Format of the log file lines; %d{...} sets the date and time; supported: %d, %p, %c, %s, %m, %h, %H, %N, %i, %n, %%",
		},
		{
			Key:         "log.file.rotation.max-file-size",
			Namespace:   NamespaceRuntime,
			Default:     "10M",
			Description: "Size at which the log file is rotated",
		},
		{
			Key:         "log.file.rotation.max-backup-index",
			Namespace:   NamespaceRuntime,
			Default:     "5",
			Description: "Number of rotated log files kept",
		},
	}

	application := []KeyEntry{
		{
			Key:         "document.enable-preview",
			Namespace:   NamespaceApplication,
			Default:     "true",
			Description: "Enables the full-page document preview",
		},
		{
			Key:         "document.enable-thumbnail",
			Namespace:   NamespaceApplication,
			Default:     "false",
			Description: "Enables document thumbnail generation",
		},
		{
			Key:         "image-document.fetch-timeout-seconds",
			Namespace:   NamespaceApplication,
			Default:     "30",
			Description: "Inactivity window of carbonio-storages transfers (fetch, upload, delete), in seconds; a transfer fails after this long without data; also the upload-body inactivity window and the HTTP server header and idle-connection timeout",
		},
		{
			Key:         "document.conversion-timeout-seconds",
			Namespace:   NamespaceApplication,
			Default:     "15",
			Description: "Max silence while converting a document with Collabora, in seconds; upload and download do not count while data flows",
		},
		{
			Key:         "cache-max-mb",
			Namespace:   NamespaceApplication,
			Default:     "256",
			Description: "Size of the rendered-output cache shared by all preview types (image, PDF, document, video), in MiB; 0 disables it",
		},
		{
			Key:          "image-document.max-concurrent-operations",
			Namespace:    NamespaceApplication,
			Default:      "", // computed at runtime → runtime.NumCPU()
			IfNotPresent: "Number of CPUs",
			Description:  "Max render operations (image, PDF, document and the resize of video previews) running at the same time; only CPU work takes a slot: storage transfers, uploads and document conversions do not; video frame extraction is bounded separately",
		},
		{
			Key:          "document.subprocess-pool-size",
			Namespace:    NamespaceApplication,
			Default:      "", // computed at runtime → runtime.NumCPU()
			IfNotPresent: "Number of CPUs",
			Description:  "Number of PDFium helper subprocesses used for PDF and document rendering; a render takes one after passing image-document/max-concurrent-operations",
		},
		{
			Key:          "video.max-concurrent-extractions",
			Namespace:    NamespaceApplication,
			Default:      "", // computed at runtime → runtime.NumCPU()
			IfNotPresent: "Number of CPUs",
			Description:  "Max video first-frame extractions (ffmpeg probe and decode, one ffmpeg subprocess each) running at the same time; source downloads and frame uploads take no slot",
		},
		// ── Database credentials ─────────────────────────────────────────────
		// Read from Consul KV at runtime inside config.Load() via
		// r.Application.Get("database.credentials.db-*"). Registered here so the
		// KV paths are documented. The secret value is NEVER rendered: Default:""
		// makes the generator emit *(not set)* plus the "If not set" note via the
		// IfNotPresent mechanism, without ever printing the value. Always set by
		// carbonio-preview-db-bootstrap. Mirrors carbonio-tasks-ce.
		{
			Key:          "database.credentials.db-name",
			Namespace:    NamespaceApplication,
			Default:      "",
			IfNotPresent: "Startup fails; always set by the database bootstrap",
			Description:  "Name of the PostgreSQL database",
		},
		{
			Key:          "database.credentials.db-password",
			Namespace:    NamespaceApplication,
			Default:      "",
			IfNotPresent: "Startup fails; always set by the database bootstrap",
			Description:  "Password of the PostgreSQL user",
		},
		{
			Key:          "database.credentials.db-username",
			Namespace:    NamespaceApplication,
			Default:      "",
			IfNotPresent: "Startup fails; always set by the database bootstrap",
			Description:  "Name of the PostgreSQL user",
		},
		// ── Database connection-pool tuning ──────────────────────────────────
		{
			Key:         "database.db-pool-max-size",
			Namespace:   NamespaceApplication,
			Default:     "10",
			Description: "Max connections in the database pool",
		},
		{
			Key:         "database.db-pool-min-size",
			Namespace:   NamespaceApplication,
			Default:     "2",
			Description: "Min connections kept open in the database pool",
		},
		{
			Key:         "database.db-pool-max-lifetime",
			Namespace:   NamespaceApplication,
			Default:     "600000",
			Description: "Max lifetime of a pooled connection, in milliseconds",
		},
		// ── Video worker tuning ───────────────────────────────────────────────
		// NOTE: a separate worker-only concurrency bound is intentionally absent.
		// Total ffmpeg concurrency is governed by video.max-concurrent-extractions
		// (VideoSem), used by the background worker. A separate worker-only
		// concurrency bound was parsed but never used and has been removed.
		{
			Key:         "video.poll-interval-seconds",
			Namespace:   NamespaceApplication,
			Default:     "15",
			Description: "Interval at which the background video worker looks for pending jobs, in seconds",
		},
		{
			Key:         "video.stuck-generation-timeout-seconds",
			Namespace:   NamespaceApplication,
			Default:     "900",
			Description: "Time after which a generation still in GENERATING state is treated as crashed and reclaimed, in seconds",
		},
		{
			Key:         "video.max-attempts",
			Namespace:   NamespaceApplication,
			Default:     "3",
			Description: "Max generation attempts before a video job is marked FAILED",
		},
		// NOTE: vips_concurrency is NOT registered here. It is a libvips
		// internal-threads setting hardcoded to 1 as a plain code constant
		// (config.vipsConcurrency) — not an operator knob, no env var, no KV path.
		// Endpoint-path knobs are hardcoded constants.
	}

	for _, e := range networking {
		if err := RegisterKey(e); err != nil {
			panic(err)
		}
	}
	for _, e := range runtime {
		if err := RegisterKey(e); err != nil {
			panic(err)
		}
	}
	for _, e := range application {
		if err := RegisterKey(e); err != nil {
			panic(err)
		}
	}
}
