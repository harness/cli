// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

// artifactPusher is the package-type-specific half of "push artifact". The handler owns everything
// that is the same for every type: registry lookup, source pattern expansion, include/exclude
// filtering, destination conflict checks and dry-run.
type artifactPusher interface {
	// plan maps each matched local file to its destination in the registry.
	plan(files []sourceFile) ([]pushJob, error)
	push(ctx *cmdctx.Ctx, jobs []pushJob) error
}

// sourceFile is a local file matched by a source pattern. relPath is slash-separated and relative
// to the pattern's non-wildcard prefix.
type sourceFile struct {
	localPath string
	relPath   string
	size      int64
}

type pushJob struct {
	sourceFile
	destPath string
}

type pusherOptions struct {
	registry           string
	destPrefix         string
	flatten            bool
	maxConcurrentFiles int
	maxConcurrentParts int
	noMultipart        bool
}

// newArtifactPusher returns the pusher for a registry's package type. Types without one are still
// pushed through their own "push artifact:<type>" command.
func newArtifactPusher(packageType string, opts pusherOptions) (artifactPusher, error) {
	switch packageType {
	case "RAW":
		return &rawPusher{opts: opts}, nil
	default:
		return nil, fmt.Errorf(
			"push artifact does not support %s registries yet; use 'harness push artifact:%s'",
			packageType, strings.ToLower(packageType))
	}
}

// pushArtifactHandler implements "push artifact".
//
// Usage:
//
//	harness push artifact <registry>[/<dest-path>] <pattern> [<pattern>...]
func pushArtifactHandler(ctx *cmdctx.Ctx) error {
	if len(ctx.Args) == 0 {
		return fmt.Errorf("push artifact requires at least one source file or pattern")
	}
	registry, destPrefix, _ := strings.Cut(ctx.Id, "/")
	if registry == "" {
		return fmt.Errorf("registry name must not be empty (got %q)", ctx.Id)
	}
	destPrefix = strings.Trim(destPrefix, "/")
	if err := validateDestPrefix(destPrefix); err != nil {
		return err
	}
	for _, pattern := range ctx.Args {
		if strings.TrimSpace(pattern) == "" {
			return fmt.Errorf("source file or pattern must not be empty")
		}
	}

	includes := cmdctx.GetStringSlice(ctx.FlagValues, "include")
	excludes := cmdctx.GetStringSlice(ctx.FlagValues, "exclude")
	if err := validateFilterPatterns(includes, excludes); err != nil {
		return err
	}
	maxConcurrentFiles, err := maxConcurrentUploadsFlag(ctx)
	if err != nil {
		return err
	}

	details, err := getRegistryDetails(ctx.Context, newHTTPClient(), applyLevelScope(ctx), registry)
	if err != nil {
		return fmt.Errorf("looking up registry %q: %w", registry, err)
	}
	pusher, err := newArtifactPusher(details.PackageType, pusherOptions{
		registry:           registry,
		destPrefix:         destPrefix,
		flatten:            cmdctx.GetBool(ctx.FlagValues, "flatten"),
		maxConcurrentFiles: maxConcurrentFiles,
		maxConcurrentParts: cmdctx.GetInt(ctx.FlagValues, "max-concurrent-parts"),
		noMultipart:        cmdctx.GetBool(ctx.FlagValues, "no-multipart"),
	})
	if err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "Scanning %d pattern(s) for %s registry %q ...\n", len(ctx.Args), details.PackageType, registry)
	files, err := expandSourcePatterns(ctx.Args, cmdctx.GetBool(ctx.FlagValues, "include-hidden"))
	if err != nil {
		return err
	}
	found := len(files)
	files = filterSourceFiles(files, includes, excludes)
	if len(files) == 0 {
		return fmt.Errorf("no files to upload: %d file(s) matched the pattern(s), %d left after --include/--exclude",
			found, len(files))
	}

	jobs, err := pusher.plan(files)
	if err != nil {
		return err
	}
	var totalBytes int64
	for _, j := range jobs {
		totalBytes += j.size
	}
	fmt.Fprintf(os.Stderr, "Found %d file(s) (%s) to upload to registry %q\n", len(jobs), formatBytes(totalBytes), registry)

	conflicts := destConflicts(jobs)
	if cmdctx.GetBool(ctx.FlagValues, "dry-run") {
		return writePushDryRun(jobs, conflicts)
	}
	if len(conflicts) > 0 {
		return fmt.Errorf("%d destination path(s) would receive more than one file; nothing was uploaded "+
			"(run with --dry-run to list them)", len(conflicts))
	}

	if err := pusher.push(ctx, jobs); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Successfully pushed %d file(s) to registry %q\n", len(jobs), registry)
	return nil
}

