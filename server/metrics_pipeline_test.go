// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zextras/carbonio-preview-ce/v4/cache"
	"github.com/zextras/carbonio-preview-ce/v4/metrics"
	"github.com/zextras/carbonio-preview-ce/v4/metrics/metricstest"
)

type fakeClock struct{ ns atomic.Int64 }

func installFakeClock(t *testing.T) *fakeClock {
	t.Helper()
	c := &fakeClock{}
	base := time.Unix(1000, 0)
	swap(t, &metrics.Now, func() time.Time { return base.Add(time.Duration(c.ns.Load())) })
	return c
}

func (c *fakeClock) advance(d time.Duration) { c.ns.Add(int64(d)) }

func renderLabels(kind, operation, outcome string) map[string]string {
	return map[string]string{"kind": kind, "operation": operation, "outcome": outcome}
}

func renderCount(t *testing.T, kind, operation, outcome string) float64 {
	t.Helper()
	return metricstest.Gather(t).Value("carbonio_preview_render_seconds", renderLabels(kind, operation, outcome))
}

func slotWaitLabels(pool, outcome string) map[string]string {
	return map[string]string{"pool": pool, "outcome": outcome}
}

func slotWaitCount(t *testing.T, pool, outcome string) float64 {
	t.Helper()
	return metricstest.Gather(t).Value("carbonio_preview_slot_wait_seconds", slotWaitLabels(pool, outcome))
}

func TestRenderTimer_KindOperationAndOutcome(t *testing.T) {
	version := 100
	next := func() string { version++; return strconv.Itoa(version) }
	id := "/" + validUUID + "/"
	cases := []struct {
		name           string
		method, target func() string
		setup          func(t *testing.T)
		status         int
		kind, op, out  string
	}{
		{
			name:   "image preview",
			method: func() string { return http.MethodGet }, target: func() string { return "/preview/image" + id + next() + "/100x100/?service_type=files" },
			setup:  func(t *testing.T) { t.Cleanup(stubImageThumbnail("", "", "", "", []byte("o"), nil)) },
			status: 200, kind: "image", op: "preview", out: "success",
		},
		{
			name:   "image thumbnail",
			method: func() string { return http.MethodGet }, target: func() string { return "/preview/image" + id + next() + "/100x100/thumbnail/?service_type=files" },
			setup:  func(t *testing.T) { t.Cleanup(stubImageThumbnail("", "", "", "", []byte("o"), nil)) },
			status: 200, kind: "image", op: "thumbnail", out: "success",
		},
		{
			name:   "image render error",
			method: func() string { return http.MethodGet }, target: func() string { return "/preview/image" + id + next() + "/100x100/?service_type=files" },
			setup:  func(t *testing.T) { t.Cleanup(stubImageThumbnail("", "", "", "", nil, errors.New("bad"))) },
			status: 400, kind: "image", op: "preview", out: "failure",
		},
		{
			name:   "pdf preview",
			method: func() string { return http.MethodGet }, target: func() string { return "/preview/pdf" + id + next() + "/?service_type=files" },
			setup:  func(t *testing.T) { t.Cleanup(stubPDFSlice([]byte("o"), nil)) },
			status: 200, kind: "pdf", op: "preview", out: "success",
		},
		{
			name:   "pdf thumbnail",
			method: func() string { return http.MethodGet }, target: func() string { return "/preview/pdf" + id + next() + "/100x100/thumbnail/?service_type=files" },
			setup:  func(t *testing.T) { t.Cleanup(stubPDFRasterize([]byte("o"), nil)) },
			status: 200, kind: "pdf", op: "thumbnail", out: "success",
		},
		{
			name:   "pdf render error",
			method: func() string { return http.MethodGet }, target: func() string { return "/preview/pdf" + id + next() + "/?service_type=files" },
			setup:  func(t *testing.T) { t.Cleanup(stubPDFSlice(nil, errors.New("corrupt"))) },
			status: 400, kind: "pdf", op: "preview", out: "failure",
		},
		{
			name:   "document preview",
			method: func() string { return http.MethodGet }, target: func() string { return "/preview/document" + id + next() + "/?service_type=files" },
			setup: func(t *testing.T) {
				t.Cleanup(stubCollaboraConvert([]byte(fakePDFBytes), nil))
				t.Cleanup(stubPDFSlice([]byte("o"), nil))
			},
			status: 200, kind: "document", op: "preview", out: "success",
		},
		{
			name:   "document thumbnail",
			method: func() string { return http.MethodGet }, target: func() string { return "/preview/document" + id + next() + "/100x100/thumbnail/?service_type=files" },
			setup: func(t *testing.T) {
				t.Cleanup(stubCollaboraConvert([]byte("png"), nil))
				t.Cleanup(stubImageThumbnail("", "", "", "", []byte("o"), nil))
			},
			status: 200, kind: "document", op: "thumbnail", out: "success",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.setup(t)
			h := newInstrumentedServer(t, &mockStore{blob: []byte(fakePDFBytes)})
			before := renderCount(t, tc.kind, tc.op, tc.out)
			rec := serveRequest(h, tc.method(), tc.target())
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.status, rec.Body.String())
			}
			if got := renderCount(t, tc.kind, tc.op, tc.out); got != before+1 {
				t.Errorf("render{%s,%s,%s} = %v, want %v", tc.kind, tc.op, tc.out, got, before+1)
			}
		})
	}
}

