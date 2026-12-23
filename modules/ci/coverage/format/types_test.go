// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import "testing"

func TestParseLineNumber(t *testing.T) {
	tests := []struct {
		in     string
		want   uint32
		wantOK bool
	}{
		{in: "1", want: 1, wantOK: true},
		{in: "4294967295", want: 4294967295, wantOK: true},
		{in: "4294967296"},
		{in: "0"},
		{in: "-1"},
		{in: ""},
		{in: "undefined"},
	}
	for _, tt := range tests {
		got, ok := parseLineNumber(tt.in)
		if got != tt.want || ok != tt.wantOK {
			t.Errorf("parseLineNumber(%q) = %d, %v; want %d, %v", tt.in, got, ok, tt.want, tt.wantOK)
		}
	}
}
