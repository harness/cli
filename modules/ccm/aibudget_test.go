// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import (
	"strings"
	"testing"
)

func TestReviewFailure(t *testing.T) {
	wrap := func(r map[string]any) any {
		return map[string]any{"response": map[string]any{"results": []any{r}}}
	}
	tests := []struct {
		name string
		resp any
		want string
	}{
		{"accepted", wrap(map[string]any{"success": true}), ""},
		{"refused", wrap(map[string]any{"success": false, "requestId": "r1", "message": "approval request not found"}), "r1: approval request not found"},
		{"refused without message", wrap(map[string]any{"success": false, "requestId": "r1"}), "request refused"},
		{"no results", map[string]any{"response": map[string]any{"results": []any{}}}, "no result"},
		{"unexpected body", nil, "no result"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := reviewFailure(tt.resp)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want error containing %q", err, tt.want)
			}
		})
	}
}
