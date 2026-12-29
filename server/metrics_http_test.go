// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zextras/carbonio-preview-ce/v4/cache"
	"github.com/zextras/carbonio-preview-ce/v4/metrics"
	"github.com/zextras/carbonio-preview-ce/v4/metrics/metricstest"
	"github.com/zextras/carbonio-preview-ce/v4/render"
	"github.com/zextras/carbonio-preview-ce/v4/server/apispec"
	"github.com/zextras/carbonio-preview-ce/v4/storage"
)

const (
	imagePreviewTemplate = "/preview/image/{id}/{version}/{area}/"
	httpFamily           = "http_server_requests_seconds"
	unexpectedFamily     = "carbonio_unexpected_exceptions_total"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureLogs(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

func httpCount(t *testing.T, method, uri string, status int) float64 {
	t.Helper()
	return metricstest.Gather(t).Value(httpFamily, map[string]string{"method": method, "uri": uri, "status": strconv.Itoa(status)})
}

func unexpectedCount(t *testing.T, api, call, exception string) float64 {
	t.Helper()
	return metricstest.Gather(t).Value(unexpectedFamily, map[string]string{"api": api, "call": call, "exception": exception})
}

func unexpectedTotal(t *testing.T) float64 {
	t.Helper()
	s := metricstest.Gather(t)
	total := 0.0
	for _, labels := range s.Series(unexpectedFamily) {
		total += s.Value(unexpectedFamily, labels)
	}
	return total
}

func serveRequest(h http.Handler, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func newInstrumentedServer(t *testing.T, store storage.Client) http.Handler {
	t.Helper()
	return New(testCfg(), store, cache.New(8<<20)).Handler()
}

func TestHTTPMetrics_RouteTemplateAndOutcomeClass(t *testing.T) {
	defer stubImageThumbnail("jpeg", "", "", "", []byte(fakeImgBytes), nil)()
	h := newInstrumentedServer(t, &mockStore{blob: []byte("src")})

	ok0 := httpCount(t, "GET", imagePreviewTemplate, 200)
	bad0 := httpCount(t, "GET", imagePreviewTemplate, 422)
	if rec := serveRequest(h, http.MethodGet, imageURL(1)); rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec := serveRequest(h, http.MethodGet, "/preview/image/not-a-uuid/1/100x100/?service_type=files"); rec.Code != 422 {
		t.Fatalf("status = %d, want 422", rec.Code)
	}

	s := metricstest.Gather(t)
	if got := httpCount(t, "GET", imagePreviewTemplate, 200); got != ok0+1 {
		t.Errorf("200 count = %v, want %v", got, ok0+1)
	}
	if got := httpCount(t, "GET", imagePreviewTemplate, 422); got != bad0+1 {
		t.Errorf("422 count = %v, want %v", got, bad0+1)
	}
	if !s.Has(httpFamily, map[string]string{"uri": imagePreviewTemplate, "status": "200", "outcome": "SUCCESS", "service": "carbonio-preview"}) {
		t.Errorf("200 series lacks outcome SUCCESS / service label")
	}
	if !s.Has(httpFamily, map[string]string{"uri": imagePreviewTemplate, "status": "422", "outcome": "CLIENT_ERROR"}) {
		t.Errorf("422 series lacks outcome CLIENT_ERROR")
	}
	for _, labels := range s.Series(httpFamily) {
		if strings.Contains(labels["uri"], validUUID) {
			t.Errorf("a raw path leaked into the uri label: %v", labels)
		}
	}
}

func TestHTTPMetrics_MetricsEndpointIsServedCountedAndNotInOpenAPI(t *testing.T) {
	h := newInstrumentedServer(t, &mockStore{})
	c0 := httpCount(t, "GET", "/internal/metrics", 200)
	rec := serveRequest(h, http.MethodGet, "/internal/metrics")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("status=%d content-type=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), `service="carbonio-preview"`) {
		t.Errorf("scrape lacks the service label")
	}
	if got := httpCount(t, "GET", "/internal/metrics", 200); got != c0+1 {
		t.Errorf("/internal/metrics count = %v, want %v", got, c0+1)
	}
	if rec := serveRequest(h, http.MethodPost, "/internal/metrics"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /internal/metrics = %d, want 405", rec.Code)
	}
	for _, f := range []string{"../docs/openapi.json", "../docs/openapi.yaml"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if strings.Contains(string(b), "internal/metrics") {
			t.Errorf("%s documents /internal/metrics", f)
		}
	}
}

func TestHTTPMetrics_UnmatchedRedirectsAndMethods(t *testing.T) {
	h := newInstrumentedServer(t, &mockStore{blob: []byte("src")})
	cases := []struct {
		name    string
		method  string
		target  string
		status  int
		wantMtd string
		uri     string
		outcome string
	}{
		{"unmatched GET", "GET", "/nope/at/all", 404, "GET", "NOT_FOUND", "CLIENT_ERROR"},
		{"trailing slash redirect keeps the route template", "GET", "/health/live", 307, "GET", "/health/live/", "REDIRECTION"},
		{"path cleaning redirect to a known route", "GET", "/health//live/", 307, "GET", "/health/live/", "REDIRECTION"},
		{"path cleaning redirect to nowhere", "GET", "/nope//x", 307, "GET", "REDIRECTION", "REDIRECTION"},
		{"known path, other method", "DELETE", "/preview/image/" + validUUID + "/1/100x100/", 405, "DELETE", "UNKNOWN", "CLIENT_ERROR"},
		{"weird method", "BREW", "/preview/image/" + validUUID + "/1/100x100/", 405, "UNKNOWN", "UNKNOWN", "CLIENT_ERROR"},
		{"unmatched weird method", "BREW", "/nope", 404, "UNKNOWN", "NOT_FOUND", "CLIENT_ERROR"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := httpCount(t, tc.wantMtd, tc.uri, tc.status)
			rec := serveRequest(h, tc.method, tc.target)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if got := httpCount(t, tc.wantMtd, tc.uri, tc.status); got != before+1 {
				t.Errorf("count = %v, want %v", got, before+1)
			}
			if !metricstest.Gather(t).Has(httpFamily, map[string]string{"method": tc.wantMtd, "uri": tc.uri, "status": strconv.Itoa(tc.status), "outcome": tc.outcome}) {
				t.Errorf("series lacks outcome %s", tc.outcome)
			}
		})
	}
}

func TestInstrument_ObservesDuration(t *testing.T) {
	now := time.Unix(1000, 0)
	swap(t, &metrics.Now, func() time.Time { return now })
	mux := http.NewServeMux()
	mux.HandleFunc("GET /slow/", func(w http.ResponseWriter, r *http.Request) { now = now.Add(60 * time.Millisecond) })
	serveRequest(instrument(mux), http.MethodGet, "/slow/")
	for _, m := range metricstest.Gather(t)[httpFamily].GetMetric() {
		for _, l := range m.GetLabel() {
			if l.GetName() == "uri" && l.GetValue() == "/slow/" {
				if sum := m.GetHistogram().GetSampleSum(); sum < 0.0599 || sum > 0.0601 {
					t.Errorf("duration sum = %v, want 0.06s", sum)
				}
				return
			}
		}
	}
	t.Fatal("series for /slow/ not found")
}

func TestInstrument_WriteWithoutHeaderIsA200(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /implicit/", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("x")) })
	mux.HandleFunc("GET /empty/", func(w http.ResponseWriter, r *http.Request) {})
	h := instrument(mux)
	for _, p := range []string{"/implicit/", "/empty/"} {
		before := httpCount(t, "GET", p, 200)
		serveRequest(h, http.MethodGet, p)
		if got := httpCount(t, "GET", p, 200); got != before+1 {
			t.Errorf("%s: 200 count = %v, want %v", p, got, before+1)
		}
	}
}

func servePanicking(t *testing.T, h http.Handler, req *http.Request) (*httptest.ResponseRecorder, any) {
	t.Helper()
	rec := httptest.NewRecorder()
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		h.ServeHTTP(rec, req)
	}()
	return rec, recovered
}

func TestInstrument_PanicIsCountedAndRethrown(t *testing.T) {
	logs := captureLogs(t)
	mux := http.NewServeMux()
	boom := errors.New("kaboom")
	mux.HandleFunc("GET /boom/{id}/", func(w http.ResponseWriter, r *http.Request) { panic(boom) })

	u0 := unexpectedCount(t, "rest", "GET /boom/{id}/", "errors.errorString")
	t0 := httpCount(t, "GET", "/boom/{id}/", 500)
	rec, recovered := servePanicking(t, instrument(mux), httptest.NewRequest(http.MethodGet, "/boom/1/", nil))
	if recovered != boom {
		t.Fatalf("recovered %v, want the handler's panic value re-panicked", recovered)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("body = %q, the middleware must not answer for the panicking handler", rec.Body.String())
	}
	if got := unexpectedCount(t, "rest", "GET /boom/{id}/", "errors.errorString"); got != u0+1 {
		t.Errorf("unexpected count = %v, want %v", got, u0+1)
	}
	if got := httpCount(t, "GET", "/boom/{id}/", 500); got != t0+1 {
		t.Errorf("http 500 count = %v, want %v", got, t0+1)
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("the middleware must leave the panic log to net/http:\n%s", logs.String())
	}
}

func TestInstrument_PanicKeepsTheNetHTTPBehaviour(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /boom/", func(w http.ResponseWriter, r *http.Request) { panic("kaboom") })
	errLog := &syncBuffer{}
	srv := httptest.NewUnstartedServer(instrument(mux))
	srv.Config.ErrorLog = log.New(errLog, "", 0)
	srv.Start()
	t.Cleanup(srv.Close)

	u0 := unexpectedCount(t, "rest", "GET /boom/", "string")
	resp, err := srv.Client().Get(srv.URL + "/boom/")
	if err == nil {
		resp.Body.Close()
		t.Fatalf("got status %d, want the connection dropped by net/http", resp.StatusCode)
	}
	if got := unexpectedCount(t, "rest", "GET /boom/", "string"); got != u0+1 {
		t.Errorf("unexpected count = %v, want %v", got, u0+1)
	}
	if out := errLog.String(); !strings.Contains(out, "panic serving") || !strings.Contains(out, "kaboom") {
		t.Errorf("net/http did not log the panic:\n%s", out)
	}
}
func TestInstrument_NonErrorPanicValueIsNamedByItsType(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /str/", func(w http.ResponseWriter, r *http.Request) { panic("text") })
	u0 := unexpectedCount(t, "rest", "POST /str/", "string")
	if _, recovered := servePanicking(t, instrument(mux), httptest.NewRequest(http.MethodPost, "/str/", nil)); recovered != "text" {
		t.Errorf("recovered %v, want the panic value re-panicked", recovered)
	}
	if got := unexpectedCount(t, "rest", "POST /str/", "string"); got != u0+1 {
		t.Errorf("count = %v, want %v", got, u0+1)
	}
}

func TestInstrument_PanicAfterHeaderWrittenKeepsTheStatus(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /late/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("partial"))
		panic("late")
	})
	u0 := unexpectedCount(t, "rest", "GET /late/", "string")
	a0 := httpCount(t, "GET", "/late/", 202)
	rec, recovered := servePanicking(t, instrument(mux), httptest.NewRequest(http.MethodGet, "/late/", nil))
	if recovered != "late" {
		t.Errorf("recovered %v, want the late panic re-panicked", recovered)
	}
	if rec.Code != http.StatusAccepted || rec.Body.String() != "partial" {
		t.Errorf("status=%d body=%q, the late panic must not rewrite the response", rec.Code, rec.Body.String())
	}
	if got := unexpectedCount(t, "rest", "GET /late/", "string"); got != u0+1 {
		t.Errorf("unexpected count = %v, want %v", got, u0+1)
	}
	if got := httpCount(t, "GET", "/late/", 202); got != a0+1 {
		t.Errorf("http 202 count = %v, want %v", got, a0+1)
	}
}
func TestInstrument_AbortHandlerIsRethrownAndNotCounted(t *testing.T) {
	logs := captureLogs(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /abort/", func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) })
	before := unexpectedTotal(t)
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		serveRequest(instrument(mux), http.MethodGet, "/abort/")
	}()
	if recovered != http.ErrAbortHandler {
		t.Errorf("recovered %v, want http.ErrAbortHandler re-panicked", recovered)
	}
	if got := unexpectedTotal(t); got != before {
		t.Errorf("unexpected total moved from %v to %v", before, got)
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("an aborted handler must not log at ERROR:\n%s", logs.String())
	}
}

