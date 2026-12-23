// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"fmt"
	"io"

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
	changedLines *changedLineIndex
	patch        bool
	hintDirs     []string // report directories walked upward to a project manifest
	pathResolver *env.Tree
}

// loadRepositoryPathOptions runs git; patch mode needs it too, so paths join
// diff_by_file.
func (o *writeOptions) loadRepositoryPathOptions(rules PathRules) RepositoryPathOptions {
	gitRoot, err := env.RepositoryRoot()
	if err != nil {
		gitRoot = ""
	}
	return RepositoryPathOptions{
		Tree:      o.pathResolver,
		HintDirs:  o.hintDirs,
		GitRoot:   gitRoot,
		Patch:     o.patch,
		PathRules: rules,
	}
}

// WithChangedLines supplies changed lines the caller already computed, keyed
// by repository-relative path. A nil or empty map means a diff with no changed
// lines. Write only reads the map, so concurrent calls may share it.
func WithChangedLines(lines map[string]map[uint32]bool) WriteOption {
	return func(o *writeOptions) {
		o.changedLines = &changedLineIndex{lines: lines}
	}
}

// WithPatch enables patch coverage mode. The output still carries every
// line; the server scores the patch from DiffByFile. Patch mode fails when the
// diff is missing or a report path does not resolve, because such a path
// cannot be joined to the diff. Requires WithChangedLines.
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

// WithPathResolver supplies a shared git path inventory for
// repository path resolution and patch matching at write time.
func WithPathResolver(resolver *env.Tree) WriteOption {
	return func(o *writeOptions) {
		o.pathResolver = resolver
	}
}

// Write encodes coverage data from r into the parquet stream w. The
// returned EncodeResult tells the caller what it produced and what
// metadata the coverage server needs with it.
// Rows carry every line in patch mode too; the server takes the patch from
// DiffByFile.
func Write(
	repoRef string,
	format string,
	r io.Reader,
	w io.Writer,
	opts ...WriteOption,
) (result EncodeResult, err error) {
	hlog.Debug("writing coverage data to stream", "format", format)
	defer hlog.Debug("finished writing coverage data to stream", "format", format)

	options := &writeOptions{}
	for _, opt := range opts {
		opt(options)
	}
	parser, err := NewParser(format)
	if err != nil {
		return EncodeResult{}, err
	}
	diff, err := loadWriteDiff(options)
	if err != nil {
		return EncodeResult{}, err
	}

	paths := NewRepositoryPathResolver(options.loadRepositoryPathOptions(parser.PathRules()))
	defer func() { result.Paths = paths.PathResolution() }()
	coverage := NewCoverage()
	parseErr, pathErr := coverage.ReadReport(parser, r, paths, nil)
	if parseErr != nil {
		return EncodeResult{}, fmt.Errorf("failed to parse %s coverage report: %w", format, parseErr)
	}
	if pathErr != nil {
		return EncodeResult{}, pathErr
	}

	records := coverage.unitRecords(repoRef)
	// Includes changed files no test ran, so TI-skipped files count in the patch.
	diffByFile := buildDiffByFile(diff)
	if err := writeUnitCoverageRecords(w, records); err != nil {
		return EncodeResult{}, err
	}
	skippedKeys := reconcileSkippedKeys(distinctUnitKeys(records), skippedCoverageKeys(parser))
	hlog.Debug("encoded parquet-bitmap coverage",
		"records", len(records), "skipped_keys", len(skippedKeys), "diff_files", len(diffByFile))
	return parquetBitmapEncode(skippedKeys, diffByFile), nil
}
