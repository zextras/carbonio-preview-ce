// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"fmt"
	"log/slog"
	"sort"
	"strings"
)

// ignoredFileKeyWarning returns the WARN message for a config.properties entry
// that cannot be applied, or "" when the key is a declared networking or
// runtime key with a non-blank value.
func ignoredFileKeyWarning(key, value string) string {
	if value == "" {
		return "'" + key + "' in config.properties has a blank value and is ignored"
	}
	if _, ok := registeredKeyMap(NamespaceNetworking)[key]; ok {
		return ""
	}
	if _, ok := registeredKeyMap(NamespaceRuntime)[key]; ok {
		if key == logLevelKey {
			if _, err := parseLogLevel(value); err != nil {
				return "'" + key + "' in config.properties is ignored: '" + value + "' is not a valid log level"
			}
		}
		return ""
	}
	reason := "it is not a declared key of " + ServiceName + "; check the spelling against docs/configs.md"
	switch {
	case strings.HasPrefix(key, NetworkingPrefix):
		reason = "write declared networking keys without the " + NetworkingPrefix + " prefix"
	case strings.HasPrefix(key, ApplicationPrefix) || isApplicationKey(key):
		reason = "application keys belong to Consul KV (" + ServiceName + "/...)"
	}
	return "'" + key + "' in config.properties is ignored: " + reason
}

func isApplicationKey(key string) bool {
	for _, e := range registeredKeys(NamespaceApplication) {
		if e.Key == key || KvPath(e.Key) == key {
			return true
		}
	}
	return false
}

// splitFileValues routes the entries of config.properties: declared networking
// keys and declared runtime keys are returned, everything else is dropped with
// a WARN.
func splitFileValues(all map[string]string) (networking, runtime map[string]string) {
	networking = map[string]string{}
	runtime = map[string]string{}
	netKeys := registeredKeyMap(NamespaceNetworking)

	keys := make([]string, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		if msg := ignoredFileKeyWarning(k, all[k]); msg != "" {
			slog.Warn(msg)
			continue
		}
		if _, ok := netKeys[k]; ok {
			networking[k] = all[k]
		} else {
			runtime[k] = all[k]
		}
	}
	return networking, runtime
}

func fileLoadedMessage(path string, networkingKeys, otherKeys int) string {
	return fmt.Sprintf("config.properties loaded from %s (%d networking keys, %d other keys)", path, networkingKeys, otherKeys)
}
