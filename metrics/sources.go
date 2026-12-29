// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package metrics

import (
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

type slotSource func() (inUse, capacity, waiters int)

type cacheSource func() (entries, bytes, capacity, evictions int64)

type dbPoolSource func() *pgxpool.Stat

var (
	renderSlots atomic.Pointer[slotSource]
	videoSlots  atomic.Pointer[slotSource]
	cacheStats  atomic.Pointer[cacheSource]
	dbPoolStats atomic.Pointer[dbPoolSource]
)

func SetSlotSource(pool string, f func() (inUse, capacity, waiters int)) {
	target := &renderSlots
	if pool == PoolVideo {
		target = &videoSlots
	}
	if f == nil {
		target.Store(nil)
		return
	}
	s := slotSource(f)
	target.Store(&s)
}

func SetCacheSource(f func() (entries, bytes, capacity, evictions int64)) {
	if f == nil {
		cacheStats.Store(nil)
		return
	}
	s := cacheSource(f)
	cacheStats.Store(&s)
}

func SetDBPoolSource(f func() *pgxpool.Stat) {
	if f == nil {
		dbPoolStats.Store(nil)
		return
	}
	s := dbPoolSource(f)
	dbPoolStats.Store(&s)
}

type slotCollector struct {
	inUse, capacity, waiters *prometheus.Desc
}

func newSlotCollector() *slotCollector {
	return &slotCollector{
		inUse:    prometheus.NewDesc("carbonio_preview_slots_in_use", "Slots held now.", []string{"pool"}, nil),
		capacity: prometheus.NewDesc("carbonio_preview_slots_capacity", "Size of the pool.", []string{"pool"}, nil),
		waiters:  prometheus.NewDesc("carbonio_preview_slot_waiters", "Callers waiting for a slot now.", []string{"pool"}, nil),
	}
}

func (c *slotCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.inUse
	ch <- c.capacity
	ch <- c.waiters
}

func (c *slotCollector) Collect(ch chan<- prometheus.Metric) {
	for pool, src := range map[string]*atomic.Pointer[slotSource]{PoolRender: &renderSlots, PoolVideo: &videoSlots} {
		var inUse, capacity, waiters int
		if f := src.Load(); f != nil {
			inUse, capacity, waiters = (*f)()
		}
		ch <- prometheus.MustNewConstMetric(c.inUse, prometheus.GaugeValue, float64(inUse), pool)
		ch <- prometheus.MustNewConstMetric(c.capacity, prometheus.GaugeValue, float64(capacity), pool)
		ch <- prometheus.MustNewConstMetric(c.waiters, prometheus.GaugeValue, float64(waiters), pool)
	}
}

type cacheCollector struct {
	entries, bytes, capacity, evictions *prometheus.Desc
}

func newCacheCollector() *cacheCollector {
	return &cacheCollector{
		entries:   prometheus.NewDesc("carbonio_preview_cache_entries", "Entries in the cache.", nil, nil),
		bytes:     prometheus.NewDesc("carbonio_preview_cache_bytes", "Bytes held by the cache entries.", nil, nil),
		capacity:  prometheus.NewDesc("carbonio_preview_cache_capacity_bytes", "Byte budget of the cache; 0 when disabled.", nil, nil),
		evictions: prometheus.NewDesc("carbonio_preview_cache_evictions_total", "Entries evicted to make room for a new one.", nil, nil),
	}
}

func (c *cacheCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.entries
	ch <- c.bytes
	ch <- c.capacity
	ch <- c.evictions
}

func (c *cacheCollector) Collect(ch chan<- prometheus.Metric) {
	var entries, bytes, capacity, evictions int64
	if f := cacheStats.Load(); f != nil {
		entries, bytes, capacity, evictions = (*f)()
	}
	ch <- prometheus.MustNewConstMetric(c.entries, prometheus.GaugeValue, float64(entries))
	ch <- prometheus.MustNewConstMetric(c.bytes, prometheus.GaugeValue, float64(bytes))
	ch <- prometheus.MustNewConstMetric(c.capacity, prometheus.GaugeValue, float64(capacity))
	ch <- prometheus.MustNewConstMetric(c.evictions, prometheus.CounterValue, float64(evictions))
}

type dbPoolCollector struct {
	connections, maxConnections, acquires, acquireSeconds, emptyAcquires, canceledAcquires *prometheus.Desc
}

func newDBPoolCollector() *dbPoolCollector {
	return &dbPoolCollector{
		connections:      prometheus.NewDesc("carbonio_preview_db_pool_connections", "Connections by state.", []string{"state"}, nil),
		maxConnections:   prometheus.NewDesc("carbonio_preview_db_pool_max_connections", "Maximum size of the pool.", nil, nil),
		acquires:         prometheus.NewDesc("carbonio_preview_db_pool_acquires_total", "Successful connection acquisitions.", nil, nil),
		acquireSeconds:   prometheus.NewDesc("carbonio_preview_db_pool_acquire_seconds_total", "Total time spent acquiring connections.", nil, nil),
		emptyAcquires:    prometheus.NewDesc("carbonio_preview_db_pool_empty_acquires_total", "Acquisitions that had to wait for an idle connection.", nil, nil),
		canceledAcquires: prometheus.NewDesc("carbonio_preview_db_pool_canceled_acquires_total", "Acquisitions abandoned because their context ended.", nil, nil),
	}
}

func (c *dbPoolCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.connections
	ch <- c.maxConnections
	ch <- c.acquires
	ch <- c.acquireSeconds
	ch <- c.emptyAcquires
	ch <- c.canceledAcquires
}

func (c *dbPoolCollector) Collect(ch chan<- prometheus.Metric) {
	f := dbPoolStats.Load()
	if f == nil {
		return
	}
	st := (*f)()
	if st == nil {
		return
	}
	ch <- prometheus.MustNewConstMetric(c.connections, prometheus.GaugeValue, float64(st.AcquiredConns()), "acquired")
	ch <- prometheus.MustNewConstMetric(c.connections, prometheus.GaugeValue, float64(st.IdleConns()), "idle")
	ch <- prometheus.MustNewConstMetric(c.connections, prometheus.GaugeValue, float64(st.ConstructingConns()), "constructing")
	ch <- prometheus.MustNewConstMetric(c.maxConnections, prometheus.GaugeValue, float64(st.MaxConns()))
	ch <- prometheus.MustNewConstMetric(c.acquires, prometheus.CounterValue, float64(st.AcquireCount()))
	ch <- prometheus.MustNewConstMetric(c.acquireSeconds, prometheus.CounterValue, st.AcquireDuration().Seconds())
	ch <- prometheus.MustNewConstMetric(c.emptyAcquires, prometheus.CounterValue, float64(st.EmptyAcquireCount()))
	ch <- prometheus.MustNewConstMetric(c.canceledAcquires, prometheus.CounterValue, float64(st.CanceledAcquireCount()))
}
