// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package metrics

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

type multiErr struct{ errs []error }

func (m multiErr) Error() string   { return "multi" }
func (m multiErr) Unwrap() []error { return m.errs }

type customErr struct{}

func (customErr) Error() string { return "custom" }

func TestPreregisteredSeries(t *testing.T) {
	want := func(parts ...string) []string {
		sort.Strings(parts)
		return parts
	}
	var render, cache []string
	for _, k := range []string{"image", "pdf", "document", "video"} {
		for _, o := range []string{"preview", "thumbnail"} {
			for _, out := range []string{"success", "failure"} {
				render = append(render, fmt.Sprintf("kind=%s,operation=%s,outcome=%s", k, o, out))
			}
			for _, r := range []string{"hit", "miss", "shared"} {
				cache = append(cache, fmt.Sprintf("kind=%s,operation=%s,result=%s", k, o, r))
			}
		}
	}
	cases := map[string][]string{
		"carbonio_preview_render_seconds":        want(render...),
		"carbonio_preview_cache_requests_total":  want(cache...),
		"carbonio_preview_slot_wait_seconds":     want("outcome=abandoned,pool=render", "outcome=acquired,pool=render", "outcome=abandoned,pool=video", "outcome=acquired,pool=video"),
		"carbonio_preview_slots_in_use":          want("pool=render", "pool=video"),
		"carbonio_preview_slots_capacity":        want("pool=render", "pool=video"),
		"carbonio_preview_slot_waiters":          want("pool=render", "pool=video"),
		"carbonio_preview_cache_entries":         {""},
		"carbonio_preview_cache_bytes":           {""},
		"carbonio_preview_cache_capacity_bytes":  {""},
		"carbonio_preview_cache_evictions_total": {""},
		"carbonio_preview_video_jobs_total":      want("status=ready", "status=unsupported", "status=render_error", "status=source_missing", "status=connectivity_error", "status=interrupted"),
		"carbonio_preview_video_ffmpeg_seconds":  want("outcome=failure,step=probe", "outcome=success,step=probe", "outcome=failure,step=extract", "outcome=success,step=extract"),
		"go_goroutines":                          {""},
		"process_resident_memory_bytes":          {""},
	}
	for name, sets := range cases {
		got := labelSets(t, name)
		if !reflect.DeepEqual(got, sets) {
			t.Errorf("%s label sets:\n got %v\nwant %v", name, got, sets)
		}
	}
	for _, name := range []string{
		"http_server_requests_seconds", "carbonio_unexpected_exceptions_total",
		"carbonio_preview_dependency_requests_seconds", "carbonio_preview_db_pool_connections",
		"carbonio_usage_preview_videos", "carbonio_usage_preview_videos_viewed_last7d",
	} {
		if got := labelSets(t, name); len(got) != 0 {
			t.Errorf("%s must not exist at startup, got %v", name, got)
		}
	}
}

func TestEveryFamilyIsWellFormed(t *testing.T) {
	for name, f := range gather(t) {
		if strings.HasSuffix(name, "_created") {
			t.Errorf("family %s is a _created series", name)
		}
		if f.GetType() == dto.MetricType_COUNTER && !strings.HasSuffix(name, "_total") {
			t.Errorf("counter family %s does not end in _total", name)
		}
		for _, m := range f.GetMetric() {
			found := false
			for _, l := range m.GetLabel() {
				if l.GetName() == "service" && l.GetValue() == "carbonio-preview" {
					found = true
				}
			}
			if !found {
				t.Errorf("series of %s lacks service=carbonio-preview: %v", name, m.GetLabel())
			}
		}
	}
}

func TestHandlerServesTextFormat(t *testing.T) {
	ObserveHTTP("GET", "/handler-test", 200, time.Millisecond)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/internal/metrics", nil)
	req.Header.Set("Accept", "application/openmetrics-text; version=1.0.0")
	Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
		t.Errorf("Content-Type = %q, want the text 0.0.4 format", ct)
	}
	body, _ := io.ReadAll(rec.Body)
	if strings.Contains(string(body), "_created") || strings.Contains(string(body), "# EOF") {
		t.Errorf("body looks like OpenMetrics")
	}
	parser := expfmt.NewTextParser(model.UTF8Validation)
	fams, err := parser.TextToMetricFamilies(strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("body is not the Prometheus text format: %v", err)
	}
	if _, ok := fams["http_server_requests_seconds"]; !ok {
		t.Errorf("http_server_requests_seconds missing from the scrape")
	}
	if !strings.Contains(string(body), `http_server_requests_seconds_count{method="GET",outcome="SUCCESS",service="carbonio-preview",status="200",uri="/handler-test"}`) {
		t.Errorf("histogram count line missing or mislabelled")
	}
}

