// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zextras/carbonio-preview-ce/v4/metrics/metricstest"
)

// newTestClient creates a DirectClient pointing at the given test server URL.
func newTestClient(serverURL string) *DirectClient {
	return NewDirectClient(serverURL, "download", "upload", "delete", 5*time.Second)
}

// TestRetrieveData_HappyPath verifies that a 200 response returns the body
// and no error.  Also checks that the query parameters are correctly
// constructed.
func TestRetrieveData_HappyPath(t *testing.T) {
	const wantBody = "fake-image-bytes"
	const wantNode = "123e4567-e89b-12d3-a456-426614174000"
	const wantVersion = "3"
	const wantType = "files"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("node") != wantNode {
			t.Errorf("node param: got %q, want %q", q.Get("node"), wantNode)
		}
		if q.Get("version") != wantVersion {
			t.Errorf("version param: got %q, want %q", q.Get("version"), wantVersion)
		}
		if q.Get("type") != wantType {
			t.Errorf("type param: got %q, want %q", q.Get("type"), wantType)
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(wantBody)) //nolint:errcheck
	}))
	defer srv.Close()

	client := newTestClient(srv.URL)
	data, err := client.RetrieveData(context.Background(), wantNode, 3, wantType, "")
	if err != nil {
		t.Fatalf("RetrieveData error: %v", err)
	}
	if string(data) != wantBody {
		t.Errorf("body: got %q, want %q", string(data), wantBody)
	}
}

// TestRetrieveData_404 verifies that a storage HTTP 404 maps to ErrNotFound.
// Python: Maybe.from_value(resp) where status==404 → check_for_storage_response_error
// returns ErrNotFound.  Non-404 errors are NOT ErrNotFound.
func TestRetrieveData_404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	client := newTestClient(srv.URL)
	_, err := client.RetrieveData(context.Background(), "some-id", 1, "files", "")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

// TestRetrieveData_5xx verifies that a storage HTTP 500 maps to ErrUnavailable
// and NOT ErrNotFound.  Python: non-404 4xx/5xx returns Nothing → ErrUnavailable.
func TestRetrieveData_5xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	client := newTestClient(srv.URL)
	_, err := client.RetrieveData(context.Background(), "some-id", 1, "files", "")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if errors.Is(err, ErrNotFound) {
		t.Error("5xx should NOT map to ErrNotFound")
	}
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("expected ErrUnavailable, got %v", err)
	}
}

// TestRetrieveData_4xx_non404 verifies that a 400 or other 4xx (non-404)
// maps to ErrUnavailable, not ErrNotFound.
func TestRetrieveData_4xx_non404(t *testing.T) {
	for _, code := range []int{400, 403, 409, 422, 429} {
		code := code
		t.Run(http.StatusText(code), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
			}))
			defer srv.Close()

			client := newTestClient(srv.URL)
			_, err := client.RetrieveData(context.Background(), "some-id", 1, "files", "")
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if errors.Is(err, ErrNotFound) {
				t.Errorf("HTTP %d should NOT map to ErrNotFound", code)
			}
			if !errors.Is(err, ErrUnavailable) {
				t.Errorf("HTTP %d: expected ErrUnavailable, got %v", code, err)
			}
		})
	}
}

// TestRetrieveData_ConnectionRefused verifies that a connection-level failure
// (server unreachable) maps to ErrUnavailable.
// Python: httpx.ConnectTimeout or httpx.RequestError → Nothing → ErrUnavailable.
func TestRetrieveData_ConnectionRefused(t *testing.T) {
	// Use a closed server to simulate connection refused.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.Close() // close immediately

	client := newTestClient(srv.URL)
	_, err := client.RetrieveData(context.Background(), "some-id", 1, "files", "")
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("expected ErrUnavailable on connection error, got %v", err)
	}
}

// TestRetrieveData_CtxTimeout verifies that a request whose context deadline
// fires while the server is hanging maps to ErrUnavailable.
//
// The idle window (5s here) is far longer than the ctx deadline (50ms), so the
// ctx deadline fires first — proving ctx-based cancellation still works
// independently of the inactivity window.
func TestRetrieveData_CtxTimeout(t *testing.T) {
	// Server that never responds (hangs until ctx is cancelled).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	client := NewDirectClient(srv.URL, "download", "upload", "delete", 5*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := client.RetrieveData(ctx, "some-id", 1, "files", "")
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("expected ErrUnavailable on ctx timeout, got %v", err)
	}
}

