// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package metrics

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"
)

type fakeUsageSource struct {
	mu          sync.Mutex
	statusCalls int
	viewedCalls int
	lastSince   time.Time
	status      func(call int) (map[string]int64, error)
	viewed      func(call int) (int64, error)
}

func (f *fakeUsageSource) CountByStatus(context.Context) (map[string]int64, error) {
	f.mu.Lock()
	f.statusCalls++
	n := f.statusCalls
	f.mu.Unlock()
	return f.status(n)
}

func (f *fakeUsageSource) CountReadyAccessedSince(_ context.Context, since time.Time) (int64, error) {
	f.mu.Lock()
	f.viewedCalls++
	n := f.viewedCalls
	f.lastSince = since
	f.mu.Unlock()
	return f.viewed(n)
}

type fakeClock struct {
	t     time.Time
	waits []time.Duration
	stop  int
}

func (c *fakeClock) clock(cancel context.CancelFunc) usageClock {
	return usageClock{
		now: func() time.Time { return c.t },
		wait: func(ctx context.Context, d time.Duration) bool {
			c.waits = append(c.waits, d)
			c.t = c.t.Add(d)
			if len(c.waits) >= c.stop {
				cancel()
				return false
			}
			return true
		},
	}
}

func runUsageFor(t *testing.T, interval time.Duration, src UsageSource, start time.Time, waits int) *fakeClock {
	t.Helper()
	resetUsage()
	t.Cleanup(resetUsage)
	fc := &fakeClock{t: start, stop: waits}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startUsage(ctx, interval, src, fc.clock(cancel)).Wait()
	return fc
}

var t0 = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

func okSource() *fakeUsageSource {
	return &fakeUsageSource{
		status: func(int) (map[string]int64, error) { return map[string]int64{"READY": 3, "FAILED": 1, "WEIRD": 8}, nil },
		viewed: func(int) (int64, error) { return 2, nil },
	}
}

func TestUsageAbsentBeforeFirstSuccessAndBookkeepingFromStart(t *testing.T) {
	src := &fakeUsageSource{
		status: func(int) (map[string]int64, error) { return nil, errors.New("db down") },
		viewed: func(int) (int64, error) { return 0, errors.New("db down") },
	}
	runUsageFor(t, time.Hour, src, t0, 1)
	if got := labelSets(t, "carbonio_usage_preview_videos"); len(got) != 0 {
		t.Errorf("status gauge present without a success: %v", got)
	}
	if got := labelSets(t, "carbonio_usage_preview_videos_viewed_last7d"); len(got) != 0 {
		t.Errorf("viewed gauge present without a success: %v", got)
	}
	for _, m := range []string{"carbonio.usage.preview.videos", "carbonio.usage.preview.videos.viewed.last7d"} {
		if v := value(t, "carbonio_usage_refresh_errors_total", "metric="+m); v != 1 {
			t.Errorf("errors{%s} = %v, want 1", m, v)
		}
		if v := value(t, "carbonio_usage_refresh_last_success_timestamp_seconds", "metric="+m); v != 0 {
			t.Errorf("last success{%s} = %v, want 0", m, v)
		}
	}
}

func TestUsageBookkeepingExistsFromEngineStart(t *testing.T) {
	src := okSource()
	runUsageFor(t, time.Hour, src, t0, 1)
	if v := value(t, "carbonio_usage_refresh_errors_total", "metric=carbonio.usage.preview.videos"); v != 0 {
		t.Errorf("errors = %v, want 0", v)
	}
}

