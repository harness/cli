// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"cmp"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
	"github.com/harness/cli/v3/modules/ci/coverage/repopath"
)

// tiReportJSON is the document shape TI produces, as agreed with the TI team.
const tiReportJSON = `{
  "tests": [
    {
      "test": "examples/per_test_coverage/tests/test_calculator.py",
      "coverage_key": "a6d49e94f218bd485917bcba54fa47ce41ffb72a",
      "coverage": {
        "files": {
          "pytest-plugin/examples/per_test_coverage/src/calculator.py": {
            "line_numbers": [1, 2, 5, 6, 9, 10, 13, 14, 15, 16],
            "covered_line_numbers": [2, 6, 10, 14, 16]
          }
        }
      }
    },
    {
      "test": "examples/per_test_coverage/tests/test_strings.py",
      "coverage_key": "88ed7f9a2c0fc0d91da595d433a970d42adb275c",
      "coverage": {
        "files": {
          "pytest-plugin/examples/per_test_coverage/src/strings.py": {
            "line_numbers": [1, 2, 5, 6, 9, 10, 11, 12],
            "covered_line_numbers": [2, 6, 10, 12]
          }
        }
      }
    }
  ]
}`

// Short names for the line maps the tests expect.
const (
	hit  = LineCovered
	miss = LineUncovered
)

// readTIReport folds report and returns its unit files sorted by (unit, path). tree may be nil.
func readTIReport(t *testing.T, report string, tree *env.Tree) ([]FileLines, []string, error) {
	t.Helper()
	p := newTIParser()
	coverage := NewCoverage()
	paths := repopath.NewResolver(repopath.Options{Tree: tree, Rules: p.PathRules()})
	pathErrs, parseErr := coverage.ReadReport(p, strings.NewReader(report), paths)
	if parseErr != nil {
		return nil, nil, parseErr
	}
	if len(pathErrs) > 0 {
		t.Fatalf("Read() errors = %v, want none", pathErrs)
	}
	files := slices.SortedFunc(coverage.All(), func(a, b FileLines) int {
		return cmp.Or(cmp.Compare(a.Unit, b.Unit), cmp.Compare(a.Path, b.Path))
	})
	return files, p.SkippedCoverageKeys(), nil
}

func TestCoverageTIParser(t *testing.T) {
	records, skipped, err := readTIReport(t, tiReportJSON, nil)
	if err != nil {
		t.Fatalf("readTIReport: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("records = %d, want 2", len(records))
	}
	if len(skipped) != 0 {
		t.Errorf("skipped keys = %v, want none", skipped)
	}

	if got := records[0].Unit; got != "88ed7f9a2c0fc0d91da595d433a970d42adb275c" {
		t.Errorf("first unit key = %q", got)
	}

	want := FileLines{
		Unit: "a6d49e94f218bd485917bcba54fa47ce41ffb72a",
		Path: "pytest-plugin/examples/per_test_coverage/src/calculator.py",
		Lines: map[uint32]LineType{
			1: miss, 2: hit, 5: miss, 6: hit, 9: miss, 10: hit, 13: miss, 14: hit, 15: miss, 16: hit,
		},
	}
	if got := records[1]; !reflect.DeepEqual(got, want) {
		t.Errorf("calculator record = %+v, want %+v", got, want)
	}
}

func TestCoverageTIParser_Errors(t *testing.T) {
	tests := []struct {
		name   string
		report string
		target error
	}{
		{"missing coverage key", `{"tests":[{"test":"t.py","coverage":{"files":{}}}]}`, errMissingCoverageKey},
		{"invalid JSON", "not json", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := readTIReport(t, tc.report, nil)
			if err == nil {
				t.Fatal("Err() = nil, want error")
			}
			if tc.target != nil && !errors.Is(err, tc.target) {
				t.Fatalf("err = %v, want %v", err, tc.target)
			}
		})
	}
}

func TestCoverageTIParser_ReuseResetsState(t *testing.T) {
	p := newTIParser()
	if _, err := p.Parse(strings.NewReader(`{"tests":[],"skipped_coverage_keys":["key-d"]}`)); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if _, err := p.Parse(strings.NewReader("not json")); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if p.Err() == nil || p.SkippedCoverageKeys() != nil {
		t.Fatalf("after bad report: Err() = %v, skipped = %v, want error and no keys", p.Err(), p.SkippedCoverageKeys())
	}
	if _, err := p.Parse(strings.NewReader(`{"tests":[]}`)); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if p.Err() != nil {
		t.Fatalf("after good report: Err() = %v, want nil", p.Err())
	}
}

func TestCoverageTIParser_SkippedCoverageKeys(t *testing.T) {
	tests := []struct {
		name   string
		report string
		want   []string
	}{
		{
			name: "with tests",
			report: `{"tests":[{"test":"t.py","coverage_key":"key-1","coverage":{"files":{}}}],
				"skipped_coverage_keys":["key-d","key-e"]}`,
			want: []string{"key-d", "key-e"},
		},
		{
			name:   "skipped only",
			report: `{"tests":[],"skipped_coverage_keys":["key-d"]}`,
			want:   []string{"key-d"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			records, skipped, err := readTIReport(t, tc.report, nil)
			if err != nil {
				t.Fatalf("readTIReport: %v", err)
			}
			if len(records) != 0 {
				t.Errorf("records = %v, want none", records)
			}
			if !reflect.DeepEqual(skipped, tc.want) {
				t.Errorf("skipped keys = %v, want %v", skipped, tc.want)
			}
		})
	}
}