func TestRenderTimer_PostUsesTheSameLabelsAsGet(t *testing.T) {
	t.Cleanup(stubImageThumbnail("", "", "", "", []byte("o"), nil))
	h := newInstrumentedServer(t, &mockStore{})
	before := renderCount(t, "image", "thumbnail", "success")
	body, ct := buildMultipart(t, "file", "a.jpg", []byte("jpeg"))
	req := httptest.NewRequest(http.MethodPost, "/preview/image/50x50/thumbnail/", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := renderCount(t, "image", "thumbnail", "success"); got != before+1 {
		t.Errorf("render count = %v, want %v", got, before+1)
	}
}

func TestRenderTimer_VideoFrameResize(t *testing.T) {
	t.Cleanup(stubImageThumbnail("", "", "", "", []byte("o"), nil))
	lim := newLimits(1)
	step := lim.forCaller(context.Background(), "getVideoThumbnail")
	before := renderCount(t, "video", "thumbnail", "success")
	if _, err := step.image(step.slogRenderErr, []byte("jpg"), 10, 10, "jpeg", "medium", "rectangular", "center"); err != nil {
		t.Fatalf("image: %v", err)
	}
	if got := renderCount(t, "video", "thumbnail", "success"); got != before+1 {
		t.Errorf("video render count = %v, want %v", got, before+1)
	}
}

func TestRenderTimer_UnknownOperationIsNotObserved(t *testing.T) {
	t.Cleanup(stubImageThumbnail("", "", "", "", []byte("o"), nil))
	lim := newLimits(1)
	step := lim.forCaller(context.Background(), "someTestOnlyOp")
	before := metricstest.Gather(t).Series("carbonio_preview_render_seconds")
	if _, err := step.image(step.slogRenderErr, []byte("x"), 10, 10, "jpeg", "medium", "rectangular", "center"); err != nil {
		t.Fatalf("image: %v", err)
	}
	if after := metricstest.Gather(t).Series("carbonio_preview_render_seconds"); len(after) != len(before) {
		t.Errorf("series count changed from %d to %d for an unknown operation", len(before), len(after))
	}
}

func TestRenderTimerExcludesTheSlotWait(t *testing.T) {
	const hold = 200 * time.Millisecond
	clock := installFakeClock(t)
	lim := newLimits(1)
	t.Cleanup(stubImageThumbnail("", "", "", "", []byte("o"), nil))
	mux := slotMux(lim, &mockStore{}, nil)
	lim.render <- struct{}{}

	renderSum := metricstest.Gather(t).Sum("carbonio_preview_render_seconds", renderLabels("image", "thumbnail", "success"))
	waitSum := metricstest.Gather(t).Sum("carbonio_preview_slot_wait_seconds", slotWaitLabels("render", "acquired"))
	body, ct := buildMultipart(t, "file", "a.jpg", []byte("jpeg"))
	req := httptest.NewRequest(http.MethodPost, "/preview/image/50x50/thumbnail/", body)
	req.Header.Set("Content-Type", ct)
	done := serveAsync(mux, req)
	waitParked(t, lim)
	clock.advance(hold)
	<-lim.render
	if rec := waitRec(t, done); rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	s := metricstest.Gather(t)
	if got := s.Sum("carbonio_preview_slot_wait_seconds", slotWaitLabels("render", "acquired")) - waitSum; got != hold.Seconds() {
		t.Errorf("slot wait recorded %.3fs, want %.3fs", got, hold.Seconds())
	}
	if got := s.Sum("carbonio_preview_render_seconds", renderLabels("image", "thumbnail", "success")) - renderSum; got != 0 {
		t.Errorf("render timer recorded %.3fs: the slot wait leaked into it", got)
	}
}

func TestCacheRequests_MissThenHit(t *testing.T) {
	renders := 0
	stubRender(t, func([]byte) ([]byte, error) { renders++; return []byte("o"), nil })
	h := newInstrumentedServer(t, &mockStore{blob: []byte("src")})
	miss0, hit0, shared0 := cacheRequestCount(t, "image", "preview", "miss"), cacheRequestCount(t, "image", "preview", "hit"), cacheRequestCount(t, "image", "preview", "shared")
	r0 := renderCount(t, "image", "preview", "success")

	for i := 0; i < 3; i++ {
		if rec := serveRequest(h, http.MethodGet, imageURL(900)); rec.Code != 200 {
			t.Fatalf("status = %d", rec.Code)
		}
	}
	if got := cacheRequestCount(t, "image", "preview", "miss") - miss0; got != 1 {
		t.Errorf("miss delta = %v, want 1", got)
	}
	if got := cacheRequestCount(t, "image", "preview", "hit") - hit0; got != 2 {
		t.Errorf("hit delta = %v, want 2", got)
	}
	if got := cacheRequestCount(t, "image", "preview", "shared") - shared0; got != 0 {
		t.Errorf("shared delta = %v, want 0", got)
	}
	if got := renderCount(t, "image", "preview", "success") - r0; got != 1 || renders != 1 {
		t.Errorf("render delta = %v (stub ran %d), want a single render for three requests", got, renders)
	}
}

func TestCacheRequests_SharedJoinersAndLeftCallers(t *testing.T) {
	lim := newLimits(0)
	c := cache.New(1 << 20)
	release := make(chan struct{})
	started := make(chan struct{})
	work := func(runner) (cache.Entry, error) {
		close(started)
		<-release
		return cache.Entry{Body: []byte("b")}, nil
	}
	const op = "getPdfPreview"
	miss0, shared0 := cacheRequestCount(t, "pdf", "preview", "miss"), cacheRequestCount(t, "pdf", "preview", "shared")

	ctx := context.Background()
	f, _, cached := lim.join(ctx, c, op, "k", work)
	if cached {
		t.Fatal("unexpected cache hit")
	}
	<-started
	for i := 0; i < 2; i++ {
		jf, _, cached := lim.join(ctx, c, op, "k", func(runner) (cache.Entry, error) { return cache.Entry{}, errors.New("must join, not start") })
		if cached || jf != f {
			t.Fatal("a second caller must join the running flight")
		}
	}
	close(release)
	select {
	case <-f.done:
	case <-time.After(slotWatchdog):
		t.Fatal("the flight never finished")
	}
	if f.err != nil {
		t.Errorf("flight: %v", f.err)
	}
	if got := cacheRequestCount(t, "pdf", "preview", "miss") - miss0; got != 1 {
		t.Errorf("miss delta = %v, want 1", got)
	}
	if got := cacheRequestCount(t, "pdf", "preview", "shared") - shared0; got != 2 {
		t.Errorf("shared delta = %v, want 2", got)
	}

	gone, cancel := context.WithCancel(context.Background())
	cancel()
	missBefore := cacheRequestCount(t, "pdf", "preview", "miss")
	if _, err := lim.serve(gone, c, op, "never-cached", work); err == nil {
		t.Fatal("a caller that already left must get an error")
	}
	if got := cacheRequestCount(t, "pdf", "preview", "miss"); got != missBefore {
		t.Errorf("a caller that left before reaching the cache was counted: miss %v -> %v", missBefore, got)
	}
}

func TestSlotWait_AcquiredAbandonedAndUnlimited(t *testing.T) {
	clock := installFakeClock(t)
	acq0, aband0 := slotWaitCount(t, "render", "acquired"), slotWaitCount(t, "render", "abandoned")

	unlimited := newLimits(0)
	if err := unlimited.acquire(context.Background(), unlimited.render, false); err != nil {
		t.Fatal(err)
	}
	if slotWaitCount(t, "render", "acquired") != acq0 {
		t.Errorf("an unlimited pool must not observe a wait")
	}

	lim := newLimits(1)
	if err := lim.acquire(context.Background(), lim.render, false); err != nil {
		t.Fatal(err)
	}
	if got := slotWaitCount(t, "render", "acquired") - acq0; got != 1 {
		t.Errorf("immediate acquire: acquired delta = %v, want 1", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- lim.acquire(ctx, lim.render, false) }()
	waitParked(t, lim)
	clock.advance(50 * time.Millisecond)
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("acquire = %v", err)
	}
	if got := slotWaitCount(t, "render", "abandoned") - aband0; got != 1 {
		t.Errorf("abandoned delta = %v, want 1", got)
	}
	if sum := metricstest.Gather(t).Sum("carbonio_preview_slot_wait_seconds", slotWaitLabels("render", "abandoned")); sum != 0.05 {
		t.Errorf("abandoned wait sum = %v, want the 50ms the caller waited", sum)
	}

	done, cancelDone := context.WithCancel(context.Background())
	cancelDone()
	aband1 := slotWaitCount(t, "render", "abandoned")
	if err := newLimits(1).acquire(done, newLimits(1).render, false); err == nil {
		t.Fatal("a done caller must not acquire")
	}
	if got := slotWaitCount(t, "render", "abandoned") - aband1; got != 1 {
		t.Errorf("immediate abandon: delta = %v, want 1", got)
	}
}

func TestGauges_ReadLiveStateAtScrape(t *testing.T) {
	cfg := testCfg()
	cfg.RenderConcurrency = 1
	cfg.VideoConcurrency = 2
	t.Cleanup(stubImageThumbnail("", "", "", "", []byte("12345"), nil))
	s := New(cfg, &mockStore{blob: []byte("src")}, cache.New(1<<20))
	h := s.Handler()

	g := metricstest.Gather(t)
	for name, want := range map[string]float64{
		"carbonio_preview_cache_capacity_bytes": 1 << 20,
		"carbonio_preview_cache_entries":        0,
		"carbonio_preview_cache_bytes":          0,
	} {
		if got := g.Value(name, nil); got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	for pool, want := range map[string]float64{"render": 1, "video": 2} {
		if got := g.Value("carbonio_preview_slots_capacity", map[string]string{"pool": pool}); got != want {
			t.Errorf("capacity{%s} = %v, want %v", pool, got, want)
		}
	}

	if rec := serveRequest(h, http.MethodGet, imageURL(950)); rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	g = metricstest.Gather(t)
	if g.Value("carbonio_preview_cache_entries", nil) != 1 || g.Value("carbonio_preview_cache_bytes", nil) != 5 {
		t.Errorf("cache gauges after one render: entries=%v bytes=%v, want 1 and 5",
			g.Value("carbonio_preview_cache_entries", nil), g.Value("carbonio_preview_cache_bytes", nil))
	}

	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	swap(t, &imageThumbnailFunc, func([]byte, int, int, string, string, string, string) ([]byte, error) {
		entered <- struct{}{}
		<-release
		return []byte("o"), nil
	})
	post := func() <-chan *httptest.ResponseRecorder {
		body, ct := buildMultipart(t, "file", "a.jpg", []byte("jpeg"))
		req := httptest.NewRequest(http.MethodPost, "/preview/image/50x50/", body)
		req.Header.Set("Content-Type", ct)
		return serveAsync(h, req)
	}
	first := post()
	<-entered
	second := post()
	spinUntil(t, func() bool {
		g := metricstest.Gather(t)
		return g.Value("carbonio_preview_slots_in_use", map[string]string{"pool": "render"}) == 1 &&
			g.Value("carbonio_preview_slot_waiters", map[string]string{"pool": "render"}) == 1
	}, "one slot held and one caller waiting")
	close(release)
	waitRec(t, first)
	waitRec(t, second)
	g = metricstest.Gather(t)
	if g.Value("carbonio_preview_slots_in_use", map[string]string{"pool": "render"}) != 0 ||
		g.Value("carbonio_preview_slot_waiters", map[string]string{"pool": "render"}) != 0 {
		t.Error("render slots not drained after both requests finished")
	}

	sem := s.worker.deps.VideoSem
	for i := 0; i < cap(sem); i++ {
		sem <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.worker.acquireSem(ctx) }()
	spinUntil(t, func() bool {
		g := metricstest.Gather(t)
		return g.Value("carbonio_preview_slots_in_use", map[string]string{"pool": "video"}) == 2 &&
			g.Value("carbonio_preview_slot_waiters", map[string]string{"pool": "video"}) == 1
	}, "a video slot held and a job waiting")
	aband0 := slotWaitCount(t, "video", "abandoned")
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("acquireSem = %v", err)
	}
	for i := 0; i < cap(sem); i++ {
		<-sem
	}
	if got := slotWaitCount(t, "video", "abandoned") - aband0; got != 1 {
		t.Errorf("video abandoned delta = %v, want 1", got)
	}
	acq0 := slotWaitCount(t, "video", "acquired")
	if err := s.worker.acquireSem(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.worker.releaseSem()
	if got := slotWaitCount(t, "video", "acquired") - acq0; got != 1 {
		t.Errorf("video acquired delta = %v, want 1", got)
	}
}

func spinUntil(t *testing.T, cond func() bool, what string) {
	t.Helper()
	for i := 0; !cond(); i++ {
		if i > 1_000_000 {
			t.Fatalf("gave up waiting for: %s", what)
		}
		runtime.Gosched()
	}
}

func TestRenderTimer_PDFRenderAbandonedByTheCallerIsNotRecorded(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			t.Cleanup(stubPDFSlice(nil, cause))
			t.Cleanup(stubPDFRasterize(nil, cause))
			h := newInstrumentedServer(t, &mockStore{blob: []byte(fakePDFBytes)})
			count := func(op string) float64 {
				return renderCount(t, "pdf", op, "failure") + renderCount(t, "pdf", op, "success")
			}
			p0, t0 := count("preview"), count("thumbnail")
			if rec := serveRequest(h, http.MethodGet, "/preview/pdf/"+validUUID+"/"+strconv.Itoa(300+len(cause.Error()))+"/?service_type=files"); rec.Code != 503 {
				t.Fatalf("preview status = %d, want 503", rec.Code)
			}
			if rec := serveRequest(h, http.MethodGet, "/preview/pdf/"+validUUID+"/"+strconv.Itoa(400+len(cause.Error()))+"/100x100/thumbnail/?service_type=files"); rec.Code != 503 {
				t.Fatalf("thumbnail status = %d, want 503", rec.Code)
			}
			if count("preview") != p0 || count("thumbnail") != t0 {
				t.Errorf("an abandoned render was recorded")
			}
		})
	}
}
