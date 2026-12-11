// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harness/cli/modules/har/pkg/har/genapi/ar"
)

// The timeout bounds one attempt: a slow first response is retried instead of ending the call.
func TestRetryingHTTPClientTimeoutIsPerAttempt(t *testing.T) {
	oldWait := retryWaitMax
	retryWaitMax = 20 * time.Millisecond
	defer func() { retryWaitMax = oldWait }()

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

func TestGetRegistryReportsTheStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	api, err := ar.NewClientWithResponses(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	c := &client{apiClient: api, accountID: "acc"}

	_, err = c.getRegistry(t.Context(), "maven-releases")
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("err = %v, want one naming the 403 status", err)
	}
}
