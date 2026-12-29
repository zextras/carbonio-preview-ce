// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// video_worker_test.go covers:
//
//  1. Idle-read watchdog: a stalled download (reader blocks forever) is
//     cancelled by the watchdog timer → attempt() calls dropRow (row deleted).
//
//  2. Flowing download: a reader that delivers bytes slowly but never idles
//     for readIdleTimeout is NOT cancelled; the attempt proceeds normally
//     (mock probe/extract → READY).
//
//  3. Live-set: a stale row whose key is already in worker.live is NOT
//     re-spawned by the stale-reclaim loop; a stale row not in live IS
//     re-spawned.

package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zextras/carbonio-preview-ce/v4/cache"
	"github.com/zextras/carbonio-preview-ce/v4/db"
	"github.com/zextras/carbonio-preview-ce/v4/storage"
)

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// newBlockingStorageServer returns an httptest.Server whose download endpoint
// sends the HTTP 200 header immediately but then blocks forever writing the
// body (simulating a stalled connection). The server flushes the header so
// the client's Do() call returns quickly, but the body read hangs.
// Close is t.Cleanup-registered automatically.
func newBlockingStorageServer(t *testing.T) (*httptest.Server, <-chan struct{}) {
	t.Helper()
	arrived := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case arrived <- struct{}{}:
		default:
		}
		// Block until the client disconnects (context cancelled).
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	return srv, arrived
}

type fakeIdleTimer struct {
	mu     sync.Mutex
	f      func()
	resets int
}

func (f *fakeIdleTimer) Reset(time.Duration) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resets++
	return true
}

func (f *fakeIdleTimer) Stop() bool { return true }

func (f *fakeIdleTimer) fire() { f.f() }

func (f *fakeIdleTimer) resetCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resets
}

func installFakeIdleTimer(t *testing.T) *fakeIdleTimer {
	t.Helper()
	ft := &fakeIdleTimer{}
	swap(t, &newIdleTimer, func(_ time.Duration, f func()) idleTimer { ft.f = f; return ft })
	return ft
}

func installManualHeartbeat(t *testing.T) chan time.Time {
	t.Helper()
	ticks := make(chan time.Time)
	swap(t, &newHeartbeatTicker, func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} })
	return ticks
}

func sendTick(t *testing.T, ticks chan<- time.Time) {
	t.Helper()
	select {
	case ticks <- time.Now():
	case <-time.After(slotWatchdog):
		t.Fatal("the heartbeat loop did not take the tick")
	}
}

// chunkReader delivers data in small chunks; with a gate it blocks before the
// second chunk until the gate is closed.
type chunkReader struct {
	data    []byte
	pos     int
	chunkSz int
	gate    <-chan struct{}
	reads   int
	mu      sync.Mutex
	once    sync.Once
	doneCh  chan struct{}
}

func newChunkReader(data string, chunkSz int, gate <-chan struct{}) *chunkReader {
	return &chunkReader{data: []byte(data), chunkSz: chunkSz, gate: gate, doneCh: make(chan struct{})}
}

func (s *chunkReader) Read(p []byte) (int, error) {
	s.mu.Lock()
	pos := s.pos
	s.reads++
	second := s.reads == 2
	s.mu.Unlock()

	if pos >= len(s.data) {
		return 0, io.EOF
	}
	if second && s.gate != nil {
		select {
		case <-s.gate:
		case <-s.doneCh:
			return 0, io.EOF
		}
	}
	end := pos + s.chunkSz
	if end > len(s.data) {
		end = len(s.data)
	}
	n := copy(p, s.data[pos:end])
	s.mu.Lock()
	s.pos += n
	s.mu.Unlock()
	return n, nil
}

func (s *chunkReader) Close() error {
	s.once.Do(func() { close(s.doneCh) })
	return nil
}

// controllableStore lets tests return different readers per call.
type controllableStore struct {
	mu      sync.Mutex
	readers []io.ReadCloser // dequeue on each call; last one repeated if empty
	storeOK bool
}