// TestRetrieveData_InactivityTimeout_StalledBody verifies that RetrieveData
// fails with ErrUnavailable when the body stalls for longer than the idle
// window, even with an unbounded caller ctx.
func TestRetrieveData_InactivityTimeout_StalledBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _ = w.Write([]byte("first-chunk"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// Stall past the idle window without ever finishing the body.
		<-r.Context().Done()
	}))
	defer srv.Close()

	const fetchTimeout = 150 * time.Millisecond
	client := NewDirectClient(srv.URL, "download", "upload", "delete", fetchTimeout)

	start := time.Now()
	_, err := client.RetrieveData(context.Background(), "some-id", 1, "files", "")
	elapsed := time.Since(start)

	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable from inactivity timeout, got %v", err)
	}
	if !strings.Contains(err.Error(), "no data for") {
		t.Errorf("err = %v, want inactivity message", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("elapsed = %v, expected the idle window (%v) to bound the request, not hang", elapsed, fetchTimeout)
	}
}

// TestRetrieveData_CorrectHTTPMethod verifies that RetrieveData sends a GET
// request (not POST, PUT, etc.).
func TestRetrieveData_CorrectHTTPMethod(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("expected GET, got %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok")) //nolint:errcheck
	}))
	defer srv.Close()

	client := newTestClient(srv.URL)
	_, err := client.RetrieveData(context.Background(), "abc", 0, "chats", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestRetrieveData_ChatsServiceType verifies that service_type=chats is passed
// correctly as the "type" query parameter.
func TestRetrieveData_ChatsServiceType(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.URL.Query().Get("type")
		if got != "chats" {
			t.Errorf("type param: got %q, want %q", got, "chats")
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("data")) //nolint:errcheck
	}))
	defer srv.Close()

	client := newTestClient(srv.URL)
	_, err := client.RetrieveData(context.Background(), "abc", 1, "chats", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestBuildURL verifies that buildURL assembles the correct query string.
func TestBuildURL(t *testing.T) {
	tests := []struct {
		name        string
		base        string
		fileID      string
		version     int
		serviceType string
		wantContain []string
	}{
		{
			name:        "basic files",
			base:        "http://127.78.0.6:20000/download",
			fileID:      "abc-123",
			version:     5,
			serviceType: "files",
			wantContain: []string{"node=abc-123", "version=5", "type=files"},
		},
		{
			name:        "chats version 0",
			base:        "http://localhost:8080/get",
			fileID:      "xyz",
			version:     0,
			serviceType: "chats",
			wantContain: []string{"node=xyz", "version=0", "type=chats"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := buildURL(tt.base, tt.fileID, tt.version, tt.serviceType)
			if err != nil {
				t.Fatalf("buildURL error: %v", err)
			}
			for _, want := range tt.wantContain {
				if !strings.Contains(got, want) {
					t.Errorf("URL %q does not contain %q", got, want)
				}
			}
		})
	}
}

// errReader is an io.ReadCloser whose Read always fails, used to exercise the
// body-read error arm of RetrieveData.
type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("simulated body read error") }
func (errReader) Close() error             { return nil }

// errBodyRoundTripper returns a 200 response whose Body errors on Read.
type errBodyRoundTripper struct{}

func (errBodyRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       errReader{},
		Header:     make(http.Header),
	}, nil
}

// TestRetrieveData_BodyReadError verifies that a failure while reading the
// response body on the success path maps to ErrUnavailable.
func TestRetrieveData_BodyReadError(t *testing.T) {
	client := &DirectClient{
		downloadURL: "http://127.0.0.1:20000/download",
		client:      &http.Client{Transport: errBodyRoundTripper{}},
		idle:        time.Second,
	}
	_, err := client.RetrieveData(context.Background(), "id", 1, "files", "")
	if err == nil {
		t.Fatal("expected error from body read failure, got nil")
	}
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("expected ErrUnavailable, got %v", err)
	}
	if !strings.Contains(err.Error(), "reading body") {
		t.Errorf("error = %v, want it to mention reading body", err)
	}
}

