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

// LineRecord is one row of per-line coverage emitted by a Parser. Its parquet
// tags are the old line upload schema, which Write no longer emits. Write does
// not set Diff; the changed lines go to the server as EncodeResult.DiffByFile.
type LineRecord struct {
	RepoRef    string   `parquet:"repo_ref,dict"`
	FilePath   string   `parquet:"file_path,dict"`
	LineNumber uint32   `parquet:"line_number"`
	LineType   LineType `parquet:"line_type,rle"`
	Diff       bool     `parquet:"diff"`
	// PathCandidates are exact repository paths the parser can infer (e.g. a
	// JaCoCo module plus source root). Not every parser populates this.
	PathCandidates []string `parquet:"-"`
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

// Parser decodes one coverage report dialect into lineRecords.
type Parser interface {
	Parse(reader io.Reader) (iter.Seq[LineRecord], error)
	Err() error
}

const (
	FormatGo        = "go"
	FormatLCOV      = "lcov"
	FormatJacoco    = "jacoco"
	FormatClover    = "clover"
	FormatCobertura = "cobertura"
	FormatCoveralls = "coveralls"

	// FormatTIRunner identifies TI Runner per-test coverage reports. Write
	// encodes them as parquet-bitmap; NewParser has no line parser for it.
	FormatTIRunner = "ti-runner"
)

// NewParser returns the Parser for format, one of the
// format* constants.
func NewParser(format string) (Parser, error) {
	var p Parser
	switch format {
	case FormatGo:
		p = newGotxtParser()
	case FormatLCOV:
		p = newLcovParser()
	case FormatJacoco:
		p = newJacocoParser()
	case FormatClover:
		p = newCloverParser()
	case FormatCobertura:
		p = newCoberturaParser()
	case FormatCoveralls:
		p = newCoverallsParser()
	default:
		return nil, fmt.Errorf("unsupported coverage format: %s", format)
	}
	return &inputParser{Parser: p}, nil
}

// inputParser drops a leading UTF-8 BOM the way Detect does, and, like
// Codecov reading the whole report before parsing it, reads the input to
// the end so a read error after a complete XML or JSON document still fails.
type inputParser struct {
	Parser
	src *readErrRecorder
}

func (p *inputParser) Parse(reader io.Reader) (iter.Seq[LineRecord], error) {
	p.src = &readErrRecorder{r: reader}
	seq, err := p.Parser.Parse(skipBOM(p.src))
	if err != nil {
		if p.src.err != nil {
			return nil, fmt.Errorf("reading coverage report: %w", p.src.err)
		}
		return nil, err
	}
	return func(yield func(LineRecord) bool) {
		stopped := false
		seq(func(record LineRecord) bool {
			stopped = !yield(record)
			return !stopped
		})
		if !stopped {
			_, _ = io.Copy(io.Discard, p.src)
		}
	}, nil
}

func (p *inputParser) Err() error {
	if p.src != nil && p.src.err != nil {
		return fmt.Errorf("reading coverage report: %w", p.src.err)
	}
	return p.Parser.Err()
}
