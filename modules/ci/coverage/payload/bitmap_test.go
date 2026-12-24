// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package payload

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/parquet-go/parquet-go"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
	"github.com/harness/cli/v3/modules/ci/coverage/format"
	"github.com/harness/cli/v3/modules/ci/coverage/repopath"
)

const tiBitmapReportJSON = `{
  "tests": [
    {
      "test": "tests/test_calculator.py",
      "coverage_key": "key-a",
      "coverage": {
        "files": {
          "src/calculator.py": {"line_numbers": [1, 2, 5], "covered_line_numbers": [2]},
          "vendor/lib.py": {"line_numbers": [7], "covered_line_numbers": [7]}
        }
      }
    }
  ],
  "skipped_coverage_keys": ["key-b"]
}`

func writeTI(t *testing.T, report string, opts ...Option) (Result, []UnitCoverageRecord, error) {
	t.Helper()
	var buf bytes.Buffer
	enc, err := Write("owner/repo", format.FormatTIRunner, strings.NewReader(report), &buf, opts...)
	if err != nil {
		return enc, nil, err
	}
	records, readErr := readUnitCoverageRecords(bytes.NewReader(buf.Bytes()))
	if readErr != nil {
		t.Fatalf("output is not a valid parquet-bitmap stream: %v", readErr)
	}
	return enc, records, nil
}

func tiReportOf(files ...[2]string) string {
	var tests []string
	for i, f := range files {
		tests = append(tests, `{"test":"t`+string(rune('a'+i))+`","coverage_key":"key-1","coverage":{"files":{"`+
			f[0]+`":`+f[1]+`}}}`)
	}
	return `{"tests":[` + strings.Join(tests, ",") + `]}`
}

func TestCoverageWriteTIRunner(t *testing.T) {
	enc, records, err := writeTI(t, tiBitmapReportJSON)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if enc.Format != formatParquetBitmap {
		t.Errorf("format = %q, want %q", enc.Format, formatParquetBitmap)
	}
	if !slices.Equal(enc.SkippedKeys, []string{"key-b"}) {
		t.Errorf("skipped keys = %v, want [key-b]", enc.SkippedKeys)
	}
	if enc.DiffByFile != nil {
		t.Errorf("DiffByFile = %v, want nil without a diff base", enc.DiffByFile)
	}
	if len(records) != 2 {
		t.Fatalf("records = %d, want 2", len(records))
	}
	for _, r := range records {
		if r.RepoRef != "owner/repo" || r.UnitKey != "key-a" {
			t.Errorf("record = (%q, %q), want (owner/repo, key-a)", r.RepoRef, r.UnitKey)
		}
	}
}

// --patch must not narrow the rows: the server derives patch totals from the
// per-record bitmap and reuses the full history for skipped keys.
func TestCoverageWriteTIRunner_PatchDoesNotNarrowPayload(t *testing.T) {
	_, want, err := writeTI(t, tiBitmapReportJSON)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}

	enc, got, err := writeTI(t, tiBitmapReportJSON,
		WithPatch(true),
		WithChangedLines(map[string]map[uint32]bool{}),
		WithPathResolver(env.NewTree([]string{"src/calculator.py", "vendor/lib.py"})),
	)
	if err != nil {
		t.Fatalf("Write with patch: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("records with --patch = %d, want %d", len(got), len(want))
	}
	for i := range got {
		if got[i].FilePath != want[i].FilePath ||
			!slices.Equal(got[i].HitLines, want[i].HitLines) ||
			!slices.Equal(got[i].ExecutableLines, want[i].ExecutableLines) {
			t.Errorf("record %d was changed by --patch: %+v vs %+v", i, got[i], want[i])
		}
	}
	if !slices.Equal(enc.SkippedKeys, []string{"key-b"}) {
		t.Errorf("skipped keys = %v, want [key-b]", enc.SkippedKeys)
	}
}

func TestCoverageWriteTIRunner_PatchFailsWithoutDiff(t *testing.T) {
	_, _, err := writeTI(t, tiBitmapReportJSON,
		WithPatch(true),
		WithPathResolver(env.NewTree([]string{"src/calculator.py", "vendor/lib.py"})),
	)
	if err == nil || !strings.Contains(err.Error(), "patch coverage requires a diff base") {
		t.Fatalf("err = %v, want a missing diff base error", err)
	}
}

func TestCoverageWriteTIRunner_PatchAcceptsEmptyChangedLines(t *testing.T) {
	_, _, err := writeTI(t, tiBitmapReportJSON,
		WithPatch(true),
		WithChangedLines(map[string]map[uint32]bool{}),
		WithPathResolver(env.NewTree([]string{"src/calculator.py", "vendor/lib.py"})),
	)
	if err != nil {
		t.Fatalf("Write with --patch and an empty diff: %v", err)
	}
}

