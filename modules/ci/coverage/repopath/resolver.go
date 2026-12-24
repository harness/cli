// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package repopath

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
	"github.com/harness/cli/v3/pkg/hlog"
)

// Options controls repository-relative path resolution.
type Options struct {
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
	// Rules come from the report's Parser.
	Rules Rules
}

// Rules are the report-wide rules for resolving a report path to a
// repository path. The zero value suits reports whose paths carry their
// directories.
type Rules struct {
	// StopOnManifestMiss leaves a path unresolved when it misses under a
	// non-empty manifest directory, instead of trying a unique suffix match.
	StopOnManifestMiss bool
	// AllowBasenameMatch accepts a unique suffix match for a bare file name.
	// Otherwise a bare name can match the wrong file in a monorepo.
	AllowBasenameMatch bool
}

// Hint is what a parser knows about where a raw path sits in the
// repository. The zero value adds nothing.
type Hint struct {
	// Candidates are full repository paths, tried in order. The first tracked
	// one wins; when none is tracked, raw is resolved on its own.
	Candidates []string
	// Module is a directory the report names for the file. It is tried before
	// the project manifest directories.
	Module string
	// SourceRoots are directories raw may sit under, in preference order. ""
	// stands for raw itself. Parsers may share one slice across hints, so
	// treat it as read-only.
	SourceRoots []string
}

// Choice is one resolved coverage path.
// Skip means the file was dropped or had no path to store.
type Choice struct {
	Path string
	Skip bool
}

// Resolver resolves each raw parser path once per report.
type Resolver struct {
	opts         Options
	choices      map[string]cachedChoice
	goModules    []goModule
	manifestRels []string
	stats        Resolution
}

type cachedChoice struct {
	choice Choice
	err    error
}

// NewResolver returns a path resolver for one coverage report.
func NewResolver(opts Options) *Resolver {
	modules, manifests := discoverModules(opts)
	return &Resolver{
		opts:         opts,
		choices:      make(map[string]cachedChoice),
		goModules:    modules,
		manifestRels: manifests,
	}
}

// Select resolves raw with the parser's hint.
// An ambiguous file is dropped in full coverage and fails patch.
func (c *Resolver) Select(raw string, hint Hint) (Choice, error) {
	cacheKey := selectCacheKey(raw, hint)
	if cached, ok := c.choices[cacheKey]; ok {
		return cached.choice, cached.err
	}
	choice, err := c.selectUncached(raw, hint)
	c.choices[cacheKey] = cachedChoice{choice: choice, err: err}
	return choice, err
}

func selectCacheKey(raw string, hint Hint) string {
	var b strings.Builder
	b.WriteString(raw)
	b.WriteByte(0)
	b.WriteString(hint.Module)
	b.WriteByte(0)
	for _, candidate := range hint.Candidates {
		b.WriteString(candidate)
		b.WriteByte(0)
	}
	b.WriteByte(1)
	for _, root := range hint.SourceRoots {
		b.WriteString(root)
		b.WriteByte(0)
	}
	return b.String()
}

// Resolution returns this report's path counts. The copy is shallow: Examples
// is shared with the resolver, so read it after the report is resolved.
func (c *Resolver) Resolution() Resolution {
	return c.stats
}

// IsEqual reports whether h and other would resolve a raw path the same way.
func (h Hint) IsEqual(other Hint) bool {
	return h.Module == other.Module &&
		slices.Equal(h.Candidates, other.Candidates) &&
		slices.Equal(h.SourceRoots, other.SourceRoots)
}

func (c *Resolver) selectUncached(raw string, hint Hint) (Choice, error) {
	if HasParentTraversal(raw) {
		if c.opts.Patch {
			return Choice{}, fmt.Errorf("patch coverage path %q escapes the repository", raw)
		}
		c.stats.noteDropped(raw)
		hlog.Warn("coverage path escapes the repository; dropping the file", "path", raw)
		return Choice{Skip: true}, nil
	}
	switch {
	case len(hint.Candidates) > 0:
		return c.selectSourceCandidates(raw, hint.Candidates)
	case len(hint.SourceRoots) > 0:
		return c.selectUnderSourceRoots(raw, hint)
	}
	canonical, err := c.resolvePath(raw, c.opts.Rules.StopOnManifestMiss)
	return c.finishChoice(canonical, err)
}

