// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import "fmt"

// changedLineIndex looks up changed lines by repository-relative file path.
type changedLineIndex struct {
	lines map[string]map[uint32]bool
}

// With --patch a missing diff is an error, so patch coverage is never skipped silently.
func loadWriteDiff(options *writeOptions) (*changedLineIndex, error) {
	if options.patch && options.changedLines == nil {
		return nil, fmt.Errorf("patch coverage requires a diff base")
	}
	return options.changedLines, nil
}
