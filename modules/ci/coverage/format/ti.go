// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
	"github.com/harness/cli/v3/pkg/hlog"
)

var errMissingCoverageKey = errors.New("test entry has no coverage_key")

type tiResult struct {
	Records             []UnitCoverageRecord
	SkippedCoverageKeys []string
}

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

// parseTIReport folds a TI Runner report into one record per (coverage key,
// source file). resolver may be nil, in which case report paths are kept.
func parseTIReport(repoRef string, r io.Reader, resolver *env.Tree) (tiResult, error) {
	var rep tiReport
	if err := json.NewDecoder(r).Decode(&rep); err != nil {
		return tiResult{}, fmt.Errorf("failed to decode TI coverage report: %w", err)
	}
	return tiResult{
		Records:             aggregateTITests(repoRef, rep.Tests, resolver),
		SkippedCoverageKeys: rep.SkippedCoverageKeys,
	}, nil
}

type tiUnitFile struct {
	key  string
	file string
}

type tiUnitFileLines struct {
	hit        map[uint32]struct{}
	executable map[uint32]struct{}
}

func addTILines(dst map[uint32]struct{}, lines []uint32) {
	for _, line := range lines {
		dst[line] = struct{}{}
	}
}

func sortedTILines(set map[uint32]struct{}) []uint32 {
	if len(set) == 0 {
		return nil
	}
	out := make([]uint32, 0, len(set))
	for line := range set {
		out = append(out, line)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// tiPathCanonicalizer maps report paths onto repository-relative paths before
// aggregation, so two spellings of one file merge into a single record.
type tiPathCanonicalizer struct {
	resolver   *env.Tree
	cache      map[string]string
	resolved   int
	unresolved int
}

func newTIPathCanonicalizer(resolver *env.Tree) *tiPathCanonicalizer {
	return &tiPathCanonicalizer{resolver: resolver, cache: make(map[string]string)}
}

// canonical returns filePath unchanged when it cannot be placed: an approximate
// path still carries its coverage, whereas dropping it would understate it.
func (c *tiPathCanonicalizer) canonical(filePath string) string {
	if !c.resolver.Available() {
		return filePath
	}
	if cached, ok := c.cache[filePath]; ok {
		return cached
	}

	result := c.resolver.ResolveExact(filePath)
	if result == "" {
		result = c.resolver.Resolve(filePath)
	}
	if result == "" {
		result = filePath
		c.unresolved++
		hlog.Debug("ti path unresolved, keeping report path", "path", filePath)
	} else {
		c.resolved++
	}

	c.cache[filePath] = result
	return result
}

func (c *tiPathCanonicalizer) logSummary() {
	if !c.resolver.Available() || c.resolved+c.unresolved == 0 {
		return
	}
	if c.unresolved > 0 {
		hlog.Warn("ti path resolution has unresolved paths; run with debug logging to list them",
			"resolved", c.resolved, "unresolved", c.unresolved)
		return
	}
	hlog.Debug("ti path resolution", "resolved", c.resolved, "unresolved", 0)
}

// aggregateTITests fills only HitLines and ExecutableLines; TI does not send
// partial coverage. A covered line is always executable.
func aggregateTITests(repoRef string, tests []tiTest, resolver *env.Tree) []UnitCoverageRecord {
	merged := make(map[tiUnitFile]*tiUnitFileLines)
	paths := newTIPathCanonicalizer(resolver)
	for _, t := range tests {
		for filePath, coverage := range t.Files {
			id := tiUnitFile{key: t.Key, file: paths.canonical(filePath)}
			lines, ok := merged[id]
			if !ok {
				lines = &tiUnitFileLines{
					hit:        make(map[uint32]struct{}),
					executable: make(map[uint32]struct{}),
				}
				merged[id] = lines
			}
			addTILines(lines.hit, coverage.CoveredLineNumbers)
			addTILines(lines.executable, coverage.LineNumbers)
			addTILines(lines.executable, coverage.CoveredLineNumbers)
		}
	}

	paths.logSummary()

	ids := make([]tiUnitFile, 0, len(merged))
	for id := range merged {
		ids = append(ids, id)
	}
	// Sorted so a given report always produces byte-identical parquet.
	sort.Slice(ids, func(i, j int) bool {
		if ids[i].key != ids[j].key {
			return ids[i].key < ids[j].key
		}
		return ids[i].file < ids[j].file
	})

	records := make([]UnitCoverageRecord, 0, len(ids))
	for _, id := range ids {
		lines := merged[id]
		records = append(records, UnitCoverageRecord{
			RepoRef:         repoRef,
			UnitKey:         id.key,
			FilePath:        id.file,
			HitLines:        sortedTILines(lines.hit),
			ExecutableLines: sortedTILines(lines.executable),
		})
	}
	return records
}
