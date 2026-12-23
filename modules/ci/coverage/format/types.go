// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import "strconv"

// LineType orders uncovered < partial < covered so merging two
// records for the same line can take the max.
type LineType uint32

const (
	LineUncovered LineType = iota
	LinePartial
	LineCovered
)

// LineRecord is one line of coverage emitted by a Parser.
type LineRecord struct {
	// UnitKey is the TI test's coverage key, empty for other formats. An empty
	// key selects the file-row merge, so a per-test parser must reject one.
	UnitKey    string
	FilePath   string
	LineNumber uint32
	LineType   LineType
	// FileOnly marks a listed file with no lines; it still gets an empty row.
	FileOnly bool
	// PathHint is what the parser knows about the file's repository path.
	// Not every parser sets it.
	PathHint PathHint
}

// parseLineNumber reads a 1-based line number. ok is false when s is not a
// number, is 0, or does not fit in uint32.
func parseLineNumber(s string) (n uint32, ok bool) {
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil || v == 0 {
		return 0, false
	}
	return uint32(v), true
}

// UnitCoverageRecord is one row of coverage for one source file: per test
// for TI runner reports, with the test's coverage key as UnitKey, and per file
// with an empty UnitKey for every other format. It is the schema of the
// parquet-bitmap wire format and must match the coverage service.
type UnitCoverageRecord struct {
	RepoRef         string   `parquet:"repo_ref,dict"`
	UnitKey         string   `parquet:"unit_key,dict"`
	FilePath        string   `parquet:"file_path,dict"`
	HitLines        []uint32 `parquet:"hit_lines,list"`
	PartialLines    []uint32 `parquet:"partial_lines,list"`
	ExecutableLines []uint32 `parquet:"executable_lines,list"`
}
