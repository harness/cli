// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"fmt"
	"io"
	"iter"
)

// Parser reads one report; use a new Parser for each. Parse returns only setup
// errors; a malformed report is reported by Err once the sequence is consumed.
// PathRules says how the report's paths resolve to repository paths.
type Parser interface {
	Parse(reader io.Reader) (iter.Seq[LineRecord], error)
	Err() error
	PathRules() PathRules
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