// expandSourcePatterns expands every source argument and fails if any one matches nothing, so a typo in
// one of several patterns cannot silently upload a partial set.
func expandSourcePatterns(patterns []string, includeHidden bool) ([]sourceFile, error) {
	var files []sourceFile
	for _, pattern := range patterns {
		matched, err := expandSourcePattern(pattern, includeHidden)
		if err != nil {
			return nil, err
		}
		if len(matched) == 0 {
			hint := ""
			if !includeHidden {
				hint = " (hidden files are skipped unless --include-hidden is set)"
			}
			return nil, fmt.Errorf("%q matched no files; nothing was uploaded%s", pattern, hint)
		}
		files = append(files, matched...)
	}
	return dedupeSourceFiles(files), nil
}

// expandSourcePattern returns the files matched by one source argument: a file, a directory (walked
// recursively, keeping its own name as the first path segment) or a glob (*, **, ?, [...], {a,b}).
// Unless includeHidden is set, wildcards and directory walks skip dot-files and dot-directories the
// way a shell glob does; a pattern that names one explicitly (".github/**", "conf/.env*") still matches.
func expandSourcePattern(pattern string, includeHidden bool) ([]sourceFile, error) {
	root, glob := splitPatternRoot(pattern)
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("cannot resolve %q: %w", root, err)
	}

	prefix := ""
	if glob == "" {
		info, err := os.Stat(absRoot)
		if err != nil {
			return nil, fmt.Errorf("cannot access %q: %w", pattern, err)
		}
		if info.Mode().IsRegular() {
			return []sourceFile{{localPath: absRoot, relPath: filepath.Base(absRoot), size: info.Size()}}, nil
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%q is not a regular file or directory", pattern)
		}
		glob = "**"
		prefix = filepath.Base(absRoot) + "/"
	}

	var opts []doublestar.GlobOption
	if !includeHidden {
		opts = append(opts, doublestar.WithNoHidden())
	}
	var files []sourceFile
	err = doublestar.GlobWalk(os.DirFS(absRoot), glob, func(rel string, d fs.DirEntry) error {
		if d.IsDir() {
			return nil
		}
		localPath := filepath.Join(absRoot, filepath.FromSlash(rel))
		// d.Info does not follow symlinks; os.Stat does, so a link to a file uploads the target.
		info, err := os.Stat(localPath)
		if err != nil {
			if d.Type()&fs.ModeSymlink != 0 {
				fmt.Fprintf(os.Stderr, "Skipping broken symlink %s\n", localPath)
				return nil
			}
			return fmt.Errorf("stat %s: %w", localPath, err)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		files = append(files, sourceFile{localPath: localPath, relPath: prefix + rel, size: info.Size()})
		return nil
	}, opts...)
	if err != nil {
		return nil, fmt.Errorf("expanding %q: %w", pattern, err)
	}
	return files, nil
}

// splitPatternRoot splits a pattern into its leading wildcard-free directory and the glob after it,
// so that "build/libs/**/*.jar" walks only build/libs and reports paths relative to it.
func splitPatternRoot(pattern string) (root, glob string) {
	parts := strings.Split(filepath.ToSlash(pattern), "/")
	for i, p := range parts {
		if strings.ContainsAny(p, "*?[{") {
			glob = strings.Join(parts[i:], "/")
			parts = parts[:i]
			break
		}
	}
	root = strings.Join(parts, "/")
	switch {
	case root == "" && len(parts) > 0:
		root = "/"
	case root == "":
		root = "."
	}
	return filepath.FromSlash(root), glob
}

func validateDestPrefix(destPrefix string) error {
	if destPrefix == "" {
		return nil
	}
	for _, seg := range strings.Split(destPrefix, "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("destination path %q must not contain '.' or '..' segments", destPrefix)
		}
	}
	return nil
}

