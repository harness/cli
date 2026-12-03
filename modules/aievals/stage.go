// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ValidatorSnippet is the D2 loader invocation. sys.argv[1] is a .harness/evals directory.
var ValidatorSnippet = "import sys\nfrom ai_evals.onboarding.load import load_onboarding_tree\ntree = load_onboarding_tree(sys.argv[1])\n" + metricValidationSnippet

//go:embed metric_validate.py
var metricValidationSnippet string

// ValidatorArgs is the subprocess the staging step runs.
func ValidatorArgs(python, evalsRoot string) []string {
	return []string{python, "-I", "-c", ValidatorSnippet, evalsRoot}
}

// OnboardArgs is the D2 local/live command.
func OnboardArgs(bin, root, agent, environment string) []string {
	if environment == "" {
		environment = "local"
	}
	return []string{bin, OnboardCommand, "--root", root, "--agent", agent, "--environment", environment}
}

// CommandResult is one subprocess invocation.
type CommandResult struct {
	Stdout string
	Stderr string
	Code   int
}

// CommandFunc runs a subprocess. dir and env may be empty.
type CommandFunc func(name string, args []string, env []string, dir string) (CommandResult, error)

// StageResult reports which destination files were written or left unchanged.
type StageResult struct {
	Wrote      []string
	Identical  []string
	Collisions []string
}

const maxProtectedTreeEntries = 10000

// Stage validates a merged snapshot but publishes only the candidate files.
// Callers must supply the pinned runner executor; staging never launches an arbitrary binary.
func Stage(repo string, files map[string]string, python string, run CommandFunc) (StageResult, error) {
	return stageWithCommitWriter(repo, files, python, run, writeTreeFile)
}

func stageWithCommitWriter(repo string, files map[string]string, python string, run CommandFunc, writeFile func(string, string, []byte) error) (StageResult, error) {
	if len(files) == 0 {
		return StageResult{}, fmt.Errorf("no candidate files to stage")
	}
	if run == nil {
		return StageResult{}, fmt.Errorf("staging requires the pinned runner executor")
	}
	repoRoot, err := canonicalRepoRoot(repo)
	if err != nil {
		return StageResult{}, err
	}
	destRoot := filepath.Join(repoRoot, ".harness", "evals")
	existing, err := snapshotProtectedTree(destRoot)
	if err != nil {
		return StageResult{}, err
	}
	combined, candidates, result, err := overlayCandidateFiles(existing, files)
	if err != nil {
		return result, err
	}
	tmp, err := os.MkdirTemp("", "aievals-stage-")
	if err != nil {
		return StageResult{}, err
	}
	defer os.RemoveAll(tmp)
	// Resolve the private temp path without rejecting system aliases such as macOS /var.
	stagingDir, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		return StageResult{}, err
	}
	evals := filepath.Join(stagingDir, "repo", ".harness", "evals")
	rels := make([]string, 0, len(combined))
	for rel := range combined {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		if err := writeTreeFile(evals, rel, []byte(combined[rel])); err != nil {
			return StageResult{}, err
		}
	}
	args := ValidatorArgs(python, evals)
	validationResult, err := run(args[0], args[1:], nil, stagingDir)
	if err != nil {
		return StageResult{}, err
	}
	if validationResult.Code != 0 {
		msg := strings.TrimSpace(validationResult.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(validationResult.Stdout)
		}
		return StageResult{}, fmt.Errorf("onboarding validator failed: %s", msg)
	}
	return commitFilesWithWriter(destRoot, candidates, writeFile)
}

func canonicalRepoRoot(repo string) (string, error) {
	absolute, err := filepath.Abs(repo)
	if err != nil {
		return "", err
	}
	// Only the selected repo may be an alias; its protected tree must not be.
	return filepath.EvalSymlinks(absolute)
}

