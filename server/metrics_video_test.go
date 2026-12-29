// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zextras/carbonio-preview-ce/v4/cache"
	"github.com/zextras/carbonio-preview-ce/v4/db"
	"github.com/zextras/carbonio-preview-ce/v4/metrics/metricstest"
	"github.com/zextras/carbonio-preview-ce/v4/storage"
)

type streamErrStore struct {
	controllableStore
	err error
}

func (s *streamErrStore) RetrieveDataStreaming(context.Context, string, int, string, string) (io.ReadCloser, error) {
	return nil, s.err
}

type blockingUploadStore struct {
	controllableStore
	entered chan struct{}
}

func (s *blockingUploadStore) StoreData(ctx context.Context, _ string, _ int, _ string, _ string, _ []byte) (string, error) {
	close(s.entered)
	<-ctx.Done()
	return "", ctx.Err()
}

type midCopyFailStore struct {
	controllableStore
	onFail func()
}

type failingReader struct{ onFail func() }

func (r failingReader) Read([]byte) (int, error) {
	if r.onFail != nil {
		r.onFail()
	}
	return 0, errors.New("connection reset")
}

func (failingReader) Close() error { return nil }

func (s *midCopyFailStore) RetrieveDataStreaming(context.Context, string, int, string, string) (io.ReadCloser, error) {
	return failingReader{onFail: s.onFail}, nil
}

func videoJobCount(t *testing.T, result string) float64 {
	t.Helper()
	return metricstest.Gather(t).Value("carbonio_preview_video_jobs_total", map[string]string{"status": result})
}

func ffmpegCount(t *testing.T, step, outcome string) float64 {
	t.Helper()
	return metricstest.Gather(t).Value("carbonio_preview_video_ffmpeg_seconds", map[string]string{"step": step, "outcome": outcome})
}

func fastDownloadStore() *controllableStore {
	return &controllableStore{
		readers: []io.ReadCloser{io.NopCloser(strings.NewReader(strings.Repeat("X", 64)))},
		storeOK: true,
	}
}

func claimedVideoRow(t *testing.T, dbStore *db.Store, w *VideoWorker, suffix string) db.VideoPreview {
	t.Helper()
	ctx := context.Background()
	fileID := videoUID(t, suffix)
	if err := dbStore.EnqueueIfAbsent(ctx, fileID, 1, "owner", "files"); err != nil {
		t.Fatalf("EnqueueIfAbsent: %v", err)
	}
	if ok, err := dbStore.Claim(ctx, fileID, 1, w.instanceID); err != nil || !ok {
		t.Fatalf("Claim: ok=%v err=%v", ok, err)
	}
	row, err := dbStore.Find(ctx, fileID, 1)
	if err != nil || row == nil {
		t.Fatalf("Find: %v", err)
	}
	return *row
}

func stubFFmpeg(t *testing.T, probe func(context.Context) (string, error), extract func(context.Context) ([]byte, error)) {
	t.Helper()
	swap(t, &videoDetectCodecFromFileFunc, func(ctx context.Context, _ string) (string, error) { return probe(ctx) })
	swap(t, &videoFirstFrameFromFileFunc, func(ctx context.Context, _ string) ([]byte, error) { return extract(ctx) })
}

