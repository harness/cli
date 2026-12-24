// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import "testing"

func TestCoverageMergeLineType(t *testing.T) {
	tests := []struct {
		left, right LineType
		want        LineType
	}{
		{LineCovered, LineCovered, LineCovered},
		{LineUncovered, LineUncovered, LineUncovered},
		{LineCovered, LineUncovered, LinePartial},
		{LineUncovered, LineCovered, LinePartial},
		{LinePartial, LineCovered, LinePartial},
		{LineCovered, LinePartial, LinePartial},
	}
	for _, tt := range tests {
		if got := mergeLineType(tt.left, tt.right); got != tt.want {
			t.Errorf("mergeLineType(%v, %v) = %v, want %v", tt.left, tt.right, got, tt.want)
		}
	}
}
