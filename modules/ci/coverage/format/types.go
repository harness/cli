// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"fmt"
	"io"
	"iter"
)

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
	// PathCandidates are exact repository paths the parser can infer (e.g. a
	// JaCoCo module plus source root). Not every parser populates this.
	PathCandidates []string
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

// Parser reads one report; use a new Parser for each. Parse returns only setup
// errors; a malformed report is reported by Err once the sequence is consumed.
type Parser interface {
	Parse(reader io.Reader) (iter.Seq[LineRecord], error)
	Err() error
}

// skippedKeyReporter is implemented by parsers whose report lists coverage keys
// it skipped; SkippedCoverageKeys is valid once Parse returns.
type skippedKeyReporter interface {
	SkippedCoverageKeys() []string
}

const (
	FormatGo        = "go"
	FormatLCOV      = "lcov"
	FormatJacoco    = "jacoco"
	FormatClover    = "clover"
	FormatCobertura = "cobertura"
	FormatCoveralls = "coveralls"

	FormatTIRunner = "ti-runner"
)

// NewParser returns the Parser for format, one of the
// format* constants.
func NewParser(format string) (Parser, error) {
	switch format {
	case FormatGo:
		return newGotxtParser(), nil
	case FormatLCOV:
		return newLcovParser(), nil
	case FormatJacoco:
		return newJacocoParser(), nil
	case FormatClover:
		return newCloverParser(), nil
	case FormatCobertura:
		return newCoberturaParser(), nil
	case FormatCoveralls:
		return newCoverallsParser(), nil
	case FormatTIRunner:
		return newTIParser(), nil
	default:
		return nil, fmt.Errorf("unsupported coverage format: %s", format)
	}
}