func TestCoverageTIParser_MultipleFilesPerTest(t *testing.T) {
	records, _, err := readTIReport(t, `{"tests":[{"test":"t","coverage_key":"key-1","coverage":{"files":{
		"src/b.py":{"line_numbers":[1,2],"covered_line_numbers":[2]},
		"src/a.py":{"line_numbers":[3,4],"covered_line_numbers":[3]}}}}]}`, nil)
	if err != nil {
		t.Fatalf("readTIReport: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("records = %d, want 2", len(records))
	}
	if records[0].Path != "src/a.py" || records[1].Path != "src/b.py" {
		t.Errorf("paths = %q, %q; want sorted a.py, b.py", records[0].Path, records[1].Path)
	}
}

func TestCoverageTIParser_FoldsLines(t *testing.T) {
	tests := []struct {
		name  string
		files [][2]string
		want  map[uint32]LineType
	}{
		{
			// The same (key, file) can appear twice, e.g. after a retry. A unit
			// keeps a line's best type, so a retry never makes a line partial.
			name: "duplicate unit file is merged",
			files: [][2]string{
				{"src/a.py", `{"line_numbers":[1,2,3],"covered_line_numbers":[1]}`},
				{"src/a.py", `{"line_numbers":[1,2,3,4],"covered_line_numbers":[3]}`},
			},
			want: map[uint32]LineType{1: hit, 2: miss, 3: hit, 4: miss},
		},
		{
			// Line 7 is reported as hit but missing from line_numbers.
			name:  "covered lines are always kept",
			files: [][2]string{{"src/a.py", `{"line_numbers":[1,2],"covered_line_numbers":[2,7]}`}},
			want:  map[uint32]LineType{1: miss, 2: hit, 7: hit},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			records, _, err := readTIReport(t, tiReportOf(tc.files...), nil)
			if err != nil {
				t.Fatalf("readTIReport: %v", err)
			}
			if len(records) != 1 {
				t.Fatalf("records = %+v, want 1", records)
			}
			if !reflect.DeepEqual(records[0].Lines, tc.want) {
				t.Errorf("lines = %v, want %v", records[0].Lines, tc.want)
			}
		})
	}
}

func TestCoverageTIParser_Empty(t *testing.T) {
	tests := []struct {
		name   string
		report string
	}{
		{"no tests", `{"tests":[]}`},
		{"test with no files", `{"tests":[{"test":"t","coverage_key":"key-1","coverage":{"files":{}}}]}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			records, _, err := readTIReport(t, tc.report, nil)
			if err != nil {
				t.Fatalf("readTIReport: %v", err)
			}
			if len(records) != 0 {
				t.Errorf("records = %v, want none", records)
			}
		})
	}
}

func TestCoverageTIParser_FileWithNoLines(t *testing.T) {
	report := `{"tests":[{"test":"t","coverage_key":"key-1","coverage":{"files":{
		"src/a.py":{"line_numbers":[],"covered_line_numbers":[]}}}}],
		"skipped_coverage_keys":["key-1","key-2"]}`
	records, skipped, err := readTIReport(t, report, nil)
	if err != nil {
		t.Fatalf("readTIReport: %v", err)
	}
	want := []FileLines{{Unit: "key-1", Path: "src/a.py", Lines: map[uint32]LineType{}}}
	if !reflect.DeepEqual(records, want) {
		t.Fatalf("records = %+v, want %+v", records, want)
	}
	if !reflect.DeepEqual(skipped, []string{"key-1", "key-2"}) {
		t.Errorf("skipped keys = %v, want the report's [key-1 key-2]", skipped)
	}
}

func tiReportOf(files ...[2]string) string {
	var tests []string
	for i, f := range files {
		tests = append(tests, `{"test":"t`+string(rune('a'+i))+`","coverage_key":"key-1","coverage":{"files":{"`+
			f[0]+`":`+f[1]+`}}}`)
	}
	return `{"tests":[` + strings.Join(tests, ",") + `]}`
}

func TestCoverageTIParser_ResolvesPaths(t *testing.T) {
	const cov = `{"line_numbers":[1,2],"covered_line_numbers":[2]}`
	tree := env.NewTree([]string{"billing/src/calc.py", "src/other.py"})

	tests := []struct {
		name, reported, want string
	}{
		{"module-relative path gets its prefix", "src/calc.py", "billing/src/calc.py"},
		{"bare file name gets its directory", "calc.py", "billing/src/calc.py"},
		{"repo-relative path is untouched", "src/other.py", "src/other.py"},
		{"path git does not track is kept", "generated/x.py", "generated/x.py"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			records, _, err := readTIReport(t, tiReportOf([2]string{tc.reported, cov}), tree)
			if err != nil {
				t.Fatalf("readTIReport: %v", err)
			}
			if len(records) != 1 || records[0].Path != tc.want {
				t.Fatalf("records = %+v, want one record at %q", records, tc.want)
			}
		})
	}
}

func TestCoverageTIParser_MergesPathsThatResolveTogether(t *testing.T) {
	report := tiReportOf(
		[2]string{"src/calc.py", `{"line_numbers":[1,2],"covered_line_numbers":[1]}`},
		[2]string{"billing/src/calc.py", `{"line_numbers":[1,2],"covered_line_numbers":[2]}`},
	)
	records, _, err := readTIReport(t, report, env.NewTree([]string{"billing/src/calc.py"}))
	if err != nil {
		t.Fatalf("readTIReport: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("records = %+v, want the two spellings merged into one", records)
	}
	if got, want := records[0].Lines, map[uint32]LineType{1: hit, 2: hit}; !reflect.DeepEqual(got, want) {
		t.Errorf("lines = %v, want %v", got, want)
	}
}
