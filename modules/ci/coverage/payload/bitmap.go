// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package payload

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"

	"github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/compress/snappy"

	"github.com/harness/cli/v3/modules/ci/coverage/format"
	"github.com/harness/cli/v3/pkg/hlog"
)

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

// skippedKeyReporter is implemented by parsers whose report lists coverage keys
// it skipped; SkippedCoverageKeys is valid once Parse returns.
type skippedKeyReporter interface {
	SkippedCoverageKeys() []string
}

// unitRecords gives a file with no lines a row too. ExecutableLines holds every
// line, so HitLines and PartialLines are subsets of it, as the server expects.
func unitRecords(coverage *format.Coverage, repoRef string) []UnitCoverageRecord {
	records := make([]UnitCoverageRecord, 0, coverage.Len())
	for file := range coverage.All() {
		record := UnitCoverageRecord{RepoRef: repoRef, UnitKey: file.Unit, FilePath: file.Path}
		if len(file.Lines) > 0 {
			record.ExecutableLines = slices.Sorted(maps.Keys(file.Lines))
		}
		for _, line := range record.ExecutableLines {
			switch file.Lines[line] {
			case format.LineCovered:
				record.HitLines = append(record.HitLines, line)
			case format.LinePartial:
				record.PartialLines = append(record.PartialLines, line)
			}
		}
		records = append(records, record)
	}
	// Sorted so a given report always produces byte-identical parquet.
	slices.SortFunc(records, func(a, b UnitCoverageRecord) int {
		return cmp.Or(cmp.Compare(a.UnitKey, b.UnitKey), cmp.Compare(a.FilePath, b.FilePath))
	})
	return records
}

// writeUnitCoverageRecords writes zero records as a schema-only file, which
// an all-skipped upload still needs.
func writeUnitCoverageRecords(w io.Writer, records []UnitCoverageRecord) error {
	pw := parquet.NewGenericWriter[UnitCoverageRecord](w, parquet.Compression(&snappy.Codec{}))
	if len(records) > 0 {
		if _, err := pw.Write(records); err != nil {
			_ = pw.Close()
			return fmt.Errorf("failed to write parquet-bitmap records: %w", err)
		}
	}
	if err := pw.Close(); err != nil {
		return fmt.Errorf("failed to close parquet-bitmap writer: %w", err)
	}
	return nil
}

// reconcileSkippedKeys dedupes and sorts skipped keys and drops any that also
// ran, so no key lands in both the parquet and the skipped list.
func reconcileSkippedKeys(ranKeys []string, skippedKeys []string) []string {
	if len(skippedKeys) == 0 {
		return nil
	}

	ran := make(map[string]struct{}, len(ranKeys))
	for _, key := range ranKeys {
		ran[key] = struct{}{}
	}

	seen := make(map[string]struct{}, len(skippedKeys))
	reconciled := make([]string, 0, len(skippedKeys))
	for _, key := range skippedKeys {
		if _, isRan := ran[key]; isRan {
			hlog.Debug("dropping skipped key that also ran in this report", "key", key)
			continue
		}
		if _, isDuplicate := seen[key]; isDuplicate {
			continue
		}
		seen[key] = struct{}{}
		reconciled = append(reconciled, key)
	}

	if len(reconciled) == 0 {
		return nil
	}
	sort.Strings(reconciled)
	return reconciled
}

func distinctUnitKeys(records []UnitCoverageRecord) []string {
	seen := make(map[string]struct{}, len(records))
	keys := make([]string, 0, len(records))
	for _, record := range records {
		if _, ok := seen[record.UnitKey]; ok {
			continue
		}
		seen[record.UnitKey] = struct{}{}
		keys = append(keys, record.UnitKey)
	}
	return keys
}

func skippedCoverageKeys(parser format.Parser) []string {
	if reporter, ok := parser.(skippedKeyReporter); ok {
		return reporter.SkippedCoverageKeys()
	}
	return nil
}
