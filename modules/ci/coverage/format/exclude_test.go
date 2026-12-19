// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"strings"
	"testing"
)

func TestCoverageCompileExcludePatterns(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		path    string
		want    bool
	}{
		{"glob match", "**/vendor/**", "pkg/vendor/foo.go", true},
		{"glob no match", "**/vendor/**", "pkg/foo.go", false},
		{"regex prefix match", "regex:^generated_.*\\.go$", "generated_foo.go", true},
		{"regex prefix no match", "regex:^generated_.*\\.go$", "foo.go", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			compiled, err := compileExcludePatterns([]string{tt.pattern})
			if err != nil {
				t.Fatalf("compileExcludePatterns() error = %v", err)
			}
			if got := matchesAnyExcludePattern(tt.path, compiled); got != tt.want {
				t.Errorf("MatchesAnyExcludePattern(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

func TestCoverageCompileExcludePatterns_InvalidPatternErrors(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		wantErr string
	}{
		{"invalid regex", "regex:(", "invalid regex exclude pattern"},
		{"invalid glob", "[", "invalid glob exclude pattern"},
		{"empty regex", "regex:", "empty regex exclude pattern"},
		{"blank regex", "regex:   ", "empty regex exclude pattern"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := compileExcludePatterns([]string{"**/vendor/**", tt.pattern})
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestCoverageCompileExcludePatterns_NilAndEmptyList(t *testing.T) {
	compiled, err := compileExcludePatterns(nil)
	if err != nil || len(compiled) != 0 {
		t.Fatalf("compileExcludePatterns(nil) = (%v, %v), want (empty, nil)", compiled, err)
	}
	compiled, err = compileExcludePatterns([]string{})
	if err != nil || len(compiled) != 0 {
		t.Fatalf("compileExcludePatterns([]) = (%v, %v), want (empty, nil)", compiled, err)
	}
}

func TestCoverageMatchesAnyExcludePattern(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		path    string
		want    bool
	}{
		{"single star does not cross directories", "*.go", "pkg/foo.go", false},
		{"single star matches within one segment", "*.go", "foo.go", true},
		{"question mark matches single char", "fo?.go", "foo.go", true},
		{"question mark does not match multiple chars", "fo?.go", "fooo.go", false},
		{"regex anchored prefix excludes mid-string match", "regex:^foo", "barfoo.go", false},
		{"regex anchored prefix matches start", "regex:^foo", "foo.go", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			compiled, err := compileExcludePatterns([]string{tt.pattern})
			if err != nil {
				t.Fatalf("compileExcludePatterns() error = %v", err)
			}
			if got := matchesAnyExcludePattern(tt.path, compiled); got != tt.want {
				t.Errorf("MatchesAnyExcludePattern(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

func TestCoverageMatchesAnyExcludePattern_ShortCircuitsOnFirstMatch(t *testing.T) {
	compiled, err := compileExcludePatterns([]string{"**/vendor/**", "regex:^generated_"})
	if err != nil {
		t.Fatalf("compileExcludePatterns() error = %v", err)
	}
	if !matchesAnyExcludePattern("pkg/vendor/foo.go", compiled) {
		t.Error("want match via first (glob) pattern")
	}
	if !matchesAnyExcludePattern("generated_foo.go", compiled) {
		t.Error("want match via second (regex) pattern")
	}
	if matchesAnyExcludePattern("pkg/foo.go", compiled) {
		t.Error("want no match when neither pattern applies")
	}
}

func TestCoverageExclusions_IsPathExcluded(t *testing.T) {
	compiled, err := compileExcludePatterns([]string{"**/vendor/**"})
	if err != nil {
		t.Fatalf("compileExcludePatterns() error = %v", err)
	}
	tests := []struct {
		name       string
		exclusions *Exclusions
		path       string
		want       bool
	}{
		{"nil exclusions keep every path", nil, "pkg/vendor/foo.go", false},
		{"zero value keeps every path", &Exclusions{}, "pkg/vendor/foo.go", false},
		{"matching path is excluded", NewExclusions(compiled), "pkg/vendor/foo.go", true},
		{"other path is kept", NewExclusions(compiled), "pkg/foo.go", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.exclusions.IsPathExcluded(tt.path); got != tt.want {
				t.Errorf("IsPathExcluded(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

func TestCoverageExclusions_LogsEachExcludedPathOnce(t *testing.T) {
	compiled, err := compileExcludePatterns([]string{"**/vendor/**"})
	if err != nil {
		t.Fatalf("compileExcludePatterns() error = %v", err)
	}
	exclusions := &Exclusions{patterns: compiled}
	for _, path := range []string{"a/vendor/x.go", "a/vendor/x.go", "b/vendor/y.go", "pkg/kept.go"} {
		exclusions.IsPathExcluded(path)
	}
	if len(exclusions.logged) != 2 {
		t.Fatalf("logged = %v, want the two distinct excluded paths", exclusions.logged)
	}
}

func TestCoverageCompileCLIExcludePatterns_Empty(t *testing.T) {
	got, err := CompileCLIExcludePatterns(nil)
	if err != nil {
		t.Fatalf("CompileCLIExcludePatterns(nil) error = %v", err)
	}
	if got != nil {
		t.Errorf("CompileCLIExcludePatterns(nil) = %v, want nil", got)
	}
}