func TestInstrument_RequestGoroutinePanicThroughTheRealHandler(t *testing.T) {
	prev := imageThumbnailFunc
	imageThumbnailFunc = func([]byte, int, int, string, string, string, string) ([]byte, error) {
		panic(errors.New("vips exploded"))
	}
	t.Cleanup(func() { imageThumbnailFunc = prev })
	h := newInstrumentedServer(t, &mockStore{})

	const call = "POST /preview/image/{area}/"
	u0 := unexpectedCount(t, "rest", call, "errors.errorString")
	t0 := httpCount(t, "POST", "/preview/image/{area}/", 500)
	body, ct := buildMultipart(t, "file", "a.jpg", []byte("jpeg"))
	req := httptest.NewRequest(http.MethodPost, "/preview/image/100x100/", body)
	req.Header.Set("Content-Type", ct)
	if _, recovered := servePanicking(t, h, req); recovered == nil {
		t.Fatal("the panic did not reach net/http")
	}
	if got := unexpectedCount(t, "rest", call, "errors.errorString"); got != u0+1 {
		t.Errorf("unexpected count = %v, want %v", got, u0+1)
	}
	if got := httpCount(t, "POST", "/preview/image/{area}/", 500); got != t0+1 {
		t.Errorf("http 500 count = %v, want %v", got, t0+1)
	}
}
func TestUnexpected_FlightPanicWithSeveralWaitersIsCountedOnce(t *testing.T) {
	logs := captureLogs(t)
	newInstrumentedServer(t, &mockStore{})
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	work := func(runner) (cache.Entry, error) {
		calls.Add(1)
		close(entered)
		<-release
		panic("flight exploded")
	}
	l := newLimits(0)
	c := cache.New(8 << 20)

	const waiters = 4
	const op = "getImagePreview"
	const call = "GET " + imagePreviewTemplate
	u0 := unexpectedCount(t, "rest", call, "string")
	shared0 := cacheRequestCount(t, "image", "preview", "shared")
	var f *flight
	for i := 0; i < waiters; i++ {
		fl, _, cached := l.join(context.Background(), c, op, "k", work)
		if cached {
			t.Fatal("unexpected cache hit")
		}
		if f == nil {
			f = fl
			<-entered
		} else if fl != f {
			t.Fatal("waiter did not join the running flight")
		}
	}
	if got := cacheRequestCount(t, "image", "preview", "shared"); got != shared0+waiters-1 {
		t.Errorf("shared count = %v, want %v", got, shared0+waiters-1)
	}
	close(release)
	select {
	case <-f.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the flight never finished")
	}
	var he huma.StatusError
	if !errors.As(f.err, &he) || he.GetStatus() != 500 {
		t.Errorf("flight error = %v, want a 500", f.err)
	}
	if calls.Load() != 1 {
		t.Errorf("render ran %d times, want 1", calls.Load())
	}
	if got := unexpectedCount(t, "rest", call, "string"); got != u0+1 {
		t.Errorf("unexpected count = %v, want exactly %v (one per flight, not per waiter)", got, u0+1)
	}
	if n := strings.Count(logs.String(), "render work panicked"); n != 1 {
		t.Errorf("flight panic logged %d times, want 1", n)
	}
}

