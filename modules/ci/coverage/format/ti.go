// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"slices"

	"github.com/harness/cli/v3/modules/ci/coverage/repopath"
)

var errMissingCoverageKey = errors.New("test entry has no coverage_key")

type tiReport struct {
	Tests               []tiTest `json:"tests"`
	SkippedCoverageKeys []string `json:"skipped_coverage_keys"`
}

type tiTest struct {
	TestPath string
	Key      string
	Files    map[string]tiFileCoverage
}

type tiFileCoverage struct {
	// LineNumbers is every executable line, not just the covered ones.
	LineNumbers        []uint32 `json:"line_numbers"`
	CoveredLineNumbers []uint32 `json:"covered_line_numbers"`
}

type tiRawTest struct {
	Test        string `json:"test"`
	CoverageKey string `json:"coverage_key"`
	Coverage    struct {
		Files map[string]tiFileCoverage `json:"files"`
	} `json:"coverage"`
}

func (t *tiTest) UnmarshalJSON(data []byte) error {
	var raw tiRawTest
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw.CoverageKey == "" {
		return fmt.Errorf("%w: test %q", errMissingCoverageKey, raw.Test)
	}
	t.TestPath = raw.Test
	t.Key = raw.CoverageKey
	t.Files = raw.Coverage.Files
	return nil
}

type tiParser struct {
	skippedKeys []string
	err         error
}

func newTIParser() *tiParser {
	return &tiParser{}
}

func (p *tiParser) Err() error { return p.err }

func (p *tiParser) SkippedCoverageKeys() []string { return p.skippedKeys }

// PathRules accepts a basename match: TI agents report bare file names.
func (p *tiParser) PathRules() repopath.Rules { return repopath.Rules{AllowBasenameMatch: true} }

func (p *tiParser) Parse(reader io.Reader) (iter.Seq[LineRecord], error) {
	p.err, p.skippedKeys = nil, nil
	var report tiReport
	if err := json.NewDecoder(reader).Decode(&report); err != nil {
		p.err = fmt.Errorf("failed to decode TI coverage report: %w", err)
		return func(func(LineRecord) bool) {}, nil
	}
	p.skippedKeys = report.SkippedCoverageKeys

	return func(yield func(LineRecord) bool) {
		for _, test := range report.Tests {
			if !yieldTITest(test, yield) {
				return
			}
		}
	}, nil
}

// Files go in path order so path errors are reported in a stable order.
func yieldTITest(test tiTest, yield func(LineRecord) bool) bool {
	for _, path := range slices.Sorted(maps.Keys(test.Files)) {
		if !yieldTIFile(test.Key, path, test.Files[path], yield) {
			return false
		}
	}
	return true
}

// A covered line is executable even when line_numbers omits it. A file with
// no lines yields a FileOnly record, so the test still counts as ran.
func yieldTIFile(key, path string, coverage tiFileCoverage, yield func(LineRecord) bool) bool {
	if len(coverage.LineNumbers) == 0 && len(coverage.CoveredLineNumbers) == 0 {
		return yield(LineRecord{UnitKey: key, FilePath: path, FileOnly: true})
	}
	covered := make(map[uint32]bool, len(coverage.CoveredLineNumbers))
	for _, line := range coverage.CoveredLineNumbers {
		covered[line] = true
	}
	record := LineRecord{UnitKey: key, FilePath: path, LineType: LineUncovered}
	for _, line := range coverage.LineNumbers {
		if covered[line] {
			continue
		}
		record.LineNumber = line
		if !yield(record) {
			return false
		}
	}
	record.LineType = LineCovered
	for _, line := range coverage.CoveredLineNumbers {
		record.LineNumber = line
		if !yield(record) {
			return false
		}
	}
	return true
}