// dedupeSourceFiles drops repeats of the same file at the same relative path, as matched by overlapping
// patterns, so they do not show up as a destination conflict with itself.
func dedupeSourceFiles(files []sourceFile) []sourceFile {
	type key struct{ localPath, relPath string }
	seen := make(map[key]bool, len(files))
	kept := files[:0]
	for _, f := range files {
		k := key{f.localPath, f.relPath}
		if seen[k] {
			continue
		}
		seen[k] = true
		kept = append(kept, f)
	}
	return kept
}

func validateFilterPatterns(includes, excludes []string) error {
	for _, p := range includes {
		if !doublestar.ValidatePattern(p) {
			return fmt.Errorf("--include pattern %q is not a valid glob", p)
		}
	}
	for _, p := range excludes {
		if !doublestar.ValidatePattern(p) {
			return fmt.Errorf("--exclude pattern %q is not a valid glob", p)
		}
	}
	return nil
}

// filterSourceFiles keeps files matching any include (all files when there are none) and drops files
// matching any exclude.
func filterSourceFiles(files []sourceFile, includes, excludes []string) []sourceFile {
	var kept []sourceFile
	for _, f := range files {
		if len(includes) > 0 && !matchesAnyFilter(includes, f.relPath) {
			continue
		}
		if matchesAnyFilter(excludes, f.relPath) {
			continue
		}
		kept = append(kept, f)
	}
	return kept
}

// matchesAnyFilter matches a pattern without a "/" against the file name only (like find -name),
// so "*test*" also catches files in sub-directories; other patterns match the whole relative path.
func matchesAnyFilter(patterns []string, relPath string) bool {
	for _, p := range patterns {
		target := relPath
		if !strings.Contains(p, "/") {
			target = path.Base(relPath)
		}
		if doublestar.MatchUnvalidated(p, target) {
			return true
		}
	}
	return false
}

type pushConflict struct {
	DestPath   string   `json:"destPath"`
	LocalPaths []string `json:"localPaths"`
}

// destConflicts returns every destination that more than one job would write, in first-seen order.
func destConflicts(jobs []pushJob) []pushConflict {
	byDest := map[string][]string{}
	var order []string
	for _, j := range jobs {
		if _, seen := byDest[j.destPath]; !seen {
			order = append(order, j.destPath)
		}
		byDest[j.destPath] = append(byDest[j.destPath], j.localPath)
	}
	var conflicts []pushConflict
	for _, dest := range order {
		if len(byDest[dest]) > 1 {
			conflicts = append(conflicts, pushConflict{DestPath: dest, LocalPaths: byDest[dest]})
		}
	}
	return conflicts
}

type pushDryRunFile struct {
	LocalPath string `json:"localPath"`
	DestPath  string `json:"destPath"`
	SizeBytes int64  `json:"sizeBytes"`
}

// writePushDryRun writes the planned uploads to dry-run-output/, next to the download dry-run reports.
func writePushDryRun(jobs []pushJob, conflicts []pushConflict) error {
	files := make([]pushDryRunFile, len(jobs))
	for i, j := range jobs {
		files[i] = pushDryRunFile{LocalPath: j.localPath, DestPath: j.destPath, SizeBytes: j.size}
	}
	b, err := json.MarshalIndent(struct {
		Files     []pushDryRunFile `json:"files"`
		Conflicts []pushConflict   `json:"conflicts,omitempty"`
	}{files, conflicts}, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding dry-run report: %w", err)
	}
	target := filepath.Join("dry-run-output", fmt.Sprintf("push-dryrun-output-%s.json", time.Now().Format("20060102_150405")))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fmt.Errorf("creating dry-run output directory: %w", err)
	}
	if err := os.WriteFile(target, b, 0o644); err != nil {
		return fmt.Errorf("writing dry-run report: %w", err)
	}

	fmt.Fprintf(os.Stderr, "Dry run: %d file(s) would be uploaded; report written to %s\n", len(jobs), target)
	if len(conflicts) > 0 {
		return fmt.Errorf("%d destination path(s) would receive more than one file; see \"conflicts\" in %s",
			len(conflicts), target)
	}
	return nil
}