func TestVideoJobMetrics(t *testing.T) {
	dbStore := startVideoPostgres(t)
	h264 := func(context.Context) (string, error) { return "h264", nil }
	jpeg := func(context.Context) ([]byte, error) { return []byte("jpg"), nil }

	type outcome struct {
		results map[string]float64
		ffmpeg  map[[2]string]float64
	}
	cases := []struct {
		name    string
		store   func() storage.Client
		probe   func(context.Context) (string, error)
		extract func(context.Context) ([]byte, error)
		want    outcome
	}{
		{
			name: "ready", store: func() storage.Client { return fastDownloadStore() }, probe: h264, extract: jpeg,
			want: outcome{map[string]float64{"ready": 1}, map[[2]string]float64{{"probe", "success"}: 1, {"extract", "success"}: 1}},
		},
		{
			name: "unsupported codec", store: func() storage.Client { return fastDownloadStore() },
			probe: func(context.Context) (string, error) { return "prores_unknown", nil },
			extract: func(context.Context) ([]byte, error) {
				t.Error("extract must not run for an unsupported codec")
				return nil, nil
			},
			want: outcome{map[string]float64{"unsupported": 1}, map[[2]string]float64{{"probe", "success"}: 1}},
		},
		{
			name: "probe error is a render error", store: func() storage.Client { return fastDownloadStore() },
			probe:   func(context.Context) (string, error) { return "", errors.New("no video stream") },
			extract: jpeg,
			want:    outcome{map[string]float64{"render_error": 1}, map[[2]string]float64{{"probe", "failure"}: 1}},
		},
		{
			name: "extract error is a render error", store: func() storage.Client { return fastDownloadStore() }, probe: h264,
			extract: func(context.Context) ([]byte, error) { return nil, errors.New("corrupt frame") },
			want:    outcome{map[string]float64{"render_error": 1}, map[[2]string]float64{{"probe", "success"}: 1, {"extract", "failure"}: 1}},
		},
		{
			name:  "source gone from storage",
			store: func() storage.Client { return &streamErrStore{err: storage.ErrNotFound} }, probe: h264, extract: jpeg,
			want: outcome{map[string]float64{"source_missing": 1}, nil},
		},
		{
			name:  "download failure",
			store: func() storage.Client { return &streamErrStore{err: errors.New("storage unreachable")} }, probe: h264, extract: jpeg,
			want: outcome{map[string]float64{"connectivity_error": 1}, nil},
		},
		{
			name: "frame upload failure", probe: h264, extract: jpeg,
			store: func() storage.Client { s := fastDownloadStore(); s.storeOK = false; return s },
			want:  outcome{map[string]float64{"connectivity_error": 1}, map[[2]string]float64{{"probe", "success"}: 1, {"extract", "success"}: 1}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubFFmpeg(t, tc.probe, tc.extract)
			w := makeWorkerWithSem(dbStore, tc.store(), 3)
			row := claimedVideoRow(t, dbStore, w, "job")

			results := []string{"ready", "unsupported", "render_error", "source_missing", "connectivity_error", "interrupted"}
			before := map[string]float64{}
			for _, r := range results {
				before[r] = videoJobCount(t, r)
			}
			ffBefore := map[[2]string]float64{}
			for _, step := range []string{"probe", "extract"} {
				for _, out := range []string{"success", "failure"} {
					ffBefore[[2]string{step, out}] = ffmpegCount(t, step, out)
				}
			}

			w.attempt(context.Background(), row)

			for _, r := range results {
				if got := videoJobCount(t, r) - before[r]; got != tc.want.results[r] {
					t.Errorf("jobs{%s} delta = %v, want %v", r, got, tc.want.results[r])
				}
			}
			for k, was := range ffBefore {
				if got := ffmpegCount(t, k[0], k[1]) - was; got != tc.want.ffmpeg[k] {
					t.Errorf("ffmpeg{%s,%s} delta = %v, want %v", k[0], k[1], got, tc.want.ffmpeg[k])
				}
			}
		})
	}

	t.Run("stored codec skips the probe timer", func(t *testing.T) {
		stubFFmpeg(t, func(context.Context) (string, error) { t.Error("probe must be skipped"); return "", nil }, jpeg)
		w := makeWorkerWithSem(dbStore, fastDownloadStore(), 3)
		row := claimedVideoRow(t, dbStore, w, "codec")
		codec := "h264"
		row.Codec = &codec
		probe0, extract0 := ffmpegCount(t, "probe", "success"), ffmpegCount(t, "extract", "success")
		w.attempt(context.Background(), row)
		if got := ffmpegCount(t, "probe", "success") - probe0; got != 0 {
			t.Errorf("probe observed %v times for a known codec", got)
		}
		if got := ffmpegCount(t, "extract", "success") - extract0; got != 1 {
			t.Errorf("extract observed %v times, want 1", got)
		}
	})

	t.Run("interrupted while extracting", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stubFFmpeg(t, h264, func(c context.Context) ([]byte, error) { cancel(); <-c.Done(); return nil, c.Err() })
		w := makeWorkerWithSem(dbStore, fastDownloadStore(), 3)
		row := claimedVideoRow(t, dbStore, w, "intr_ffmpeg")
		before, renderErr := videoJobCount(t, "interrupted"), videoJobCount(t, "render_error")
		w.attempt(ctx, row)
		if got := videoJobCount(t, "interrupted") - before; got != 1 {
			t.Errorf("interrupted delta = %v, want 1", got)
		}
		if got := videoJobCount(t, "render_error") - renderErr; got != 0 {
			t.Errorf("a shutdown must not count as a render error, got %v", got)
		}
	})

	t.Run("interrupted while waiting for a video slot", func(t *testing.T) {
		stubFFmpeg(t, func(context.Context) (string, error) { t.Error("must not probe"); return "", nil }, jpeg)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		w := makeWorkerWithSem(dbStore, fastDownloadStore(), 3)
		w.deps.VideoSem <- struct{}{}
		row := claimedVideoRow(t, dbStore, w, "intr_slot")
		before, aband := videoJobCount(t, "interrupted"), slotWaitCount(t, "video", "abandoned")
		done := make(chan struct{})
		go func() { defer close(done); w.attempt(ctx, row) }()
		spinUntil(t, func() bool { return w.slotWaiters.Load() == 1 }, "the job to wait for a slot")
		cancel()
		select {
		case <-done:
		case <-time.After(slotWatchdog):
			t.Fatal("attempt did not end")
		}
		if got := videoJobCount(t, "interrupted") - before; got != 1 {
			t.Errorf("interrupted delta = %v, want 1", got)
		}
		if got := slotWaitCount(t, "video", "abandoned") - aband; got != 1 {
			t.Errorf("video abandoned delta = %v, want 1", got)
		}
	})

	t.Run("interrupted while uploading the frame", func(t *testing.T) {
		stubFFmpeg(t, h264, jpeg)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		store := &blockingUploadStore{controllableStore: controllableStore{
			readers: []io.ReadCloser{io.NopCloser(strings.NewReader(strings.Repeat("X", 64)))},
		}, entered: make(chan struct{})}
		w := makeWorkerWithSem(dbStore, store, 3)
		row := claimedVideoRow(t, dbStore, w, "intr_upload")
		before, conn := videoJobCount(t, "interrupted"), videoJobCount(t, "connectivity_error")
		done := make(chan struct{})
		go func() { defer close(done); w.attempt(ctx, row) }()
		select {
		case <-store.entered:
		case <-time.After(slotWatchdog):
			t.Fatal("the upload never started")
		}
		cancel()
		select {
		case <-done:
		case <-time.After(slotWatchdog):
			t.Fatal("attempt did not end")
		}
		if got := videoJobCount(t, "interrupted") - before; got != 1 {
			t.Errorf("interrupted delta = %v, want 1", got)
		}
		if got := videoJobCount(t, "connectivity_error") - conn; got != 0 {
			t.Errorf("a shutdown must not count as a connectivity error, got %v", got)
		}
	})

	jobDelta := func(t *testing.T, run func()) map[string]float64 {
		t.Helper()
		results := []string{"ready", "unsupported", "render_error", "source_missing", "connectivity_error", "interrupted"}
		before := map[string]float64{}
		for _, r := range results {
			before[r] = videoJobCount(t, r)
		}
		run()
		d := map[string]float64{}
		for _, r := range results {
			if got := videoJobCount(t, r) - before[r]; got != 0 {
				d[r] = got
			}
		}
		return d
	}
	wantOnly := func(t *testing.T, got map[string]float64, result string) {
		t.Helper()
		if len(got) != 1 || got[result] != 1 {
			t.Errorf("job results delta = %v, want only %s=1", got, result)
		}
	}

	t.Run("download fails after shutdown is interrupted", func(t *testing.T) {
		w := makeWorkerWithSem(dbStore, &streamErrStore{err: errors.New("context canceled")}, 3)
		row := claimedVideoRow(t, dbStore, w, "dl_intr")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		wantOnly(t, jobDelta(t, func() { w.attempt(ctx, row) }), "interrupted")
	})

	t.Run("temp file failure is a connectivity error", func(t *testing.T) {
		w := makeWorkerWithSem(dbStore, fastDownloadStore(), 3)
		row := claimedVideoRow(t, dbStore, w, "tmp")
		t.Setenv("TMPDIR", t.TempDir()+"/missing")
		wantOnly(t, jobDelta(t, func() { w.attempt(context.Background(), row) }), "connectivity_error")
	})

	t.Run("copy cut by shutdown is interrupted", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		w := makeWorkerWithSem(dbStore, &midCopyFailStore{onFail: cancel}, 3)
		row := claimedVideoRow(t, dbStore, w, "copy_intr")
		wantOnly(t, jobDelta(t, func() { w.attempt(ctx, row) }), "interrupted")
	})

	t.Run("copy failure without shutdown is a connectivity error", func(t *testing.T) {
		w := makeWorkerWithSem(dbStore, &midCopyFailStore{}, 3)
		row := claimedVideoRow(t, dbStore, w, "copy_fail")
		wantOnly(t, jobDelta(t, func() { w.attempt(context.Background(), row) }), "connectivity_error")
	})

	t.Run("shutdown during ffmpeg is not an ffmpeg error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stubFFmpeg(t, func(c context.Context) (string, error) { cancel(); <-c.Done(); return "", c.Err() }, jpeg)
		w := makeWorkerWithSem(dbStore, fastDownloadStore(), 3)
		row := claimedVideoRow(t, dbStore, w, "ff_probe_intr")
		pe, ps := ffmpegCount(t, "probe", "failure"), ffmpegCount(t, "probe", "success")
		w.attempt(ctx, row)
		if ffmpegCount(t, "probe", "failure") != pe || ffmpegCount(t, "probe", "success") != ps {
			t.Error("a probe killed by shutdown was recorded")
		}

		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		stubFFmpeg(t, h264, func(c context.Context) ([]byte, error) { cancel2(); <-c.Done(); return nil, c.Err() })
		row2 := claimedVideoRow(t, dbStore, w, "ff_extract_intr")
		ee, es := ffmpegCount(t, "extract", "failure"), ffmpegCount(t, "extract", "success")
		w.attempt(ctx2, row2)
		if ffmpegCount(t, "extract", "failure") != ee || ffmpegCount(t, "extract", "success") != es {
			t.Error("an extraction killed by shutdown was recorded")
		}
	})

	t.Run("extract ceiling still counts as an ffmpeg error", func(t *testing.T) {
		swap(t, &extractCeiling, 50*time.Millisecond)
		stubFFmpeg(t, h264, func(c context.Context) ([]byte, error) { <-c.Done(); return nil, c.Err() })
		w := makeWorkerWithSem(dbStore, fastDownloadStore(), 3)
		row := claimedVideoRow(t, dbStore, w, "ceiling")
		before := ffmpegCount(t, "extract", "failure")
		w.attempt(context.Background(), row)
		if got := ffmpegCount(t, "extract", "failure") - before; got != 1 {
			t.Errorf("extract error delta = %v, want 1", got)
		}
	})

	t.Run("stalled storage header wait is a dependency error and a connectivity error, a shutdown is neither", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		newStalledServer := func(arrived chan<- struct{}) *httptest.Server {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case arrived <- struct{}{}:
				default:
				}
				select {
				case <-release:
				case <-r.Context().Done():
				}
			}))
			t.Cleanup(srv.Close)
			return srv
		}
		dep := func() float64 {
			return metricstest.Gather(t).Value("carbonio_preview_dependency_requests_seconds",
				map[string]string{"dependency": "storage", "operation": "download", "outcome": "failure"})
		}

		swap(t, &readIdleTimeout, time.Nanosecond)
		stalled := newStalledServer(make(chan struct{}, 1))
		w := makeWorkerWithSem(dbStore, storage.NewDirectClient(stalled.URL, "download", "upload", "delete", time.Second), 3)
		row := claimedVideoRow(t, dbStore, w, "stall")
		dep0 := dep()
		wantOnly(t, jobDelta(t, func() { w.attempt(context.Background(), row) }), "connectivity_error")
		if got := dep() - dep0; got != 1 {
			t.Errorf("stalled download: dependency error delta = %v, want 1", got)
		}

		swap(t, &readIdleTimeout, time.Minute)
		arrived := make(chan struct{}, 1)
		blocked := newStalledServer(arrived)
		w2 := makeWorkerWithSem(dbStore, storage.NewDirectClient(blocked.URL, "download", "upload", "delete", time.Second), 3)
		row2 := claimedVideoRow(t, dbStore, w2, "stall_intr")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		dep1 := dep()
		wantOnly(t, jobDelta(t, func() {
			done := make(chan struct{})
			go func() { defer close(done); w2.attempt(ctx, row2) }()
			select {
			case <-arrived:
			case <-time.After(slotWatchdog):
				t.Error("the download request never reached the storage")
			}
			cancel()
			select {
			case <-done:
			case <-time.After(slotWatchdog):
				t.Error("attempt did not end")
			}
		}), "interrupted")
		if got := dep() - dep1; got != 0 {
			t.Errorf("shutdown during the download recorded a dependency error: delta %v", got)
		}
	})

	t.Run("a panic in an attempt is counted as a job exception, not a result", func(t *testing.T) {
		captureLogs(t)
		stubFFmpeg(t, func(context.Context) (string, error) { panic("ffmpeg wrapper bug") }, jpeg)
		w := makeWorkerWithSem(dbStore, fastDownloadStore(), 3)
		row := claimedVideoRow(t, dbStore, w, "panic")
		results := []string{"ready", "unsupported", "render_error", "source_missing", "connectivity_error", "interrupted"}
		before := map[string]float64{}
		for _, r := range results {
			before[r] = videoJobCount(t, r)
		}
		u0 := unexpectedCount(t, "job", "video_job", "string")
		w.attempt(context.Background(), row)
		if got := unexpectedCount(t, "job", "video_job", "string"); got != u0+1 {
			t.Errorf("job exception count = %v, want %v", got, u0+1)
		}
		for _, r := range results {
			if got := videoJobCount(t, r); got != before[r] {
				t.Errorf("jobs{%s} moved on a panic: %v -> %v", r, before[r], got)
			}
		}
	})
}

