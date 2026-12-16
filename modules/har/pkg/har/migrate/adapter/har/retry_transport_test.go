// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// rewindBody is a one-shot stream that can be reopened, like a source download. Every reopened
// body is a separate object, as the retry transport requires.
type rewindBody struct {
	data    string
	r       *strings.Reader
	reopens *atomic.Int32
}

func newRewindBody(data string) *rewindBody {
	return &rewindBody{data: data, r: strings.NewReader(data), reopens: &atomic.Int32{}}
}

func (b *rewindBody) Read(p []byte) (int, error) { return b.r.Read(p) }
func (b *rewindBody) Close() error               { return nil }
func (b *rewindBody) Reopen() (io.ReadCloser, error) {
	b.reopens.Add(1)
	return &rewindBody{data: b.data, r: strings.NewReader(b.data), reopens: b.reopens}, nil
}

// plainBody cannot be rewound and has no GetBody: it is sent once, like a pipe.
type plainBody struct{ io.Reader }

func (plainBody) Close() error { return nil }

func uploadServer(t *testing.T, statuses ...int) (*httptest.Server, *atomic.Int32, func() []string) {
	t.Helper()
	var calls atomic.Int32
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(calls.Add(1)) - 1
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		if n < len(statuses) {
			w.WriteHeader(statuses[n])
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), bodies...)
	}
}

func send(t *testing.T, url, method string, body io.Reader) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	return (&http.Client{Transport: &retryTransport{base: http.DefaultTransport}}).Do(req)
}

func TestRetryTransportReplaysARewindableUpload(t *testing.T) {
	fastRetryWaits(t)
	srv, calls, bodies := uploadServer(t, 503, 429, 502)
	body := newRewindBody("jar-bytes")

	resp, err := send(t, srv.URL, http.MethodPut, body)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || calls.Load() != 4 {
		t.Fatalf("status %d after %d calls, want 201 after 4", resp.StatusCode, calls.Load())
	}
	for i, b := range bodies() {
		if b != "jar-bytes" {
			t.Errorf("attempt %d body = %q, want the whole file", i, b)
		}
	}
	if body.reopens.Load() != 3 {
		t.Errorf("reopens = %d, want 3", body.reopens.Load())
	}
}

func TestRetryTransportReplaysABufferedBody(t *testing.T) {
	fastRetryWaits(t)
	srv, calls, bodies := uploadServer(t, 503)
	resp, err := send(t, srv.URL, http.MethodPut, bytes.NewReader([]byte(`{"tag":"x"}`)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if calls.Load() != 2 || len(bodies()) != 2 || bodies()[1] != `{"tag":"x"}` {
		t.Errorf("calls = %d, bodies = %q", calls.Load(), bodies())
	}
}

func TestRetryTransportStopsAfterTheLimit(t *testing.T) {
	fastRetryWaits(t)
	srv, calls, _ := uploadServer(t, 503, 503, 503, 503, 503)
	resp, err := send(t, srv.URL, http.MethodPut, newRewindBody("x"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 || calls.Load() != uploadRetries+1 {
		t.Errorf("status %d after %d calls, want 503 after %d", resp.StatusCode, calls.Load(), uploadRetries+1)
	}
}

func TestRetryTransportDoesNotRetryOtherStatuses(t *testing.T) {
	fastRetryWaits(t)
	for _, status := range []int{400, 401, 403, 404, 409, 500} {
		srv, calls, _ := uploadServer(t, status)
		resp, err := send(t, srv.URL, http.MethodPut, newRewindBody("x"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if calls.Load() != 1 {
			t.Errorf("status %d: calls = %d, want 1", status, calls.Load())
		}
	}
}

func TestRetryTransportSendsAnUnrewindableBodyOnce(t *testing.T) {
	fastRetryWaits(t)
	srv, calls, _ := uploadServer(t, 503)
	resp, err := send(t, srv.URL, http.MethodPost, plainBody{strings.NewReader("piped")})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 || calls.Load() != 1 {
		t.Errorf("status %d after %d calls, want 503 after 1", resp.StatusCode, calls.Load())
	}
}

func TestRetryTransportLeavesRequestsWithoutABodyAlone(t *testing.T) {
	fastRetryWaits(t)
	srv, calls, _ := uploadServer(t, 503)
	resp, err := send(t, srv.URL, http.MethodHead, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 || calls.Load() != 1 {
		t.Errorf("status %d after %d calls: existence checks retry in their caller", resp.StatusCode, calls.Load())
	}
}

func TestRetryTransportRetriesAResetConnection(t *testing.T) {
	fastRetryWaits(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if calls.Add(1) == 1 {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	resp, err := send(t, srv.URL, http.MethodPut, newRewindBody("x"))
	if err != nil {
		t.Fatalf("a reset upload should be retried: %v", err)
	}
	resp.Body.Close()
	if calls.Load() != 2 {
		t.Errorf("calls = %d, want 2", calls.Load())
	}
}

func TestRetryTransportDoesNotRetryARefusedConnection(t *testing.T) {
	fastRetryWaits(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	// Count attempts instead of timing them: a wrongly retried refusal then fails fast.
	counter := &countingTransport{base: http.DefaultTransport}
	req, err := http.NewRequest(http.MethodPut, url, newRewindBody("x"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&http.Client{Transport: &retryTransport{base: counter}}).Do(req); err == nil {
		t.Fatal("want a connection error")
	}
	if n := counter.calls.Load(); n != 1 {
		t.Errorf("attempts = %d, want 1: a refused connection must not be retried", n)
	}
}

func TestRetryableUploadIgnoresACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	resp := &http.Response{StatusCode: http.StatusServiceUnavailable}
	if retryableUpload(ctx, resp, nil) {
		t.Error("a cancelled request must not be retried")
	}
}

func TestRetryTransportSurvivesAnEarlyResponse(t *testing.T) {
	fastRetryWaits(t)
	data := strings.Repeat("0123456789abcdef", 1<<16) // 1 MiB, more than the transport buffers
	var calls atomic.Int32
	var got atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			// Answer before reading the body: the transport may still be reading it for a while.
			w.Header().Set("Connection", "close")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		b, _ := io.ReadAll(r.Body)
		got.Store(string(b))
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	resp, err := send(t, srv.URL, http.MethodPut, newRewindBody(data))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || calls.Load() != 2 {
		t.Fatalf("status %d after %d calls, want 201 after 2", resp.StatusCode, calls.Load())
	}
	if s, _ := got.Load().(string); s != data {
		t.Errorf("the retried upload sent %d bytes, want %d intact", len(s), len(data))
	}
}

// countingTransport counts the round trips that reach the network.
type countingTransport struct {
	base  http.RoundTripper
	calls atomic.Int32
}

func (c *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c.calls.Add(1)
	return c.base.RoundTrip(req)
}
