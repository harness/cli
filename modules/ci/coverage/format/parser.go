// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"fmt"
	"io"
	"iter"

	"github.com/harness/cli/v3/modules/ci/coverage/repopath"
)

// Parser reads one report; use a new Parser for each. Parse returns only setup
// errors; a malformed report is reported by Err once the sequence is consumed.
// PathRules says how the report's paths resolve to repository paths.
type Parser interface {
	Parse(reader io.Reader) (iter.Seq[LineRecord], error)
	Err() error
	PathRules() repopath.Rules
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
	case FormatTIRunner:
		p = newTIParser()
	default:
		return nil, fmt.Errorf("unsupported coverage format: %s", format)
	}
	return &inputParser{Parser: p}, nil
}

// inputParser skips a leading BOM like Detect and drains fully consumed reports,
// so read failures after a complete XML or JSON document are still reported.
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
		if !stopped && p.Parser.Err() == nil {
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

func (p *inputParser) SkippedCoverageKeys() []string {
	if reporter, ok := p.Parser.(interface{ SkippedCoverageKeys() []string }); ok {
		return reporter.SkippedCoverageKeys()
	}
	return nil
}
