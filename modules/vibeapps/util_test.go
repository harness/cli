// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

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
