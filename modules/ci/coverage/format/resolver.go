// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
	"github.com/harness/cli/v3/pkg/hlog"
)

// RepositoryPathOptions controls repository-relative path resolution.
type RepositoryPathOptions struct {
	// Tree is the git file inventory. Nil or unavailable inventory keeps a
	// safe stored path in full mode and fails patch mode.
	Tree *env.Tree
	// HintDirs are coverage-file directories. They are used only to walk upward
	// to a directory that contains a project manifest. The directory itself is
	// not glued onto a path.
	HintDirs []string
	// GitRoot converts absolute coverage paths into repository-relative paths.
	// Empty skips that conversion.
	GitRoot string
	// Patch fails when a path cannot be resolved or is ambiguous. Full coverage
	// keeps a safe stored path for a miss, and drops an ambiguous file.
	Patch bool
	// Format is the coverage format. Only Go stops when its module directory
	// misses. Other formats continue to a unique repository file.
	Format string
}

// pathChoice is one resolved coverage path.
// Skip means the file was dropped or had no path to store.
type pathChoice struct {
	Path string
	Skip bool
}

// RepositoryPathResolver resolves each raw parser path once per report.
type RepositoryPathResolver struct {
	opts         RepositoryPathOptions
	choices      map[string]cachedChoice
	goModules    []goModule
	manifestRels []string
	stats        pathResolutionStats
}

type cachedChoice struct {
	choice pathChoice
	err    error
}

// NewRepositoryPathResolver returns a path resolver for one coverage report.
func NewRepositoryPathResolver(opts RepositoryPathOptions) *RepositoryPathResolver {
	modules, manifests := discoverModules(opts)
	return &RepositoryPathResolver{
		opts:         opts,
		choices:      make(map[string]cachedChoice),
		goModules:    modules,
		manifestRels: manifests,
	}
}

// Resolve returns the canonical path for raw. extra lists exact repository
// paths supplied by the parser, such as JaCoCo module and source-root paths.
// Select owns the policy, including full-mode ambiguity.
func (c *RepositoryPathResolver) Resolve(raw string, extra ...string) (string, error) {
	choice, err := c.Select(raw, extra...)
	if err != nil {
		return "", err
	}
	return choice.Path, nil
}

// Select resolves raw.
// JaCoCo candidates are tried in order. The first path that matches one
// tracked file wins. A miss tries the next path. The report name comes
// before the report directory. An ambiguous file is dropped in full coverage
// and fails patch.
func (c *RepositoryPathResolver) Select(raw string, extra ...string) (pathChoice, error) {
	cacheKey := selectCacheKey(raw, extra)
	if cached, ok := c.choices[cacheKey]; ok {
		return cached.choice, cached.err
	}
	choice, err := c.selectUncached(raw, extra)
	c.choices[cacheKey] = cachedChoice{choice: choice, err: err}
	return choice, err
}

func selectCacheKey(raw string, extra []string) string {
	var b strings.Builder
	b.WriteString(raw)
	b.WriteByte(0)
	for _, candidate := range extra {
		b.WriteString(candidate)
		b.WriteByte(0)
	}
	return b.String()
}

// PathResolution returns a copy of this report's path counts.
func (c *RepositoryPathResolver) PathResolution() PathResolution {
	return PathResolution{stats: c.stats}
}

func (c *RepositoryPathResolver) selectUncached(raw string, extra []string) (pathChoice, error) {
	if hasParentTraversal(raw) {
		if c.opts.Patch {
			return pathChoice{}, fmt.Errorf("patch coverage path %q escapes the repository", raw)
		}
		c.noteDropped(raw)
		hlog.Warn("coverage path escapes the repository; dropping the file", "path", raw)
		return pathChoice{Skip: true}, nil
	}
	if len(extra) > 0 && c.opts.Format == FormatCobertura {
		return c.selectSourceCandidates(raw, extra)
	}
	if len(extra) > 0 {
		return c.selectNamedCandidates(raw, extra)
	}
	canonical, err := c.resolvePath(raw, c.opts.Format == FormatGo)
	return c.finishChoice(canonical, err)
}

// selectSourceCandidates tries each Cobertura <source> joined with the class
// filename, in report order. The first tracked file wins. When none is
// tracked, the bare filename goes through the normal lookup.
func (c *RepositoryPathResolver) selectSourceCandidates(raw string, extra []string) (pathChoice, error) {
	if c.opts.Tree != nil && c.opts.Tree.Available() {
		for _, candidate := range extra {
			if tracked := c.trackedSourceCandidate(candidate); tracked != "" {
				c.noteExact()
				return pathChoice{Path: tracked}, nil
			}
		}
	}
	canonical, err := c.resolvePath(raw, false)
	return c.finishChoice(canonical, err)
}

