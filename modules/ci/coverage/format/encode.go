// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"fmt"
	"io"
	"iter"
	"slices"
	"strings"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
	"github.com/harness/cli/v3/pkg/hlog"
)

// Sent verbatim in the presign request, so it must match the coverage
// server's types.CoverageFormat value.
const formatParquetBitmap = "parquet-bitmap"

// EncodeResult describes what Write produced for the server
// (mirrors format.IndexResult).
type EncodeResult struct {
	Format      string
	SkippedKeys []string
	DiffByFile  map[string][]uint32
	// Paths is this report's path-resolution summary. Callers log it with the report file.
	Paths PathResolution
}

// parquetBitmapEncode builds the result for the parquet-bitmap format.
func parquetBitmapEncode(skippedKeys []string, diffByFile map[string][]uint32) EncodeResult {
	return EncodeResult{
		Format:      formatParquetBitmap,
		SkippedKeys: skippedKeys,
		DiffByFile:  diffByFile,
	}
}

// WriteOption is a functional option for configuring Write.
type WriteOption func(*writeOptions)

// writeOptions contains configuration for Write.
type writeOptions struct {
	baseRev            string
	headRev            string
	changedLines       *changedLineIndex
	patch              bool
	hintDirs           []string // report directories walked upward to a project manifest
	excludePatterns    []string
	compiledExcludes   []ExcludePattern
	hasCompiledExclude bool
	pathResolver       *env.Tree
}

func (o *writeOptions) excludeMatchers() ([]ExcludePattern, error) {
	if o.hasCompiledExclude {
		return o.compiledExcludes, nil
	}
	return compileExcludePatterns(o.excludePatterns)
}

// WithDiff enables diff tracking against the specified base revision.
// baseRev can be a branch name (e.g., "main"), remote branch (e.g.,
// "origin/main"), or commit SHA. headRev is optional - if provided, uses
// explicit commit range (baseRev..headRev) for precise diff. If baseRev is
// empty, diff tracking is disabled.
func WithDiff(baseRev, headRev string) WriteOption {
	return func(o *writeOptions) {
		o.baseRev = baseRev
		o.headRev = headRev
	}
}

// WithChangedLines supplies changed lines the caller already computed, keyed
// by repository-relative path. It takes precedence over WithDiff. A nil or
// empty map means a diff with no changed lines. Write only reads the map, so
// concurrent calls may share it.
func WithChangedLines(lines map[string]map[uint32]bool) WriteOption {
	return func(o *writeOptions) {
		o.changedLines = &changedLineIndex{lines: lines}
	}
}

// WithPatch enables patch coverage mode. The output still carries every
// line; the server scores the patch from DiffByFile. Patch mode fails when the
// diff is missing or a report path does not resolve, because such a path
// cannot be joined to the diff. Requires WithDiff or WithChangedLines.
func WithPatch(v bool) WriteOption {
	return func(o *writeOptions) {
		o.patch = v
	}
}

// WithHintDirs provides coverage report directories. Repository path
// resolution walks upward from them to tracked project manifests; it never
// uses a report directory itself as a source path prefix.
func WithHintDirs(dirs ...string) WriteOption {
	return func(o *writeOptions) {
		o.hintDirs = append(o.hintDirs, dirs...)
	}
}

// WithExclude excludes source files whose paths match any of the
// given patterns. Patterns prefixed with "regex:" are compiled as regular
// expressions; all others are treated as doublestar glob patterns.
func WithExclude(patterns []string) WriteOption {
	return func(o *writeOptions) {
		o.excludePatterns = patterns
	}
}

// WithExcludePatterns applies already compiled exclude patterns so
// Write does not compile them a second time.
func WithExcludePatterns(patterns []ExcludePattern) WriteOption {
	return func(o *writeOptions) {
		o.compiledExcludes = patterns
		o.hasCompiledExclude = true
	}
}

// WithPathResolver supplies a shared git path inventory for
// repository path resolution, excludes, and patch matching at write time.
func WithPathResolver(resolver *env.Tree) WriteOption {
	return func(o *writeOptions) {
		o.pathResolver = resolver
	}
}

// Write encodes coverage data from r into the parquet stream w. The
// returned EncodeResult tells the caller what it produced and what
// metadata the coverage server needs with it.
//
// Every format is written as parquet-bitmap. Per-test (TI runner) coverage
// has its own reader and writes one row per test and file; every other format
// goes through a line parser and writes one row per file.
func Write(
	repoRef string,
	format string,
	r io.Reader,
	w io.Writer,
	opts ...WriteOption,
) (EncodeResult, error) {
	hlog.Debug("writing coverage data to stream", "format", format)
	defer hlog.Debug("finished writing coverage data to stream", "format", format)

	options := &writeOptions{}
	for _, opt := range opts {
		opt(options)
	}

	if format == FormatTIRunner {
		return writeParquetBitmap(repoRef, r, w, options)
	}

	return writeLineBitmap(repoRef, format, r, w, options)
}

type lineRecordKey struct {
	path string
	line uint32
}