func TestVideoWorkerBackgroundPanicsAreCountedByJob(t *testing.T) {
	captureLogs(t)
	broken := &db.Store{}
	w := NewVideoWorker(Deps{Cfg: testCfg(), Store: &mockStore{}, Cache: cache.New(0), DB: broken})

	sweep0 := unexpectedCount(t, "job", "video_sweep", "runtime.errorString")
	w.tick(context.Background())
	if got := unexpectedCount(t, "job", "video_sweep", "runtime.errorString"); got != sweep0+1 {
		t.Errorf("video_sweep count = %v, want %v", got, sweep0+1)
	}

	cleanup0 := unexpectedCount(t, "job", "video_cleanup", "runtime.errorString")
	w.cleanupOnce(context.Background())
	if got := unexpectedCount(t, "job", "video_cleanup", "runtime.errorString"); got != cleanup0+1 {
		t.Errorf("video_cleanup count = %v, want %v", got, cleanup0+1)
	}
}

func TestUsageEngineLifecycleFollowsTheVideoDB(t *testing.T) {
	store, dsn := startVideoPostgresWithDSN(t)
	ctx := context.Background()
	if err := store.InsertReady(ctx, videoUID(t, "a"), 1, "owner", "files", "pid-a"); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertReady(ctx, videoUID(t, "b"), 1, "owner", "files", "pid-b"); err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueIfAbsent(ctx, videoUID(t, "c"), 1, "owner", "files"); err != nil {
		t.Fatal(err)
	}

	cfg := testCfg()
	cfg.DBDSN = dsn
	cfg.DBPoolMaxConns = 7
	cfg.MetricsUsageRefreshInterval = time.Hour
	s := New(cfg, &mockStore{}, cache.New(0))

	if metricstest.Gather(t).Has("carbonio_preview_db_pool_max_connections", nil) {
		t.Fatal("the pool gauge exists before the database is connected")
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.StartVideoDBAsync(runCtx, cfg)

	initDone := make(chan struct{})
	go func() { s.videoInit.Wait(); close(initDone) }()
	select {
	case <-initDone:
	case <-time.After(30 * time.Second):
		t.Fatal("the video DB never came up")
	}
	s.videoMu.Lock()
	engine := s.usage
	s.videoMu.Unlock()
	if engine == nil {
		t.Fatal("usage engine not registered after the video DB came up")
	}
	select {
	case <-engine.FirstRefresh():
	case <-time.After(30 * time.Second):
		t.Fatal("the first usage refresh never completed")
	}

	g := metricstest.Gather(t)
	for status, want := range map[string]float64{"ready": 2, "pending": 1, "generating": 0, "unsupported": 0, "failed": 0} {
		if got := g.Value("carbonio_usage_preview_videos", map[string]string{"status": status}); got != want {
			t.Errorf("videos{%s} = %v, want %v", status, got, want)
		}
	}
	if got := metricstest.Gather(t).Value("carbonio_usage_preview_videos_viewed_last7d", nil); got != 2 {
		t.Errorf("viewed_last7d = %v, want 2", got)
	}
	for _, metric := range []string{"carbonio.usage.preview.videos", "carbonio.usage.preview.videos.viewed.last7d"} {
		labels := map[string]string{"metric": metric}
		if got := g.Value("carbonio_usage_refresh_errors_total", labels); got != 0 {
			t.Errorf("errors{%s} = %v, want 0", metric, got)
		}
	}
	if got := g.Value("carbonio_usage_refresh_last_success_timestamp_seconds", map[string]string{"metric": "carbonio.usage.preview.videos"}); got <= 0 {
		t.Errorf("last success timestamp = %v, want > 0", got)
	}
	if got := metricstest.Gather(t).Value("carbonio_preview_db_pool_max_connections", nil); got != 7 {
		t.Errorf("db pool max connections = %v, want 7", got)
	}

	s.stopVideo()
	if metricstest.Gather(t).Has("carbonio_preview_db_pool_max_connections", nil) {
		t.Errorf("the pool gauge survives stopVideo")
	}
	s.videoMu.Lock()
	engine = s.usage
	s.videoMu.Unlock()
	if engine != nil {
		t.Errorf("usage engine still registered after stopVideo")
	}
}
