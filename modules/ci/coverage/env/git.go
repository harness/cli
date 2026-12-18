// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package env

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/harness/cli/v3/pkg/hlog"
)

// RefExists checks if a git ref (branch, tag, or commit) exists locally.
func RefExists(ref string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--verify", ref)
	err := cmd.Run()
	return err == nil
}

// netrcGitArgs returns git "-c" args that install an inline credential helper for
// https://$DRONE_NETRC_MACHINE, reading the Harness-injected DRONE_NETRC_* env vars.
// The secret is read by git's helper from the environment, so it never appears in argv.
// Returns nil when any of machine/username/password is unset (e.g. public repo, SSH).
func netrcGitArgs() []string {
	machine := os.Getenv("DRONE_NETRC_MACHINE")
	if machine == "" || os.Getenv("DRONE_NETRC_USERNAME") == "" || os.Getenv("DRONE_NETRC_PASSWORD") == "" {
		return nil
	}
	hlog.Debug("using DRONE_NETRC credentials for git fetch", "machine", machine)
	key := "credential.https://" + machine + ".helper"
	return []string{
		"-c", key + "=", // reset inherited helpers
		// printf, not echo: dash's echo expands backslash escapes and would mangle the password.
		"-c", key + `=!f() { printf 'username=%s\n' "$DRONE_NETRC_USERNAME"; printf 'password=%s\n' "$DRONE_NETRC_PASSWORD"; }; f`,
	}
}

// EnsureRefFetched ensures a ref is available locally, fetching it from
// origin if needed. Returns the ref name to use for git operations (may be
// prefixed with "origin/" if local branch doesn't exist). For refs like
// "origin/main", it will fetch from remote if not present. For refs like
// "main", it will try to fetch and return "origin/main" if local "main" does
// not exist. This function never fails - it logs warnings if fetch fails and
// returns the original ref.
func EnsureRefFetched(ref string) string {
	// If ref already exists locally, use it as-is
	if RefExists(ref) {
		hlog.Debug("ref exists locally", "ref", ref)
		return ref
	}

	hlog.Debug("ref not found locally, attempting to fetch", "ref", ref)

	// Determine what to fetch and what ref to use after fetching
	var fetchRef string
	var useRef string
	if strings.HasPrefix(ref, "origin/") {
		// ref is "origin/main", fetch the branch "main" from origin
		fetchRef = strings.TrimPrefix(ref, "origin/")
		useRef = ref // use "origin/main"
	} else {
		// ref is "main", fetch it from origin, then use "origin/main"
		fetchRef = ref
		useRef = "origin/" + ref
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Fetch the ref from origin
	hlog.Debug("running git fetch", "ref", fetchRef)
	args := append(netrcGitArgs(), "fetch", "origin", fetchRef)
	cmd := exec.CommandContext(ctx, "git", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		hlog.Debug("git fetch output", "output", string(out))
		hlog.Warn("failed to fetch ref, continuing anyway", "ref", ref, "err", err)
		return ref // return original ref, let subsequent commands fail with better error
	}

	hlog.Debug("successfully fetched ref", "ref", ref, "useRef", useRef)
	return useRef
}

// GetMergeBase returns the merge-base SHA between the base and head refs.
func GetMergeBase(base, head string) (string, error) {
	hlog.Debug("running git merge-base", "base", base, "head", head)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "merge-base", base, head)
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			hlog.Debug("git merge-base stderr", "stderr", string(exitErr.Stderr))
		}
		return "", fmt.Errorf("failed to get merge-base: %w", err)
	}
	result := strings.TrimSpace(string(out))
	hlog.Debug("merge-base result", "result", result)
	return result, nil
}

