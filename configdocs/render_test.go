// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package configdocs_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/zextras/carbonio-preview-ce/v4/config"
	"github.com/zextras/carbonio-preview-ce/v4/configdocs"
)

// -- Drift-guard tests ---------------------------------------------------------
//
// docs/configs.md is build-time generated OUTPUT: nothing embeds it and nothing
// reads it back at runtime. These guards are therefore the only thing tying the
// committed file to the live registry, and they are what makes CI's
// "Verify Build Outputs" gate meaningful. They read the file from disk on
// purpose -- that is the artefact under guard.

// committedConfigsMd reads the committed docs/configs.md from disk.
func committedConfigsMd(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "docs", "configs.md"))
	if err != nil {
		t.Fatalf("could not read docs/configs.md: %v", err)
	}
	return string(b)
}

// repoRoot walks up from this test file's directory to find the directory
// containing go.mod.
func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not determine test file path")
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate repo root (go.mod not found)")
		}
		dir = parent
	}
}

// TestDriftGuard_ConfigsMd_RuntimeRender verifies that config.ConfigsMd() --
// the exact string `carbonio-preview --setup <url>` prints, rendered at runtime
// from the compiled-in registry -- is byte-for-byte identical to the committed
// docs/configs.md. This is what replaced the old go:embed of docs/configs.md:
// the operator-facing output must not silently diverge from the documented file
// now that they are produced by two separate invocations of the same renderer.
func TestDriftGuard_ConfigsMd_RuntimeRender(t *testing.T) {
	want := committedConfigsMd(t)
	got := config.ConfigsMd()
	if got != want {
		t.Errorf("config.ConfigsMd() (what --setup prints) has drifted from docs/configs.md.\n"+
			"Run: go run ./cmd/configdocs\n\n"+
			"--- want (committed) ---\n%s\n--- got (runtime render) ---\n%s",
			want, got)
	}
}

// TestDriftGuard_ConfigsMd verifies that rendering the live registry produces
// output that is byte-for-byte identical to the committed docs/configs.md.
func TestDriftGuard_ConfigsMd(t *testing.T) {
	want := committedConfigsMd(t)
	got := configdocs.RenderMd(config.DocsFromRegistry())
	if got != want {
		t.Errorf("docs/configs.md has drifted from the registry.\n"+
			"Run: go run ./cmd/configdocs\n\n"+
			"--- want (committed) ---\n%s\n--- got (rendered) ---\n%s",
			want, got)
	}
}

// TestDriftGuard_Mutation verifies that mutating the registry (by using a
// modified key list) produces DIFFERENT output, proving the drift-guard is
// not vacuously passing.
func TestDriftGuard_Mutation(t *testing.T) {
	// Build docs with an extra key injected -- output must differ from committed.
	keys := config.RegisteredKeys()
	raw := make([]configdocs.RawKey, len(keys)+1)
	for i, k := range keys {
		raw[i] = configdocs.RawKey{
			Key:          k.Key,
			Namespace:    string(k.Namespace),
			Default:      k.Default,
			IfNotPresent: k.IfNotPresent,
		}
	}
	raw[len(keys)] = configdocs.RawKey{
		Key:       "zzz-extra-sentinel-key",
		Namespace: "application",
		Default:   "sentinel",
	}
	mutatedDocs := configdocs.BuildDocs(config.ServiceName, config.ShortName, raw)

	got := configdocs.RenderMd(mutatedDocs)
	committed := committedConfigsMd(t)
	if got == committed {
		t.Error("mutated registry produced identical output -- drift-guard cannot detect drift")
	}
}

// -- Unit tests ----------------------------------------------------------------

// TestAlphabeticalOrder verifies that entries are sorted alphabetically by
// DisplayKey regardless of registration order.
func TestAlphabeticalOrder(t *testing.T) {
	docs := configdocs.BuildDocs("carbonio-svc", "svc", []configdocs.RawKey{
		{Key: "zebra", Namespace: "application", Default: "z"},
		{Key: "alpha", Namespace: "application", Default: "a"},
		{Key: "middle", Namespace: "application", Default: "m"},
	})
	md := configdocs.RenderMd(docs)

	idxAlpha := strings.Index(md, "carbonio-svc/alpha")
	idxMiddle := strings.Index(md, "carbonio-svc/middle")
	idxZebra := strings.Index(md, "carbonio-svc/zebra")

	if idxAlpha < 0 || idxMiddle < 0 || idxZebra < 0 {
		t.Fatalf("expected all keys in output; got:\n%s", md)
	}
	if !(idxAlpha < idxMiddle && idxMiddle < idxZebra) {
		t.Errorf("keys not in alphabetical order: alpha=%d middle=%d zebra=%d\n%s",
			idxAlpha, idxMiddle, idxZebra, md)
	}
}