// trackedSourceCandidate returns the tracked file for one source candidate.
// An absolute source must be under the git root.
func (c *RepositoryPathResolver) trackedSourceCandidate(candidate string) string {
	if hasParentTraversal(candidate) {
		return ""
	}
	if filepath.IsAbs(candidate) || strings.HasPrefix(candidate, "/") {
		rel := relToGitRoot(candidate, c.opts.GitRoot)
		if rel == "" {
			return ""
		}
		return c.opts.Tree.ResolveExact(rel)
	}
	return c.exactCandidate(candidate)
}

func (c *RepositoryPathResolver) selectNamedCandidates(raw string, extra []string) (pathChoice, error) {
	normalized := normalizeRepoPath(raw)
	if normalized == "" {
		if c.opts.Patch {
			return pathChoice{}, fmt.Errorf("patch coverage path %q is empty", raw)
		}
		return pathChoice{Skip: true}, nil
	}
	if c.opts.Tree == nil || !c.opts.Tree.Available() {
		if c.opts.Patch {
			return pathChoice{}, fmt.Errorf("patch coverage path %q cannot be resolved: git file inventory is unavailable", raw)
		}
		return pathChoice{Path: normalized}, nil
	}

	for _, candidate := range c.orderedJacocoPaths(normalized, extra) {
		if exact := c.exactCandidate(candidate); exact != "" {
			c.noteExact()
			return pathChoice{Path: exact}, nil
		}
	}
	for _, candidate := range nonEmptySourceRootSuffixes(normalized) {
		choice, err, next := c.matchSourceRoot(raw, candidate)
		if err != nil {
			return c.finishChoice("", err)
		}
		if next {
			continue
		}
		return choice, nil
	}
	canonical, err := c.resolvePath(raw, false)
	return c.finishChoice(canonical, err)
}

// orderedJacocoPaths lists exact paths to try. The report name comes first.
// The module that owns the report file is the fallback. Within each prefix,
// the package path comes first, then production source roots, then test roots.
func (c *RepositoryPathResolver) orderedJacocoPaths(filePath string, extra []string) []string {
	suffixes := sourceRootSuffixes(filePath)
	suffixSet := make(map[string]struct{}, len(suffixes))
	for _, suffix := range suffixes {
		suffixSet[suffix] = struct{}{}
	}
	var qualifier string
	for _, candidate := range extra {
		if hasParentTraversal(candidate) {
			continue
		}
		if _, ok := suffixSet[normalizeRepoPath(candidate)]; ok {
			continue
		}
		parsed, ok := qualifierBeforeSuffix(candidate, suffixes)
		if !ok || parsed == "" || hasParentTraversal(parsed) {
			continue
		}
		qualifier = parsed
		break
	}

	var ordered []string
	if qualifier != "" {
		ordered = appendJoined(ordered, qualifier, suffixes)
	}
	for _, dir := range nonEmptyManifestRels(c.manifestRels) {
		ordered = appendJoined(ordered, dir, suffixes)
	}
	return ordered
}

func qualifierBeforeSuffix(candidate string, suffixes []string) (string, bool) {
	candidate = normalizeRepoPath(candidate)
	// The longest suffix is the source-root path, so the remainder is only
	// the module directory and not src/main/java.
	bestSuffix := ""
	for _, suffix := range suffixes {
		if suffix == "" || candidate == suffix || len(suffix) < len(bestSuffix) {
			continue
		}
		if strings.HasSuffix(candidate, "/"+suffix) {
			bestSuffix = suffix
		}
	}
	if bestSuffix == "" {
		return "", false
	}
	return strings.TrimSuffix(candidate, "/"+bestSuffix), true
}

func appendJoined(paths []string, prefix string, suffixes []string) []string {
	if prefix == "" || hasParentTraversal(prefix) {
		return paths
	}
	for _, suffix := range suffixes {
		if suffix == "" || hasParentTraversal(suffix) {
			continue
		}
		paths = append(paths, path.Join(prefix, suffix))
	}
	return paths
}

func nonEmptySourceRootSuffixes(filePath string) []string {
	suffixes := sourceRootSuffixes(filePath)
	var roots []string
	for _, suffix := range suffixes {
		if suffix == "" || suffix == filePath || hasParentTraversal(suffix) {
			continue
		}
		roots = append(roots, suffix)
	}
	return roots
}