func registerThrowawayOps(t *testing.T) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	api := apispec.NewAPI(mux)
	type body struct {
		Body []byte `contentMediaType:"application/octet-stream"`
	}
	get := func(id, path string, f func() error) {
		huma.Register(api, huma.Operation{OperationID: id, Method: http.MethodGet, Path: path},
			func(context.Context, *struct{}) (*struct{}, error) { return nil, f() })
	}
	get("plainError", "/plain/", func() error { return errors.New("db exploded") })
	get("wrappedError", "/wrapped/", func() error { return errors.Join(storage.ErrUnavailable, errors.New("x")) })
	get("accepted", "/accepted/", func() error { return huma.NewError(http.StatusAccepted, "generating") })
	get("failedDependency", "/dependency/", func() error { return huma.NewError(http.StatusFailedDependency, "no db") })
	get("badGateway", "/gateway/", func() error { return huma.NewError(http.StatusBadGateway, "storage") })
	get("busy", "/busy/", func() error { return errServerBusy() })
	get("explicit500", "/explicit500/", func() error { return huma.NewError(http.StatusInternalServerError, "internal error") })
	huma.Register(api, huma.Operation{OperationID: "upload", Method: http.MethodPost, Path: "/upload/"},
		func(context.Context, *body) (*struct{}, error) { return nil, nil })
	return instrument(mux)
}

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("connection reset by peer") }