// RepositoryRoot returns the absolute path of the git repository root.
func RepositoryRoot() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to get git root: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// ChangedLines returns changed line numbers keyed by repository-relative
// path. baseRev is required - the revision to compare against (e.g., "main",
// "origin/main", or a commit SHA). headRev is optional. An empty head compares
// against HEAD. The comparison is triple-dot: changes head introduced since it
// diverged from base. When both are commit SHAs, the diff is more reproducible
// across environments.
func ChangedLines(baseRev, headRev string) (map[string]map[uint32]bool, error) {
	if baseRev == "" {
		return nil, fmt.Errorf("baseRev is required")
	}

	hlog.Debug("ChangedLines called", "baseRev", baseRev, "headRev", headRev)

	// If baseRev and headRev are the same commit, there's no diff
	if headRev != "" && baseRev == headRev {
		hlog.Debug("baseRev and headRev are the same commit, returning empty diff", "rev", baseRev)
		return make(map[string]map[uint32]bool), nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if headRev == "" {
		headRev = "HEAD"
	}

	// Use triple-dot to get only what headRev introduced since diverging from baseRev.
	// Two-dot ("git diff baseRev") would compare the working tree to baseRev directly,
	// picking up all commits on baseRev not yet merged into the current branch.
	hlog.Debug("running git diff", "base", baseRev, "head", headRev)
	// The flags pin the output parseDiff reads, whatever the user's git config says.
	cmd := exec.CommandContext(ctx, "git",
		"-c", "core.quotePath=false", "-c", "diff.relative=false",
		"diff", "--no-color", "--no-ext-diff", "--no-textconv",
		"--src-prefix=a/", "--dst-prefix=b/", "--unified=0",
		baseRev+"..."+headRev)

	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			hlog.Debug("git diff stderr", "stderr", string(exitErr.Stderr))
		}
		return nil, fmt.Errorf("failed to get git diff: %w", err)
	}

	return parseDiff(string(out))
}

// parseDiff returns the new-side line numbers each file's hunks touch. A deleted file has no entry.
func parseDiff(diffOutput string) (map[string]map[uint32]bool, error) {
	result := make(map[string]map[uint32]bool)
	var currentFile string
	// File headers sit between "diff --git" and the first hunk; later "+++" lines are content.
	inHeader := false

	for _, line := range strings.Split(diffOutput, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git"):
			currentFile = ""
			inHeader = true
		case inHeader && strings.HasPrefix(line, "+++ "):
			currentFile = newSidePath(line)
			if currentFile == "" {
				continue
			}
			if result[currentFile] == nil {
				result[currentFile] = make(map[uint32]bool)
			}
		case strings.HasPrefix(line, "@@"):
			inHeader = false
			if currentFile == "" {
				continue
			}
			start, count, err := parseHunkNewRange(line)
			if err != nil {
				return nil, err
			}
			for i := uint32(0); i < count; i++ {
				result[currentFile][start+i] = true
			}
		}
	}

	return result, nil
}

// newSidePath returns the path of a "+++ " header, or "" for /dev/null. Git adds a
// trailing tab to a path with a space, and C-quotes a path with special characters.
func newSidePath(header string) string {
	p := strings.TrimSuffix(strings.TrimPrefix(header, "+++ "), "\t")
	if strings.HasPrefix(p, `"`) {
		if unquoted, err := strconv.Unquote(p); err == nil {
			p = unquoted
		}
	}
	if p == "/dev/null" {
		return ""
	}
	return strings.TrimPrefix(p, "b/")
}

// parseHunkNewRange reads the "+start[,count]" range of "@@ -a,b +start,count @@". Count defaults to 1.
func parseHunkNewRange(header string) (uint32, uint32, error) {
	fields := strings.Fields(header)
	if len(fields) < 3 || !strings.HasPrefix(fields[2], "+") {
		return 0, 0, fmt.Errorf("malformed hunk header %q", header)
	}
	startStr, countStr, hasCount := strings.Cut(strings.TrimPrefix(fields[2], "+"), ",")
	start, err := strconv.ParseUint(startStr, 10, 32)
	if err != nil {
		return 0, 0, fmt.Errorf("malformed hunk header %q: %w", header, err)
	}
	count := uint64(1)
	if hasCount {
		if count, err = strconv.ParseUint(countStr, 10, 32); err != nil {
			return 0, 0, fmt.Errorf("malformed hunk header %q: %w", header, err)
		}
	}
	return uint32(start), uint32(count), nil
}