// TestBuildURL_ParseError verifies that an unparseable base URL makes buildURL
// return a non-nil error.
func TestBuildURL_ParseError(t *testing.T) {
	_, err := buildURL("http://[::1", "id", 1, "files") // unterminated IPv6 → url.Parse fails
	if err == nil {
		t.Fatal("expected url.Parse error for malformed base, got nil")
	}
}

// TestRetrieveData_BuildURLError verifies that a malformed downloadURL surfaces
// as an ErrUnavailable-wrapped error from RetrieveData (the buildURL error arm).
func TestRetrieveData_BuildURLError(t *testing.T) {
	client := &DirectClient{
		downloadURL: "http://[::1", // unparseable
		client:      &http.Client{},
	}
	_, err := client.RetrieveData(context.Background(), "id", 1, "files", "")
	if err == nil {
		t.Fatal("expected error from malformed downloadURL, got nil")
	}
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("expected ErrUnavailable, got %v", err)
	}
	if !strings.Contains(err.Error(), "building URL") {
		t.Errorf("error = %v, want it to mention building URL", err)
	}
}

var _ io.ReadCloser = errReader{}

func TestRetrieveDataStreaming_HappyPath(t *testing.T) {
	want := []byte("the-blob-bytes")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s", r.Method)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(want)
	}))
	defer srv.Close()

	client := NewDirectClient(srv.URL, "download", "upload", "delete", 5*time.Second)
	rc, err := client.RetrieveDataStreaming(context.Background(), "node-1", 1, "files", "")
	if err != nil {
		t.Fatalf("RetrieveDataStreaming: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != string(want) {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestRetrieveDataStreaming_404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	client := NewDirectClient(srv.URL, "download", "upload", "delete", 5*time.Second)
	_, err := client.RetrieveDataStreaming(context.Background(), "x", 1, "files", "")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

// TestRetrieveDataStreaming_ExceedsFetchTimeout_NotAborted verifies that
// RetrieveDataStreaming does not go through the inactivity helper. A body
// that trickles in over a duration far longer than the idle window must still
// be delivered in full (see TestRetrieveData_InactivityTimeout_StalledBody for
// the buffered path).
func TestRetrieveDataStreaming_ExceedsFetchTimeout_NotAborted(t *testing.T) {
	const chunkDelay = 60 * time.Millisecond
	chunks := []string{"chunk0-", "chunk1-", "chunk2-", "chunk3"}
	want := strings.Join(chunks, "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		if flusher != nil {
			// Flush headers immediately (before any sleep) so Do() returns
			// promptly and every chunkDelay below happens during the
			// subsequent io.ReadAll, making the elapsed measurement below
			// deterministic.
			flusher.Flush()
		}
		for _, c := range chunks {
			time.Sleep(chunkDelay)
			_, _ = w.Write([]byte(c))
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer srv.Close()

	// fetchTimeout is much shorter than the total time the body takes to
	// arrive (len(chunks) * chunkDelay). If RetrieveDataStreaming used the
	// inactivity helper, this transfer would be aborted partway through.
	const fetchTimeout = 80 * time.Millisecond
	client := NewDirectClient(srv.URL, "download", "upload", "delete", fetchTimeout)

	rc, err := client.RetrieveDataStreaming(context.Background(), "node-1", 1, "files", "")
	if err != nil {
		t.Fatalf("RetrieveDataStreaming: %v", err)
	}
	defer rc.Close()

	start := time.Now()
	got, err := io.ReadAll(rc)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("reading streamed body: %v (elapsed %v, fetchTimeout %v)", err, elapsed, fetchTimeout)
	}
	if string(got) != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if elapsed < time.Duration(len(chunks))*chunkDelay {
		t.Errorf("elapsed = %v, want >= %v (chunks should have trickled in over time)", elapsed, time.Duration(len(chunks))*chunkDelay)
	}
}

// TestRetrieveDataStreaming_CtxCancel_AbortsDespiteUnboundedTimeout verifies
// that, even though streamClient carries no wall-clock Timeout, cancelling
// the caller's ctx still aborts an in-flight streaming download. fetchTimeout
// is deliberately large (5s) so that if the read is aborted quickly, it can
// only be due to ctx cancellation — not a client-side timeout.
func TestRetrieveDataStreaming_CtxCancel_AbortsDespiteUnboundedTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// Hang until the client aborts the connection.
		<-r.Context().Done()
	}))
	defer srv.Close()

	client := NewDirectClient(srv.URL, "download", "upload", "delete", 5*time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	rc, err := client.RetrieveDataStreaming(ctx, "node-1", 1, "files", "")
	if err != nil {
		t.Fatalf("RetrieveDataStreaming: %v", err)
	}
	defer rc.Close()

	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	_, err = io.ReadAll(rc)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected read to be aborted by ctx cancellation, got nil error")
	}
	if elapsed > 1*time.Second {
		t.Errorf("elapsed = %v, expected ctx cancellation (~50ms) to abort well before fetchTimeout (5s)", elapsed)
	}
}

