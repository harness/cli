// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"fmt"
	"io"
	"sort"

	"github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/compress/snappy"

	"github.com/harness/cli/v3/pkg/hlog"
)

func buildDiffByFile(diff *changedLineIndex, exclusions *Exclusions) map[string][]uint32 {
	if diff == nil || len(diff.lines) == 0 {
		return nil
	}

	paths := make([]string, 0, len(diff.lines))
	for path := range diff.lines {
		if exclusions.IsPathExcluded(path) {
			continue
		}
		paths = append(paths, path)
	}
	sort.Strings(paths)

	result := make(map[string][]uint32, len(paths))
	for _, path := range paths {
		fileLines := diff.lines[path]
		lines := make([]uint32, 0, len(fileLines))
		for line, changed := range fileLines {
			if changed {
				lines = append(lines, line)
			}
		}
		if len(lines) == 0 {
			continue
		}
		sort.Slice(lines, func(i, j int) bool { return lines[i] < lines[j] })
		result[path] = lines
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

func skippedCoverageKeys(parser Parser) []string {
	if reporter, ok := parser.(skippedKeyReporter); ok {
		return reporter.SkippedCoverageKeys()
	}
	return nil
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
