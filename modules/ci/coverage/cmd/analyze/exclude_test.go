// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package analyze

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
	"github.com/harness/cli/v3/modules/ci/coverage/format"
	"github.com/harness/cli/v3/modules/ci/coverage/repopath"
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

func TestCoveragePathExclusions_IsPathExcluded(t *testing.T) {
	compiled, err := compileExcludePatterns([]string{"**/vendor/**"})
	if err != nil {
		t.Fatalf("compileExcludePatterns() error = %v", err)
	}
	tests := []struct {
		name   string
		filter *pathExclusions
		path   string
		want   bool
	}{
		{"nil exclusions keep every path", nil, "pkg/vendor/foo.go", false},
		{"zero value keeps every path", &pathExclusions{}, "pkg/vendor/foo.go", false},
		{"matching path is excluded", newPathExclusions(compiled), "pkg/vendor/foo.go", true},
		{"other path is kept", newPathExclusions(compiled), "pkg/foo.go", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.filter.isPathExcluded(tt.path); got != tt.want {
				t.Errorf("isPathExcluded(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

func TestCoveragePathExclusions_FilterFiles(t *testing.T) {
	compiled, err := compileExcludePatterns([]string{"vendor/**"})
	if err != nil {
		t.Fatalf("compileExcludePatterns() error = %v", err)
	}
	tests := []struct {
		name   string
		filter *pathExclusions
		want   []string
	}{
		{"nil exclusions keep every file", nil, []string{"src/calculator.go", "vendor/generated.go"}},
		{"excluded file is dropped", newPathExclusions(compiled), []string{"src/calculator.go"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]map[uint32]format.LineType{
				"vendor/generated.go": {1: format.LineCovered},
				"src/calculator.go":   {1: format.LineCovered},
			}
			tt.filter.filterFiles(files)
			if got := slices.Sorted(maps.Keys(files)); !slices.Equal(got, tt.want) {
				t.Errorf("files = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCoveragePathExclusions_FilterPathErrors(t *testing.T) {
	compiled, err := compileExcludePatterns([]string{"gen*/**"})
	if err != nil {
		t.Fatalf("compileExcludePatterns() error = %v", err)
	}
	allExcluded := &repopath.AmbiguousError{Raw: "src/a.ts", Candidates: []string{"genA/src/a.ts", "genB/src/a.ts"}}
	oneKept := &repopath.AmbiguousError{Raw: "src/b.ts", Candidates: []string{"genA/src/b.ts", "app/src/b.ts"}}
	other := errors.New("unresolvable")
	tests := []struct {
		name   string
		filter *pathExclusions
		want   []error
	}{
		{"nil exclusions keep every error", nil, []error{allExcluded, oneKept, other}},
		{"every candidate excluded is dropped", newPathExclusions(compiled), []error{oneKept, other}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.filter.filterPathErrors([]error{allExcluded, oneKept, other})
			if !slices.Equal(got, tt.want) {
				t.Errorf("filterPathErrors() = %v, want %v", got, tt.want)
			}
		})
	}
}

// One raw path read under two hints: the excluded ambiguity must not hide the
// other one, or --patch passes a report it should reject.
func TestCoveragePathExclusions_FilterPathErrors_TwoHints(t *testing.T) {
	compiled, err := compileExcludePatterns([]string{"**/genA/**"})
	if err != nil {
		t.Fatalf("compileExcludePatterns() error = %v", err)
	}
	paths := repopath.NewResolver(repopath.Options{
		Tree: env.NewTree([]string{
			"x/genA/src/service.ts", "y/genA/src/service.ts",
			"x/app/src/service.ts", "y/app/src/service.ts",
		}),
		Patch: true,
	})
	lines := []format.LineRecord{
		{FilePath: "src/service.ts", LineNumber: 1, LineType: format.LineCovered,
			PathHint: repopath.Hint{SourceRoots: []string{"genA"}}},
		{FilePath: "src/service.ts", LineNumber: 1, LineType: format.LineCovered,
			PathHint: repopath.Hint{SourceRoots: []string{"app"}}},
	}
	errs := newPathExclusions(compiled).filterPathErrors(format.NewCoverage().Read(slices.Values(lines), paths))
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "x/app/src/service.ts") {
		t.Fatalf("filterPathErrors() = %v, want the app ambiguity only", errs)
	}
}

func TestCoverageCompileCLIExcludePatterns_Empty(t *testing.T) {
	got, err := compileCLIExcludePatterns(nil)
	if err != nil {
		t.Fatalf("compileCLIExcludePatterns(nil) error = %v", err)
	}
	if got != nil {
		t.Errorf("compileCLIExcludePatterns(nil) = %v, want nil", got)
	}
}
