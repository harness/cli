// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"syscall"
	"time"

	"github.com/harness/cli/v3/pkg/hlog"
)

const (
	// maxRetries is how many times a request is repeated after the first attempt.
	maxRetries = 3
	// retryMaxDelay bounds one backoff wait, and a Retry-After the server asks for.
	retryMaxDelay = 30 * time.Second
)

// retryBaseDelay is the first backoff wait; it doubles per retry. A variable so tests can shrink it.
var retryBaseDelay = 500 * time.Millisecond

// sendWithRetry sends req and repeats it on a transient failure. hc.Timeout bounds each
// attempt, not the whole call, so one slow response no longer uses up the budget of its retries.
//
// Reads (GET, HEAD, OPTIONS, TRACE) retry on network errors, timeouts and 429/502/503/504.
// Writes retry only on 429 and 503, where the server says it did not process the request:
// a timed-out or reset write may have been applied, and replaying it could duplicate it.
// A request whose body cannot be replayed (a stream) is sent once.
func sendWithRetry(hc *http.Client, req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	for attempt := 0; ; attempt++ {
		attemptReq, err := cloneForAttempt(req, attempt)
		if err != nil {
			return nil, err
		}
		resp, err := DoWithProxyCheck(hc, attemptReq)
		if attempt >= maxRetries || !replayable(req) || !shouldRetry(req.Method, resp, err, ctx) {
			return resp, err
		}
		wait := retryDelay(attempt, resp)
		hlog.Info("retrying "+req.Method+" "+req.URL.Path, "attempt", attempt+1, "of", maxRetries,
			"wait_ms", wait.Milliseconds(), "reason", retryReason(resp, err))
		if resp != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
		}
		if err := sleepCtx(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// cloneForAttempt returns the request for one attempt, with a fresh body after the first.
func cloneForAttempt(req *http.Request, attempt int) (*http.Request, error) {
	if attempt == 0 {
		return req, nil
	}
	clone := req.Clone(req.Context())
	if req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		clone.Body = body
	}
	return clone, nil
}

// replayable reports whether req can be sent again: it has no body, or a body GetBody can rebuild.
func replayable(req *http.Request) bool {
	return req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
}

func isReadMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	return false
}

func shouldRetry(method string, resp *http.Response, err error, ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	read := isReadMethod(method)
	if err != nil {
		return read && transientNetworkError(err)
	}
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return true
	case http.StatusBadGateway, http.StatusGatewayTimeout:
		return read
	}
	return false
}

// transientNetworkError is true for timeouts and connection resets, and false for a refused
// connection, a host that does not exist, a bad proxy setting or a cancelled request, which a
// retry cannot fix.
func transientNetworkError(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	if dnsErr, ok := errors.AsType[*net.DNSError](err); ok {
		return !dnsErr.IsNotFound
	}
	// A refused connection means a wrong URL or a server that is down; waiting does not help.
	if errors.Is(err, syscall.ECONNREFUSED) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		return true
	}
	// Dial, read and write failures (reset, broken pipe). TLS and certificate errors are
	// not *net.OpError, so they are not retried.
	if _, ok := errors.AsType[*net.OpError](err); ok {
		return true
	}
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

func retryReason(resp *http.Response, err error) string {
	if err != nil {
		return err.Error()
	}
	return resp.Status
}

// retryDelay is the exponential backoff with jitter, or the server's Retry-After when it sent one.
func retryDelay(attempt int, resp *http.Response) time.Duration {
	if resp != nil {
		if d, ok := retryAfter(resp.Header.Get("Retry-After"), time.Now()); ok {
			return min(d, retryMaxDelay)
		}
	}
	d := retryBaseDelay << attempt
	d = min(d, retryMaxDelay)
	return d/2 + rand.N(d/2+1)
}

// retryAfter parses a Retry-After value in seconds or as an HTTP date.
func retryAfter(v string, now time.Time) (time.Duration, bool) {
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0), true
	}
	return 0, false
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
