// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package payload

import (
	"fmt"
	"sort"
)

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

func buildDiffByFile(diff *changedLineIndex) map[string][]uint32 {
	if diff == nil || len(diff.lines) == 0 {
		return nil
	}

	paths := make([]string, 0, len(diff.lines))
	for path := range diff.lines {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	result := make(map[string][]uint32, len(paths))
	for _, path := range paths {
		fileLines := diff.lines[path]
		lines := make([]uint32, 0, len(fileLines))
		for line, changed := range fileLines {
			if changed {
				lines = append(lines, line)
			}
		}
		if len(lines) == 0 {
			continue
		}
		sort.Slice(lines, func(i, j int) bool { return lines[i] < lines[j] })
		result[path] = lines
	}
	if len(result) == 0 {
		return nil
	}
	return result
}
