// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"io"
	"iter"

	"github.com/harness/cli/v3/modules/ci/coverage/repopath"
)

// Coverage merges reports by unit and repository path. A test's lines take
// the best type; file rows (empty unit) merge whole reports, where any
// disagreement is partial. Files takes the best type across units.
type Coverage struct {
	files map[coverageUnitFile]map[uint32]LineType
}

// FileLines is one unit's lines for one repository file. Unit is empty for
// file rows. Lines is the Coverage's own map; do not modify it.
type FileLines struct {
	Unit  string
	Path  string
	Lines map[uint32]LineType
}

type coverageUnitFile struct {
	unit string
	path string
}

type resolvedFile struct {
	raw  string
	hint repopath.Hint
	path string
	skip bool
	err  error
}

// NewCoverage returns an empty Coverage.
func NewCoverage() *Coverage {
	return &Coverage{files: make(map[coverageUnitFile]map[uint32]LineType)}
}

// ReadReport parses r with parser and merges its lines into c. parseErr is
// the parser's error, checked after every line is read; pathErrs is as for Read.
func (c *Coverage) ReadReport(parser Parser, r io.Reader, paths *repopath.Resolver) (pathErrs []error, parseErr error) {
	lines, err := parser.Parse(r)
	if err != nil {
		return nil, err
	}
	pathErrs = c.Read(lines, paths)
	return pathErrs, parser.Err()
}

// Read merges lines into c. Lines whose path is skipped or unresolvable are
// dropped; each distinct path error is returned once after every line is read,
// so a caller can filter them by type before joining.
func (c *Coverage) Read(lines iter.Seq[LineRecord], paths *repopath.Resolver) []error {
	var pathErrs []error
	seenPathErrs := make(map[string]struct{})
	// Parsers emit a file's lines together, so reuse the last resolution. This
	// skips building Select's cache key for every line.
	var last resolvedFile
	for line := range lines {
		if !last.isFor(line) {
			last = resolveFile(line, paths)
			if last.err != nil {
				pathErrs = repopath.AppendError(pathErrs, seenPathErrs, last.err)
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
	return pathErrs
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

// All yields every unit's files, including files with no lines, in no set order.
func (c *Coverage) All() iter.Seq[FileLines] {
	return func(yield func(FileLines) bool) {
		for id, lines := range c.files {
			if !yield(FileLines{Unit: id.unit, Path: id.path, Lines: lines}) {
				return
			}
		}
	}
}

// Len returns the number of rows All yields: one per (unit, file), so a TI
// report can count a file once per unit.
func (c *Coverage) Len() int {
	return len(c.files)
}

func (c *Coverage) file(id coverageUnitFile) map[uint32]LineType {
	lineCoverage, ok := c.files[id]
	if !ok {
		lineCoverage = make(map[uint32]LineType)
		c.files[id] = lineCoverage
	}
	return lineCoverage
}

func resolveFile(line LineRecord, paths *repopath.Resolver) resolvedFile {
	file := resolvedFile{raw: line.FilePath, hint: line.PathHint}
	choice, err := paths.Select(line.FilePath, line.PathHint)
	if err != nil {
		file.err = err
		return file
	}
	file.path = choice.Path
	file.skip = choice.Skip
	return file
}

// The zero resolvedFile matches no line.
func (f resolvedFile) isFor(line LineRecord) bool {
	return f.raw != "" && f.raw == line.FilePath && f.hint.IsEqual(line.PathHint)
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
