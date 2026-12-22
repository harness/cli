// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"cmp"
	"io"
	"iter"
	"maps"
	"slices"
)

// Coverage merges reports by unit and repository path. A test's lines take
// the best type; file rows (empty unit) merge whole reports, where any
// disagreement is partial. Files takes the best type across units.
type Coverage struct {
	files map[coverageUnitFile]map[uint32]LineType
}

type coverageUnitFile struct {
	unit string
	path string
}

type resolvedFile struct {
	raw        string
	candidates []string
	path       string
	skip       bool
	err        error
}

// NewCoverage returns an empty Coverage.
func NewCoverage() *Coverage {
	return &Coverage{files: make(map[coverageUnitFile]map[uint32]LineType)}
}

// ReadReport parses r with parser and merges its lines into c. parseErr is
// the parser's error, checked after every line is read; pathErr is as for Read.
func (c *Coverage) ReadReport(
	parser Parser,
	r io.Reader,
	paths *RepositoryPathResolver,
	exclusions *Exclusions,
) (parseErr, pathErr error) {
	lines, err := parser.Parse(r)
	if err != nil {
		return err, nil
	}
	pathErr = c.Read(lines, paths, exclusions)
	return parser.Err(), pathErr
}

// Read merges lines into c. Lines whose path is skipped, excluded or
// unresolvable are dropped; path errors are joined and returned after every
// line is read.
func (c *Coverage) Read(lines iter.Seq[LineRecord], paths *RepositoryPathResolver, exclusions *Exclusions) error {
	var pathErrs []error
	seenPathErrs := make(map[string]struct{})
	// Parsers emit a file's lines together, so reuse the last resolution. This
	// skips building Select's cache key for every line.
	var last resolvedFile
	for line := range lines {
		if !last.isFor(line) {
			last = resolveFile(line, paths, exclusions)
			if last.err != nil {
				pathErrs = AppendPathError(pathErrs, seenPathErrs, line.FilePath, last.err)
			}
		}
		if last.isDropped() {
			continue
		}
		lineCoverage := c.file(coverageUnitFile{unit: line.UnitKey, path: last.path})
		if !line.FileOnly {
			addLine(lineCoverage, line.UnitKey, line.LineNumber, line.LineType)
		}
	}
	return JoinPathErrors(pathErrs)
}

// Files leaves out files with no lines.
func (c *Coverage) Files() map[string]map[uint32]LineType {
	files := make(map[string]map[uint32]LineType)
	for id, lineCoverage := range c.files {
		if len(lineCoverage) == 0 {
			continue
		}
		merged, ok := files[id.path]
		if !ok {
			merged = make(map[uint32]LineType, len(lineCoverage))
			files[id.path] = merged
		}
		for line, lineType := range lineCoverage {
			if prev, seen := merged[line]; !seen || lineType > prev {
				merged[line] = lineType
			}
		}
	}
	return files
}

func (c *Coverage) file(id coverageUnitFile) map[uint32]LineType {
	lineCoverage, ok := c.files[id]
	if !ok {
		lineCoverage = make(map[uint32]LineType)
		c.files[id] = lineCoverage
	}
	return lineCoverage
}

// unitRecords gives a file with no lines a row too. ExecutableLines holds every
// line, so HitLines and PartialLines are subsets of it, as the server expects.
func (c *Coverage) unitRecords(repoRef string) []UnitCoverageRecord {
	records := make([]UnitCoverageRecord, 0, len(c.files))
	for id, lineCoverage := range c.files {
		record := UnitCoverageRecord{RepoRef: repoRef, UnitKey: id.unit, FilePath: id.path}
		if len(lineCoverage) > 0 {
			record.ExecutableLines = slices.Sorted(maps.Keys(lineCoverage))
		}
		for _, line := range record.ExecutableLines {
			switch lineCoverage[line] {
			case LineCovered:
				record.HitLines = append(record.HitLines, line)
			case LinePartial:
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

func resolveFile(line LineRecord, paths *RepositoryPathResolver, exclusions *Exclusions) resolvedFile {
	file := resolvedFile{raw: line.FilePath, candidates: line.PathCandidates}
	choice, err := paths.Select(line.FilePath, line.PathCandidates...)
	switch {
	case err != nil && exclusions.IsAmbiguityExcluded(err):
		file.skip = true
	case err != nil:
		file.err = err
	default:
		file.path = choice.Path
		file.skip = choice.Skip || exclusions.IsPathExcluded(choice.Path)
	}
	return file
}

// The zero resolvedFile matches no line.
func (f resolvedFile) isFor(line LineRecord) bool {
	return f.raw != "" && f.raw == line.FilePath && slices.Equal(f.candidates, line.PathCandidates)
}

func (f resolvedFile) isDropped() bool {
	return f.skip || f.err != nil
}

func addLine(lineCoverage map[uint32]LineType, unit string, line uint32, lineType LineType) {
	prev, ok := lineCoverage[line]
	switch {
	case !ok:
		lineCoverage[line] = lineType
	case unit != "":
		lineCoverage[line] = max(prev, lineType)
	default:
		lineCoverage[line] = mergeLineType(prev, lineType)
	}
}

// Any disagreement, including covered plus uncovered, is partial.
func mergeLineType(left, right LineType) LineType {
	if left == LinePartial || right == LinePartial || left != right {
		return LinePartial
	}
	return left
}
