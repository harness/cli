// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"syscall"
	"time"

	"github.com/harness/cli/modules/har/pkg/har/migrate/adapter"
)

// uploadRetries is how many times an upload is repeated after the first attempt.
const uploadRetries = 3

// retryTransport retries uploads on a transient failure. An upload body is a stream of the source
// download, so only a body that can be started again is retried: an adapter.Rewinder (the source
// download, rewound) or one with GetBody. Requests without a body (existence checks) pass straight
// through: their callers already retry them, and retrying here too would multiply the attempts.
type retryTransport struct {
	base http.RoundTripper
}

func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rewinder, isRewinder := req.Body.(adapter.Rewinder)
	if !isRewinder && (req.Body == nil || req.Body == http.NoBody || req.GetBody == nil) {
		return t.base.RoundTrip(req)
	}
	for attempt := 0; ; attempt++ {
		resp, err := t.base.RoundTrip(req)
		if attempt >= uploadRetries || !retryableUpload(req.Context(), resp, err) {
			return resp, err
		}
		wait := retryBackoff(retryWaitMin, retryWaitMax, attempt, resp)
		if resp != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
		}
		if err := sleepContext(req.Context(), wait); err != nil {
			return nil, err
		}
		// Each attempt gets its own body: the transport may still be reading or closing the body of
		// the failed one, so it is never reused.
		var body io.ReadCloser
		var bodyErr error
		if isRewinder {
			body, bodyErr = rewinder.Reopen()
		} else {
			body, bodyErr = req.GetBody()
		}
		if bodyErr != nil {
			return nil, bodyErr
		}
		req = req.Clone(req.Context())
		req.Body = body
	}
}

// retryableUpload is true for a timeout, a reset connection and 429/502/503/504. A refused
// connection, an unknown host, a TLS error and any other status are not retried.
func retryableUpload(ctx context.Context, resp *http.Response, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	if err != nil {
		return transientNetworkError(err)
	}
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

func transientNetworkError(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, syscall.ECONNREFUSED) {
		return false
	}
	if dnsErr, ok := errors.AsType[*net.DNSError](err); ok {
		return !dnsErr.IsNotFound
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		return true
	}
	if _, ok := errors.AsType[*net.OpError](err); ok {
		return true
	}
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
