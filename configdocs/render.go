// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// Package configdocs contains the Markdown renderer used by the config-docs
// generator (cmd/configdocs) and by the drift-guard tests.
//
// The Markdown pipe-table format replicates the Java generator in
// carbonio-quarkus-extensions (ExtensionsBootstrapProcessor.generateConfigDocumentation).
package configdocs

import (
	"sort"
	"strings"
)

// RawKey describes a single config key in namespace-agnostic terms.
// Callers pass one per registry entry; BuildDocs separates them by namespace
// and constructs the display keys.
type RawKey struct {
	// Key is the dot-notation key (e.g. "storages.download-api").
	Key string

	// Namespace is "networking", "runtime" or "application".
	Namespace string

	// Default is the hard-coded default; empty means absent.
	Default string

	// IfNotPresent is the note for absent-by-default keys.
	IfNotPresent string

	// Description is the short explanation shown in the Description column.
	Description string

	// HiddenFromDocs, when true, causes this key to be excluded from the
	// rendered documentation output.
	HiddenFromDocs bool
}

// BuildDocs converts a flat slice of RawKey entries (typically from
// config.RegisteredKeys()) into a Docs value ready for rendering.
//
// Keys with HiddenFromDocs=true are silently excluded from the output.
//
// Networking and runtime keys are displayed with their raw dot-notation key.
// Application keys are displayed as Consul KV paths:
//
//	serviceName + "/" + strings.ReplaceAll(key, ".", "/")
//
// This mirrors ExtensionsBootstrapProcessor.addConfigEntries display-key logic.
func BuildDocs(serviceName, shortName string, keys []RawKey) Docs {
	d := Docs{
		ServiceName: serviceName,
		ShortName:   shortName,
	}
	for _, k := range keys {
		if k.HiddenFromDocs {
			continue
		}
		e := Entry{
			Default:      k.Default,
			IfNotPresent: k.IfNotPresent,
			Description:  k.Description,
		}
		switch k.Namespace {
		case "networking":
			e.DisplayKey = k.Key
			d.NetworkingEntries = append(d.NetworkingEntries, e)
		case "runtime":
			e.DisplayKey = k.Key
			d.RuntimeEntries = append(d.RuntimeEntries, e)
		default: // application
			e.DisplayKey = serviceName + "/" + strings.ReplaceAll(k.Key, ".", "/")
			d.ApplicationEntries = append(d.ApplicationEntries, e)
		}
	}
	return d
}

// Entry is a single configuration key for documentation purposes.
type Entry struct {
	// DisplayKey is the key as it should appear in the documentation.
	// For networking entries this is the raw dot-notation key.
	// For application entries this is the Consul KV path
	// (e.g. "carbonio-preview/storages/download-api").
	DisplayKey string

	// Default is the hard-coded fallback value. Empty string means absent.
	Default string

	// IfNotPresent is the note shown when Default is empty and this field is
	// non-empty.  The column is omitted from the table when no entry in the
	// section has this combination.
	IfNotPresent string

	// Description is the short explanation; the column is omitted from the
	// table when no entry in the section has one.
	Description string
}

// SectionDoc holds rendered inputs for one config section.
type SectionDoc struct {
	Entries []Entry

	// keepOrder renders the entries in declaration order instead of sorted.
	keepOrder bool
}

// sort returns a copy of Entries sorted alphabetically by DisplayKey.
func (s SectionDoc) sorted() []Entry {
	out := make([]Entry, len(s.Entries))
	copy(out, s.Entries)
	if s.keepOrder {
		return out
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].DisplayKey < out[j].DisplayKey
	})
	return out
}

// hasIfNotPresent returns true when at least one entry has an empty default
// AND a non-empty IfNotPresent (matching the Java condition).
func (s SectionDoc) hasIfNotPresent() bool {
	for _, e := range s.Entries {
		if e.Default == "" && e.IfNotPresent != "" {
			return true
		}
	}
	return false
}

// hasDescription returns true when at least one entry has a description.
func (s SectionDoc) hasDescription() bool {
	for _, e := range s.Entries {
		if e.Description != "" {
			return true
		}
	}
	return false
}

// Docs groups the sections.
type Docs struct {
	ServiceName        string // e.g. "carbonio-preview"
	ShortName          string // e.g. "preview"
	SidecarEntries     []Entry
	NetworkingEntries  []Entry
	RuntimeEntries     []Entry
	ApplicationEntries []Entry
}

