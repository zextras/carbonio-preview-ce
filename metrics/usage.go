// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package metrics

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

const (
	usageVideosMetric = "carbonio.usage.preview.videos"
	usageViewedMetric = "carbonio.usage.preview.videos.viewed.last7d"

	usageFirstRetry   = 30 * time.Second
	usageQueryTimeout = 125 * time.Second
	usageViewedWindow = 7 * 24 * time.Hour
)

var usageStatuses = []string{"PENDING", "GENERATING", "READY", "UNSUPPORTED", "FAILED"}

type UsageSource interface {
	CountByStatus(ctx context.Context) (map[string]int64, error)
	CountReadyAccessedSince(ctx context.Context, since time.Time) (int64, error)
}

type usageClock struct {
	now  func() time.Time
	wait func(ctx context.Context, d time.Duration) bool
}

func realUsageClock() usageClock {
	return usageClock{
		now: time.Now,
		wait: func(ctx context.Context, d time.Duration) bool {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
				return true
			case <-ctx.Done():
				return false
			}
		},
	}
}

type usageGauge struct {
	name      string
	refresh   func(ctx context.Context, now time.Time) error
	succeeded bool
}

type UsageEngine struct {
	done  chan struct{}
	first chan struct{}
}

func (e *UsageEngine) FirstRefresh() <-chan struct{} {
	return e.first
}

func (e *UsageEngine) Wait() {
	<-e.done
}

func StartUsage(ctx context.Context, interval time.Duration, src UsageSource) *UsageEngine {
	return startUsage(ctx, interval, src, realUsageClock())
}

func startUsage(ctx context.Context, interval time.Duration, src UsageSource, clock usageClock) *UsageEngine {
	gauges := []*usageGauge{
		{name: usageVideosMetric, refresh: func(ctx context.Context, _ time.Time) error {
			counts, err := src.CountByStatus(ctx)
			if err != nil {
				return err
			}
			for _, s := range usageStatuses {
				usageVideos.WithLabelValues(strings.ToLower(s)).Set(float64(counts[s]))
			}
			return nil
		}},
		{name: usageViewedMetric, refresh: func(ctx context.Context, now time.Time) error {
			n, err := src.CountReadyAccessedSince(ctx, now.Add(-usageViewedWindow))
			if err != nil {
				return err
			}
			usageViewed.WithLabelValues().Set(float64(n))
			return nil
		}},
	}
	for _, g := range gauges {
		usageErrors.WithLabelValues(g.name)
		usageLastSuccess.WithLabelValues(g.name).Set(0)
	}
	e := &UsageEngine{done: make(chan struct{}), first: make(chan struct{})}
	go func() {
		defer close(e.done)
		runUsage(ctx, interval, gauges, clock, e.first)
	}()
	return e
}

func runUsage(ctx context.Context, interval time.Duration, gauges []*usageGauge, clock usageClock, first chan<- struct{}) {
	refresh(ctx, gauges, clock, true)
	close(first)
	lastFull := clock.now()
	retry := min(usageFirstRetry, interval)
	for {
		var delay time.Duration
		if !allSucceeded(gauges) {
			delay = retry
			retry = min(retry*2, interval)
		} else {
			delay = max(0, lastFull.Add(interval).Sub(clock.now()))
			retry = min(usageFirstRetry, interval)
		}
		if !clock.wait(ctx, delay) {
			return
		}
		now := clock.now()
		full := allSucceeded(gauges) || now.Sub(lastFull) >= interval
		refresh(ctx, gauges, clock, full)
		if full {
			lastFull = now
		}
	}
}

func allSucceeded(gauges []*usageGauge) bool {
	for _, g := range gauges {
		if !g.succeeded {
			return false
		}
	}
	return true
}

func refresh(ctx context.Context, gauges []*usageGauge, clock usageClock, all bool) {
	for _, g := range gauges {
		if ctx.Err() != nil {
			return
		}
		if !all && g.succeeded {
			continue
		}
		now := clock.now()
		if err := refreshOne(ctx, g, now); err != nil {
			if ctx.Err() != nil {
				return
			}
			usageErrors.WithLabelValues(g.name).Inc()
			slog.Warn("usage gauge refresh failed", "metric", g.name, "err", err)
			continue
		}
		g.succeeded = true
		usageLastSuccess.WithLabelValues(g.name).Set(float64(now.Unix()))
	}
}

func refreshOne(ctx context.Context, g *usageGauge, now time.Time) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, usageQueryTimeout)
	defer cancel()
	return g.refresh(ctx, now)
}
