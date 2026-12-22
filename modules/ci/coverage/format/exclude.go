// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"errors"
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
// It runs after path resolution, so a pattern never changes which file wins.
// A nil or zero Exclusions excludes nothing. Not safe for concurrent use.
type Exclusions struct {
	patterns  []ExcludePattern
	decisions map[string]bool // memoized per path; callers check every line record
}

// NewExclusions logs the patterns once and returns their filter.
func NewExclusions(patterns []ExcludePattern) *Exclusions {
	logExcludePatterns(patterns)
	return &Exclusions{patterns: patterns}
}

// IsPathExcluded reports whether path matches a pattern, logging each
// excluded path once.
func (e *Exclusions) IsPathExcluded(path string) bool {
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

// IsAmbiguityExcluded reports whether err is an ambiguous path whose
// candidates are all excluded, so the file is dropped instead of failing.
func (e *Exclusions) IsAmbiguityExcluded(err error) bool {
	var ambiguous *ambiguousPathsError
	if !errors.As(err, &ambiguous) || len(ambiguous.candidates) == 0 {
		return false
	}
	for _, candidate := range ambiguous.candidates {
		if !e.IsPathExcluded(candidate) {
			return false
		}
	}
	return true
}

// compileExcludePatterns compiles a list of exclude patterns.
// Patterns prefixed with "regex:" are treated as regular expressions;
// all others are treated as doublestar glob patterns.
func compileExcludePatterns(patterns []string) ([]ExcludePattern, error) {
	compiled := make([]ExcludePattern, 0, len(patterns))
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
