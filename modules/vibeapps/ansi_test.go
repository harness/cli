// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import "testing"

func TestStripANSI(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "colors and cursor controls", input: "\x1b[33;1mbuild\x1b[0m \x1b[2Kdone", want: "build done"},
		{name: "osc hyperlink", input: "\x1b]8;;https://example.test\aopen\x1b]8;;\a", want: "open"},
		{name: "string sequence", input: "before\x1bPprivate\x1b\\after", want: "beforeafter"},
		{name: "plain content unchanged", input: "unicode ✓ [31m literal\x1b", want: "unicode ✓ [31m literal\x1b"},
		{name: "unterminated sequence unchanged", input: "before\x1b[31", want: "before\x1b[31"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := stripANSI(tt.input); got != tt.want {
				t.Fatalf("stripANSI() = %q, want %q", got, tt.want)
			}
		})
	}
}