func TestUsageZeroFilledStatusesAndTimestamps(t *testing.T) {
	src := okSource()
	runUsageFor(t, time.Hour, src, t0, 1)
	want := map[string]float64{"pending": 0, "generating": 0, "ready": 3, "unsupported": 0, "failed": 1}
	if got := labelSets(t, "carbonio_usage_preview_videos"); len(got) != 5 {
		t.Fatalf("status series = %v, want the five statuses only", got)
	}
	for s, w := range want {
		if v := value(t, "carbonio_usage_preview_videos", "status="+s); v != w {
			t.Errorf("status %s = %v, want %v", s, v, w)
		}
	}
	if v := value(t, "carbonio_usage_preview_videos_viewed_last7d", ""); v != 2 {
		t.Errorf("viewed = %v, want 2", v)
	}
	if want := t0.Add(-7 * 24 * time.Hour); !src.lastSince.Equal(want) {
		t.Errorf("since = %v, want %v", src.lastSince, want)
	}
	for _, m := range []string{"carbonio.usage.preview.videos", "carbonio.usage.preview.videos.viewed.last7d"} {
		if v := value(t, "carbonio_usage_refresh_last_success_timestamp_seconds", "metric="+m); v != float64(t0.Unix()) {
			t.Errorf("last success{%s} = %v, want %d", m, v, t0.Unix())
		}
	}
}

func TestUsageKeepsLastValueOnFailure(t *testing.T) {
	src := &fakeUsageSource{
		status: func(n int) (map[string]int64, error) {
			if n == 1 {
				return map[string]int64{"READY": 5}, nil
			}
			return nil, errors.New("timeout")
		},
		viewed: func(n int) (int64, error) {
			if n == 1 {
				return 4, nil
			}
			return 0, errors.New("timeout")
		},
	}
	fc := runUsageFor(t, time.Hour, src, t0, 2)
	if !reflect.DeepEqual(fc.waits, []time.Duration{time.Hour, time.Hour}) {
		t.Errorf("waits = %v, want one interval each once everything succeeded", fc.waits)
	}
	if src.statusCalls != 2 || src.viewedCalls != 2 {
		t.Fatalf("calls = %d/%d, want 2/2 (all gauges refreshed every interval)", src.statusCalls, src.viewedCalls)
	}
	if v := value(t, "carbonio_usage_preview_videos", "status=ready"); v != 5 {
		t.Errorf("ready = %v, want the last good value 5", v)
	}
	if v := value(t, "carbonio_usage_preview_videos_viewed_last7d", ""); v != 4 {
		t.Errorf("viewed = %v, want the last good value 4", v)
	}
	if v := value(t, "carbonio_usage_refresh_errors_total", "metric=carbonio.usage.preview.videos"); v != 1 {
		t.Errorf("errors = %v, want 1", v)
	}
	if v := value(t, "carbonio_usage_refresh_last_success_timestamp_seconds", "metric=carbonio.usage.preview.videos"); v != float64(t0.Unix()) {
		t.Errorf("last success moved on failure: %v", v)
	}
}

func TestUsageBackoffRefreshesOnlyNeverSucceededGauge(t *testing.T) {
	newSrc := func() *fakeUsageSource {
		return &fakeUsageSource{
			status: func(int) (map[string]int64, error) { return map[string]int64{"PENDING": 1}, nil },
			viewed: func(int) (int64, error) { return 0, errors.New("db down") },
		}
	}
	src := newSrc()
	fc := runUsageFor(t, time.Hour, src, t0, 8)
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour}
	if !reflect.DeepEqual(fc.waits, want) {
		t.Errorf("waits = %v, want %v", fc.waits, want)
	}

	src = newSrc()
	runUsageFor(t, time.Hour, src, t0, 7)
	if src.statusCalls != 1 || src.viewedCalls != 7 {
		t.Errorf("after 6 retries calls = %d/%d, want the succeeded gauge untouched (1/7)", src.statusCalls, src.viewedCalls)
	}

	src = newSrc()
	runUsageFor(t, time.Hour, src, t0, 8)
	if src.statusCalls != 2 || src.viewedCalls != 8 {
		t.Errorf("after one interval calls = %d/%d, want a full refresh (2/8)", src.statusCalls, src.viewedCalls)
	}
}