// TestNotSetRendering verifies that an empty Default is rendered as
// "*(not set)*" in the md output.
func TestNotSetRendering(t *testing.T) {
	docs := configdocs.BuildDocs("carbonio-svc", "svc", []configdocs.RawKey{
		{Key: "empty-key", Namespace: "application", Default: "", IfNotPresent: "some note"},
		{Key: "set-key", Namespace: "application", Default: "val"},
	})

	md := configdocs.RenderMd(docs)
	if !strings.Contains(md, "*(not set)*") {
		t.Errorf("md: expected '*(not set)*' for empty default; got:\n%s", md)
	}
	// Non-empty default should be backtick-quoted.
	if !strings.Contains(md, "`val`") {
		t.Errorf("md: expected backtick-quoted value; got:\n%s", md)
	}
}

// TestConditionalThirdColumn_Present verifies the "If not set" column is
// present when at least one entry has empty default + non-empty IfNotPresent.
func TestConditionalThirdColumn_Present(t *testing.T) {
	docs := configdocs.BuildDocs("carbonio-svc", "svc", []configdocs.RawKey{
		{Key: "a", Namespace: "application", Default: ""},
		{Key: "b", Namespace: "application", Default: "", IfNotPresent: "some note"},
	})
	md := configdocs.RenderMd(docs)
	if !strings.Contains(md, "If not set") {
		t.Errorf("md: expected 'If not set' column; got:\n%s", md)
	}
}

// TestConditionalThirdColumn_Absent verifies the "If not set" column is
// OMITTED when no entry has empty default AND non-empty IfNotPresent.
func TestConditionalThirdColumn_Absent(t *testing.T) {
	docs := configdocs.BuildDocs("carbonio-svc", "svc", []configdocs.RawKey{
		{Key: "a", Namespace: "application", Default: "val1"},
		{Key: "b", Namespace: "application", Default: "val2"},
	})
	md := configdocs.RenderMd(docs)
	if strings.Contains(md, "If not set") {
		t.Errorf("md: expected NO 'If not set' column when no entry qualifies; got:\n%s", md)
	}
}

// TestConditionalThirdColumn_EmptyDefaultNoNote verifies that an entry with
// empty default but EMPTY IfNotPresent does NOT trigger the third column.
func TestConditionalThirdColumn_EmptyDefaultNoNote(t *testing.T) {
	docs := configdocs.BuildDocs("carbonio-svc", "svc", []configdocs.RawKey{
		{Key: "no-note", Namespace: "application", Default: "", IfNotPresent: ""},
		{Key: "has-val", Namespace: "application", Default: "present"},
	})
	md := configdocs.RenderMd(docs)
	if strings.Contains(md, "If not set") {
		t.Errorf("empty IfNotPresent should NOT trigger third column; got:\n%s", md)
	}
}

// TestConditionalThirdColumn_PerSection verifies asymmetric behaviour: the
// networking section has no (not set) entries so uses 2 columns, while the
// application section uses 3 columns.  This is the actual behaviour with the
// current preview registry keys.
func TestConditionalThirdColumn_PerSection(t *testing.T) {
	// Networking: all have defaults -> 2 columns.
	// Application: one has empty default + IfNotPresent -> 3 columns.
	docs := configdocs.BuildDocs("carbonio-preview", "preview", []configdocs.RawKey{
		{Key: "carbonio.service.host", Namespace: "networking", Default: "127.0.0.1"},
		{Key: "workers", Namespace: "application", Default: "2"},
		{Key: "document.subprocess-pool-size", Namespace: "application", Default: "", IfNotPresent: "Defaults to CPUs"},
	})
	md := configdocs.RenderMd(docs)

	// Split into sections by looking at the section headers.
	netStart := strings.Index(md, "## Networking Config")
	appStart := strings.Index(md, "## Application Config")
	if netStart < 0 || appStart < 0 {
		t.Fatalf("section headers not found:\n%s", md)
	}
	netSection := md[netStart:appStart]
	appSection := md[appStart:]

	if strings.Contains(netSection, "If not set") {
		t.Errorf("networking section should NOT have 'If not set' column; got:\n%s", netSection)
	}
	if !strings.Contains(appSection, "If not set") {
		t.Errorf("application section SHOULD have 'If not set' column; got:\n%s", appSection)
	}
}