func TestCoverageWriteTIRunner_PatchFailsForUnresolvedPath(t *testing.T) {
	_, _, err := writeTI(t, tiBitmapReportJSON,
		WithPatch(true),
		WithChangedLines(map[string]map[uint32]bool{}),
		WithPathResolver(env.NewTree([]string{"different/file.py"})),
	)
	if err == nil || !strings.Contains(err.Error(), "was not found in the repository") {
		t.Fatalf("err = %v, want unresolved repository path", err)
	}
}

// A report with no coverage must still produce a readable stream, since it is
// uploaded like any other.
func TestCoverageWriteTIRunner_Empty(t *testing.T) {
	enc, records, err := writeTI(t, `{"tests":[]}`)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if enc.Format != formatParquetBitmap || enc.SkippedKeys != nil || len(records) != 0 {
		t.Errorf("got format=%q skipped=%v records=%d", enc.Format, enc.SkippedKeys, len(records))
	}
}

// With no rows, the skipped keys still have to reach the server.
func TestCoverageWriteTIRunner_AllSkipped(t *testing.T) {
	enc, _, err := writeTI(t, `{"skipped_coverage_keys":["k1"]}`)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if !slices.Equal(enc.SkippedKeys, []string{"k1"}) {
		t.Errorf("skipped keys = %v, want [k1]", enc.SkippedKeys)
	}
}

// The empty row keeps key-1 out of the skipped keys: the test ran.
func TestCoverageWriteTIRunner_FileWithNoLines(t *testing.T) {
	report := `{"tests":[{"test":"t","coverage_key":"key-1","coverage":{"files":{
		"src/a.py":{"line_numbers":[],"covered_line_numbers":[]}}}}],
		"skipped_coverage_keys":["key-1","key-2"]}`
	enc, records, err := writeTI(t, report)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	assertUnitRecords(t, records, []UnitCoverageRecord{{RepoRef: "owner/repo", UnitKey: "key-1", FilePath: "src/a.py"}})
	if !slices.Equal(enc.SkippedKeys, []string{"key-2"}) {
		t.Errorf("skipped keys = %v, want [key-2]", enc.SkippedKeys)
	}
}

func TestCoverageWriteTIRunner_InvalidJSON(t *testing.T) {
	if _, _, err := writeTI(t, `{"tests":`); err == nil {
		t.Error("want an error on a truncated TI report")
	}
}

// A key that ran never also appears in skipped_keys.
func TestCoverageReconcileSkippedKeys(t *testing.T) {
	got := reconcileSkippedKeys([]string{"key-a"}, []string{"key-c", "key-a", "key-b", "key-c"})
	if want := []string{"key-b", "key-c"}; !slices.Equal(got, want) {
		t.Errorf("skipped = %v, want %v (key-a ran, key-c duplicated)", got, want)
	}
	if got := reconcileSkippedKeys([]string{"key-a"}, []string{"key-a"}); got != nil {
		t.Errorf("skipped = %v, want nil when every key ran", got)
	}
}

func TestCoverageBuildDiffByFile(t *testing.T) {
	diff := &changedLineIndex{lines: map[string]map[uint32]bool{
		"src/a.go":    {9: true, 3: true, 5: false},
		"src/none.go": {1: false},
	}}

	got := buildDiffByFile(diff)
	if len(got) != 1 || !slices.Equal(got["src/a.go"], []uint32{3, 9}) {
		t.Errorf("diffByFile = %v, want only src/a.go: [3 9]", got)
	}
	if got := buildDiffByFile(&changedLineIndex{lines: map[string]map[uint32]bool{"a": {1: false}}}); got != nil {
		t.Errorf("diffByFile = %v, want nil when nothing changed", got)
	}
}

func readUnitCoverageRecords(r io.ReaderAt) ([]UnitCoverageRecord, error) {
	reader := parquet.NewGenericReader[UnitCoverageRecord](r)
	defer func() { _ = reader.Close() }()

	if reader.NumRows() == 0 {
		return nil, nil
	}
	var records []UnitCoverageRecord
	buf := make([]UnitCoverageRecord, 1024)
	for {
		n, err := reader.Read(buf)
		records = append(records, buf[:n]...)
		if errors.Is(err, io.EOF) || (err == nil && n == 0) {
			return records, nil
		}
		if err != nil {
			return nil, fmt.Errorf("failed to read parquet-bitmap records: %w", err)
		}
	}
}

func TestCoverageWriteTIRunner_ReportsPathResolution(t *testing.T) {
	report := tiReportOf([2]string{"src/calc.py", `{"line_numbers":[1],"covered_line_numbers":[1]}`})
	var buf bytes.Buffer
	res, err := Write("owner/repo", format.FormatTIRunner, strings.NewReader(report), &buf,
		WithPathResolver(env.NewTree([]string{"billing/src/calc.py"})))
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	records, err := readUnitCoverageRecords(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(records) != 1 || records[0].FilePath != "billing/src/calc.py" {
		t.Fatalf("records = %+v", records)
	}
	if reflect.DeepEqual(res.Paths, repopath.Resolution{}) {
		t.Error("Result.Paths is empty; the upload log would show no path resolution")
	}
}