// writeLineBitmap encodes a line-coverage format as parquet-bitmap: parse to
// LineRecord, resolve and merge the lines, then fold them into one row per
// file with an empty unit key. Rows carry every line in patch mode too; the
// server takes the patch from DiffByFile.
func writeLineBitmap(
	repoRef string,
	format string,
	r io.Reader,
	w io.Writer,
	options *writeOptions,
) (result EncodeResult, err error) {
	parser, err := NewParser(format)
	if err != nil {
		return EncodeResult{}, err
	}
	excludePatterns, err := options.excludeMatchers()
	if err != nil {
		return EncodeResult{}, err
	}
	logExcludePatterns(excludePatterns)
	excludedFiles := make(map[string]struct{})

	diff, err := loadWriteDiff(options)
	if err != nil {
		return EncodeResult{}, err
	}

	hlog.Debug("parsing coverage data")
	defer hlog.Debug("finished parsing coverage data")
	lines, err := parser.Parse(r)
	if err != nil {
		return EncodeResult{}, err
	}
	gitRoot, rootErr := env.RepositoryRoot()
	if rootErr != nil {
		gitRoot = ""
	}
	paths := NewRepositoryPathResolver(RepositoryPathOptions{
		Tree:     options.pathResolver,
		HintDirs: options.hintDirs,
		GitRoot:  gitRoot,
		Patch:    options.patch,
		Format:   format,
	})
	defer func() { result.Paths = paths.PathResolution() }()

	covLines, pathErr := mergeLineRecords(lines, paths, excludePatterns, excludedFiles)
	// The iterator reports its own error only once it is consumed.
	if err := parser.Err(); err != nil {
		return EncodeResult{}, fmt.Errorf("failed to parse %s coverage report: %w", format, err)
	}
	if pathErr != nil {
		return EncodeResult{}, pathErr
	}

	records := lineUnitRecords(repoRef, covLines)
	diffByFile := buildDiffByFile(diff, excludePatterns, excludedFiles)
	if err := writeUnitCoverageRecords(w, records); err != nil {
		return EncodeResult{}, err
	}
	hlog.Debug("encoded line coverage as parquet-bitmap", "files", len(records), "diff_files", len(diffByFile))
	return parquetBitmapEncode(nil, diffByFile), nil
}

// mergeLineRecords resolves each line to a repository path, drops excluded
// files, and merges repeated observations of a line with MergeLineType.
// It returns the joined path errors.
func mergeLineRecords(
	lines iter.Seq[LineRecord],
	paths *RepositoryPathResolver,
	excludePatterns []ExcludePattern,
	excludedFiles map[string]struct{},
) ([]LineRecord, error) {
	merged := make([]LineRecord, 0, 1000)
	lineIndex := make(map[lineRecordKey]int)
	var pathErrs []error
	seenPathErrs := make(map[string]struct{})
	for line := range lines {
		choice, err := paths.Select(line.FilePath, excludePatterns, excludedFiles, line.PathCandidates...)
		if err != nil {
			pathErrs = AppendPathError(pathErrs, seenPathErrs, line.FilePath, err)
			continue
		}
		if choice.Skip {
			continue
		}
		line.FilePath = choice.Path

		key := lineRecordKey{path: line.FilePath, line: line.LineNumber}
		if existing, ok := lineIndex[key]; ok {
			merged[existing].LineType = MergeLineType(merged[existing].LineType, line.LineType)
			continue
		}
		lineIndex[key] = len(merged)
		merged = append(merged, line)
	}
	return merged, JoinPathErrors(pathErrs)
}

// lineUnitRecords folds merged lines into one row per file, sorted by path.
// It matches how the server folds a legacy line upload: every line is
// executable, a covered line is also hit, and a partial line is also partial.
func lineUnitRecords(repoRef string, lines []LineRecord) []UnitCoverageRecord {
	byPath := make(map[string]*UnitCoverageRecord)
	for _, line := range lines {
		record, ok := byPath[line.FilePath]
		if !ok {
			record = &UnitCoverageRecord{RepoRef: repoRef, FilePath: line.FilePath}
			byPath[line.FilePath] = record
		}
		switch line.LineType {
		case LineCovered:
			record.HitLines = append(record.HitLines, line.LineNumber)
		case LinePartial:
			record.PartialLines = append(record.PartialLines, line.LineNumber)
		}
		record.ExecutableLines = append(record.ExecutableLines, line.LineNumber)
	}

	records := make([]UnitCoverageRecord, 0, len(byPath))
	for _, record := range byPath {
		slices.Sort(record.HitLines)
		slices.Sort(record.PartialLines)
		slices.Sort(record.ExecutableLines)
		records = append(records, *record)
	}
	slices.SortFunc(records, func(a, b UnitCoverageRecord) int { return strings.Compare(a.FilePath, b.FilePath) })
	return records
}

// MergeLineType combines two observations of the same source line.
// Any disagreement, including covered plus uncovered, becomes partial.
func MergeLineType(left, right LineType) LineType {
	if left == LinePartial || right == LinePartial || left != right {
		return LinePartial
	}
	return left
}
