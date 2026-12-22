// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
)

func TestCoverageMergeLineType(t *testing.T) {
	tests := []struct {
		left, right LineType
		want        LineType
	}{
		{LineCovered, LineCovered, LineCovered},
		{LineUncovered, LineUncovered, LineUncovered},
		{LineCovered, LineUncovered, LinePartial},
		{LineUncovered, LineCovered, LinePartial},
		{LinePartial, LineCovered, LinePartial},
		{LineCovered, LinePartial, LinePartial},
	}
	for _, tt := range tests {
		if got := mergeLineType(tt.left, tt.right); got != tt.want {
			t.Errorf("mergeLineType(%v, %v) = %v, want %v", tt.left, tt.right, got, tt.want)
		}
	}
}

// writeLines encodes a line-coverage report and decodes the bitmap rows.
func writeLines(t *testing.T, format, report string, opts ...WriteOption) (EncodeResult, []UnitCoverageRecord) {
	t.Helper()
	var buf bytes.Buffer
	enc, err := Write("repo-ref", format, strings.NewReader(report), &buf, opts...)
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	records, err := readUnitCoverageRecords(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("output is not a valid parquet-bitmap stream: %v", err)
	}
	return enc, records
}

// assertUnitRecords compares rows field by field, so a nil list equals an empty one.
func assertUnitRecords(t *testing.T, got, want []UnitCoverageRecord) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d records %+v, want %d %+v", len(got), got, len(want), want)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.RepoRef != w.RepoRef || g.UnitKey != w.UnitKey || g.FilePath != w.FilePath ||
			!slices.Equal(g.HitLines, w.HitLines) || !slices.Equal(g.PartialLines, w.PartialLines) ||
			!slices.Equal(g.ExecutableLines, w.ExecutableLines) {
			t.Errorf("record %d = %+v, want %+v", i, g, w)
		}
	}
}

const goTwoLineReport = `mode: set
example.com/pkg/file.go:3.1,3.10 1 1
example.com/pkg/file.go:4.1,4.10 1 0
`

func TestCoverageWriteLineBitmap_RoundTrip(t *testing.T) {
	result, records := writeLines(t, FormatGo, goTwoLineReport)
	if result.Format != formatParquetBitmap {
		t.Fatalf("result.Format = %q, want %q", result.Format, formatParquetBitmap)
	}
	if result.SkippedKeys != nil || result.DiffByFile != nil {
		t.Errorf("SkippedKeys = %v, DiffByFile = %v, want both nil", result.SkippedKeys, result.DiffByFile)
	}
	assertUnitRecords(t, records, []UnitCoverageRecord{{
		RepoRef:         "repo-ref",
		FilePath:        "example.com/pkg/file.go",
		HitLines:        []uint32{3},
		ExecutableLines: []uint32{3, 4},
	}})
}

func TestCoverageUnitRecords(t *testing.T) {
	tests := []struct {
		name  string
		lines []LineRecord
		want  []UnitCoverageRecord
	}{
		{
			name: "covered is hit, partial is partial, every line is executable",
			lines: []LineRecord{
				{FilePath: "a.go", LineNumber: 3, LineType: LineUncovered},
				{FilePath: "a.go", LineNumber: 1, LineType: LineCovered},
				{FilePath: "a.go", LineNumber: 2, LineType: LinePartial},
			},
			want: []UnitCoverageRecord{{
				RepoRef: "r", FilePath: "a.go",
				HitLines: []uint32{1}, PartialLines: []uint32{2}, ExecutableLines: []uint32{1, 2, 3},
			}},
		},
		{
			name: "one row per file, sorted by path",
			lines: []LineRecord{
				{FilePath: "z.go", LineNumber: 1, LineType: LineCovered},
				{FilePath: "a.go", LineNumber: 1, LineType: LineUncovered},
			},
			want: []UnitCoverageRecord{
				{RepoRef: "r", FilePath: "a.go", ExecutableLines: []uint32{1}},
				{RepoRef: "r", FilePath: "z.go", HitLines: []uint32{1}, ExecutableLines: []uint32{1}},
			},
		},
		{name: "no lines", lines: nil, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			coverage := NewCoverage()
			paths := NewRepositoryPathResolver(RepositoryPathOptions{})
			if err := coverage.Read(slices.Values(tt.lines), paths, NewExclusions(nil)); err != nil {
				t.Fatalf("Read() error = %v", err)
			}
			assertUnitRecords(t, coverage.unitRecords("r"), tt.want)
		})
	}
}

func TestCoverageWriteLineBitmap_MergesRepeatedLines(t *testing.T) {
	// Two LCOV sections for one file disagree on line 3.
	report := "SF:example.com/pkg/file.go\nDA:3,1\nend_of_record\n" +
		"SF:example.com/pkg/file.go\nDA:3,0\nend_of_record\n"
	_, records := writeLines(t, FormatLCOV, report)
	assertUnitRecords(t, records, []UnitCoverageRecord{{
		RepoRef:         "repo-ref",
		FilePath:        "example.com/pkg/file.go",
		PartialLines:    []uint32{3},
		ExecutableLines: []uint32{3},
	}})
}

func TestCoverageWriteLineBitmap_PatchWithoutDiffBaseFails(t *testing.T) {
	var buf bytes.Buffer
	_, err := Write("repo-ref", FormatGo, strings.NewReader(goTwoLineReport), &buf, WithPatch(true))
	if err == nil || !strings.Contains(err.Error(), "patch coverage requires a diff base") {
		t.Fatalf("Write() error = %v, want: patch coverage requires a diff base", err)
	}
}