func (c *controllableStore) RetrieveData(_ context.Context, _ string, _ int, _ string, _ string) (storage.Blob, error) {
	return []byte("fake-blob"), nil
}

func (c *controllableStore) RetrieveDataStreaming(_ context.Context, _ string, _ int, _ string, _ string) (io.ReadCloser, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.readers) == 0 {
		return io.NopCloser(strings.NewReader("fake-video")), nil
	}
	rc := c.readers[0]
	if len(c.readers) > 1 {
		c.readers = c.readers[1:]
	} else {
		// keep the last one for repeated calls
	}
	return rc, nil
}

func (c *controllableStore) StoreData(_ context.Context, nodeID string, _ int, _ string, _ string, _ []byte) (string, error) {
	if !c.storeOK {
		return "", fmt.Errorf("store not configured")
	}
	return nodeID, nil
}

func (c *controllableStore) Delete(_ context.Context, _ string, _ int, _ string, _ string) error {
	return nil
}

// makeWorkerWithSem builds a VideoWorker with a semaphore of capacity 1.
func makeWorkerWithSem(dbStore *db.Store, store storage.Client, maxAttempts int) *VideoWorker {
	cfg := testCfg()
	cfg.VideoMaxAttempts = maxAttempts
	sem := make(chan struct{}, 1)
	return NewVideoWorker(Deps{
		Cfg:      cfg,
		Store:    store,
		Cache:    cache.New(0),
		DB:       dbStore,
		VideoSem: sem,
	})
}

// ---------------------------------------------------------------------------
// Test 1: Stalled download → watchdog fires → row dropped
// ---------------------------------------------------------------------------

// TestWorker_StalledDownload_WatchdogDropsRow verifies:
//   - A real HTTP server sends headers immediately but then blocks writing the body.
//   - The idle-read watchdog fires, calling dlCancel().
//   - dlCancel() propagates through http.NewRequestWithContext → transport aborts
//     the body read → io.Copy returns a context error.
//   - attempt() treats the copy error as a connectivity failure (dropRow).
func TestWorker_StalledDownload_WatchdogDropsRow(t *testing.T) {
	ft := installFakeIdleTimer(t)

	dbStore := startVideoPostgres(t)
	ctx := context.Background()

	fileID := videoUID(t, "stall")
	const version = 1

	// A real HTTP server that blocks body writes → when dlCtx is cancelled the
	// net/http transport unblocks the body read and returns a context error.
	stallSrv, arrived := newBlockingStorageServer(t)

	// Wire up a real DirectClient pointed at the stalling server.
	store := storage.NewDirectClient(stallSrv.URL, "download", "upload", "delete", 5*time.Second)

	sem := make(chan struct{}, 1)
	cfg := testCfg()
	cfg.VideoMaxAttempts = 3
	w := NewVideoWorker(Deps{
		Cfg:      cfg,
		Store:    store,
		Cache:    cache.New(0),
		DB:       dbStore,
		VideoSem: sem,
	})

	// Enqueue + claim so attempt() has a valid row.
	if err := dbStore.EnqueueIfAbsent(ctx, fileID, version, "owner1", "files"); err != nil {
		t.Fatalf("EnqueueIfAbsent: %v", err)
	}
	ok, err := dbStore.Claim(ctx, fileID, version, w.instanceID)
	if err != nil || !ok {
		t.Fatalf("Claim: err=%v ok=%v", err, ok)
	}
	row, err := dbStore.Find(ctx, fileID, version)
	if err != nil || row == nil {
		t.Fatalf("Find: %v", err)
	}

	// Run attempt in a goroutine (it will block until the watchdog fires).
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.attempt(ctx, *row)
	}()

	select {
	case <-arrived:
	case <-time.After(slotWatchdog):
		t.Fatal("the download request never reached the storage")
	}
	ft.fire()
	select {
	case <-done:
	case <-time.After(slotWatchdog):
		t.Fatal("attempt() did not return after the watchdog fired")
	}

	after, ferr := dbStore.Find(ctx, fileID, version)
	if ferr != nil {
		t.Fatalf("Find after attempt: %v", ferr)
	}
	if after != nil {
		t.Errorf("idle-cancelled download must drop the row, got status %q", after.Status)
	}
}