// RenderMd produces the Markdown pipe-table format, matching
// generateConfigDocumentation / appendTable in ExtensionsBootstrapProcessor.
// The output begins with an SPDX HTML comment block (year 2026, Zextras) so
// that the committed docs/configs.md satisfies REUSE/SPDX requirements.
func RenderMd(d Docs) string {
	sidecar := SectionDoc{Entries: d.SidecarEntries, keepOrder: true}
	net := SectionDoc{Entries: d.NetworkingEntries}
	runtime := SectionDoc{Entries: d.RuntimeEntries}
	app := SectionDoc{Entries: d.ApplicationEntries}

	configPropertiesPath := "/etc/carbonio/" + d.ShortName + "/config.properties"

	// spdxBlock is broken across multiple concatenations so that the reuse
	// scanner does not mistake these string literals for SPDX file headers.
	const (
		spdxCopyright = "SPDX-FileCopyright" + "Text: 2026 Zextras <https://www.zextras.com>"
		spdxLicense   = "SPDX-License-Identi" + "fier: AGPL-3.0-only"
	)

	var sb strings.Builder
	sb.WriteString("<!--\n")
	sb.WriteString(spdxCopyright)
	sb.WriteString("\n\n")
	sb.WriteString(spdxLicense)
	sb.WriteString("\n")
	sb.WriteString("-->\n")
	sb.WriteString("\n")
	sb.WriteString("# Default Configuration\n\n")

	if len(sidecar.Entries) > 0 {
		sb.WriteString("## Sidecar Config\n\n")
		sb.WriteString("Overridable by `/etc/zextras/service-discover/" + d.ServiceName + ".env`, one `KEY=value` per line.\n")
		sb.WriteString("Invalid values are ignored and the default is used.\n")
		sb.WriteString("The service-discover hcl is generated from a packaged template by `" + d.ServiceName + " setup`, which applies the changes: do not edit the hcl by hand.\n\n")
		appendMdTable(&sb, sidecar)
	}

	if len(net.Entries) > 0 {
		sb.WriteString("## Networking Config\n\n")
		sb.WriteString("Overridable by `")
		sb.WriteString(configPropertiesPath)
		sb.WriteString("`\n\n")
		sb.WriteString("Keys are written without the `networking-config.` prefix.\n\n")
		appendMdTable(&sb, net)

		sb.WriteString("### Other keys in `")
		sb.WriteString(configPropertiesPath)
		sb.WriteString("`\n\n")
		sb.WriteString("Environment variables still win over this file. A restart is needed.\n\n")
		sb.WriteString("Keys that cannot be applied are ignored, with a warning in the journal: blank values, keys not declared in this document, keys written with the `networking-config.` prefix and Consul KV keys (see Application Config).\n\n")

		if len(runtime.Entries) > 0 {
			appendLogging(&sb, d, runtime)
		}
	}

	if len(app.Entries) > 0 {
		sb.WriteString("## Application Config\n\n")
		sb.WriteString("Overridable by Consul KV\n\n")
		appendMdTable(&sb, app)
	}

	return sb.String()
}

func appendLogging(sb *strings.Builder, d Docs, runtime SectionDoc) {
	envVar := strings.ToUpper(d.ShortName) + "_LOG_LEVEL"
	dropIn := "/etc/systemd/system/" + d.ServiceName + ".service.d/90-logging.conf"

	sb.WriteString("#### Logging\n\n")
	appendMdTable(sb, runtime)
	sb.WriteString("The environment variable `" + envVar + "` takes precedence over `log.level`. An invalid value stops the service at startup, whichever of the two it comes from; only the value that wins is checked.\n\n")
	sb.WriteString("Logs go to stderr and are collected by journald: `journalctl -u " + d.ServiceName + "`.\n\n")
	sb.WriteString("To set the level through the environment variable instead, create a separately named systemd drop-in, `" + dropIn + "`:\n\n")
	sb.WriteString("```ini\n[Service]\nEnvironment=" + envVar + "=DEBUG\n```\n\n")
	sb.WriteString("Then run `systemctl daemon-reload` and restart the service. Do not use `override.conf`: setup rewrites it.\n\n")
}

// appendMdTable renders a single Markdown pipe-table section, identical to
// the Java appendTable method.
func appendMdTable(sb *strings.Builder, sec SectionDoc) {
	entries := sec.sorted()
	showIfN := sec.hasIfNotPresent()
	showDesc := sec.hasDescription()

	header := "| Key | Default"
	rule := "| --- | -------"
	if showIfN {
		header += " | If not set"
		rule += " | ----------"
	}
	if showDesc {
		header += " | Description"
		rule += " | -----------"
	}
	sb.WriteString(header + " |\n")
	sb.WriteString(rule + " |\n")

	for _, e := range entries {
		defaultCol := "*(not set)*"
		if e.Default != "" {
			defaultCol = "`" + e.Default + "`"
		}
		sb.WriteString("| `")
		sb.WriteString(e.DisplayKey)
		sb.WriteString("` | ")
		sb.WriteString(defaultCol)
		if showIfN {
			ifNotSetCol := ""
			if e.Default == "" {
				ifNotSetCol = e.IfNotPresent
			}
			sb.WriteString(" | ")
			sb.WriteString(ifNotSetCol)
		}
		if showDesc {
			sb.WriteString(" | ")
			sb.WriteString(e.Description)
		}
		sb.WriteString(" |\n")
	}

	sb.WriteString("\n")
}
