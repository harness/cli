// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package nexus

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGetAssetRetriesOnlyTransientFailures(t *testing.T) {
	cases := []struct {
		name      string
		statuses  []int
		wantErr   string
		wantCalls int32
	}{
		{"recovers after 500s", []int{500, 503, 200}, "", 3},
		{"429 is retried", []int{429, 200}, "", 2},
		{"404 is final", []int{404}, "status code: 404", 1},
		{"gives up", []int{500, 500, 500, 500, 500}, "giving up after 4 attempts", 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				i := int(calls.Add(1)) - 1
				w.WriteHeader(tc.statuses[i])
				if tc.statuses[i] == 200 {
					_, _ = w.Write([]byte("data"))
				}
			}))
			defer srv.Close()

			body, _, err := newTestAdapter(t, srv.URL).client.getAsset(srv.URL + "/file")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("getAsset: %v", err)
				}
				if b, _ := io.ReadAll(body); string(b) != "data" {
					t.Fatalf("body = %q", b)
				}
				body.Close()
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if got := calls.Load(); got != tc.wantCalls {
				t.Fatalf("calls = %d, want %d", got, tc.wantCalls)
			}
		})
	}
}
