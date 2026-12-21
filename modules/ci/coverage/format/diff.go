// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"fmt"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
	"github.com/harness/cli/v3/pkg/hlog"
)

// changedLineIndex looks up changed lines by repository-relative file path.
type changedLineIndex struct {
	lines map[string]map[uint32]bool
}

// loadChangedLineIndex returns repository-relative changed lines, from
// WithChangedLines when set, else from git for WithDiff.
// A missing base is not an error; callers that require a diff for --patch
// check for a nil index. A git failure is returned so --patch can fail closed.
func loadChangedLineIndex(options *writeOptions) (*changedLineIndex, error) {
	if options == nil {
		return nil, nil
	}
	if options.changedLines != nil {
		return options.changedLines, nil
	}
	if options.baseRev == "" {
		return nil, nil
	}

	if options.headRev != "" {
		hlog.Debug("getting diff lines using merge-base range", "base", options.baseRev, "head", options.headRev)
	} else {
		hlog.Debug("getting diff lines for base revision", "base", options.baseRev)
	}

	diffLines, err := env.ChangedLines(options.baseRev, options.headRev)
	if err != nil {
		return nil, err
	}

	hlog.Debug("found files with changes", "count", len(diffLines))
	for filename := range diffLines {
		hlog.Debug("diff file", "file", filename)
	}

	return &changedLineIndex{lines: diffLines}, nil
}

// loadWriteDiff loads the changed lines for Write. Without --patch a git
// failure only turns diff tracking off. With --patch a missing or failed diff
// is an error, so a green upload cannot mean the patch diff was left out.
func loadWriteDiff(options *writeOptions) (*changedLineIndex, error) {
	diff, err := loadChangedLineIndex(options)
	if err != nil {
		if options.patch {
			return nil, fmt.Errorf("failed to compute patch diff: %w", err)
		}
		hlog.Warn("failed to get diff lines, continuing without diff tracking", "err", err)
		diff = nil
	}
	if options.patch && diff == nil {
		return nil, fmt.Errorf("patch coverage requires a diff base")
	}
	return diff, nil
}