// TestKvPathDisplay verifies application keys are shown as Consul KV paths.
func TestKvPathDisplay(t *testing.T) {
	docs := configdocs.BuildDocs("carbonio-preview", "preview", []configdocs.RawKey{
		{Key: "storages.download-api", Namespace: "application", Default: "download"},
		{Key: "image-document.fetch-timeout-seconds", Namespace: "application", Default: "30"},
	})
	md := configdocs.RenderMd(docs)
	if !strings.Contains(md, "carbonio-preview/storages/download-api") {
		t.Errorf("expected KV path 'carbonio-preview/storages/download-api'; got:\n%s", md)
	}
	if !strings.Contains(md, "carbonio-preview/image-document/fetch-timeout-seconds") {
		t.Errorf("expected KV path 'carbonio-preview/image-document/fetch-timeout-seconds'; got:\n%s", md)
	}
	// Networking keys should appear as raw dot-notation.
	docs2 := configdocs.BuildDocs("carbonio-preview", "preview", []configdocs.RawKey{
		{Key: "carbonio.service.host", Namespace: "networking", Default: "127.0.0.1"},
	})
	md2 := configdocs.RenderMd(docs2)
	if !strings.Contains(md2, "carbonio.service.host") {
		t.Errorf("networking key should appear as raw dot-notation; got:\n%s", md2)
	}
}

// TestHiddenFromDocs_Filtered verifies that keys with HiddenFromDocs=true are
// excluded from the md rendered output.
func TestHiddenFromDocs_Filtered(t *testing.T) {
	docs := configdocs.BuildDocs("carbonio-svc", "svc", []configdocs.RawKey{
		{Key: "visible-key", Namespace: "application", Default: "v"},
		{Key: "hidden-key", Namespace: "application", Default: "h", HiddenFromDocs: true},
	})

	md := configdocs.RenderMd(docs)
	if strings.Contains(md, "hidden-key") {
		t.Errorf("md: HiddenFromDocs key must not appear in output; got:\n%s", md)
	}
	if !strings.Contains(md, "visible-key") {
		t.Errorf("md: visible key must appear in output; got:\n%s", md)
	}
}

// TestTimeoutKeysPresentInGeneratedDocs verifies that the live registry's
// timeout keys ("image-document/fetch-timeout-seconds", "document/conversion-timeout-seconds")
// ARE present in the rendered md output. They are documented (not hidden) because
// the V1 upgrade migration carries an operator's customized timeout into these
// Consul KV keys, so operators must be able to discover them.
func TestTimeoutKeysPresentInGeneratedDocs(t *testing.T) {
	md := configdocs.RenderMd(config.DocsFromRegistry())

	for _, key := range []string{
		"carbonio-preview/image-document/fetch-timeout-seconds",
		"carbonio-preview/document/conversion-timeout-seconds",
	} {
		if !strings.Contains(md, key) {
			t.Errorf("md: documented key %q must appear in output but is missing:\n%s", key, md)
		}
	}
}

// TestRenderMd_TrailingNewline verifies the Markdown output ends with a blank
// line after the last table.
func TestRenderMd_TrailingNewline(t *testing.T) {
	docs := configdocs.BuildDocs("carbonio-svc", "svc", []configdocs.RawKey{
		{Key: "k", Namespace: "application", Default: "v"},
	})
	md := configdocs.RenderMd(docs)
	if !strings.HasSuffix(md, "\n\n") {
		t.Errorf("expected output to end with '\\n\\n'; got %q (last 10 chars: %q)",
			md, md[max(0, len(md)-10):])
	}
}

func TestDescriptionColumn_PresentOnlyWhenSomeEntryHasOne(t *testing.T) {
	with := configdocs.RenderMd(configdocs.BuildDocs("carbonio-svc", "svc", []configdocs.RawKey{
		{Key: "a", Namespace: "application", Default: "1", Description: "explained"},
		{Key: "b", Namespace: "application", Default: "2"},
	}))
	if !strings.Contains(with, "| Key | Default | Description |\n| --- | ------- | ----------- |\n") {
		t.Errorf("expected Description column; got:\n%s", with)
	}
	if !strings.Contains(with, "| `carbonio-svc/a` | `1` | explained |\n| `carbonio-svc/b` | `2` |  |\n") {
		t.Errorf("unexpected rows; got:\n%s", with)
	}

	without := configdocs.RenderMd(configdocs.BuildDocs("carbonio-svc", "svc", []configdocs.RawKey{
		{Key: "a", Namespace: "application", Default: "1"},
	}))
	if strings.Contains(without, "Description") {
		t.Errorf("expected no Description column; got:\n%s", without)
	}
}

func TestDescriptionColumn_AfterIfNotSet(t *testing.T) {
	md := configdocs.RenderMd(configdocs.BuildDocs("carbonio-svc", "svc", []configdocs.RawKey{
		{Key: "a", Namespace: "application", IfNotPresent: "note", Description: "d"},
	}))
	want := "| Key | Default | If not set | Description |\n| --- | ------- | ---------- | ----------- |\n| `carbonio-svc/a` | *(not set)* | note | d |\n\n"
	if !strings.Contains(md, want) {
		t.Errorf("want table %q in:\n%s", want, md)
	}
}