func (c *RepositoryPathResolver) exactCandidate(candidate string) string {
	candidate = repoRelativePath(candidate)
	if candidate == "" {
		return ""
	}
	return c.opts.Tree.ResolveExact(candidate)
}

// matchSourceRoot tries one source-root suffix.
// next means this root did not choose a file, so the following root is tried.
// An ambiguous root stops the search: a later test root must not win.
func (c *RepositoryPathResolver) matchSourceRoot(raw, candidate string) (pathChoice, error, bool) {
	if hasParentTraversal(candidate) || !strings.Contains(candidate, "/") {
		return pathChoice{}, nil, true
	}
	resolution := c.opts.Tree.ResolveWithOutcome(candidate)
	switch resolution.Kind {
	case env.PathResolutionExact, env.PathResolutionUnique:
		if resolution.Kind == env.PathResolutionUnique {
			c.noteSuffix(raw, resolution.Path)
		} else {
			c.noteExact()
		}
		return pathChoice{Path: resolution.Path}, nil, false
	case env.PathResolutionAmbiguous:
		return pathChoice{}, ambiguousPathError(raw, resolution.Candidates), false
	default:
		return pathChoice{}, nil, true
	}
}

// stopOnManifestMiss is true only for Go. A pom.xml or package.json above a
// Cobertura, Clover, LCOV, or Coveralls report must not block a unique match.
func (c *RepositoryPathResolver) resolvePath(raw string, stopOnManifestMiss bool) (string, error) {
	normalized := normalizeRepoPath(raw)
	if normalized == "" {
		if c.opts.Patch {
			return "", fmt.Errorf("patch coverage path %q is empty", raw)
		}
		return "", nil
	}

	if filepath.IsAbs(raw) {
		rel := relToGitRoot(raw, c.opts.GitRoot)
		stored := storedUnresolvedPath(raw, rel, normalized)
		if c.opts.Tree == nil || !c.opts.Tree.Available() {
			if c.opts.Patch {
				return "", fmt.Errorf("patch coverage path %q cannot be resolved: git file inventory is unavailable", raw)
			}
			return stored, nil
		}
		if rel == "" {
			return c.unresolved(raw, stored)
		}
		if exact := c.opts.Tree.ResolveExact(rel); exact != "" {
			c.noteExact()
			return exact, nil
		}
		// Under the git root but untracked: keep the git-relative path, not a
		// slash-stripped absolute that looks like a tracked repo file.
		return c.unresolved(raw, rel)
	}

	if c.opts.Tree == nil || !c.opts.Tree.Available() {
		if c.opts.Patch {
			return "", fmt.Errorf("patch coverage path %q cannot be resolved: git file inventory is unavailable", raw)
		}
		return normalized, nil
	}

	if exact := c.opts.Tree.ResolveExact(normalized); exact != "" {
		c.noteExact()
		return exact, nil
	}
	if exact, err := c.matchGoModule(normalized); err != nil || exact != "" {
		if err == nil && exact != "" {
			c.noteExact()
		}
		return exact, err
	}
	// A non-empty module directory is authoritative. A miss must not unique-suffix
	// onto a sibling. A manifest at the repository root does not disable unique suffix.
	if prefixed := nonEmptyManifestRels(c.manifestRels); len(prefixed) > 0 {
		exact, err := c.matchManifestPrefixes(raw, normalized, prefixed)
		if err != nil || exact != "" {
			if err == nil && exact != "" {
				c.noteExact()
			}
			return exact, err
		}
		if stopOnManifestMiss {
			return c.unresolved(raw, normalized)
		}
	}

	switch resolution := c.opts.Tree.ResolveWithOutcome(normalized); resolution.Kind {
	case env.PathResolutionExact:
		c.noteExact()
		return resolution.Path, nil
	case env.PathResolutionUnique:
		// A bare basename can unique-match the wrong file in a monorepo. TI
		// agents can report a bare file name, so TI accepts the match.
		if !strings.Contains(normalized, "/") && c.opts.Format != FormatTIRunner {
			if c.opts.Patch {
				return "", fmt.Errorf(
					"patch coverage path %q matched %q by basename only; refusing unique-suffix match",
					raw, resolution.Path,
				)
			}
			c.noteBasename(raw, resolution.Path, normalized)
			return normalized, nil
		}
		c.noteSuffix(raw, resolution.Path)
		return resolution.Path, nil
	case env.PathResolutionAmbiguous:
		return "", ambiguousPathError(raw, resolution.Candidates)
	default:
		return c.unresolved(raw, normalized)
	}
}