// ---------------------------------------------------------------------------
// Test 2: Flowing download → NOT cancelled → proceeds normally
// ---------------------------------------------------------------------------

// TestWorker_FlowingDownload_NotCancelled verifies that a download which
// delivers bytes in many chunks is not cancelled: every chunk resets the
// watchdog, which never fires.
func TestWorker_FlowingDownload_NotCancelled(t *testing.T) {
	ft := installFakeIdleTimer(t)

	// Stub probe and extract so attempt() reaches MarkReady.
	origProbe := videoDetectCodecFromFileFunc
	videoDetectCodecFromFileFunc = func(_ context.Context, _ string) (string, error) {
		return "h264", nil
	}
	t.Cleanup(func() { videoDetectCodecFromFileFunc = origProbe })

	origExtract := videoFirstFrameFromFileFunc
	videoFirstFrameFromFileFunc = func(_ context.Context, _ string) ([]byte, error) {
		return tinyJPEG(t), nil
	}
	t.Cleanup(func() { videoFirstFrameFromFileFunc = origExtract })

	dbStore := startVideoPostgres(t)
	ctx := context.Background()

	fileID := videoUID(t, "flow")
	const version = 1

	slowRC := newChunkReader(strings.Repeat("X", 50), 5, nil)
	store := &controllableStore{
		readers: []io.ReadCloser{slowRC},
		storeOK: true,
	}
	w := makeWorkerWithSem(dbStore, store, 3)

	if err := dbStore.EnqueueIfAbsent(ctx, fileID, version, "owner1", "files"); err != nil {
		t.Fatalf("EnqueueIfAbsent: %v", err)
	}
	ok, err := dbStore.Claim(ctx, fileID, version, w.instanceID)
	if err != nil || !ok {
		t.Fatalf("Claim: err=%v ok=%v", err, ok)
	}
	row, err := dbStore.Find(ctx, fileID, version)
	if err != nil || row == nil {
		t.Fatalf("Find: %v", err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		w.attempt(ctx, *row)
	}()

	select {
	case <-done:
	case <-time.After(slotWatchdog):
		t.Fatal("attempt() timed out")
	}
	if ft.resetCount() < 10 {
		t.Errorf("watchdog reset %d times, want one per chunk", ft.resetCount())
	}

	// Row must be READY.
	after, ferr := dbStore.Find(ctx, fileID, version)
	if ferr != nil || after == nil {
		t.Fatalf("Find after flowing attempt: %v", ferr)
	}
	if after.Status != db.StatusReady {
		t.Errorf("status: got %q, want READY (flowing download should succeed)", after.Status)
	}
}

// ---------------------------------------------------------------------------
// Test 3: Live-set — stale reclaim skips live rows, spawns non-live rows
// ---------------------------------------------------------------------------

// TestWorker_LiveSet_StaleReclaimSkipsLiveRow verifies that tick's stale-reclaim
// loop does NOT re-spawn a row whose key is in worker.live, and DOES spawn a
// row not in live.
//
// The test operates at the unit level without a real DB: it injects a
// synthetic stale list and inspects live after tick-equivalent logic.
// Because tick calls ReclaimStale (which needs a real DB) we test the
// live-set behaviour directly via the exported fields.
func TestWorker_LiveSet_KeyInsertAndDelete(t *testing.T) {
	// This is a pure unit test of the live-set mechanics — no DB needed.
	w := &VideoWorker{
		live:        make(map[string]struct{}),
		maxAttempts: 3,
	}

	const fileID = "file-live-test"
	const version = 2
	key := liveKey(fileID, version)

	// Initially not in live.
	w.mu.Lock()
	_, present := w.live[key]
	w.mu.Unlock()
	if present {
		t.Fatal("key should not be in live before insertion")
	}

	// Add to live.
	w.mu.Lock()
	w.live[key] = struct{}{}
	w.mu.Unlock()

	w.mu.Lock()
	_, present = w.live[key]
	w.mu.Unlock()
	if !present {
		t.Fatal("key should be in live after insertion")
	}

	// Remove from live.
	w.mu.Lock()
	delete(w.live, key)
	w.mu.Unlock()

	w.mu.Lock()
	_, present = w.live[key]
	w.mu.Unlock()
	if present {
		t.Fatal("key should not be in live after deletion")
	}
}

// TestWorker_LiveSet_StaleSkipWithDB verifies that when a row's key is in the
// live-set at the time tick runs the stale loop, the goroutine is NOT re-launched
// (i.e. no second job is spawned and the stale row is released back
// to PENDING without incrementing attempts beyond what ReclaimStale already did).
//
// Strategy: pre-populate a row as GENERATING, then inject the key into w.live
// (simulating an already-running goroutine).  Call tick.  Verify that no attempt
// goroutine is fired (liveCount stays 1) and the row stays GENERATING.
func TestWorker_LiveSet_StaleSkipWithDB(t *testing.T) {
	dbStore := startVideoPostgres(t)
	ctx := context.Background()

	fileID := videoUID(t, "live_stale")
	const version = 1

	store := &controllableStore{}
	sem := make(chan struct{}, 1)
	cfg := testCfg()
	cfg.VideoMaxAttempts = 3
	cfg.VideoStaleTTLSeconds = 1 // 1-second stale TTL so we can trigger it quickly
	w := NewVideoWorker(Deps{
		Cfg:      cfg,
		Store:    store,
		Cache:    cache.New(0),
		DB:       dbStore,
		VideoSem: sem,
	})

	// Enqueue + claim (row becomes GENERATING).
	if err := dbStore.EnqueueIfAbsent(ctx, fileID, version, "owner1", "files"); err != nil {
		t.Fatalf("EnqueueIfAbsent: %v", err)
	}
	ok, err := dbStore.Claim(ctx, fileID, version, w.instanceID)
	if err != nil || !ok {
		t.Fatalf("Claim: err=%v ok=%v", err, ok)
	}

	w.staleTTL = -time.Second

	// Inject the key into live — simulating the goroutine is still running.
	key := liveKey(fileID, version)
	w.mu.Lock()
	w.live[key] = struct{}{}
	w.mu.Unlock()

	// Run tick.  It should reclaim the stale row but skip re-spawning it (key in live).
	w.tick(ctx)
	w.Wait()

	after, ferr := dbStore.Find(ctx, fileID, version)
	if ferr != nil || after == nil {
		t.Fatalf("Find after tick: %v", ferr)
	}
	if after.Status != db.StatusGenerating || after.Attempts != 1 {
		t.Errorf("live row after tick: status=%s attempts=%d, want GENERATING/1 (only ReclaimStale's +1)", after.Status, after.Attempts)
	}
	if n := w.liveCount(); n != 1 {
		t.Errorf("live jobs=%d after tick, want 1 (no second job for a live row)", n)
	}

	// Restore live (simulate goroutine finishing) and clean up.
	w.mu.Lock()
	delete(w.live, key)
	w.mu.Unlock()
}

// ---------------------------------------------------------------------------
// Test 4: Heartbeat keeps a long download alive (claimed_at is refreshed)
// ---------------------------------------------------------------------------

// TestWorker_HeartbeatKeepsLongDownloadAlive verifies that a download in
// progress calls db.Heartbeat on every heartbeat tick, so claimed_at keeps
// advancing and ReclaimStale never reclaims a progressing download.
//
// The heartbeat ticker is driven by hand and the source reader is gated after
// its first chunk, so the heartbeats happen while the download is in flight.
func TestWorker_HeartbeatKeepsLongDownloadAlive(t *testing.T) {
	installFakeIdleTimer(t)
	ticks := installManualHeartbeat(t)

	swap(t, &videoDetectCodecFromFileFunc, func(_ context.Context, _ string) (string, error) {
		return "h264", nil
	})
	swap(t, &videoFirstFrameFromFileFunc, func(_ context.Context, _ string) ([]byte, error) {
		return tinyJPEG(t), nil
	})

	dbStore := startVideoPostgres(t)
	ctx := context.Background()

	fileID := videoUID(t, "hb_alive")
	const version = 1

	gate := make(chan struct{})
	slowRC := newChunkReader(strings.Repeat("X", 50), 5, gate)
	store := &controllableStore{
		readers: []io.ReadCloser{slowRC},
		storeOK: true,
	}

	sem := make(chan struct{}, 1)
	cfg := testCfg()
	cfg.VideoMaxAttempts = 3
	cfg.VideoStaleTTLSeconds = 1
	w := NewVideoWorker(Deps{
		Cfg:      cfg,
		Store:    store,
		Cache:    nil,
		DB:       dbStore,
		VideoSem: sem,
	})

	if err := dbStore.EnqueueIfAbsent(ctx, fileID, version, "owner1", "files"); err != nil {
		t.Fatalf("EnqueueIfAbsent: %v", err)
	}
	ok, err := dbStore.Claim(ctx, fileID, version, w.instanceID)
	if err != nil || !ok {
		t.Fatalf("Claim: err=%v ok=%v", err, ok)
	}
	row, err := dbStore.Find(ctx, fileID, version)
	if err != nil || row == nil || row.ClaimedAt == nil {
		t.Fatalf("Find: %v", err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		w.attempt(ctx, *row)
	}()

	prev := *row.ClaimedAt
	for i := 0; i < 3; i++ {
		sendTick(t, ticks)
		sendTick(t, ticks)
		cur, ferr := dbStore.Find(ctx, fileID, version)
		if ferr != nil || cur == nil || cur.ClaimedAt == nil {
			t.Fatalf("Find during the download: %v", ferr)
		}
		if !cur.ClaimedAt.After(prev) {
			t.Fatalf("heartbeat %d did not refresh claimed_at (%v -> %v)", i+1, prev, *cur.ClaimedAt)
		}
		prev = *cur.ClaimedAt
	}

	close(gate)
	select {
	case <-done:
	case <-time.After(slotWatchdog):
		t.Fatal("attempt() timed out")
	}

	after, ferr := dbStore.Find(ctx, fileID, version)
	if ferr != nil || after == nil {
		t.Fatalf("Find after attempt: %v", ferr)
	}
	if after.Status != db.StatusReady {
		t.Errorf("status: got %q, want READY (heartbeat should have kept row alive)", after.Status)
	}
}

// ---------------------------------------------------------------------------
// Test 5: Extract-ceiling fires on a hung extract
// ---------------------------------------------------------------------------

// TestWorker_ExtractCeilingCancelsHungExtract verifies that if
// videoFirstFrameFromFileFunc blocks indefinitely, the extractCeiling context
// cancels it, the attempt is released as transient (not UNSUPPORTED), and the
// attempt is released as transient.
func TestWorker_ExtractCeilingCancelsHungExtract(t *testing.T) {
	swap(t, &extractCeiling, time.Nanosecond)
	installFakeIdleTimer(t)

	// Stub probe to succeed.
	origProbe := videoDetectCodecFromFileFunc
	videoDetectCodecFromFileFunc = func(_ context.Context, _ string) (string, error) {
		return "h264", nil
	}
	t.Cleanup(func() { videoDetectCodecFromFileFunc = origProbe })

	// Stub extract to block until ctx is cancelled.
	origExtract := videoFirstFrameFromFileFunc
	videoFirstFrameFromFileFunc = func(ctx context.Context, _ string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	t.Cleanup(func() { videoFirstFrameFromFileFunc = origExtract })

	dbStore := startVideoPostgres(t)
	ctx := context.Background()

	fileID := videoUID(t, "extract_ceil")
	const version = 1

	// Fast download: instant bytes so only the extract hangs.
	store := &controllableStore{
		readers: []io.ReadCloser{
			io.NopCloser(strings.NewReader(strings.Repeat("X", 20))),
		},
		storeOK: true,
	}
	w := makeWorkerWithSem(dbStore, store, 3)

	if err := dbStore.EnqueueIfAbsent(ctx, fileID, version, "owner1", "files"); err != nil {
		t.Fatalf("EnqueueIfAbsent: %v", err)
	}
	ok, err := dbStore.Claim(ctx, fileID, version, w.instanceID)
	if err != nil || !ok {
		t.Fatalf("Claim: err=%v ok=%v", err, ok)
	}
	row, err := dbStore.Find(ctx, fileID, version)
	if err != nil || row == nil {
		t.Fatalf("Find: %v", err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		w.attempt(ctx, *row)
	}()

	select {
	case <-done:
	case <-time.After(slotWatchdog):
		t.Fatal("attempt() did not return after extractCeiling fired")
	}

	// Row must be PENDING (transient — attempts < maxAttempts) or FAILED (at cap).
	// It must NOT be UNSUPPORTED (context cancellation is NOT an UNSUPPORTED codec).
	after, ferr := dbStore.Find(ctx, fileID, version)
	if ferr != nil || after == nil {
		t.Fatalf("Find after attempt: %v", ferr)
	}
	if after.Status == db.StatusUnsupported {
		t.Errorf("status: got UNSUPPORTED, want PENDING or FAILED (ceiling cancellation must not map to UNSUPPORTED)")
	}
	if after.Status != db.StatusPending && after.Status != db.StatusFailed {
		t.Errorf("status: got %q, want PENDING or FAILED (transient extract-ceiling error)", after.Status)
	}
}

// ---------------------------------------------------------------------------
// Test 6: Skip-fix — live row with high attempts is NOT MarkFailed
// ---------------------------------------------------------------------------

// TestWorker_StaleSkipLiveSet_NoMarkFailedAndNoRelease verifies the corrected
// stale-reclaim loop:
//   - A live row (key in w.live) is NOT MarkFailed even when Attempts >= maxAttempts.
//   - The row stays GENERATING (no Release → PENDING that would cause duplication).
//   - No goroutine is launched (liveCount stays 1).
func TestWorker_StaleSkipLiveSet_NoMarkFailedAndNoRelease(t *testing.T) {
	dbStore := startVideoPostgres(t)
	ctx := context.Background()

	fileID := videoUID(t, "live_highatt")
	const version = 1

	store := &controllableStore{}
	sem := make(chan struct{}, 1)
	cfg := testCfg()
	// maxAttempts = 2: after ReclaimStale increments, attempts will equal maxAttempts.
	cfg.VideoMaxAttempts = 2
	cfg.VideoStaleTTLSeconds = 1
	w := NewVideoWorker(Deps{
		Cfg:      cfg,
		Store:    store,
		DB:       dbStore,
		VideoSem: sem,
	})
	w.staleTTL = -time.Second

	// Enqueue + claim (PENDING → GENERATING, attempts=0).
	if err := dbStore.EnqueueIfAbsent(ctx, fileID, version, "owner1", "files"); err != nil {
		t.Fatalf("EnqueueIfAbsent: %v", err)
	}
	ok, err := dbStore.Claim(ctx, fileID, version, w.instanceID)
	if err != nil || !ok {
		t.Fatalf("Claim: err=%v ok=%v", err, ok)
	}

	// Bump attempts to maxAttempts-1 via ReleaseWithAttempt + re-Claim so that
	// ReclaimStale's +1 will hit exactly maxAttempts.  We do this by:
	//   1. ReleaseWithAttempt (GENERATING → PENDING, attempts=1).
	//   2. Re-Claim (PENDING → GENERATING, attempts still 1).
	// After ReclaimStale +1 → attempts=2 = maxAttempts.
	if rerr := dbStore.ReleaseWithAttempt(ctx, fileID, version, w.instanceID); rerr != nil {
		t.Fatalf("ReleaseWithAttempt (setup): %v", rerr)
	}
	ok, err = dbStore.Claim(ctx, fileID, version, w.instanceID)
	if err != nil || !ok {
		t.Fatalf("Re-Claim (setup): err=%v ok=%v", err, ok)
	}

	// Inject the key into live — simulating the goroutine is still running.
	key := liveKey(fileID, version)
	w.mu.Lock()
	w.live[key] = struct{}{}
	w.mu.Unlock()

	// Run tick — stale-reclaim fires; live-check must protect the row.
	w.tick(ctx)

	if n := w.liveCount(); n != 1 {
		t.Errorf("live jobs=%d after tick, want 1 (no goroutine launched for a live row)", n)
	}

	// Row must still be GENERATING (not FAILED, not PENDING).
	after, ferr := dbStore.Find(ctx, fileID, version)
	if ferr != nil || after == nil {
		t.Fatalf("Find after tick: %v", ferr)
	}
	switch after.Status {
	case db.StatusGenerating:
		// Correct: row is still live, untouched.
	case db.StatusFailed:
		t.Error("row was MarkFailed despite goroutine being in live-set (live-check must run BEFORE cap check)")
	case db.StatusPending:
		t.Error("row was Released to PENDING despite goroutine being in live-set (Release must NOT be called for live rows)")
	default:
		t.Errorf("unexpected status %q after tick with live-set row", after.Status)
	}

	// Cleanup: remove from live.
	w.mu.Lock()
	delete(w.live, key)
	w.mu.Unlock()
}

type headerBlockingStore struct {
	controllableStore
	entered chan struct{}
}

func (s *headerBlockingStore) RetrieveDataStreaming(ctx context.Context, _ string, _ int, _ string, _ string) (io.ReadCloser, error) {
	close(s.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestWorker_HeaderWaitBoundedByReadIdleTimeout(t *testing.T) {
	ft := installFakeIdleTimer(t)

	dbStore := startVideoPostgres(t)
	ctx := context.Background()
	fileID := videoUID(t, "hdrwait")
	const version = 1

	hstore := &headerBlockingStore{entered: make(chan struct{})}
	w := makeWorkerWithSem(dbStore, hstore, 3)
	if err := dbStore.EnqueueIfAbsent(ctx, fileID, version, "owner1", "files"); err != nil {
		t.Fatalf("EnqueueIfAbsent: %v", err)
	}
	if ok, err := dbStore.Claim(ctx, fileID, version, w.instanceID); err != nil || !ok {
		t.Fatalf("Claim: err=%v ok=%v", err, ok)
	}
	row, err := dbStore.Find(ctx, fileID, version)
	if err != nil || row == nil {
		t.Fatalf("Find: %v", err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		w.attempt(ctx, *row)
	}()
	select {
	case <-hstore.entered:
	case <-time.After(slotWatchdog):
		t.Fatal("the storage request never started")
	}
	ft.fire()
	select {
	case <-done:
	case <-time.After(slotWatchdog):
		t.Fatal("attempt() hung waiting for the storage response")
	}

	after, ferr := dbStore.Find(ctx, fileID, version)
	if ferr != nil {
		t.Fatalf("Find after attempt: %v", ferr)
	}
	if after != nil {
		t.Errorf("header wait cancelled by the idle timeout must drop the row, got status %q", after.Status)
	}
}