func TestExceptionName(t *testing.T) {
	base := errors.New("boom")
	cases := []struct {
		name string
		v    any
		want string
	}{
		{"plain error", base, "errors.errorString"},
		{"pointer stripped", &customErr{}, "metrics.customErr"},
		{"value error", customErr{}, "metrics.customErr"},
		{"wrapped", fmt.Errorf("a: %w", fmt.Errorf("b: %w", base)), "errors.errorString"},
		{"wrapped custom", fmt.Errorf("a: %w", customErr{}), "metrics.customErr"},
		{"joined takes the first", errors.Join(customErr{}, base), "metrics.customErr"},
		{"multi unwrap first", multiErr{errs: []error{base, customErr{}}}, "errors.errorString"},
		{"empty multi unwrap", multiErr{}, "metrics.multiErr"},
		{"string panic", "kaboom", "string"},
		{"int panic", 42, "int"},
		{"runtime error", func() (r any) {
			defer func() { r = recover() }()
			var s []int
			_ = s[len(base.Error())]
			return
		}(), "runtime.boundsError"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := exceptionName(c.v); got != c.want {
				t.Errorf("exceptionName = %q, want %q", got, c.want)
			}
		})
	}
}

func TestRecordUnexpected(t *testing.T) {
	RecordUnexpected("rest", "GET /x/{id}/", "oops")
	RecordUnexpected("rest", "GET /x/{id}/", "oops")
	if v := value(t, "carbonio_unexpected_exceptions_total", "api=rest,call=GET /x/{id}/,exception=string"); v != 2 {
		t.Errorf("counter = %v, want 2", v)
	}
}

func TestMethodAndOutcome(t *testing.T) {
	for m, want := range map[string]string{"GET": "GET", "POST": "POST", "PUT": "PUT", "PATCH": "PATCH", "DELETE": "DELETE", "HEAD": "HEAD", "OPTIONS": "OPTIONS", "FOO": "UNKNOWN", "get": "UNKNOWN", "TRACE": "UNKNOWN", "CONNECT": "UNKNOWN", "": "UNKNOWN"} {
		if got := Method(m); got != want {
			t.Errorf("Method(%q) = %q, want %q", m, got, want)
		}
	}
	for s, want := range map[int]string{100: "INFORMATIONAL", 200: "SUCCESS", 204: "SUCCESS", 301: "REDIRECTION", 404: "CLIENT_ERROR", 405: "CLIENT_ERROR", 500: "SERVER_ERROR", 503: "SERVER_ERROR", 99: "UNKNOWN", 600: "UNKNOWN"} {
		if got := outcomeClass(s); got != want {
			t.Errorf("outcomeClass(%d) = %q, want %q", s, got, want)
		}
	}
}

func TestOperationCalls(t *testing.T) {
	if got := CallForOperation("nope"); got != "UNKNOWN" {
		t.Errorf("unknown op = %q", got)
	}
	SetOperationCall("opX", "GET /x/")
	if got := CallForOperation("opX"); got != "GET /x/" {
		t.Errorf("op = %q", got)
	}
}

func TestObserveHTTPBoundsMethod(t *testing.T) {
	ObserveHTTP("BREW", "/bound", 418, time.Millisecond)
	if find(t, "http_server_requests_seconds", "method=UNKNOWN,outcome=CLIENT_ERROR,status=418,uri=/bound") == nil {
		t.Errorf("weird method not bounded to UNKNOWN")
	}
}

func TestTimersAndCounters(t *testing.T) {
	before := func(name, labels string) float64 {
		if m := find(t, name, labels); m != nil {
			return value(t, name, labels)
		}
		return 0
	}
	r0 := before("carbonio_preview_render_seconds", "kind=pdf,operation=thumbnail,outcome=failure")
	ObserveRender("pdf", "thumbnail", time.Now().Add(-time.Second), false)
	if v := value(t, "carbonio_preview_render_seconds", "kind=pdf,operation=thumbnail,outcome=failure"); v != r0+1 {
		t.Errorf("render count = %v", v)
	}
	m := find(t, "carbonio_preview_render_seconds", "kind=pdf,operation=thumbnail,outcome=failure")
	if s := m.GetHistogram().GetSampleSum(); s < 1 {
		t.Errorf("render sum = %v, want >= 1", s)
	}

	c0 := before("carbonio_preview_cache_requests_total", "kind=image,operation=preview,result=shared")
	CacheRequest("image", "preview", CacheShared)
	if v := value(t, "carbonio_preview_cache_requests_total", "kind=image,operation=preview,result=shared"); v != c0+1 {
		t.Errorf("cache shared = %v", v)
	}

	a0 := before("carbonio_preview_slot_wait_seconds", "outcome=abandoned,pool=video")
	ObserveSlotWait(PoolVideo, time.Now(), false)
	if v := value(t, "carbonio_preview_slot_wait_seconds", "outcome=abandoned,pool=video"); v != a0+1 {
		t.Errorf("slot wait abandoned = %v", v)
	}

	j0 := before("carbonio_preview_video_jobs_total", "status=interrupted")
	VideoJob(VideoInterrupted)
	if v := value(t, "carbonio_preview_video_jobs_total", "status=interrupted"); v != j0+1 {
		t.Errorf("video job = %v", v)
	}

	f0 := before("carbonio_preview_video_ffmpeg_seconds", "outcome=success,step=extract")
	ObserveFFmpeg(StepExtract, time.Now(), true)
	if v := value(t, "carbonio_preview_video_ffmpeg_seconds", "outcome=success,step=extract"); v != f0+1 {
		t.Errorf("ffmpeg = %v", v)
	}
}

