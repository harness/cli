// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func fastRetryWaits(t *testing.T) {
	t.Helper()
	oldMin, oldMax := retryWaitMin, retryWaitMax
	retryWaitMin, retryWaitMax = time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { retryWaitMin, retryWaitMax = oldMin, oldMax })
}

// The timeout bounds one attempt: a slow first response is retried instead of ending the call.
func TestRetryingHTTPClientTimeoutIsPerAttempt(t *testing.T) {
	fastRetryWaits(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			time.Sleep(400 * time.Millisecond)
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	resp, err := retryingHTTPClient(150 * time.Millisecond).Get(srv.URL)
	if err != nil {
		t.Fatalf("a slow first attempt should be retried: %v", err)
	}
	resp.Body.Close()
	if calls.Load() != 2 {
		t.Errorf("calls = %d, want 2", calls.Load())
	}
}

func TestRetryingHTTPClientRetriesServerErrors(t *testing.T) {
	fastRetryWaits(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	resp, err := retryingHTTPClient(time.Second).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || calls.Load() != 3 {
		t.Errorf("status = %d after %d calls, want 200 after 3", resp.StatusCode, calls.Load())
	}
}

func TestRetryBackoffIsExponentialJitteredAndCapped(t *testing.T) {
	minWait, maxWait := 100*time.Millisecond, time.Second
	for attempt, ceiling := range []time.Duration{100, 200, 400, 800, 1000, 1000} {
		ceiling *= time.Millisecond
		for range 50 {
			d := retryBackoff(minWait, maxWait, attempt, nil)
			// Jitter only adds to the nominal wait, and the cap still holds.
			if d < ceiling || d > min(ceiling+ceiling/2, maxWait) {
				t.Fatalf("attempt %d: wait %v outside [%v, %v]", attempt, d, ceiling, min(ceiling+ceiling/2, maxWait))
			}
		}
	}
}

func TestRetryBackoffFollowsRetryAfter(t *testing.T) {
	resp := &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": []string{"2"}}}
	if d := retryBackoff(100*time.Millisecond, 10*time.Second, 0, resp); d != 2*time.Second {
		t.Errorf("wait = %v, want the 2s the server asked for", d)
	}
}
