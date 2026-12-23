// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package metricstest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	"github.com/zextras/carbonio-preview-ce/v4/metrics"
)

type Scrape map[string]*dto.MetricFamily

func Gather(t testing.TB) Scrape {
	t.Helper()
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/internal/metrics", nil))
	parser := expfmt.NewTextParser(model.UTF8Validation)
	fams, err := parser.TextToMetricFamilies(rec.Body)
	if err != nil {
		t.Fatalf("scrape does not parse: %v", err)
	}
	return Scrape(fams)
}

func matches(m *dto.Metric, labels map[string]string) bool {
	got := map[string]string{}
	for _, l := range m.GetLabel() {
		got[l.GetName()] = l.GetValue()
	}
	for k, v := range labels {
		if got[k] != v {
			return false
		}
	}
	return true
}

func (s Scrape) find(name string, labels map[string]string) *dto.Metric {
	f, ok := s[name]
	if !ok {
		return nil
	}
	for _, m := range f.GetMetric() {
		if matches(m, labels) {
			return m
		}
	}
	return nil
}

func (s Scrape) Has(name string, labels map[string]string) bool {
	return s.find(name, labels) != nil
}

func (s Scrape) Value(name string, labels map[string]string) float64 {
	m := s.find(name, labels)
	switch {
	case m == nil:
		return 0
	case m.Counter != nil:
		return m.GetCounter().GetValue()
	case m.Gauge != nil:
		return m.GetGauge().GetValue()
	case m.Histogram != nil:
		return float64(m.GetHistogram().GetSampleCount())
	}
	return 0
}

func (s Scrape) Series(name string) []map[string]string {
	var out []map[string]string
	for _, m := range s[name].GetMetric() {
		series := map[string]string{}
		for _, l := range m.GetLabel() {
			series[l.GetName()] = l.GetValue()
		}
		out = append(out, series)
	}
	return out
}

func (s Scrape) Sum(name string, labels map[string]string) float64 {
	m := s.find(name, labels)
	if m == nil || m.Histogram == nil {
		return 0
	}
	return m.GetHistogram().GetSampleSum()
}