func TestCoverageWriteLineBitmap_PatchKeepsFullRows(t *testing.T) {
	changed := map[string]map[uint32]bool{"example.com/pkg/file.go": {4: true}}
	result, records := writeLines(t, FormatGo, goTwoLineReport,
		WithPatch(true),
		WithChangedLines(changed),
		WithPathResolver(env.NewTree([]string{"example.com/pkg/file.go"})),
	)
	assertUnitRecords(t, records, []UnitCoverageRecord{{
		RepoRef:         "repo-ref",
		FilePath:        "example.com/pkg/file.go",
		HitLines:        []uint32{3},
		ExecutableLines: []uint32{3, 4},
	}})
	want := map[string][]uint32{"example.com/pkg/file.go": {4}}
	if !reflect.DeepEqual(result.DiffByFile, want) {
		t.Errorf("DiffByFile = %v, want %v", result.DiffByFile, want)
	}
}

func TestCoverageWriteLineBitmap_PatchFailsForUnresolvedPath(t *testing.T) {
	var buf bytes.Buffer
	_, err := Write("repo-ref", FormatGo, strings.NewReader(goTwoLineReport), &buf,
		WithPatch(true),
		WithChangedLines(map[string]map[uint32]bool{}),
		WithPathResolver(env.NewTree([]string{"different/file.go"})),
	)
	if err == nil || !strings.Contains(err.Error(), "was not found in the repository") {
		t.Fatalf("Write() error = %v, want unresolved repository path", err)
	}
}

func TestCoverageWrite_UnsupportedFormatErrors(t *testing.T) {
	var buf bytes.Buffer
	if _, err := Write("repo-ref", "bogus-format", strings.NewReader(""), &buf); err == nil {
		t.Fatal("Write() error = nil, want error for an unsupported format")
	}
}

func TestCoverageWrite_WithExcludeDropsMatchingFile(t *testing.T) {
	report := `mode: set
pkg/kept.go:1.1,1.10 1 1
pkg/excluded.go:1.1,1.10 1 1
`
	changed := map[string]map[uint32]bool{"pkg/kept.go": {1: true}, "pkg/excluded.go": {1: true}}
	result, records := writeLines(t, FormatGo, report,
		WithExclude([]string{"pkg/excluded.go"}), WithChangedLines(changed))
	assertUnitRecords(t, records, []UnitCoverageRecord{{
		RepoRef:         "repo-ref",
		FilePath:        "pkg/kept.go",
		HitLines:        []uint32{1},
		ExecutableLines: []uint32{1},
	}})
	want := map[string][]uint32{"pkg/kept.go": {1}}
	if !reflect.DeepEqual(result.DiffByFile, want) {
		t.Errorf("DiffByFile = %v, want %v (the excluded file must be dropped)", result.DiffByFile, want)
	}
}

func TestCoverageWrite_WithChangedLines(t *testing.T) {
	changed := map[string]map[uint32]bool{"example.com/pkg/file.go": {4: true}}
	tests := []struct {
		name string
		opts []WriteOption
		want map[string][]uint32
	}{
		{
			name: "reports the given lines",
			opts: []WriteOption{WithChangedLines(changed)},
			want: map[string][]uint32{"example.com/pkg/file.go": {4}},
		},
		{
			name: "empty map reports no lines",
			opts: []WriteOption{WithChangedLines(map[string]map[uint32]bool{})},
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, _ := writeLines(t, FormatGo, goTwoLineReport, tt.opts...)
			if !reflect.DeepEqual(result.DiffByFile, tt.want) {
				t.Errorf("DiffByFile = %v, want %v", result.DiffByFile, tt.want)
			}
		})
	}
}

func largeTIReport(tb testing.TB, tests, files, lines int) []byte {
	tb.Helper()
	type file struct {
		LineNumbers        []uint32 `json:"line_numbers"`
		CoveredLineNumbers []uint32 `json:"covered_line_numbers"`
	}
	type test struct {
		Test        string `json:"test"`
		CoverageKey string `json:"coverage_key"`
		Coverage    struct {
			Files map[string]file `json:"files"`
		} `json:"coverage"`
	}
	report := struct {
		Tests []test `json:"tests"`
	}{}
	for t := range tests {
		entry := test{Test: fmt.Sprintf("pkg/test_%d.py::test", t), CoverageKey: fmt.Sprintf("key-%d", t)}
		entry.Coverage.Files = make(map[string]file, files)
		for f := range files {
			var cov file
			for l := range lines {
				line := uint32(l + 1)
				cov.LineNumbers = append(cov.LineNumbers, line)
				if (l+t+f)%5 < 2 {
					cov.CoveredLineNumbers = append(cov.CoveredLineNumbers, line)
				}
			}
			entry.Coverage.Files[fmt.Sprintf("src/mod_%d/file_%d.py", (t+f)%40, f)] = cov
		}
		report.Tests = append(report.Tests, entry)
	}
	data, err := json.Marshal(report)
	if err != nil {
		tb.Fatal(err)
	}
	return data
}

func BenchmarkWriteTIReport(b *testing.B) {
	report := largeTIReport(b, 2000, 30, 60)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := Write("owner/repo", FormatTIRunner, bytes.NewReader(report), io.Discard); err != nil {
			b.Fatal(err)
		}
	}
}
