// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

// Package payload encodes a coverage report as the parquet-bitmap upload the
// coverage server indexes.
package payload

import (
	"fmt"
	"io"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
	"github.com/harness/cli/v3/modules/ci/coverage/format"
	"github.com/harness/cli/v3/modules/ci/coverage/repopath"
	"github.com/harness/cli/v3/pkg/hlog"
)

// Sent verbatim in the presign request, so it must match the coverage
// server's types.CoverageFormat value.
const formatParquetBitmap = "parquet-bitmap"

// Result describes what Write produced for the server.
type Result struct {
	Format      string
	SkippedKeys []string
	DiffByFile  map[string][]uint32
	// Paths is this report's path-resolution summary. Callers log it with the report file.
	Paths repopath.Resolution
}

// Option is a functional option for configuring Write.
type Option func(*writeOptions)

// writeOptions contains configuration for Write.
type writeOptions struct {
	changedLines *changedLineIndex
	patch        bool
	hintDirs     []string // report directories walked upward to a project manifest
	pathResolver *env.Tree
}

// WithChangedLines supplies changed lines the caller already computed, keyed
// by repository-relative path. A nil or empty map means a diff with no changed
// lines. Write only reads the map, so concurrent calls may share it.
func WithChangedLines(lines map[string]map[uint32]bool) Option {
	return func(o *writeOptions) {
		o.changedLines = &changedLineIndex{lines: lines}
	}
}

// WithPatch enables patch coverage mode. The output still carries every
// line; the server scores the patch from DiffByFile. Patch mode fails when the
// diff is missing or a report path does not resolve, because such a path
// cannot be joined to the diff. Requires WithChangedLines.
func WithPatch(v bool) Option {
	return func(o *writeOptions) {
		o.patch = v
	}
}

// WithHintDirs provides coverage report directories. Repository path
// resolution walks upward from them to tracked project manifests; it never
// uses a report directory itself as a source path prefix.
func WithHintDirs(dirs ...string) Option {
	return func(o *writeOptions) {
		o.hintDirs = append(o.hintDirs, dirs...)
	}
}

// WithPathResolver supplies a shared git path inventory for
// repository path resolution and patch matching at write time.
func WithPathResolver(resolver *env.Tree) Option {
	return func(o *writeOptions) {
		o.pathResolver = resolver
	}
}

// Write encodes coverage data from r into the parquet stream w. The
// returned Result tells the caller what it produced and what
// metadata the coverage server needs with it.
// Rows carry every line in patch mode too; the server takes the patch from
// DiffByFile.
func Write(
	repoRef string,
	reportFormat string,
	r io.Reader,
	w io.Writer,
	opts ...Option,
) (result Result, err error) {
	hlog.Debug("writing coverage data to stream", "format", reportFormat)
	defer hlog.Debug("finished writing coverage data to stream", "format", reportFormat)

	options := &writeOptions{}
	for _, opt := range opts {
		opt(options)
	}
	parser, err := format.NewParser(reportFormat)
	if err != nil {
		return Result{}, err
	}
	diff, err := loadWriteDiff(options)
	if err != nil {
		return Result{}, err
	}

	paths := repopath.NewResolver(options.resolverOptions(parser.PathRules()))
	defer func() { result.Paths = paths.Resolution() }()
	coverage := format.NewCoverage()
	pathErrs, parseErr := coverage.ReadReport(parser, r, paths)
	if parseErr != nil {
		return Result{}, fmt.Errorf("failed to parse %s coverage report: %w", reportFormat, parseErr)
	}
	if len(pathErrs) > 0 {
		return Result{}, repopath.JoinErrors(pathErrs)
	}

	records := unitRecords(coverage, repoRef)
	// Includes changed files no test ran, so TI-skipped files count in the patch.
	diffByFile := buildDiffByFile(diff)
	if err := writeUnitCoverageRecords(w, records); err != nil {
		return Result{}, err
	}
	skippedKeys := reconcileSkippedKeys(distinctUnitKeys(records), skippedCoverageKeys(parser))
	hlog.Debug("encoded parquet-bitmap coverage",
		"records", len(records), "skipped_keys", len(skippedKeys), "diff_files", len(diffByFile))
	return parquetBitmapEncode(skippedKeys, diffByFile), nil
}

// resolverOptions runs git; patch mode needs it too, so paths join
// diff_by_file.
func (o *writeOptions) resolverOptions(rules repopath.Rules) repopath.Options {
	gitRoot, err := env.RepositoryRoot()
	if err != nil {
		gitRoot = ""
	}
	return repopath.Options{
		Tree:     o.pathResolver,
		HintDirs: o.hintDirs,
		GitRoot:  gitRoot,
		Patch:    o.patch,
		Rules:    rules,
	}
}

// parquetBitmapEncode builds the result for the parquet-bitmap format.
func parquetBitmapEncode(skippedKeys []string, diffByFile map[string][]uint32) Result {
	return Result{
		Format:      formatParquetBitmap,
		SkippedKeys: skippedKeys,
		DiffByFile:  diffByFile,
	}
}
