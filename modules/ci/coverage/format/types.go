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

// LineRecord is one row of per-line coverage emitted by a Parser.
// It is also the schema of the parquet wire format sent to the coverage service.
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

	// FormatTIRunner identifies TI Runner per-test coverage reports. It is a
	// file-discovery label only; NewParser does not yet support it.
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

// inputParser reads input the way Detect does: it drops a leading UTF-8 BOM,
// and it reports a read error even when the decoder already had a complete
// document and never saw the error.
type inputParser struct {
	Parser
	src *readErrRecorder
}

func (p *inputParser) Parse(reader io.Reader) (iter.Seq[LineRecord], error) {
	p.src = &readErrRecorder{r: reader}
	return p.Parser.Parse(skipBOM(p.src))
}

func (p *inputParser) Err() error {
	if p.src != nil && p.src.err != nil {
		return fmt.Errorf("reading coverage report: %w", p.src.err)
	}
	return p.Parser.Err()
}
