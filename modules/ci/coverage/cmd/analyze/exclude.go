// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package analyze

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/harness/cli/v3/modules/ci/coverage/format"
	"github.com/harness/cli/v3/modules/ci/coverage/repopath"
	"github.com/harness/cli/v3/pkg/hlog"
)

// excludePattern is a compiled exclude pattern (glob or regex).
type excludePattern struct {
	raw   string
	regex *regexp.Regexp // non-nil when pattern uses "regex:" prefix
}

// pathExclusions drops resolved repository paths that match exclude patterns.
// It runs after path resolution, so a pattern never changes which file wins.
// A nil or zero pathExclusions excludes nothing. Not safe for concurrent use.
type pathExclusions struct {
	patterns  []excludePattern
	decisions map[string]bool // memoized per path: a merged file and an ambiguity candidate can share one
}

// newPathExclusions logs the patterns once and returns their filter.
func newPathExclusions(patterns []excludePattern) *pathExclusions {
	logExcludePatterns(patterns)
	return &pathExclusions{patterns: patterns}
}

// isPathExcluded reports whether path matches a pattern, logging each
// excluded path once.
func (e *pathExclusions) isPathExcluded(path string) bool {
	if e == nil || len(e.patterns) == 0 {
		return false
	}
	if excluded, ok := e.decisions[path]; ok {
		return excluded
	}
	if e.decisions == nil {
		e.decisions = make(map[string]bool)
	}
	excluded := matchesAnyExcludePattern(path, e.patterns)
	e.decisions[path] = excluded
	if excluded {
		hlog.Debug("excluding file", "path", path)
	}
	return excluded
}

// isAmbiguityExcluded reports whether err is an ambiguous path whose
// candidates are all excluded, so the file is dropped instead of failing.
func (e *pathExclusions) isAmbiguityExcluded(err error) bool {
	var ambiguous *repopath.AmbiguousError
	if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) == 0 {
		return false
	}
	for _, candidate := range ambiguous.Candidates {
		if !e.isPathExcluded(candidate) {
			return false
		}
	}
	return true
}

// filterFiles deletes excluded repository paths from files in place.
func (e *pathExclusions) filterFiles(files map[string]map[uint32]format.LineType) {
	for path := range files {
		if e.isPathExcluded(path) {
			delete(files, path)
		}
	}
}

// filterPathErrors drops ambiguous paths whose candidates are all excluded,
// so analyze skips those files instead of failing. It reuses errs' backing
// array, so the caller must use the returned slice.
func (e *pathExclusions) filterPathErrors(errs []error) []error {
	return slices.DeleteFunc(errs, e.isAmbiguityExcluded)
}

// compileExcludePatterns compiles a list of exclude patterns.
// Patterns prefixed with "regex:" are treated as regular expressions;
// all others are treated as doublestar glob patterns.
func compileExcludePatterns(patterns []string) ([]excludePattern, error) {
	compiled := make([]excludePattern, 0, len(patterns))
	for _, p := range patterns {
		if rest, ok := strings.CutPrefix(p, "regex:"); ok {
			// Matches the coverage server, which rejects an empty regex.
			if strings.TrimSpace(rest) == "" {
				return nil, fmt.Errorf("empty regex exclude pattern %q", p)
			}
			re, err := regexp.Compile(rest)
			if err != nil {
				return nil, fmt.Errorf("invalid regex exclude pattern %q: %w", p, err)
			}
			compiled = append(compiled, excludePattern{raw: p, regex: re})
		} else {
			if !doublestar.ValidatePattern(p) {
				return nil, fmt.Errorf("invalid glob exclude pattern %q", p)
			}
			compiled = append(compiled, excludePattern{raw: p})
		}
	}
	return compiled, nil
}

// matchesAnyExcludePattern reports whether path matches any of the compiled patterns.
func matchesAnyExcludePattern(path string, patterns []excludePattern) bool {
	for _, p := range patterns {
		if p.regex != nil {
			if p.regex.MatchString(path) {
				return true
			}
		} else {
			if matched, _ := doublestar.Match(p.raw, path); matched {
				return true
			}
		}
	}
	return false
}

func logExcludePatterns(patterns []excludePattern) {
	for _, p := range patterns {
		hlog.Debug("excluding files matching pattern", "pattern", p.raw)
	}
}

// compileCLIExcludePatterns compiles --exclude patterns.
// An empty list is a no-op.
func compileCLIExcludePatterns(patterns []string) ([]excludePattern, error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	compiled, err := compileExcludePatterns(patterns)
	if err != nil {
		return nil, fmt.Errorf("invalid --exclude: %w", err)
	}
	return compiled, nil
}