func TestDependencyPreregistrationAndObservation(t *testing.T) {
	PreregisterDependency("depx", "op1", "op2")
	PreregisterDependency("depx", "op1")
	got := []string{}
	for _, s := range labelSets(t, "carbonio_preview_dependency_requests_seconds") {
		if strings.Contains(s, "dependency=depx") {
			got = append(got, s)
		}
	}
	want := []string{
		"dependency=depx,operation=op1,outcome=failure", "dependency=depx,operation=op1,outcome=success",
		"dependency=depx,operation=op2,outcome=failure", "dependency=depx,operation=op2,outcome=success",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if v := value(t, "carbonio_preview_dependency_requests_seconds", want[0]); v != 0 {
		t.Errorf("preregistered series count = %v, want 0", v)
	}
	ObserveDependency("depx", "op1", time.Now(), false)
	if v := value(t, "carbonio_preview_dependency_requests_seconds", want[0]); v != 1 {
		t.Errorf("count = %v, want 1", v)
	}
}

func TestSlotAndCacheSources(t *testing.T) {
	t.Cleanup(func() {
		SetSlotSource(PoolRender, nil)
		SetSlotSource(PoolVideo, nil)
		SetCacheSource(nil)
	})
	SetSlotSource(PoolRender, func() (int, int, int) { return 2, 4, 1 })
	SetSlotSource(PoolVideo, func() (int, int, int) { return 0, 3, 5 })
	SetCacheSource(func() (int64, int64, int64, int64) { return 7, 700, 1000, 9 })
	checks := map[[2]string]float64{
		{"carbonio_preview_slots_in_use", "pool=render"}:   2,
		{"carbonio_preview_slots_capacity", "pool=render"}: 4,
		{"carbonio_preview_slot_waiters", "pool=render"}:   1,
		{"carbonio_preview_slots_in_use", "pool=video"}:    0,
		{"carbonio_preview_slots_capacity", "pool=video"}:  3,
		{"carbonio_preview_slot_waiters", "pool=video"}:    5,
		{"carbonio_preview_cache_entries", ""}:             7,
		{"carbonio_preview_cache_bytes", ""}:               700,
		{"carbonio_preview_cache_capacity_bytes", ""}:      1000,
		{"carbonio_preview_cache_evictions_total", ""}:     9,
	}
	for k, want := range checks {
		if got := value(t, k[0], k[1]); got != want {
			t.Errorf("%s{%s} = %v, want %v", k[0], k[1], got, want)
		}
	}
	SetSlotSource(PoolRender, func() (int, int, int) { return 9, 9, 9 })
	if got := value(t, "carbonio_preview_slots_in_use", "pool=render"); got != 9 {
		t.Errorf("provider not replaced: %v", got)
	}
	SetCacheSource(nil)
	if got := value(t, "carbonio_preview_cache_capacity_bytes", ""); got != 0 {
		t.Errorf("nil cache source capacity = %v, want 0", got)
	}
}

func TestDBPoolCollector(t *testing.T) {
	t.Cleanup(func() { SetDBPoolSource(nil) })
	if got := labelSets(t, "carbonio_preview_db_pool_max_connections"); len(got) != 0 {
		t.Fatalf("db pool series present without a provider: %v", got)
	}
	SetDBPoolSource(func() *pgxpool.Stat { return nil })
	if got := labelSets(t, "carbonio_preview_db_pool_max_connections"); len(got) != 0 {
		t.Fatalf("db pool series present for a nil Stat: %v", got)
	}
	pool, err := pgxpool.New(context.Background(), "postgres://u:p@127.0.0.1:1/d?pool_max_conns=7")
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()
	SetDBPoolSource(pool.Stat)
	if got := value(t, "carbonio_preview_db_pool_max_connections", ""); got != 7 {
		t.Errorf("max connections = %v, want 7", got)
	}
	if got := labelSets(t, "carbonio_preview_db_pool_connections"); !reflect.DeepEqual(got, []string{"state=acquired", "state=constructing", "state=idle"}) {
		t.Errorf("connection states = %v", got)
	}
	for _, n := range []string{"acquires", "acquire_seconds", "empty_acquires", "canceled_acquires"} {
		if find(t, "carbonio_preview_db_pool_"+n+"_total", "") == nil {
			t.Errorf("carbonio_preview_db_pool_%s_total missing", n)
		}
	}
	SetDBPoolSource(nil)
	if got := labelSets(t, "carbonio_preview_db_pool_max_connections"); len(got) != 0 {
		t.Errorf("db pool series still present after clearing: %v", got)
	}
}
