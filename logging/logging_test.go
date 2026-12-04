// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package logging

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseLevel(t *testing.T) {
	tests := map[string]slog.Level{
		"OFF": LevelOff, "off": LevelOff, "FATAL": LevelFatal, "ERROR": slog.LevelError,
		"Warn": slog.LevelWarn, "INFO": slog.LevelInfo, "debug": slog.LevelDebug,
		"TRACE": LevelTrace, "ALL": LevelAll, "warning": slog.LevelWarn, "CRITICAL": slog.LevelError,
	}
	for in, want := range tests {
		got, err := ParseLevel(in)
		if err != nil || got != want {
			t.Errorf("ParseLevel(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"verbose", "42", ""} {
		_, err := ParseLevel(bad)
		if err == nil || !strings.Contains(err.Error(), "OFF, FATAL, ERROR, WARN, INFO, DEBUG, TRACE, ALL") {
			t.Errorf("ParseLevel(%q) error = %v", bad, err)
		}
	}
	if !(LevelTrace < slog.LevelDebug && LevelAll < LevelTrace && LevelFatal > slog.LevelError && LevelOff > LevelFatal) {
		t.Error("level ordering")
	}
}

func TestLevelName(t *testing.T) {
	tests := map[slog.Level]string{
		LevelOff: "OFF", LevelAll: "ALL", LevelTrace: "TRACE", slog.LevelDebug: "DEBUG", slog.LevelInfo: "INFO",
		slog.LevelWarn: "WARN", slog.LevelError: "ERROR", LevelFatal: "FATAL",
	}
	for l, want := range tests {
		if got := LevelName(l); got != want {
			t.Errorf("LevelName(%v) = %s, want %s", l, got, want)
		}
	}
}

func rec(level slog.Level, msg string, pc uintptr) slog.Record {
	return slog.NewRecord(time.Date(2026, 3, 4, 5, 6, 7, 8_000_000, time.Local), level, msg, pc)
}

func format(t *testing.T, pat string, r slog.Record, attrs string) string {
	t.Helper()
	p, err := ParsePattern(pat)
	if err != nil {
		t.Fatalf("ParsePattern(%q): %v", pat, err)
	}
	return p.Format(r, attrs)
}

func TestPatternConversions(t *testing.T) {
	r := rec(slog.LevelWarn, "hello", 0)
	host, _ := os.Hostname()
	short, _, _ := strings.Cut(host, ".")
	tests := []struct{ pat, want string }{
		{"%d", "2026-03-04 05:06:07,008"},
		{"%d{yyyy/MM/dd}", "2026/03/04"},
		{"%d{yy-M-d H:m:s}", "26-3-4 5:6:7"},
		{"%d{HH'h'mm 'o''clock' SSS}", "05h06 o'clock 008"},
		{"%p", "WARN"},
		{"%c|", "|"},
		{"%s", "hello"},
		{"%m", "hello"},
		{"%h", short},
		{"%H", host},
		{"%N", filepath.Base(os.Args[0])},
		{"%i", ""},
		{"a%%b%nc", "a%b\nc"},
		{"%-6p|", "WARN  |"},
		{"%6p|", "  WARN|"},
		{"%2p|", "WARN|"},
		{"[%-5p] %s", "[WARN ] hello"},
	}
	for _, tt := range tests {
		got := format(t, tt.pat, r, "")
		if tt.pat == "%i" {
			if got == "" || strings.Trim(got, "0123456789") != "" {
				t.Errorf("%%i = %q", got)
			}
			continue
		}
		if got != tt.want {
			t.Errorf("pattern %q = %q, want %q", tt.pat, got, tt.want)
		}
	}
	if got := format(t, "%s", r, " k=v"); got != "hello k=v" {
		t.Errorf("attrs suffix: %q", got)
	}
}

func TestPatternUnsupported(t *testing.T) {
	for _, pat := range []string{"%t", "%e", "%X", "ok %z", "%", "%-5", "%d{yyyy", "%p{1}", "%c{1}", "%s{x}", "%n{1}"} {
		_, err := ParsePattern(pat)
		if err == nil {
			t.Errorf("ParsePattern(%q): expected error", pat)
			continue
		}
		if pat != "%" && pat != "%-5" && pat != "%d{yyyy" && !strings.Contains(pat, "{") && !strings.Contains(err.Error(), SupportedConversions) {
			t.Errorf("error %q does not list the supported conversions", err)
		}
	}
	_, err := ParsePattern("%t")
	if !strings.Contains(err.Error(), "%t") {
		t.Errorf("error should name the conversion: %v", err)
	}
	if _, err := ParsePattern("%d{'abc}"); err == nil {
		t.Error("unterminated quote should fail")
	}
}

func TestDefaultPatterns(t *testing.T) {
	for _, pat := range []string{
		"%d{yyyy-MM-dd HH:mm:ss,SSS} %-5p [%c] %s%n",
		"%d{yyyy-MM-dd HH:mm:ss,SSS} %h %N[%i] %-5p [%c] %s%n",
	} {
		if _, err := ParsePattern(pat); err != nil {
			t.Errorf("%q: %v", pat, err)
		}
	}
}

func TestHandlerOutputAndCaller(t *testing.T) {
	p, _ := ParsePattern("%-5p [%c] %s%n")
	var buf bytes.Buffer
	h := NewHandler(slog.LevelInfo, Sink{Pattern: p, Writer: &buf})
	logger := slog.New(h)
	logger.Info("started", "port", 10000, "name", "two words")
	logger.Debug("hidden")
	logger.With("svc", "x").WithGroup("g").Warn("grouped", "k", "v")
	logger.WithGroup("a").With("b", 1).Error("m")
	want := "INFO  [logging] started port=10000 name=\"two words\"\n" +
		"WARN  [logging] grouped svc=x g.k=v\n" +
		"ERROR [logging] m a.b=1\n"
	if buf.String() != want {
		t.Errorf("got:\n%q\nwant:\n%q", buf.String(), want)
	}
}

func TestHandlerEnabledFollowsLevelVar(t *testing.T) {
	lv := &slog.LevelVar{}
	h := NewHandler(lv)
	if h.Enabled(context.Background(), slog.LevelDebug) {
		t.Error("debug enabled at info")
	}
	lv.Set(LevelTrace)
	if !h.Enabled(context.Background(), slog.LevelDebug) {
		t.Error("debug disabled at trace")
	}
	lv.Set(LevelOff)
	if h.Enabled(context.Background(), LevelFatal) {
		t.Error("fatal enabled at off")
	}
}

func TestHandlerTwoSinksDifferentFormats(t *testing.T) {
	console, _ := ParsePattern("C:%s%n")
	file, _ := ParsePattern("F:%p %s%n")
	var cb, fb bytes.Buffer
	h := NewHandler(slog.LevelInfo, Sink{console, &cb}, Sink{file, &fb})
	slog.New(h).Info("x", "a", 1)
	if cb.String() != "C:x a=1\n" || fb.String() != "F:INFO x a=1\n" {
		t.Errorf("console=%q file=%q", cb.String(), fb.String())
	}
}

func TestHandlerConcurrent(t *testing.T) {
	p, _ := ParsePattern("%s%n")
	var buf bytes.Buffer
	var mu sync.Mutex
	w := writerFunc(func(b []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(b) })
	logger := slog.New(NewHandler(slog.LevelInfo, Sink{p, w}).WithAttrs([]slog.Attr{slog.String("c", "1")}))
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				logger.Info("m", "j", j)
			}
		}()
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 20*50 {
		t.Fatalf("got %d lines, want %d", len(lines), 20*50)
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, "m c=1 j=") {
			t.Fatalf("corrupted line %q", l)
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

func TestParseSize(t *testing.T) {
	ok := map[string]int64{"1": 1, "10": 10, "10K": 10 << 10, "10k": 10 << 10, "10M": 10 << 20, "2g": 2 << 30, "1T": 1 << 40, "512": 512}
	for in, want := range ok {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "0", "0M", "-1", "+1", "M", "1.5M", "10MB", "abc", "10 M", "9999999999T"} {
		if _, err := ParseSize(bad); err == nil {
			t.Errorf("ParseSize(%q): expected error", bad)
		}
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRotatingFileCreatesDirsAndMode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a", "b", "preview.log")
	rf, err := OpenRotatingFile(p, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer rf.Close()
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm()&^0o640 != 0 {
		t.Fatalf("stat: %v %v", st, err)
	}
	ds, _ := os.Stat(filepath.Dir(p))
	if ds.Mode().Perm()&^0o755 != 0 {
		t.Errorf("dir mode %v", ds.Mode().Perm())
	}
}

func TestRotatingFileOpenFailureNamesPath(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "f")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(blocker, "x.log")
	_, err := OpenRotatingFile(p, 100, 1)
	if err == nil || !strings.Contains(err.Error(), p) {
		t.Errorf("error should name the path: %v", err)
	}
}

func TestRotatingFileAppendsToExisting(t *testing.T) {
	p := filepath.Join(t.TempDir(), "l.log")
	if err := os.WriteFile(p, []byte("old\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	rf, _ := OpenRotatingFile(p, 100, 1)
	rf.Write([]byte("new\n"))
	rf.Close()
	if got := readFile(t, p); got != "old\nnew\n" {
		t.Errorf("got %q", got)
	}
}

func TestRotatingFileRotation(t *testing.T) {
	p := filepath.Join(t.TempDir(), "preview.log")
	rf, err := OpenRotatingFile(p, 10, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer rf.Close()
	for _, s := range []string{"aaaaaa\n", "bbbbbb\n", "cccccc\n", "dddddd\n", "eeeeee\n"} {
		if _, err := rf.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{
		p: "eeeeee\n", p + ".1": "dddddd\n", p + ".2": "cccccc\n", p + ".3": "bbbbbb\n",
	}
	for f, c := range want {
		if got := readFile(t, f); got != c {
			t.Errorf("%s = %q, want %q", f, got, c)
		}
	}
	if _, err := os.Stat(p + ".4"); !os.IsNotExist(err) {
		t.Error("more backups than max-backup-index")
	}
}

func TestRotatingFileNoRotationWhileFits(t *testing.T) {
	p := filepath.Join(t.TempDir(), "preview.log")
	rf, _ := OpenRotatingFile(p, 14, 2)
	defer rf.Close()
	rf.Write([]byte("aaaaaa\n"))
	rf.Write([]byte("bbbbbb\n"))
	if _, err := os.Stat(p + ".1"); !os.IsNotExist(err) {
		t.Error("rotated although the write fits exactly")
	}
	rf.Write([]byte("c"))
	if readFile(t, p+".1") != "aaaaaa\nbbbbbb\n" || readFile(t, p) != "c" {
		t.Error("rotation contents")
	}
}

func TestRotatingFileZeroBackupsNeverRotates(t *testing.T) {
	p := filepath.Join(t.TempDir(), "preview.log")
	rf, _ := OpenRotatingFile(p, 10, 0)
	defer rf.Close()
	rf.Write([]byte("aaaaaa\n"))
	rf.Write([]byte("bbbbbb\n"))
	rf.Write([]byte("cccccc\n"))
	if got := readFile(t, p); got != "aaaaaa\nbbbbbb\ncccccc\n" {
		t.Errorf("got %q", got)
	}
	if _, err := os.Stat(p + ".1"); !os.IsNotExist(err) {
		t.Error("backup created with 0 backups")
	}
}

func TestRotatingFileOversizedFirstWrite(t *testing.T) {
	p := filepath.Join(t.TempDir(), "preview.log")
	rf, _ := OpenRotatingFile(p, 5, 2)
	defer rf.Close()
	if _, err := rf.Write([]byte("0123456789")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p + ".1"); !os.IsNotExist(err) {
		t.Error("rotated an empty file")
	}
}

func TestRotatingFileConcurrentRotation(t *testing.T) {
	p := filepath.Join(t.TempDir(), "preview.log")
	rf, _ := OpenRotatingFile(p, 50, 2)
	defer rf.Close()
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if _, err := rf.Write([]byte("line\n")); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	total := 0
	for _, f := range []string{p, p + ".1", p + ".2"} {
		c := readFile(t, f)
		if c == "" || strings.Trim(c, "line\n") != "" || !strings.HasSuffix(c, "\n") || len(c) > 50 {
			t.Errorf("%s has bad content %q", f, c)
		}
		for _, l := range strings.Split(strings.TrimSuffix(c, "\n"), "\n") {
			if l != "line" {
				t.Errorf("%s has a partial line %q", f, l)
			}
		}
		total += len(c)
	}
	if _, err := os.Stat(p + ".3"); !os.IsNotExist(err) {
		t.Error("p.3 must not exist")
	}
	if total > 150 || total < 50 {
		t.Errorf("total retained bytes %d", total)
	}
}

func TestRotatingFileRenameFailureStillWrites(t *testing.T) {
	var errs bytes.Buffer
	old := rotationErrors
	rotationErrors = &errs
	defer func() { rotationErrors = old }()

	p := filepath.Join(t.TempDir(), "preview.log")
	rf, _ := OpenRotatingFile(p, 10, 2)
	defer rf.Close()
	rf.Write([]byte("aaaaaa\n"))
	if err := os.WriteFile(p+".1", []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(p+".2", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := rf.Write([]byte("bbbbbb\n")); err != nil {
		t.Fatalf("write after a failed rename: %v", err)
	}
	rf.Write([]byte("c\n"))
	if got := readFile(t, p); got != "bbbbbb\nc\n" {
		t.Errorf("current file = %q", got)
	}
	if n := strings.Count(errs.String(), "\n"); n != 1 || !strings.Contains(errs.String(), p) {
		t.Errorf("expected exactly one rotation report naming the path, got %q", errs.String())
	}
}

func TestRotatingFileReopenFailureIsRetried(t *testing.T) {
	var errs bytes.Buffer
	old := rotationErrors
	rotationErrors = &errs
	defer func() { rotationErrors = old }()

	base := t.TempDir()
	dir := filepath.Join(base, "d")
	p := filepath.Join(dir, "preview.log")
	rf, _ := OpenRotatingFile(p, 10, 1)
	defer rf.Close()
	rf.Write([]byte("aaaaaa\n"))
	if err := os.Rename(dir, filepath.Join(base, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := rf.Write([]byte("bbbbbb\n")); err == nil {
		t.Fatal("expected the reopen to fail")
	}
	if _, err := rf.Write([]byte("cccccc\n")); err == nil {
		t.Fatal("expected the retry to fail while the path is blocked")
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := rf.Write([]byte("dddddd\n")); err != nil {
		t.Fatalf("write after the path became usable: %v", err)
	}
	if got := readFile(t, p); got != "dddddd\n" {
		t.Errorf("got %q", got)
	}
	if !strings.Contains(errs.String(), "log rotation") {
		t.Errorf("rotation failure not reported: %q", errs.String())
	}
}

func TestRotatingFileClosed(t *testing.T) {
	p := filepath.Join(t.TempDir(), "preview.log")
	rf, _ := OpenRotatingFile(p, 5, 2)
	rf.Close()
	if _, err := rf.Write([]byte("x")); err == nil {
		t.Error("write after close should fail")
	}
}

func TestDatePatternRejectsUnknownLetters(t *testing.T) {
	for pat, letter := range map[string]string{
		"%d{yyyy Z}": "Z", "%d{EEE}": "E", "%d{a}": "a", "%d{z}": "z", "%d{MMM}": "M", "%d{MMMM}": "M", "%d{HH:mm:ss x}": "x",
	} {
		_, err := ParsePattern(pat)
		if err == nil || !strings.Contains(err.Error(), "'"+letter+"'") {
			t.Errorf("ParsePattern(%q) = %v, want an error naming '%s'", pat, err, letter)
		}
	}
	for _, ok := range []string{"%d{yyyy-MM-dd'T'HH:mm:ss.SSS}", "%d{'Zone: EEE'}", "%d{yyyy MM}", "%d{dd/MM/yy}"} {
		if _, err := ParsePattern(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}

func TestMessageLineBreaksAreEscaped(t *testing.T) {
	got := format(t, "%p %s%n", rec(slog.LevelInfo, "a\r\nFAKE INFO line\nb", 0), "")
	if got != "INFO a\\r\\nFAKE INFO line\\nb\n" {
		t.Errorf("got %q", got)
	}
	if strings.Count(got, "\n") != 1 {
		t.Errorf("message forged extra lines: %q", got)
	}
}

func TestZeroTimeRendersEmpty(t *testing.T) {
	r := slog.NewRecord(time.Time{}, slog.LevelInfo, "m", 0)
	if got := format(t, "[%d]%s", r, ""); got != "[]m" {
		t.Errorf("got %q", got)
	}
}

type loggingValuer struct{ l *slog.Logger }

func (v loggingValuer) LogValue() slog.Value {
	v.l.Info("inner")
	return slog.StringValue("resolved")
}

func TestHandlerAttrs(t *testing.T) {
	p, _ := ParsePattern("%s%n")
	var buf bytes.Buffer
	l := slog.New(NewHandler(slog.LevelInfo, Sink{p, &buf}))
	l.Info("m", "time", "t", "level", "lv", "msg", "mm", "source", "src", "empty", "", "sp", "a b", "q", `x"y`, "eq", "a=b", "nl", "a\nb")
	l.Info("g", slog.Group("grp", slog.Int("a", 1), slog.Group("in", slog.String("b", "2"))), slog.Group("none"), slog.Group("", slog.Int("inl", 3)), slog.Attr{})
	l.Info("e", "err", errors.New("bad thing"), "d", 2*time.Second)
	slog.New(l.Handler().WithGroup("w").WithAttrs([]slog.Attr{slog.Int("a", 1), slog.Group("empty")})).Info("wg", "b", 2)
	want := "m time=t level=lv msg=mm source=src empty=\"\" sp=\"a b\" q=\"x\\\"y\" eq=\"a=b\" nl=\"a\\nb\"\n" +
		"g grp.a=1 grp.in.b=2 inl=3\n" +
		"e err=\"bad thing\" d=2s\n" +
		"wg w.a=1 w.b=2\n"
	if buf.String() != want {
		t.Errorf("got:\n%q\nwant:\n%q", buf.String(), want)
	}
}

func TestHandlerLogValuerMayLog(t *testing.T) {
	p, _ := ParsePattern("%s%n")
	var buf bytes.Buffer
	var mu sync.Mutex
	w := writerFunc(func(b []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(b) })
	l := slog.New(NewHandler(slog.LevelInfo, Sink{p, w}))
	done := make(chan struct{})
	go func() {
		l.Info("outer", "v", loggingValuer{l})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock: a LogValuer that logs blocked the handler")
	}
	mu.Lock()
	defer mu.Unlock()
	if buf.String() != "inner\nouter v=resolved\n" {
		t.Errorf("got %q", buf.String())
	}
}
