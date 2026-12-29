// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package storage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testIdle = 300 * time.Millisecond

type fakeIdleTimer struct {
	mu     sync.Mutex
	f      func()
	resets int
	stops  int
}

func (f *fakeIdleTimer) Reset(time.Duration) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resets++
	return true
}

func (f *fakeIdleTimer) Stop() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	return true
}

func (f *fakeIdleTimer) fire() { f.f() }

func (f *fakeIdleTimer) resetCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resets
}

func installFakeIdleTimer(t *testing.T) *fakeIdleTimer {
	t.Helper()
	ft := &fakeIdleTimer{}
	prev := newIdleTimer
	newIdleTimer = func(_ time.Duration, f func()) idleTimer { ft.f = f; return ft }
	t.Cleanup(func() { newIdleTimer = prev })
	return ft
}

func doReq(t *testing.T, ctx context.Context, srv *httptest.Server, method string, body io.Reader) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, srv.URL, body)
	if err != nil {
		t.Fatal(err)
	}
	return DoWithInactivity(&http.Client{Transport: NewTransport()}, req, testIdle)
}

func TestNewTransport(t *testing.T) {
	tr := NewTransport()
	if tr.MaxIdleConnsPerHost != 0 || tr.MaxIdleConns != 0 || tr.IdleConnTimeout != idleConnTimeout || tr.DialContext == nil || tr.Proxy != nil {
		t.Fatalf("unexpected transport: %+v", tr)
	}
}

func TestDoWithInactivity_FlowingBodyKeepsResettingTheTimer(t *testing.T) {
	ft := installFakeIdleTimer(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f := w.(http.Flusher)
		for i := 0; i < 8; i++ {
			_, _ = w.Write([]byte("x"))
			f.Flush()
		}
	}))
	defer srv.Close()

	resp, err := doReq(t, context.Background(), srv, http.MethodGet, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	afterHeaders := ft.resetCount()
	got, err := io.ReadAll(resp.Body)
	if err != nil || len(got) != 8 {
		t.Fatalf("got %d bytes, err %v", len(got), err)
	}
	if ft.resetCount() <= afterHeaders {
		t.Fatalf("body progress did not reset the inactivity timer")
	}
}

func TestDoWithInactivity_StalledBodyFails(t *testing.T) {
	ft := installFakeIdleTimer(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("x"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()

	resp, err := doReq(t, context.Background(), srv, http.MethodGet, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	ft.fire()
	_, err = io.ReadAll(resp.Body)
	if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "no data for") {
		t.Fatalf("err = %v", err)
	}
}

func TestDoWithInactivity_DelayedHeadersFail(t *testing.T) {
	ft := installFakeIdleTimer(t)
	arrived := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-r.Context().Done()
	}))
	defer srv.Close()

	errCh := make(chan error, 1)
	go func() {
		_, err := doReq(t, context.Background(), srv, http.MethodGet, nil)
		errCh <- err
	}()
	<-arrived
	ft.fire()
	err := <-errCh
	if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "no data for") {
		t.Fatalf("err = %v", err)
	}
}

func TestDoWithInactivity_RequestBodyProgressResetsTheTimer(t *testing.T) {
	ft := installFakeIdleTimer(t)
	const total = 8
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ := io.ReadAll(r.Body)
		if len(got) != total {
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	resp, err := doReq(t, context.Background(), srv, http.MethodPut, strings.NewReader(strings.Repeat("x", total)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if ft.resetCount() < 2 {
		t.Fatalf("upload progress did not reset the inactivity timer (resets=%d)", ft.resetCount())
	}
}

func TestDoWithInactivity_CallerCancelIsNotInactivity(t *testing.T) {
	arrived := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-arrived; cancel() }()
	_, err := doReq(t, ctx, srv, http.MethodGet, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "no data for") {
		t.Fatalf("caller cancel reported as inactivity: %v", err)
	}
}
