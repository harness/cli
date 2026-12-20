// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/client"
)

func TestDecodeVibeError(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		message    string
		url        string
		want       string
		wantHint   bool
		wantAbsent string
	}{
		{
			name:     "flat error",
			status:   http.StatusConflict,
			body:     `{"status":409,"code":"space_not_active","message":"space is provisioning","requestId":"request-test","type":"ERROR"}`,
			want:     "space_not_active: space is provisioning (request-test)",
			wantHint: true,
		},
		{
			name:       "unknown code",
			status:     http.StatusBadRequest,
			body:       `{"status":400,"code":"unknown_code","message":"bad input","requestId":"request-test","type":"ERROR"}`,
			want:       "unknown_code: bad input (request-test)",
			wantAbsent: "hint:",
		},
		{
			name:       "missing request id",
			status:     http.StatusNotFound,
			body:       `{"status":404,"code":"not_found","message":"app missing","type":"ERROR"}`,
			want:       "not_found: app missing",
			wantAbsent: "(",
		},
		{
			name:     "security approval forbidden",
			status:   http.StatusForbidden,
			body:     `{"status":403,"code":"forbidden","message":"denied","requestId":"request-test","type":"ERROR"}`,
			url:      "/security-approvals",
			want:     "forbidden: denied (request-test)",
			wantHint: true,
		},
		{
			name:       "non JSON",
			status:     http.StatusBadGateway,
			body:       "upstream unavailable",
			message:    "upstream unavailable",
			want:       "API error 502: upstream unavailable",
			wantAbsent: "hint:",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := decodeVibeError(&client.APIError{Status: tt.status, Msg: tt.message, Body: []byte(tt.body), URL: tt.url})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
			if tt.wantHint && !strings.Contains(err.Error(), "hint:") {
				t.Errorf("error = %q, want actionable hint", err)
			}
			if tt.wantAbsent != "" && strings.Contains(err.Error(), tt.wantAbsent) {
				t.Errorf("error = %q, must not contain %q", err, tt.wantAbsent)
			}
		})
	}
}

func TestDecodeVibeErrorHintTable(t *testing.T) {
	for code, hint := range apiErrorHints {
		t.Run(code, func(t *testing.T) {
			body := fmt.Sprintf(`{"status":409,"code":%q,"message":"failed","type":"ERROR"}`, code)
			err := decodeVibeError(&client.APIError{Status: http.StatusConflict, Body: []byte(body)})
			if hint == "" || !strings.Contains(err.Error(), "hint: "+hint) {
				t.Errorf("error = %v, want hint %q", err, hint)
			}
		})
	}
}

func TestRetryVibeTransientConflictSettlingDeploy(t *testing.T) {
	saved := vibeConflictRetry
	t.Cleanup(func() { vibeConflictRetry = saved })
	vibeConflictRetry.attempts = 3
	vibeConflictRetry.sleep = func(context.Context, time.Duration) bool { return true }

	for _, test := range []struct {
		name          string
		finished      bool
		checkErr      error
		failures      int
		wantCalls     int
		wantChecks    int
		wantErr       bool
		wantRetryNote bool
	}{
		{name: "finished run is retried and succeeds", finished: true, failures: 1, wantCalls: 2, wantChecks: 1, wantRetryNote: true},
		{name: "running run is not retried", failures: 1, wantCalls: 1, wantChecks: 1, wantErr: true},
		{name: "check error is not retried", checkErr: fmt.Errorf("status unavailable"), failures: 1, wantCalls: 1, wantChecks: 1, wantErr: true},
		{name: "budget exhausted returns original error", finished: true, failures: 4, wantCalls: 3, wantChecks: 2, wantErr: true, wantRetryNote: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls, checks := 0, 0
			original := &ApiError{Status: http.StatusConflict, Code: "deploy_in_progress", Message: "settling", Hint: "retry later"}
			var out bytes.Buffer
			raw, err := retryVibeTransientConflict(context.Background(), &out, func() (any, error) {
				calls++
				if calls <= test.failures {
					return nil, original
				}
				return map[string]any{"id": "deployment"}, nil
			}, func() (bool, error) {
				checks++
				return test.finished, test.checkErr
			})
			if calls != test.wantCalls || checks != test.wantChecks {
				t.Fatalf("calls=%d checks=%d, want %d and %d", calls, checks, test.wantCalls, test.wantChecks)
			}
			if test.wantErr {
				if err != original {
					t.Fatalf("error = %v, want original %v", err, original)
				}
			} else if err != nil || raw == nil {
				t.Fatalf("raw=%v err=%v", raw, err)
			}
			wantNotes := 0
			if test.wantRetryNote {
				wantNotes = 1
			}
			if got := strings.Count(out.String(), "the previous run is still settling; retrying..."); got != wantNotes {
				t.Fatalf("retry notes=%d output=%q", got, out.String())
			}
		})
	}
}

func TestVibeLatestRunFinished(t *testing.T) {
	for _, test := range []struct {
		name       string
		version    map[string]any
		owner      string
		runID      string
		status     string
		wantFinish bool
	}{
		{name: "finished deployment", version: map[string]any{"deploymentId": "deployment", "onboardingId": "old"}, owner: "deployments", runID: "deployment", status: "SUCCESS", wantFinish: true},
		{name: "failed onboarding is finished", version: map[string]any{"onboardingId": "onboarding"}, owner: "onboardings", runID: "onboarding", status: "FAILED", wantFinish: true},
		{name: "running deployment", version: map[string]any{"deploymentId": "deployment"}, owner: "deployments", runID: "deployment", status: "RUNNING"},
		{name: "waiting onboarding", version: map[string]any{"onboardingId": "onboarding"}, owner: "onboardings", runID: "onboarding", status: "WAITING"},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := spacePath("space") + "/apps/app"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case base + "/versions":
					if r.URL.Query().Get("size") != "1" {
						t.Errorf("size = %q, want 1", r.URL.Query().Get("size"))
					}
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"content": []any{test.version}})
				case base + "/" + test.owner + "/" + test.runID + "/status":
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"status": test.status})
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					writeDeployTestError(t, w, http.StatusNotFound, "not_found", "unexpected")
				}
			}))
			t.Cleanup(server.Close)
			finished, err := vibeLatestRunFinished(deployTestContext(server.URL), "space", "app")()
			if err != nil || finished != test.wantFinish {
				t.Fatalf("finished=%t err=%v, want %t", finished, err, test.wantFinish)
			}
		})
	}
}