// TestRetrieveData_2xxVariants verifies that non-200 success codes (201, 206,
// 302) are also treated as successful.
func TestRetrieveData_2xxVariants(t *testing.T) {
	for _, code := range []int{200, 201, 206} {
		code := code
		t.Run(http.StatusText(code), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
				w.Write([]byte("payload")) //nolint:errcheck
			}))
			defer srv.Close()

			client := newTestClient(srv.URL)
			data, err := client.RetrieveData(context.Background(), "id", 1, "files", "")
			if err != nil {
				t.Errorf("HTTP %d: expected no error, got %v", code, err)
			}
			if len(data) == 0 {
				t.Errorf("HTTP %d: expected non-empty body", code)
			}
		})
	}
}

// TestDirectClient_StoreData_HappyPath verifies that the CE DirectClient
// uploads data via PUT multipart and returns the caller-supplied nodeID.
func TestDirectClient_StoreData_HappyPath(t *testing.T) {
	const nodeID = "11111111-1111-1111-1111-111111111111"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("expected PUT, got %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if q := r.URL.Query().Get("node"); q != nodeID {
			t.Errorf("node param: got %q, want %q", q, nodeID)
		}
		if q := r.URL.Query().Get("version"); q != "0" {
			t.Errorf("version param: got %q, want %q", q, "0")
		}
		if q := r.URL.Query().Get("type"); q != "chats" {
			t.Errorf("type param: got %q, want %q", q, "chats")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := NewDirectClient(srv.URL, "download", "upload", "delete", 5*time.Second)
	got, err := c.StoreData(context.Background(), nodeID, 0, "chats", "owner", []byte("jpg"))
	if err != nil {
		t.Fatalf("StoreData error: %v", err)
	}
	if got != nodeID {
		t.Errorf("returned nodeID: got %q, want %q", got, nodeID)
	}
}

// TestDirectClient_Delete_HappyPath verifies that the CE DirectClient
// sends DELETE and treats 200 as success.
func TestDirectClient_Delete_HappyPath(t *testing.T) {
	const nodeID = "22222222-2222-2222-2222-222222222222"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("expected DELETE, got %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if q := r.URL.Query().Get("node"); q != nodeID {
			t.Errorf("node param: got %q, want %q", q, nodeID)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := NewDirectClient(srv.URL, "download", "upload", "delete", 5*time.Second)
	if err := c.Delete(context.Background(), nodeID, 1, "files", ""); err != nil {
		t.Fatalf("Delete error: %v", err)
	}
}

type splitBodyTransport struct {
	payload []byte
	known   bool
}

func (rt splitBodyTransport) RoundTrip(*http.Request) (*http.Response, error) {
	cut := len(rt.payload) - 200
	resp := &http.Response{
		StatusCode:    http.StatusOK,
		Header:        http.Header{},
		ContentLength: -1,
		Body: io.NopCloser(io.MultiReader(
			bytes.NewReader(rt.payload[:cut]),
			bytes.NewReader(rt.payload[cut:]),
		)),
	}
	if rt.known {
		resp.ContentLength = int64(len(rt.payload))
	}
	return resp, nil
}

func TestRetrieveData_PresizedAndUnknownLength(t *testing.T) {
	payload := bytes.Repeat([]byte("abcdefgh"), 1<<16)
	for _, known := range []bool{true, false} {
		c := &DirectClient{
			downloadURL: "http://storage.invalid/download",
			client:      &http.Client{Transport: splitBodyTransport{payload: payload, known: known}},
			idle:        time.Second,
		}
		got, err := c.RetrieveData(context.Background(), "id", 1, "files", "")
		if err != nil {
			t.Fatalf("known=%v: %v", known, err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("known=%v: body mismatch (len %d)", known, len(got))
		}
		if known && cap(got) != len(got) {
			t.Fatalf("presize defeated: cap %d, len %d", cap(got), len(got))
		}
	}
}

func TestRetrieveData_ShortBodyIsUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("short"))
	}))
	defer srv.Close()
	if _, err := newTestClient(srv.URL).RetrieveData(context.Background(), "id", 1, "files", ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestRetrieveData_NoSizeLimit(t *testing.T) {
	const size = 64 << 20
	chunk := make([]byte, 1<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < size/len(chunk); i++ {
			_, _ = w.Write(chunk)
		}
	}))
	defer srv.Close()
	got, err := newTestClient(srv.URL).RetrieveData(context.Background(), "id", 1, "files", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != size {
		t.Fatalf("got %d bytes, want %d", len(got), size)
	}
}

