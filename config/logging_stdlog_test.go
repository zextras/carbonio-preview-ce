// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"bytes"
	"log"
	"log/slog"
	"testing"

	"github.com/zextras/carbonio-preview-ce/v4/logging"
)

func TestStandardLogCallsCarryTheCallerPackage(t *testing.T) {
	prev := slog.Default()
	prevFlags := log.Flags()
	t.Cleanup(func() {
		slog.SetDefault(prev)
		log.SetFlags(prevFlags)
	})
	pattern, err := logging.ParsePattern("[%c] %s%n")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	setDefaultHandler(logging.NewHandler(&slog.LevelVar{}, logging.Sink{Pattern: pattern, Writer: &buf}))

	log.Printf("render failed: %v", "boom")

	if got, want := buf.String(), "[config] render failed: boom\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