func TestUnexpected_HumaHandlerPlainErrorIsCountedOnce(t *testing.T) {
	logs := captureLogs(t)
	h := registerThrowawayOps(t)

	u0 := unexpectedCount(t, "rest", "GET /plain/", "errors.errorString")
	rec := serveRequest(h, http.MethodGet, "/plain/")
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "unexpected error occurred") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := unexpectedCount(t, "rest", "GET /plain/", "errors.errorString"); got != u0+1 {
		t.Errorf("unexpected count = %v, want %v", got, u0+1)
	}
	if n := strings.Count(logs.String(), "level=ERROR"); n != 1 {
		t.Errorf("ERROR log lines = %d, want 1:\n%s", n, logs.String())
	}
	if !strings.Contains(logs.String(), `call="GET /plain/"`) || !strings.Contains(logs.String(), "db exploded") {
		t.Errorf("log lacks the call and the cause:\n%s", logs.String())
	}

	w0 := unexpectedCount(t, "rest", "GET /wrapped/", "errors.errorString")
	if rec := serveRequest(h, http.MethodGet, "/wrapped/"); rec.Code != 500 {
		t.Fatalf("wrapped status = %d", rec.Code)
	}
	if got := unexpectedCount(t, "rest", "GET /wrapped/", "errors.errorString"); got != w0+1 {
		t.Errorf("a joined error must be named by its first innermost error: count = %v, want %v", got, w0+1)
	}
}

