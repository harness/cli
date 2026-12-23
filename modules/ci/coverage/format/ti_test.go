// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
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

// readTIReport folds report the way Write does. tree may be nil.
func readTIReport(t *testing.T, report string, tree *env.Tree) ([]UnitCoverageRecord, []string, error) {
	t.Helper()
	p := newTIParser()
	coverage := NewCoverage()
	paths := NewRepositoryPathResolver(RepositoryPathOptions{Tree: tree, PathRules: p.PathRules()})
	parseErr, pathErr := coverage.ReadReport(p, strings.NewReader(report), paths, NewExclusions(nil))
	if parseErr != nil {
		return nil, nil, parseErr
	}
	if pathErr != nil {
		t.Fatalf("Read() error = %v, want nil", pathErr)
	}
	return coverage.unitRecords("owner/repo"), p.SkippedCoverageKeys(), nil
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

	// Records are sorted by (unit key, file path), so ordering is deterministic.
	if got := records[0].UnitKey; got != "88ed7f9a2c0fc0d91da595d433a970d42adb275c" {
		t.Errorf("first unit key = %q", got)
	}

	want := UnitCoverageRecord{
		RepoRef:         "owner/repo",
		UnitKey:         "a6d49e94f218bd485917bcba54fa47ce41ffb72a",
		FilePath:        "pytest-plugin/examples/per_test_coverage/src/calculator.py",
		HitLines:        []uint32{2, 6, 10, 14, 16},
		ExecutableLines: []uint32{1, 2, 5, 6, 9, 10, 13, 14, 15, 16},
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
	if records[0].FilePath != "src/a.py" || records[1].FilePath != "src/b.py" {
		t.Errorf("paths = %q, %q; want sorted a.py, b.py", records[0].FilePath, records[1].FilePath)
	}
}

func TestCoverageTIParser_FoldsLines(t *testing.T) {
	tests := []struct {
		name           string
		files          [][2]string
		wantHit        []uint32
		wantExecutable []uint32
	}{
		{
			// The same (key, file) can appear twice, e.g. after a retry.
			name: "duplicate unit file is merged",
			files: [][2]string{
				{"src/a.py", `{"line_numbers":[1,2,3],"covered_line_numbers":[1]}`},
				{"src/a.py", `{"line_numbers":[1,2,3,4],"covered_line_numbers":[3]}`},
			},
			wantHit:        []uint32{1, 3},
			wantExecutable: []uint32{1, 2, 3, 4},
		},
		{
			// Line 7 is reported as hit but missing from line_numbers.
			name:           "covered lines are always executable",
			files:          [][2]string{{"src/a.py", `{"line_numbers":[1,2],"covered_line_numbers":[2,7]}`}},
			wantHit:        []uint32{2, 7},
			wantExecutable: []uint32{1, 2, 7},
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
			if !reflect.DeepEqual(records[0].HitLines, tc.wantHit) {
				t.Errorf("hit lines = %v, want %v", records[0].HitLines, tc.wantHit)
			}
			if records[0].PartialLines != nil {
				t.Errorf("partial lines = %v, want none", records[0].PartialLines)
			}
			if !reflect.DeepEqual(records[0].ExecutableLines, tc.wantExecutable) {
				t.Errorf("executable lines = %v, want %v", records[0].ExecutableLines, tc.wantExecutable)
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
	// The empty row keeps key-1 out of the skipped keys: the test ran.
	want := []UnitCoverageRecord{{RepoRef: "owner/repo", UnitKey: "key-1", FilePath: "src/a.py"}}
	if !reflect.DeepEqual(records, want) {
		t.Fatalf("records = %+v, want %+v", records, want)
	}
	if got := reconcileSkippedKeys(distinctUnitKeys(records), skipped); !reflect.DeepEqual(got, []string{"key-2"}) {
		t.Errorf("skipped keys = %v, want [key-2]", got)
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
			if len(records) != 1 || records[0].FilePath != tc.want {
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
	if got, want := records[0].HitLines, []uint32{1, 2}; !reflect.DeepEqual(got, want) {
		t.Errorf("hit lines = %v, want %v", got, want)
	}
}