func TestStoreData_StalledServerFailsOnInactivity(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer srv.Close()
	defer close(release)
	c := NewDirectClient(srv.URL, "download", "upload", "delete", 150*time.Millisecond)
	if _, err := c.StoreData(context.Background(), "n", 1, "files", "", []byte("x")); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "no data for") {
		t.Fatalf("StoreData err = %v", err)
	}
	if err := c.Delete(context.Background(), "n", 1, "files", ""); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "no data for") {
		t.Fatalf("Delete err = %v", err)
	}
}

func dependencyCount(t *testing.T, operation, outcome string) float64 {
	t.Helper()
	return metricstest.Gather(t).Value("carbonio_preview_dependency_requests_seconds",
		map[string]string{"dependency": "storage", "operation": operation, "outcome": outcome})
}

func TestNewDirectClientPreregistersStorageDependency(t *testing.T) {
	_ = NewDirectClient("http://127.0.0.1:1", "download", "upload", "delete", time.Second)
	s := metricstest.Gather(t)
	for _, op := range []string{"download", "upload", "delete"} {
		for _, out := range []string{"success", "failure"} {
			if !s.Has("carbonio_preview_dependency_requests_seconds", map[string]string{"dependency": "storage", "operation": op, "outcome": out}) {
				t.Errorf("storage/%s/%s not preregistered", op, out)
			}
		}
	}
}

func TestDependencyMetrics_StorageOutcomes(t *testing.T) {
	var status int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte("body"))
	}))
	defer srv.Close()
	c := newTestClient(srv.URL)
	ctx := context.Background()

	cases := []struct {
		name      string
		status    int
		operation string
		outcome   string
		call      func() error
	}{
		{"download 200", 200, "download", "success", func() error { _, err := c.RetrieveData(ctx, "n", 1, "files", ""); return err }},
		{"download 404", 404, "download", "failure", func() error { _, err := c.RetrieveData(ctx, "n", 1, "files", ""); return err }},
		{"download 500", 500, "download", "failure", func() error { _, err := c.RetrieveData(ctx, "n", 1, "files", ""); return err }},
		{"stream 200", 200, "download", "success", func() error {
			rc, err := c.RetrieveDataStreaming(ctx, "n", 1, "files", "")
			if err == nil {
				rc.Close()
			}
			return err
		}},
		{"stream 404", 404, "download", "failure", func() error { _, err := c.RetrieveDataStreaming(ctx, "n", 1, "files", ""); return err }},
		{"upload 200", 200, "upload", "success", func() error { _, err := c.StoreData(ctx, "n", 1, "files", "", []byte("x")); return err }},
		{"upload 500", 500, "upload", "failure", func() error { _, err := c.StoreData(ctx, "n", 1, "files", "", []byte("x")); return err }},
		{"delete 200", 200, "delete", "success", func() error { return c.Delete(ctx, "n", 1, "files", "") }},
		{"delete 404 is success", 404, "delete", "success", func() error { return c.Delete(ctx, "n", 1, "files", "") }},
		{"delete 500", 500, "delete", "failure", func() error { return c.Delete(ctx, "n", 1, "files", "") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := dependencyCount(t, tc.operation, tc.outcome)
			otherOutcome := map[string]string{"success": "failure", "failure": "success"}[tc.outcome]
			otherBefore := dependencyCount(t, tc.operation, otherOutcome)
			status = tc.status
			_ = tc.call()
			if got := dependencyCount(t, tc.operation, tc.outcome); got != before+1 {
				t.Errorf("%s/%s count = %v, want %v", tc.operation, tc.outcome, got, before+1)
			}
			if got := dependencyCount(t, tc.operation, otherOutcome); got != otherBefore {
				t.Errorf("%s/%s moved to %v, want %v", tc.operation, otherOutcome, got, otherBefore)
			}
		})
	}
}

