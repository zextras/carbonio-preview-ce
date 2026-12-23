// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package metrics

import (
	"sort"
	"strings"
	"testing"

	dto "github.com/prometheus/client_model/go"
)

func gather(t *testing.T) map[string]*dto.MetricFamily {
	t.Helper()
	fams, err := registry.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	out := make(map[string]*dto.MetricFamily, len(fams))
	for _, f := range fams {
		out[f.GetName()] = f
	}
	return out
}

func labelKey(m *dto.Metric) string {
	var parts []string
	for _, l := range m.GetLabel() {
		if l.GetName() == "service" {
			continue
		}
		parts = append(parts, l.GetName()+"="+l.GetValue())
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

func labelSets(t *testing.T, name string) []string {
	t.Helper()
	f, ok := gather(t)[name]
	if !ok {
		return nil
	}
	var out []string
	for _, m := range f.GetMetric() {
		out = append(out, labelKey(m))
	}
	sort.Strings(out)
	return out
}

func find(t *testing.T, name, labels string) *dto.Metric {
	t.Helper()
	f, ok := gather(t)[name]
	if !ok {
		return nil
	}
	for _, m := range f.GetMetric() {
		if labelKey(m) == labels {
			return m
		}
	}
	return nil
}

func value(t *testing.T, name, labels string) float64 {
	t.Helper()
	m := find(t, name, labels)
	if m == nil {
		t.Fatalf("series %s{%s} not found", name, labels)
	}
	switch {
	case m.Counter != nil:
		return m.GetCounter().GetValue()
	case m.Gauge != nil:
		return m.GetGauge().GetValue()
	case m.Histogram != nil:
		return float64(m.GetHistogram().GetSampleCount())
	}
	t.Fatalf("series %s{%s} has no value", name, labels)
	return 0
}

func resetUsage() {
	usageVideos.Reset()
	usageViewed.Reset()
	usageErrors.Reset()
	usageLastSuccess.Reset()
}