func TestUsageBackoffCappedAtShortInterval(t *testing.T) {
	src := &fakeUsageSource{
		status: func(int) (map[string]int64, error) { return nil, errors.New("down") },
		viewed: func(int) (int64, error) { return 0, errors.New("down") },
	}
	fc := runUsageFor(t, 45*time.Second, src, t0, 4)
	want := []time.Duration{30 * time.Second, 45 * time.Second, 45 * time.Second, 45 * time.Second}
	if !reflect.DeepEqual(fc.waits, want) {
		t.Errorf("waits = %v, want %v", fc.waits, want)
	}
	fc = runUsageFor(t, 10*time.Second, src, t0, 2)
	if fc.waits[0] != 10*time.Second {
		t.Errorf("first retry = %v, want the interval when shorter than 30s", fc.waits[0])
	}
}

func TestUsageBackoffResetsAfterAllSucceeded(t *testing.T) {
	src := &fakeUsageSource{
		status: func(int) (map[string]int64, error) { return map[string]int64{}, nil },
		viewed: func(n int) (int64, error) {
			if n <= 2 {
				return 0, errors.New("down")
			}
			return 1, nil
		},
	}
	fc := runUsageFor(t, time.Hour, src, t0, 4)
	want := []time.Duration{30 * time.Second, time.Minute, time.Hour - 90*time.Second, time.Hour}
	if !reflect.DeepEqual(fc.waits, want) {
		t.Errorf("waits = %v, want %v", fc.waits, want)
	}
}

func TestUsagePanicIsRecoveredAndOtherGaugeRuns(t *testing.T) {
	src := &fakeUsageSource{
		status: func(int) (map[string]int64, error) { panic("bug") },
		viewed: func(int) (int64, error) { return 6, nil },
	}
	runUsageFor(t, time.Hour, src, t0, 1)
	if v := value(t, "carbonio_usage_refresh_errors_total", "metric=carbonio.usage.preview.videos"); v != 1 {
		t.Errorf("errors = %v, want 1", v)
	}
	if v := value(t, "carbonio_usage_preview_videos_viewed_last7d", ""); v != 6 {
		t.Errorf("viewed = %v, want 6 despite the other gauge panicking", v)
	}
	if got := labelSets(t, "carbonio_usage_preview_videos"); len(got) != 0 {
		t.Errorf("status gauge present after a panic: %v", got)
	}
}

func TestUsageEngineStopsWithContext(t *testing.T) {
	resetUsage()
	t.Cleanup(resetUsage)
	ctx, cancel := context.WithCancel(context.Background())
	e := StartUsage(ctx, time.Hour, okSource())
	cancel()
	done := make(chan struct{})
	go func() { e.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("engine did not stop after its context ended")
	}
}

func TestUsageContextEndDuringQueryIsNotAnError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	src := &fakeUsageSource{
		status: func(int) (map[string]int64, error) { cancel(); return nil, context.Canceled },
		viewed: func(int) (int64, error) { return 1, nil },
	}
	resetUsage()
	t.Cleanup(resetUsage)
	StartUsage(ctx, time.Hour, src).Wait()
	if v := value(t, "carbonio_usage_refresh_errors_total", "metric=carbonio.usage.preview.videos"); v != 0 {
		t.Errorf("shutdown counted as a refresh error: %v", v)
	}
}

func TestUsageFullRefreshStaysOnTheIntervalAfterPartialRecovery(t *testing.T) {
	fc := &fakeClock{t: t0, stop: 6}
	var statusAt []time.Time
	src := &fakeUsageSource{
		status: func(int) (map[string]int64, error) {
			statusAt = append(statusAt, fc.t)
			return map[string]int64{"READY": 1}, nil
		},
		viewed: func(n int) (int64, error) {
			if n <= 3 {
				return 0, errors.New("db down")
			}
			return 1, nil
		},
	}
	resetUsage()
	t.Cleanup(resetUsage)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startUsage(ctx, time.Hour, src, fc.clock(cancel)).Wait()

	want := []time.Time{t0, t0.Add(time.Hour), t0.Add(2 * time.Hour)}
	if !reflect.DeepEqual(statusAt, want) {
		t.Errorf("status refreshed at %v, want %v (every interval from the last full refresh)", statusAt, want)
	}
}
