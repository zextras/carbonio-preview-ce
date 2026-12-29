// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const serviceName = "carbonio-preview"

const (
	PoolRender = "render"
	PoolVideo  = "video"

	CacheHit    = "hit"
	CacheMiss   = "miss"
	CacheShared = "shared"

	VideoReady             = "ready"
	VideoUnsupported       = "unsupported"
	VideoRenderError       = "render_error"
	VideoSourceMissing     = "source_missing"
	VideoConnectivityError = "connectivity_error"
	VideoInterrupted       = "interrupted"

	StepProbe   = "probe"
	StepExtract = "extract"
)

var (
	kinds      = []string{"image", "pdf", "document", "video"}
	operations = []string{"preview", "thumbnail"}
	outcomes   = []string{"success", "failure"}
	pools      = []string{PoolRender, PoolVideo}

	durationBuckets = []float64{0.005, 0.025, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120}
	httpBuckets     = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120}
)

var (
	registry   = prometheus.NewRegistry()
	registerer = prometheus.WrapRegistererWith(prometheus.Labels{"service": serviceName}, registry)

	httpRequests = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_server_requests_seconds",
		Help:    "Requests answered by the service.",
		Buckets: httpBuckets,
	}, []string{"method", "uri", "status", "outcome"})

	unexpected = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "carbonio_unexpected_exceptions_total",
		Help: "Failures nobody handled, turned into a server error.",
	}, []string{"api", "call", "exception"})

	renderSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "carbonio_preview_render_seconds",
		Help:    "CPU step of a preview, timed while holding a render slot.",
		Buckets: durationBuckets,
	}, []string{"kind", "operation", "outcome"})

	cacheRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "carbonio_preview_cache_requests_total",
		Help: "GET preview requests that reached the cache.",
	}, []string{"kind", "operation", "result"})

	slotWait = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "carbonio_preview_slot_wait_seconds",
		Help:    "Time from asking for a CPU slot to getting it or giving up.",
		Buckets: durationBuckets,
	}, []string{"pool", "outcome"})

	videoJobs = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "carbonio_preview_video_jobs_total",
		Help: "Video generation attempts by the outcome they reached.",
	}, []string{"status"})

	ffmpegSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "carbonio_preview_video_ffmpeg_seconds",
		Help:    "One ffmpeg run on the downloaded source, under a video slot.",
		Buckets: durationBuckets,
	}, []string{"step", "outcome"})

	dependencySeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "carbonio_preview_dependency_requests_seconds",
		Help:    "Calls preview makes to another service, until the response head arrived.",
		Buckets: durationBuckets,
	}, []string{"dependency", "operation", "outcome"})

	usageVideos = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "carbonio_usage_preview_videos",
		Help: "Video previews by status.",
	}, []string{"status"})

	usageViewed = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "carbonio_usage_preview_videos_viewed_last7d",
		Help: "READY video previews generated or served in the last 7 days.",
	}, nil)

	usageErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "carbonio_usage_refresh_errors_total",
		Help: "Failed refreshes of a usage gauge.",
	}, []string{"metric"})

	usageLastSuccess = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "carbonio_usage_refresh_last_success_timestamp_seconds",
		Help: "Epoch seconds of the last successful refresh of a usage gauge.",
	}, []string{"metric"})
)

func init() {
	registerer.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		httpRequests, unexpected, renderSeconds, cacheRequests, slotWait, videoJobs, ffmpegSeconds,
		dependencySeconds, usageVideos, usageViewed, usageErrors, usageLastSuccess,
		newSlotCollector(), newCacheCollector(), newDBPoolCollector(),
	)

	for _, k := range kinds {
		for _, o := range operations {
			for _, r := range []string{CacheHit, CacheMiss, CacheShared} {
				cacheRequests.WithLabelValues(k, o, r)
			}
			for _, out := range outcomes {
				renderSeconds.WithLabelValues(k, o, out)
			}
		}
	}
	for _, p := range pools {
		slotWait.WithLabelValues(p, "acquired")
		slotWait.WithLabelValues(p, "abandoned")
	}
	for _, r := range []string{VideoReady, VideoUnsupported, VideoRenderError, VideoSourceMissing, VideoConnectivityError, VideoInterrupted} {
		videoJobs.WithLabelValues(r)
	}
	for _, s := range []string{StepProbe, StepExtract} {
		for _, out := range outcomes {
			ffmpegSeconds.WithLabelValues(s, out)
		}
	}
}

var Now = time.Now

func Handler() http.Handler {
	return promhttp.HandlerFor(registry, promhttp.HandlerOpts{})
}

func outcomeLabel(ok bool) string {
	if ok {
		return "success"
	}
	return "failure"
}

func ObserveRender(kind, operation string, start time.Time, ok bool) {
	renderSeconds.WithLabelValues(kind, operation, outcomeLabel(ok)).Observe(Now().Sub(start).Seconds())
}

func CacheRequest(kind, operation, result string) {
	cacheRequests.WithLabelValues(kind, operation, result).Inc()
}

func ObserveSlotWait(pool string, start time.Time, acquired bool) {
	outcome := "abandoned"
	if acquired {
		outcome = "acquired"
	}
	slotWait.WithLabelValues(pool, outcome).Observe(Now().Sub(start).Seconds())
}

func VideoJob(status string) {
	videoJobs.WithLabelValues(status).Inc()
}

func ObserveFFmpeg(step string, start time.Time, ok bool) {
	ffmpegSeconds.WithLabelValues(step, outcomeLabel(ok)).Observe(Now().Sub(start).Seconds())
}

func PreregisterDependency(dependency string, ops ...string) {
	for _, op := range ops {
		for _, out := range outcomes {
			dependencySeconds.WithLabelValues(dependency, op, out)
		}
	}
}

func ObserveDependency(dependency, operation string, start time.Time, ok bool) {
	dependencySeconds.WithLabelValues(dependency, operation, outcomeLabel(ok)).Observe(Now().Sub(start).Seconds())
}
