// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fastRetries(t *testing.T) {
	t.Helper()
	old := retryBaseDelay
	retryBaseDelay = time.Millisecond
	t.Cleanup(func() { retryBaseDelay = old })
}

// flakyServer answers with the given statuses in order, then 200; it counts calls and records bodies.
func flakyServer(t *testing.T, statuses ...int) (*httptest.Server, *atomic.Int32, *[]string) {
	t.Helper()
	var calls atomic.Int32
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(calls.Add(1)) - 1
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		if n < len(statuses) {
			w.WriteHeader(statuses[n])
			return
		}
		w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls, &bodies
}

func TestRetry_ReadRetriesTransientStatuses(t *testing.T) {
	fastRetries(t)
	for _, status := range []int{429, 502, 503, 504} {
		srv, calls, _ := flakyServer(t, status, status)
		_, _, err := testClient(srv.URL).Get("/x", nil)
		if err != nil {
			t.Fatalf("status %d: %v", status, err)
		}
		if calls.Load() != 3 {
			t.Errorf("status %d: calls = %d, want 3", status, calls.Load())
		}
	}
}

func TestRetry_GivesUpAfterMaxRetries(t *testing.T) {
	fastRetries(t)
	srv, calls, _ := flakyServer(t, 503, 503, 503, 503, 503, 503)
	_, _, err := testClient(srv.URL).Get("/x", nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 503 {
		t.Fatalf("err = %v, want a 503 APIError", err)
	}
	if want := int32(maxRetries + 1); calls.Load() != want {
		t.Errorf("calls = %d, want %d", calls.Load(), want)
	}
}

func TestRetry_PermanentStatusesAreNotRetried(t *testing.T) {
	fastRetries(t)
	for _, status := range []int{400, 401, 403, 404, 409, 500} {
		srv, calls, _ := flakyServer(t, status)
		_, _, err := testClient(srv.URL).Get("/x", nil)
		if err == nil {
			t.Fatalf("status %d: want an error", status)
		}
		if calls.Load() != 1 {
			t.Errorf("status %d: calls = %d, want 1", status, calls.Load())
		}
	}
}

func TestRetry_WriteRetriesOnlyWhenNotProcessed(t *testing.T) {
	fastRetries(t)
	srv, calls, bodies := flakyServer(t, 503, 429)
	_, _, err := testClient(srv.URL).Post("/x", nil, map[string]string{"a": "b"})
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls = %d, want 3", calls.Load())
	}
	for i, b := range *bodies {
		if b != `{"a":"b"}` {
			t.Errorf("attempt %d body = %q, want the same body replayed", i, b)
		}
	}
	for _, status := range []int{502, 504} {
		srv, calls, _ := flakyServer(t, status)
		if _, _, err := testClient(srv.URL).Post("/x", nil, nil); err == nil {
			t.Fatalf("status %d: want an error", status)
		}
		if calls.Load() != 1 {
			t.Errorf("POST %d: calls = %d, want 1: the write may have been applied", status, calls.Load())
		}
	}
}

func TestRetry_TimeoutIsPerAttempt(t *testing.T) {
	fastRetries(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			time.Sleep(300 * time.Millisecond)
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := testClient(srv.URL)
	c.http = &http.Client{Timeout: 100 * time.Millisecond}
	if _, _, err := c.Get("/x", nil); err != nil {
		t.Fatalf("a slow first attempt should be retried: %v", err)
	}
	if calls.Load() != 2 {
		t.Errorf("calls = %d, want 2", calls.Load())
	}
}

func TestRetry_WriteTimeoutIsNotRetried(t *testing.T) {
	fastRetries(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		time.Sleep(300 * time.Millisecond)
	}))
	defer srv.Close()
	c := testClient(srv.URL)
	c.http = &http.Client{Timeout: 100 * time.Millisecond}
	if _, _, err := c.Post("/x", nil, nil); err == nil {
		t.Fatal("want a timeout error")
	}
	time.Sleep(400 * time.Millisecond)
	if calls.Load() != 1 {
		t.Errorf("calls = %d, want 1", calls.Load())
	}
}

func TestRetry_ConnectionRefusedIsNotRetried(t *testing.T) {
	old := retryBaseDelay
	retryBaseDelay = time.Hour // a retry would wait for ages
	defer func() { retryBaseDelay = old }()
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	start := time.Now()
	if _, _, err := testClient(url).Get("/x", nil); err == nil {
		t.Fatal("want a connection error")
	}
	if time.Since(start) > 5*time.Second {
		t.Error("a refused connection was retried")
	}
}

func TestRetry_ConnectionResetRetriedForReadsOnly(t *testing.T) {
	fastRetries(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close() // drop the connection without a response
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	if _, _, err := testClient(srv.URL).Get("/x", nil); err != nil {
		t.Fatalf("a reset read should be retried: %v", err)
	}
	if calls.Load() != 2 {
		t.Errorf("GET calls = %d, want 2", calls.Load())
	}

	calls.Store(0)
	if _, _, err := testClient(srv.URL).Post("/x", nil, nil); err == nil {
		t.Fatal("a reset write must not be replayed")
	}
	if calls.Load() != 1 {
		t.Errorf("POST calls = %d, want 1", calls.Load())
	}
}

func TestRetry_StreamBodyIsSentOnce(t *testing.T) {
	fastRetries(t)
	srv, calls, _ := flakyServer(t, 503)
	_, _, err := testClient(srv.URL).DoRequest(Request{
		Method: "PUT", Path: "/x", BodyStream: strings.NewReader("data"), BodyLength: 4,
	})
	if err == nil {
		t.Fatal("want the 503")
	}
	if calls.Load() != 1 {
		t.Errorf("calls = %d, want 1: a stream cannot be replayed", calls.Load())
	}
}

func TestRetry_CancelledContextStops(t *testing.T) {
	fastRetries(t)
	old := retryBaseDelay
	retryBaseDelay = time.Hour
	defer func() { retryBaseDelay = old }()
	srv, calls, _ := flakyServer(t, 503, 503, 503)
	c := testClient(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	c.ctx = ctx
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	if _, _, err := c.Get("/x", nil); err == nil {
		t.Fatal("want an error")
	}
	if calls.Load() != 1 {
		t.Errorf("calls = %d, want 1", calls.Load())
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"", 0, false}, {"7", 7 * time.Second, true}, {"0", 0, true}, {"junk", 0, false}, {"-3", 0, false},
		{now.Add(5 * time.Second).UTC().Format(http.TimeFormat), 5 * time.Second, true},
		{now.Add(-time.Minute).UTC().Format(http.TimeFormat), 0, true},
	} {
		got, ok := retryAfter(tc.in, now)
		if got != tc.want || ok != tc.ok {
			t.Errorf("retryAfter(%q) = %v, %v; want %v, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestRetryDelay_HonoursRetryAfterAndCapsIt(t *testing.T) {
	resp := &http.Response{Header: http.Header{"Retry-After": []string{"2"}}}
	if d := retryDelay(0, resp); d != 2*time.Second {
		t.Errorf("delay = %v, want 2s", d)
	}
	resp.Header.Set("Retry-After", "86400")
	if d := retryDelay(0, resp); d != retryMaxDelay {
		t.Errorf("delay = %v, want the %v cap", d, retryMaxDelay)
	}
	for attempt := range maxRetries {
		if d := retryDelay(attempt, nil); d > retryMaxDelay || d <= 0 {
			t.Errorf("attempt %d delay = %v out of range", attempt, d)
		}
	}
}