func TestUnexpected_HandledFailuresAreNotCounted(t *testing.T) {
	h := registerThrowawayOps(t)
	before := unexpectedTotal(t)
	for path, want := range map[string]int{
		"/accepted/": 202, "/dependency/": 424, "/gateway/": 502, "/busy/": 503, "/explicit500/": 500,
	} {
		if rec := serveRequest(h, http.MethodGet, path); rec.Code != want {
			t.Errorf("%s = %d, want %d", path, rec.Code, want)
		}
	}
	if rec := serveRequest(h, http.MethodGet, "/missing/"); rec.Code != 404 {
		t.Errorf("/missing/ = %d, want 404", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/upload/", failingBody{})
	req.Header.Set("Content-Type", "application/octet-stream")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "cannot read request body") {
		t.Fatalf("unreadable body: status=%d body=%s, want huma's 500 'cannot read request body'", rec.Code, rec.Body.String())
	}
	if got := unexpectedTotal(t); got != before {
		t.Errorf("unexpected total moved from %v to %v: a handled failure was counted", before, got)
	}
}

func TestUnexpected_RealHandlersDoNotCountHandledStatuses(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(t *testing.T) (http.Handler, *http.Request)
		status int
	}{
		{"404 item not found", func(t *testing.T) (http.Handler, *http.Request) {
			return newInstrumentedServer(t, &mockStore{err: storage.ErrNotFound}), httptest.NewRequest(http.MethodGet, imageURL(2), nil)
		}, 404},
		{"422 bad uuid", func(t *testing.T) (http.Handler, *http.Request) {
			return newInstrumentedServer(t, &mockStore{}), httptest.NewRequest(http.MethodGet, "/preview/image/x/1/100x100/?service_type=files", nil)
		}, 422},
		{"400 renderer rejects the input", func(t *testing.T) (http.Handler, *http.Request) {
			t.Cleanup(stubImageThumbnail("", "", "", "", nil, errors.New("bad image")))
			return newInstrumentedServer(t, &mockStore{blob: []byte("x")}), httptest.NewRequest(http.MethodGet, imageURL(3), nil)
		}, 400},
		{"424 video without a database", func(t *testing.T) (http.Handler, *http.Request) {
			return newInstrumentedServer(t, &mockStore{}), httptest.NewRequest(http.MethodGet, "/preview/video/"+validUUID+"/1/100x100/?service_type=files", nil)
		}, 424},
		{"502 docs editor failure", func(t *testing.T) (http.Handler, *http.Request) {
			t.Cleanup(stubCollaboraConvert(nil, errors.New("collabora down")))
			return newInstrumentedServer(t, &mockStore{blob: []byte("doc")}), httptest.NewRequest(http.MethodGet, "/preview/document/"+validUUID+"/1/?service_type=files", nil)
		}, 502},
		{"503 pdf renderer unavailable", func(t *testing.T) (http.Handler, *http.Request) {
			t.Cleanup(stubPDFSlice(nil, render.ErrRenderUnavailable))
			return newInstrumentedServer(t, &mockStore{blob: []byte(fakePDFBytes)}), httptest.NewRequest(http.MethodGet, "/preview/pdf/"+validUUID+"/1/?service_type=files", nil)
		}, 503},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, req := tc.setup(t)
			before := unexpectedTotal(t)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.status, rec.Body.String())
			}
			if got := unexpectedTotal(t); got != before {
				t.Errorf("unexpected total moved from %v to %v", before, got)
			}
		})
	}
}

func TestOperationCallsCoverEveryRegisteredOperation(t *testing.T) {
	mux := http.NewServeMux()
	api := newHumaAPI(mux)
	RegisterOperations(api, Deps{Cfg: testCfg(), Store: &mockStore{}})
	registerOperationCalls(api)
	want := map[string]string{
		"getImagePreview":    "GET /preview/image/{id}/{version}/{area}/",
		"postPdfPreview":     "POST /preview/pdf/",
		"getHealthLive":      "GET /health/live/",
		"deleteVideoPreview": "DELETE /preview/video/{id}/{version}/",
	}
	for op, call := range want {
		if got := metrics.CallForOperation(op); got != call {
			t.Errorf("call for %s = %q, want %q", op, got, call)
		}
	}
	for op := range previewOps {
		if metrics.CallForOperation(op) == "UNKNOWN" {
			t.Errorf("preview op %q of the render timer map is not a registered operation id", op)
		}
	}
}

func cacheRequestCount(t *testing.T, kind, operation, result string) float64 {
	t.Helper()
	return metricstest.Gather(t).Value("carbonio_preview_cache_requests_total",
		map[string]string{"kind": kind, "operation": operation, "result": result})
}