func TestDependencyMetrics_NoAnswerIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()
	c := newTestClient(url)
	before := dependencyCount(t, "download", "failure")
	if _, err := c.RetrieveData(context.Background(), "n", 1, "files", ""); err == nil {
		t.Fatal("want an error from a closed server")
	}
	if got := dependencyCount(t, "download", "failure"); got != before+1 {
		t.Errorf("count = %v, want %v", got, before+1)
	}
}

func blockingServer(t *testing.T) (*httptest.Server, <-chan struct{}) {
	t.Helper()
	release := make(chan struct{})
	arrived := make(chan struct{}, 1)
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
	t.Cleanup(func() { close(release); srv.Close() })
	return srv, arrived
}

func cancelOnArrival(t *testing.T, arrived <-chan struct{}, cancel func()) {
	t.Helper()
	go func() {
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			t.Error("the request never reached the server")
		}
		cancel()
	}()
}

func TestDependencyMetrics_AbandonedCallsAreNotRecorded(t *testing.T) {
	srv, arrived := blockingServer(t)
	c := newTestClient(srv.URL)
	calls := map[string]func(ctx context.Context) error{
		"download": func(ctx context.Context) error { _, err := c.RetrieveData(ctx, "n", 1, "files", ""); return err },
		"stream": func(ctx context.Context) error {
			_, err := c.RetrieveDataStreaming(ctx, "n", 1, "files", "")
			return err
		},
		"upload": func(ctx context.Context) error {
			_, err := c.StoreData(ctx, "n", 1, "files", "", []byte("x"))
			return err
		},
		"delete": func(ctx context.Context) error { return c.Delete(ctx, "n", 1, "files", "") },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			op := map[string]string{"download": "download", "stream": "download", "upload": "upload", "delete": "delete"}[name]
			before := dependencyCount(t, op, "failure") + dependencyCount(t, op, "success")
			ctx, cancel := context.WithCancel(context.Background())
			cancelOnArrival(t, arrived, cancel)
			if err := call(ctx); err == nil {
				t.Fatal("want an error")
			}
			if got := dependencyCount(t, op, "failure") + dependencyCount(t, op, "success"); got != before {
				t.Errorf("an abandoned %s was recorded: %v -> %v", name, before, got)
			}
		})
	}
}

func TestDependencyMetrics_InactivityStallStillCountsAsError(t *testing.T) {
	srv, _ := blockingServer(t)
	c := NewDirectClient(srv.URL, "download", "upload", "delete", time.Nanosecond)
	before := dependencyCount(t, "download", "failure")
	if _, err := c.RetrieveData(context.Background(), "n", 1, "files", ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	if got := dependencyCount(t, "download", "failure"); got != before+1 {
		t.Errorf("stall count = %v, want %v", got, before+1)
	}
}

func TestDependencyMetrics_StreamingCancelledWithACauseStillCountsAsError(t *testing.T) {
	srv, arrived := blockingServer(t)
	c := newTestClient(srv.URL)
	before := dependencyCount(t, "download", "failure")
	ctx, cancel := context.WithCancelCause(context.Background())
	cancelOnArrival(t, arrived, func() { cancel(errors.New("watchdog")) })
	if _, err := c.RetrieveDataStreaming(ctx, "n", 1, "files", ""); err == nil {
		t.Fatal("want an error")
	}
	if got := dependencyCount(t, "download", "failure"); got != before+1 {
		t.Errorf("count = %v, want %v", got, before+1)
	}
}