func TestRenderMd_SectionOrder(t *testing.T) {
	md := config.ConfigsMd()
	markers := []string{
		"# Default Configuration\n",
		"\n## Sidecar Config\n",
		"\n## Logging Config\n",
		"\n## Networking Config\n",
		"\n## Application Config\n",
	}
	prev := -1
	for _, m := range markers {
		i := strings.Index(md, m)
		if i < 0 {
			t.Fatalf("marker %q missing", m)
		}
		if i <= prev {
			t.Errorf("marker %q out of order", m)
		}
		prev = i
	}
	for _, want := range []string{
		"| `CHECK_TIMEOUT` | `1s` | Timeout of the Consul health check |\n| `CHECK_INTERVAL` | `5s` | Interval between two Consul health checks |\n\n",
		"| `log.level` | `INFO` | ",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, gone := range []string{
		"Other keys in",
		"#### Logging",
		"90-logging.conf",
		"override.conf",
		"PREVIEW_LOG_LEVEL=DEBUG",
	} {
		if strings.Contains(md, gone) {
			t.Errorf("removed text %q still present", gone)
		}
	}
}

func TestLoggingConfigSection(t *testing.T) {
	md := config.ConfigsMd()
	logStart := strings.Index(md, "## Logging Config\n")
	netStart := strings.Index(md, "## Networking Config\n")
	if logStart < 0 || netStart < 0 || logStart > netStart {
		t.Fatalf("Logging Config must precede Networking Config (log=%d net=%d)", logStart, netStart)
	}
	section := md[logStart:netStart]
	want := "## Logging Config\n\n" +
		"Logs are visible by default with `journalctl -u carbonio-preview`.\n\n" +
		"Overridable by `/etc/carbonio/preview/config.properties`\n\n" +
		"| Key | Default | Description |\n| --- | ------- | ----------- |\n" +
		"| `log.level` | `INFO` | "
	if !strings.HasPrefix(section, want) {
		t.Errorf("unexpected Logging Config section:\n%s", section)
	}
	var keys []string
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(line, "| `") {
			keys = append(keys, strings.SplitN(line, "`", 3)[1])
		}
	}
	wantKeys := []string{
		"log.level", "log.console.format", "log.file.enabled", "log.file.path",
		"log.file.format", "log.file.rotation.max-file-size", "log.file.rotation.max-backup-index",
	}
	if strings.Join(keys, ",") != strings.Join(wantKeys, ",") {
		t.Errorf("Logging Config keys = %v, want %v", keys, wantKeys)
	}
}

func TestLoggingConfigSection_Synthetic(t *testing.T) {
	md := configdocs.RenderMd(configdocs.BuildDocs("carbonio-svc", "svc", []configdocs.RawKey{
		{Key: "log.level", Namespace: "runtime", Default: "INFO", Description: "level"},
		{Key: "net.host", Namespace: "networking", Default: "h"},
	}))
	want := "## Logging Config\n\nLogs are visible by default with `journalctl -u carbonio-svc`.\n\n" +
		"Overridable by `/etc/carbonio/svc/config.properties`\n\n" +
		"| Key | Default | Description |\n| --- | ------- | ----------- |\n| `log.level` | `INFO` | level |\n\n## Networking Config\n"
	if !strings.Contains(md, want) {
		t.Errorf("want %q in:\n%s", want, md)
	}

	noLog := configdocs.RenderMd(configdocs.BuildDocs("carbonio-svc", "svc", []configdocs.RawKey{
		{Key: "net.host", Namespace: "networking", Default: "h"},
	}))
	if strings.Contains(noLog, "Logging Config") {
		t.Errorf("Logging Config must be omitted without runtime keys:\n%s", noLog)
	}
}

func TestConfigsMd_NoSPDXHeaderAndNoPrefixSentence(t *testing.T) {
	md := config.ConfigsMd()
	if strings.HasPrefix(md, "<!--") || strings.Contains(md, "SPDX") {
		t.Error("generated docs must not carry an SPDX header")
	}
	if strings.Contains(md, "Keys are written") {
		t.Error("the networking prefix sentence must be gone")
	}
	var order []string
	for _, h := range []string{"## Sidecar Config", "## Logging Config", "## Networking Config", "## Application Config"} {
		i := strings.Index(md, h)
		if i < 0 {
			t.Fatalf("section %q missing", h)
		}
		order = append(order, h)
		if len(order) > 1 && i < strings.Index(md, order[len(order)-2]) {
			t.Errorf("section %q out of order", h)
		}
	}
}