func snapshotProtectedTree(path string) (map[string]string, error) {
	tree := map[string]string{}
	if err := ensureNoSymlink(path); err != nil {
		return nil, err
	}
	rootInfo, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return tree, nil
	}
	if err != nil {
		return nil, err
	}
	if !rootInfo.IsDir() {
		return nil, fmt.Errorf("protected .harness/evals path is not a directory")
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	rootFile, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	openedRootInfo, statErr := rootFile.Stat()
	closeErr := rootFile.Close()
	if statErr != nil {
		return nil, statErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if !os.SameFile(rootInfo, openedRootInfo) {
		return nil, fmt.Errorf("protected .harness/evals root changed while opening")
	}
	var entries int
	var totalBytes int64
	err = fs.WalkDir(root.FS(), ".", func(rel string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if rel == "." {
			return nil
		}
		entries++
		if entries > maxProtectedTreeEntries {
			return fmt.Errorf("protected .harness/evals tree exceeds the entry limit")
		}
		info, err := root.Lstat(rel)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("protected .harness/evals tree contains a symlink: %s", rel)
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("protected .harness/evals tree contains a special file: %s", rel)
		}
		if info.Size() > int64(MaxMemberBytes) {
			return fmt.Errorf("protected .harness/evals file exceeds the size limit: %s", rel)
		}
		if info.Size() > int64(MaxExpandedBytes)-totalBytes {
			return fmt.Errorf("protected .harness/evals tree exceeds the total size limit")
		}
		file, err := root.Open(rel)
		if err != nil {
			return err
		}
		openedInfo, statErr := file.Stat()
		if statErr != nil || !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
			_ = file.Close()
			if statErr != nil {
				return statErr
			}
			return fmt.Errorf("protected .harness/evals file changed while being read: %s", rel)
		}
		data, readErr := io.ReadAll(io.LimitReader(file, int64(MaxMemberBytes)+1))
		closeErr := file.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		if len(data) > MaxMemberBytes {
			return fmt.Errorf("protected .harness/evals file exceeds the size limit: %s", rel)
		}
		if int64(len(data)) > int64(MaxExpandedBytes)-totalBytes {
			return fmt.Errorf("protected .harness/evals tree exceeds the total size limit")
		}
		tree[rel] = string(data)
		totalBytes += int64(len(data))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return tree, nil
}

func overlayCandidateFiles(existing, files map[string]string) (map[string]string, map[string]string, StageResult, error) {
	combined := make(map[string]string, len(existing)+len(files))
	for rel, body := range existing {
		combined[rel] = body
	}
	candidates := make(map[string]string, len(files))
	rels := make([]string, 0, len(files))
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	var result StageResult
	for _, rel := range rels {
		if err := relativeTreePath(rel); err != nil {
			return nil, nil, result, err
		}
		clean := filepath.ToSlash(filepath.Clean(rel))
		if clean == "." {
			return nil, nil, result, fmt.Errorf("candidate path must name a file")
		}
		body := files[rel]
		if previous, exists := candidates[clean]; exists {
			if previous != body {
				result.Collisions = append(result.Collisions, clean)
			}
			continue
		}
		candidates[clean] = body
		if previous, exists := combined[clean]; exists {
			if previous != body {
				result.Collisions = append(result.Collisions, clean)
			}
			continue
		}
		combined[clean] = body
	}
	if len(result.Collisions) > 0 {
		sort.Strings(result.Collisions)
		return nil, nil, result, fmt.Errorf("candidate paths conflict or destination differs: %s", strings.Join(result.Collisions, ", "))
	}
	return combined, candidates, result, nil
}

func writeTreeFile(root, rel string, data []byte) error {
	if err := relativeTreePath(rel); err != nil {
		return err
	}
	clean := filepath.Clean(rel)
	if clean == "." {
		return fmt.Errorf("candidate path must name a file")
	}
	dest := filepath.Join(root, clean)
	parent := filepath.Dir(dest)
	if err := ensureNoSymlink(dest); err != nil {
		return err
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	if err := ensureNoSymlink(dest); err != nil {
		return err
	}
	return writeAtomicNoReplace(dest, data, 0o644)
}

func commitFiles(destRoot string, files map[string]string) (StageResult, error) {
	return commitFilesWithWriter(destRoot, files, writeTreeFile)
}

func commitFilesWithWriter(destRoot string, files map[string]string, writeFile func(string, string, []byte) error) (StageResult, error) {
	var result StageResult
	if writeFile == nil {
		return result, fmt.Errorf("staging requires an atomic file writer")
	}
	type pending struct {
		rel  string
		body string
	}
	normalized := make(map[string]string, len(files))
	for rel, body := range files {
		if err := relativeTreePath(rel); err != nil {
			return result, err
		}
		clean := filepath.ToSlash(filepath.Clean(rel))
		if clean == "." {
			return result, fmt.Errorf("candidate path must name a file")
		}
		if previous, exists := normalized[clean]; exists && previous != body {
			result.Collisions = append(result.Collisions, clean)
			continue
		}
		normalized[clean] = body
	}
	if len(result.Collisions) > 0 {
		sort.Strings(result.Collisions)
		return result, fmt.Errorf("candidate paths conflict: %s", strings.Join(result.Collisions, ", "))
	}
	files = normalized
	var writes []pending
	rels := make([]string, 0, len(files))
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Slice(rels, func(i, j int) bool {
		iEntry, jEntry := isAgentEntrypoint(rels[i]), isAgentEntrypoint(rels[j])
		if iEntry != jEntry {
			return !iEntry
		}
		return rels[i] < rels[j]
	})
	for _, rel := range rels {
		body := files[rel]
		dest := filepath.Join(destRoot, filepath.Clean(rel))
		if err := ensureNoSymlink(dest); err != nil {
			return StageResult{}, err
		}
		existing, err := os.ReadFile(dest)
		if err != nil {
			if os.IsNotExist(err) {
				writes = append(writes, pending{rel, body})
				continue
			}
			return StageResult{}, err
		}
		if string(existing) == body {
			result.Identical = append(result.Identical, rel)
			continue
		}
		result.Collisions = append(result.Collisions, rel)
	}
	if len(result.Collisions) > 0 {
		return result, fmt.Errorf("destination differs and was left unchanged: %s", strings.Join(result.Collisions, ", "))
	}
	for _, item := range writes {
		if err := ensureNoSymlink(filepath.Join(destRoot, filepath.Dir(item.rel))); err != nil {
			return result, err
		}
	}
	for _, item := range writes {
		if err := writeFile(destRoot, item.rel, []byte(item.body)); err != nil {
			if !errors.Is(err, os.ErrExist) {
				return result, err
			}
			identical, verifyErr := existingRegularFileMatches(filepath.Join(destRoot, filepath.Clean(item.rel)), item.body)
			if verifyErr != nil {
				return result, verifyErr
			}
			if !identical {
				result.Collisions = append(result.Collisions, item.rel)
				return result, fmt.Errorf("destination appeared during staging and was left unchanged: %s", item.rel)
			}
			result.Identical = append(result.Identical, item.rel)
			continue
		}
		result.Wrote = append(result.Wrote, item.rel)
	}
	return result, nil
}

func isAgentEntrypoint(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	return len(parts) == 3 && parts[0] == "agents" && parts[2] == "agent.yaml"
}

func existingRegularFileMatches(path, expected string) (bool, error) {
	if err := ensureNoSymlink(path); err != nil {
		return false, err
	}
	before, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !before.Mode().IsRegular() {
		return false, fmt.Errorf("staging destination is not a regular file: %s", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		_ = file.Close()
		if err != nil {
			return false, err
		}
		return false, fmt.Errorf("staging destination changed while being checked: %s", path)
	}
	if opened.Size() != int64(len(expected)) {
		if err := file.Close(); err != nil {
			return false, err
		}
		return false, nil
	}
	data, readErr := io.ReadAll(io.LimitReader(file, int64(len(expected))+1))
	closeErr := file.Close()
	if readErr != nil {
		return false, readErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	if len(data) != len(expected) || string(data) != expected {
		return false, nil
	}
	if err := ensureNoSymlink(path); err != nil {
		return false, err
	}
	after, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if !after.Mode().IsRegular() || !os.SameFile(opened, after) {
		return false, fmt.Errorf("staging destination changed while being checked: %s", path)
	}
	return true, nil
}

func stagingFailureWithPartialWrites(err error, result StageResult) error {
	if err == nil || len(result.Wrote) == 0 {
		return err
	}
	return fmt.Errorf("%w; already-written files remain in place: %s. Resolve the write error and retry staging; identical files are accepted", err, strings.Join(result.Wrote, ", "))
}

func ensureNoSymlink(path string) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	volume := filepath.VolumeName(absolute)
	current := volume + string(filepath.Separator)
	rest := strings.TrimPrefix(absolute, current)
	for _, part := range strings.Split(rest, string(filepath.Separator)) {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("staging path contains a symlink: %s", current)
		}
	}
	return nil
}