func (c *RepositoryPathResolver) unresolved(raw, stored string) (string, error) {
	if c.opts.Patch {
		return "", fmt.Errorf("patch coverage path %q was not found in the repository", raw)
	}
	c.noteNotFound(raw, stored)
	return stored, nil
}

// storedUnresolvedPath chooses what full coverage keeps when a path
// cannot be joined to a tracked repository file. Absolute paths under the git
// root keep the git-relative form; absolute paths outside the repository keep
// the original absolute string so they are not mistaken for repo paths.
func storedUnresolvedPath(raw, rel, normalized string) string {
	if rel != "" {
		return rel
	}
	if filepath.IsAbs(raw) {
		return filepath.ToSlash(filepath.Clean(raw))
	}
	return normalized
}

func (c *RepositoryPathResolver) matchGoModule(normalized string) (string, error) {
	bestLen := -1
	var matches []string
	seen := make(map[string]struct{})
	for _, module := range c.goModules {
		candidate := modulePath(module, normalized)
		if candidate == "" || len(module.name) < bestLen {
			continue
		}
		exact := c.opts.Tree.ResolveExact(candidate)
		if exact == "" {
			continue
		}
		if len(module.name) > bestLen {
			bestLen = len(module.name)
			matches = matches[:0]
			seen = map[string]struct{}{exact: {}}
			matches = append(matches, exact)
			continue
		}
		if _, ok := seen[exact]; ok {
			continue
		}
		seen[exact] = struct{}{}
		matches = append(matches, exact)
	}
	return oneExactMatch(normalized, matches)
}

func (c *RepositoryPathResolver) matchManifestPrefixes(raw, normalized string, rels []string) (string, error) {
	if hasParentTraversal(normalized) {
		return "", nil
	}
	var matches []string
	for _, rel := range rels {
		if rel != "" && hasParentTraversal(rel) {
			continue
		}
		candidate := normalized
		if rel != "" {
			candidate = path.Join(rel, normalized)
		}
		if hasParentTraversal(candidate) {
			continue
		}
		if exact := c.opts.Tree.ResolveExact(candidate); exact != "" {
			matches = append(matches, exact)
		}
	}
	return oneExactMatch(raw, matches)
}

func nonEmptyManifestRels(rels []string) []string {
	var prefixed []string
	for _, rel := range rels {
		if rel != "" {
			prefixed = append(prefixed, rel)
		}
	}
	return prefixed
}

func oneExactMatch(raw string, matches []string) (string, error) {
	switch len(matches) {
	case 0:
		return "", nil
	case 1:
		return matches[0], nil
	default:
		return "", ambiguousPathError(raw, matches)
	}
}

func (c *RepositoryPathResolver) finishChoice(path string, err error) (pathChoice, error) {
	if err != nil {
		if !c.opts.Patch && isAmbiguousPath(err) {
			var ambiguous *ambiguousPathsError
			if errors.As(err, &ambiguous) {
				c.noteDropped(ambiguous.raw)
			}
			hlog.Warn("dropping the file", "err", err.Error())
			return pathChoice{Skip: true}, nil
		}
		return pathChoice{}, err
	}
	if path == "" {
		return pathChoice{Skip: true}, nil
	}
	return pathChoice{Path: path}, nil
}

func (c *RepositoryPathResolver) noteExact() {
	c.stats.exact++
}

func (c *RepositoryPathResolver) noteSuffix(raw, resolved string) {
	c.stats.suffix++
	hlog.Debug("coverage path matched by unique suffix", "path", raw, "matched", resolved)
	c.noteExample(raw)
}

func (c *RepositoryPathResolver) noteNotFound(raw, stored string) {
	c.stats.notFound++
	hlog.Debug("coverage path was not found in the repository", "path", raw, "stored", stored)
	c.noteExample(raw)
}

func (c *RepositoryPathResolver) noteBasename(raw, matched, stored string) {
	c.stats.basename++
	hlog.Debug("coverage path matched by basename only; refusing unique-suffix match",
		"path", raw, "matched", matched, "stored", stored)
	c.noteExample(raw)
}

func (c *RepositoryPathResolver) noteDropped(raw string) {
	c.stats.dropped++
	c.noteExample(raw)
}

func (c *RepositoryPathResolver) noteExample(raw string) {
	if len(c.stats.examples) >= pathResolutionExampleLimit {
		return
	}
	c.stats.examples = append(c.stats.examples, raw)
}
