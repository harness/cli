// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/harness/cli/v3/pkg/hlog"
)

// ExcludePattern is a compiled exclude pattern (glob or regex).
type ExcludePattern struct {
	raw   string
	regex *regexp.Regexp // non-nil when pattern uses "regex:" prefix
}

// Exclusions drops resolved repository paths that match exclude patterns.
// It runs after path resolution, so a pattern never changes which file a
// coverage path maps to. A nil *Exclusions excludes nothing.
type Exclusions struct {
	patterns []ExcludePattern
	logged   map[string]struct{}
}

// NewExclusions logs the patterns once and returns their filter.
func NewExclusions(patterns []ExcludePattern) *Exclusions {
	logExcludePatterns(patterns)
	return &Exclusions{patterns: patterns, logged: make(map[string]struct{})}
}

// IsPathExcluded reports whether path matches a pattern, logging each
// excluded path once.
func (e *Exclusions) IsPathExcluded(path string) bool {
	if e == nil || !matchesAnyExcludePattern(path, e.patterns) {
		return false
	}
	logExcludedFileOnce(e.logged, path)
	return true
}

// compileExcludePatterns compiles a list of exclude patterns.
// Patterns prefixed with "regex:" are treated as regular expressions;
// all others are treated as doublestar glob patterns.
func compileExcludePatterns(patterns []string) ([]ExcludePattern, error) {
	compiled := make([]ExcludePattern, 0, len(patterns))
	for _, p := range patterns {
		if rest, ok := strings.CutPrefix(p, "regex:"); ok {
			re, err := regexp.Compile(rest)
			if err != nil {
				return nil, fmt.Errorf("invalid regex exclude pattern %q: %w", p, err)
			}
			compiled = append(compiled, ExcludePattern{raw: p, regex: re})
		} else {
			if !doublestar.ValidatePattern(p) {
				return nil, fmt.Errorf("invalid glob exclude pattern %q", p)
			}
			compiled = append(compiled, ExcludePattern{raw: p})
		}
	}
	return compiled, nil
}

// matchesAnyExcludePattern reports whether path matches any of the compiled patterns.
func matchesAnyExcludePattern(path string, patterns []ExcludePattern) bool {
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

func logExcludePatterns(patterns []ExcludePattern) {
	for _, p := range patterns {
		hlog.Debug("excluding files matching pattern", "pattern", p.raw)
	}
}

// logExcludedFileOnce prints a debug line for each unique source file
// that was actually dropped by exclude matching.
func logExcludedFileOnce(seen map[string]struct{}, path string) {
	if seen != nil {
		if _, ok := seen[path]; ok {
			return
		}
		seen[path] = struct{}{}
	}
	hlog.Debug("excluding file", "path", path)
}

// CompileCLIExcludePatterns compiles --exclude patterns.
// An empty list is a no-op.
func CompileCLIExcludePatterns(patterns []string) ([]ExcludePattern, error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	compiled, err := compileExcludePatterns(patterns)
	if err != nil {
		return nil, fmt.Errorf("invalid --exclude: %w", err)
	}
	return compiled, nil
}