// selectSourceCandidates tries each candidate, in report order. The first
// tracked file wins. When none is tracked, raw goes through the normal lookup.
func (c *Resolver) selectSourceCandidates(raw string, candidates []string) (Choice, error) {
	if c.hasInventory() {
		for _, candidate := range candidates {
			if tracked := c.trackedSourceCandidate(candidate); tracked != "" {
				c.stats.noteExact()
				return Choice{Path: tracked}, nil
			}
		}
	}
	canonical, err := c.resolvePath(raw, false)
	return c.finishChoice(canonical, err)
}

// trackedSourceCandidate returns the tracked file for one source candidate.
// An absolute source must be under the git root.
func (c *Resolver) trackedSourceCandidate(candidate string) string {
	if HasParentTraversal(candidate) {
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

// selectUnderSourceRoots places raw under each source root. It first tries
// each rooted path as an exact file under the hint's module, then under each
// project manifest directory, then alone by unique suffix.
func (c *Resolver) selectUnderSourceRoots(raw string, hint Hint) (Choice, error) {
	normalized := normalizeRepoPath(raw)
	if normalized == "" {
		return c.finishChoice(c.emptyPath(raw))
	}
	if !c.hasInventory() {
		return c.finishChoice(c.withoutInventory(raw, normalized))
	}

	rooted := underSourceRoots(normalized, hint.SourceRoots)
	for _, candidate := range c.prefixedPaths(hint.Module, rooted) {
		if exact := c.exactCandidate(candidate); exact != "" {
			c.stats.noteExact()
			return Choice{Path: exact}, nil
		}
	}
	for _, candidate := range rooted {
		if candidate == normalized {
			continue
		}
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

// underSourceRoots joins filePath under each root, in root order.
func underSourceRoots(filePath string, roots []string) []string {
	rooted := make([]string, 0, len(roots))
	for _, root := range roots {
		candidate := path.Join(root, filePath)
		if HasParentTraversal(candidate) {
			continue
		}
		rooted = append(rooted, candidate)
	}
	return rooted
}

// prefixedPaths lists the exact paths to try. The module comes first, then
// each project manifest directory. Within each prefix, rooted keeps its order.
func (c *Resolver) prefixedPaths(module string, rooted []string) []string {
	var ordered []string
	ordered = appendJoined(ordered, Relative(module), rooted)
	for _, dir := range nonEmptyManifestRels(c.manifestRels) {
		ordered = appendJoined(ordered, dir, rooted)
	}
	return ordered
}

func appendJoined(paths []string, prefix string, suffixes []string) []string {
	if prefix == "" || HasParentTraversal(prefix) {
		return paths
	}
	for _, suffix := range suffixes {
		if suffix == "" || HasParentTraversal(suffix) {
			continue
		}
		paths = append(paths, path.Join(prefix, suffix))
	}
	return paths
}

func (c *Resolver) exactCandidate(candidate string) string {
	candidate = Relative(candidate)
	if candidate == "" {
		return ""
	}
	return c.opts.Tree.ResolveExact(candidate)
}

// matchSourceRoot tries one rooted path by unique suffix.
// next means this root did not choose a file, so the following root is tried.
// An ambiguous root stops the search: a later test root must not win.
func (c *Resolver) matchSourceRoot(raw, candidate string) (Choice, error, bool) {
	if HasParentTraversal(candidate) || !strings.Contains(candidate, "/") {
		return Choice{}, nil, true
	}
	resolution := c.opts.Tree.ResolveWithOutcome(candidate)
	switch resolution.Kind {
	case env.PathResolutionExact, env.PathResolutionUnique:
		if resolution.Kind == env.PathResolutionUnique {
			c.stats.noteSuffix(raw, resolution.Path)
		} else {
			c.stats.noteExact()
		}
		return Choice{Path: resolution.Path}, nil, false
	case env.PathResolutionAmbiguous:
		return Choice{}, ambiguousPathError(raw, resolution.Candidates), false
	default:
		return Choice{}, nil, true
	}
}

// resolvePath resolves raw to a repository path. stopOnManifestMiss leaves raw
// unresolved when it misses under a non-empty manifest directory: Select passes
// Rules.StopOnManifestMiss. Paths a parser already placed under a source
// root or candidate pass false, so a manifest above them does not block a
// unique match.
func (c *Resolver) resolvePath(raw string, stopOnManifestMiss bool) (string, error) {
	normalized := normalizeRepoPath(raw)
	if normalized == "" {
		return c.emptyPath(raw)
	}
	if filepath.IsAbs(raw) {
		return c.resolveAbsolute(raw, normalized)
	}
	return c.resolveRelative(raw, normalized, stopOnManifestMiss)
}

func (c *Resolver) resolveAbsolute(raw, normalized string) (string, error) {
	rel := relToGitRoot(raw, c.opts.GitRoot)
	stored := storedUnresolvedPath(raw, rel, normalized)
	if !c.hasInventory() {
		return c.withoutInventory(raw, stored)
	}
	if rel == "" {
		return c.unresolved(raw, stored)
	}
	if exact := c.opts.Tree.ResolveExact(rel); exact != "" {
		c.stats.noteExact()
		return exact, nil
	}
	// Under the git root but untracked: keep the git-relative path, not a
	// slash-stripped absolute that looks like a tracked repo file.
	return c.unresolved(raw, rel)
}

func (c *Resolver) resolveRelative(raw, normalized string, stopOnManifestMiss bool) (string, error) {
	if !c.hasInventory() {
		return c.withoutInventory(raw, normalized)
	}
	if exact := c.opts.Tree.ResolveExact(normalized); exact != "" {
		c.stats.noteExact()
		return exact, nil
	}
	if exact, err := c.matchGoModule(normalized); err != nil || exact != "" {
		if err == nil && exact != "" {
			c.stats.noteExact()
		}
		return exact, err
	}
	// A non-empty module directory is authoritative. A miss must not unique-suffix
	// onto a sibling. A manifest at the repository root does not disable unique suffix.
	if prefixed := nonEmptyManifestRels(c.manifestRels); len(prefixed) > 0 {
		exact, err := c.matchManifestPrefixes(raw, normalized, prefixed)
		if err != nil || exact != "" {
			if err == nil && exact != "" {
				c.stats.noteExact()
			}
			return exact, err
		}
		if stopOnManifestMiss {
			return c.unresolved(raw, normalized)
		}
	}
	return c.resolveBySuffix(raw, normalized)
}

func (c *Resolver) resolveBySuffix(raw, normalized string) (string, error) {
	switch resolution := c.opts.Tree.ResolveWithOutcome(normalized); resolution.Kind {
	case env.PathResolutionExact:
		c.stats.noteExact()
		return resolution.Path, nil
	case env.PathResolutionUnique:
		if !strings.Contains(normalized, "/") && !c.opts.Rules.AllowBasenameMatch {
			if c.opts.Patch {
				return "", fmt.Errorf(
					"patch coverage path %q matched %q by basename only; refusing unique-suffix match",
					raw, resolution.Path,
				)
			}
			c.stats.noteBasename(raw, resolution.Path, normalized)
			return normalized, nil
		}
		c.stats.noteSuffix(raw, resolution.Path)
		return resolution.Path, nil
	case env.PathResolutionAmbiguous:
		return "", ambiguousPathError(raw, resolution.Candidates)
	default:
		return c.unresolved(raw, normalized)
	}
}

func (c *Resolver) hasInventory() bool {
	return c.opts.Tree != nil && c.opts.Tree.Available()
}

// withoutInventory fails patch coverage and keeps stored in full coverage.
func (c *Resolver) withoutInventory(raw, stored string) (string, error) {
	if c.opts.Patch {
		return "", fmt.Errorf("patch coverage path %q cannot be resolved: git file inventory is unavailable", raw)
	}
	return stored, nil
}

// emptyPath fails patch coverage and skips the file in full coverage.
func (c *Resolver) emptyPath(raw string) (string, error) {
	if c.opts.Patch {
		return "", fmt.Errorf("patch coverage path %q is empty", raw)
	}
	return "", nil
}

func (c *Resolver) unresolved(raw, stored string) (string, error) {
	if c.opts.Patch {
		return "", fmt.Errorf("patch coverage path %q was not found in the repository", raw)
	}
	c.stats.noteNotFound(raw, stored)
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

func (c *Resolver) matchGoModule(normalized string) (string, error) {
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

func (c *Resolver) matchManifestPrefixes(raw, normalized string, rels []string) (string, error) {
	if HasParentTraversal(normalized) {
		return "", nil
	}
	var matches []string
	for _, rel := range rels {
		if rel != "" && HasParentTraversal(rel) {
			continue
		}
		candidate := normalized
		if rel != "" {
			candidate = path.Join(rel, normalized)
		}
		if HasParentTraversal(candidate) {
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

func (c *Resolver) finishChoice(path string, err error) (Choice, error) {
	if err != nil {
		if !c.opts.Patch && isAmbiguousPath(err) {
			var ambiguous *AmbiguousError
			if errors.As(err, &ambiguous) {
				c.stats.noteDropped(ambiguous.Raw)
			}
			hlog.Warn("dropping the file", "err", err.Error())
			return Choice{Skip: true}, nil
		}
		return Choice{}, err
	}
	if path == "" {
		return Choice{Skip: true}, nil
	}
	return Choice{Path: path}, nil
}
