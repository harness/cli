// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"path"
	"path/filepath"
	"strings"
)

func normalizeRepoPath(raw string) string {
	cleaned := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if cleaned == "" {
		return ""
	}
	absolute := strings.HasPrefix(cleaned, "/") || filepath.IsAbs(raw)
	cleaned = path.Clean(cleaned)
	if absolute {
		cleaned = strings.TrimPrefix(cleaned, "/")
	}
	cleaned = strings.TrimPrefix(cleaned, "./")
	if cleaned == "." || cleaned == "" {
		return ""
	}
	return cleaned
}

// repoRelativePath is normalizeRepoPath for a path that must not leave the
// repository: one with a ".." segment yields "".
func repoRelativePath(raw string) string {
	if hasParentTraversal(raw) {
		return ""
	}
	return normalizeRepoPath(raw)
}

// hasParentTraversal reports a ".." segment under either path separator.
func hasParentTraversal(filePath string) bool {
	for _, segment := range strings.Split(strings.ReplaceAll(filePath, "\\", "/"), "/") {
		if segment == ".." {
			return true
		}
	}
	return false
}

func relToGitRoot(raw, gitRoot string) string {
	if gitRoot == "" || !filepath.IsAbs(raw) {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(gitRoot); err == nil {
		gitRoot = resolved
	}
	if resolved, err := filepath.EvalSymlinks(raw); err == nil {
		raw = resolved
	}
	rel, err := filepath.Rel(gitRoot, raw)
	if err != nil || rel == "." || rel == "" || hasParentTraversal(rel) {
		return ""
	}
	return filepath.ToSlash(rel)
}

// repositoryRelative reports whether dir is inside gitRoot. An empty
// rel means dir is the repository root.
func repositoryRelative(dir, gitRoot string) (string, bool) {
	if gitRoot == "" {
		return "", false
	}
	dir = resolvedDir(dir)
	gitRoot = resolvedDir(gitRoot)
	rel, err := filepath.Rel(gitRoot, dir)
	if err != nil || hasParentTraversal(rel) {
		return "", false
	}
	if rel == "." {
		return "", true
	}
	return filepath.ToSlash(rel), true
}

func resolvedDir(dir string) string {
	if dir == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	return dir
}
