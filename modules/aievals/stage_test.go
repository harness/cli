// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestAtomicFilePermissionsSeparateDefinitionsAndRunnerState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not preserved on Windows")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := writeTreeFile(root, "agents/agent.yaml", []byte("definition")); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(filepath.Join(root, "handshake.json"), []byte("state")); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]os.FileMode{"agents/agent.yaml": 0o644, "handshake.json": 0o600} {
		info, err := os.Stat(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != mode {
			t.Errorf("%s mode = %o, want %o", path, got, mode)
		}
	}
}

func TestCommitFilesChecksCollisionsBeforeWriting(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "agents", "existing.yaml"), []byte("user content"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = commitFiles(root, map[string]string{
		"agents/existing.yaml": "generated content",
		"agents/new.yaml":      "new content",
	})
	if err == nil {
		t.Fatal("commitFiles() accepted a collision")
	}
	if _, statErr := os.Stat(filepath.Join(root, "agents", "new.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("collision wrote another pending file: %v", statErr)
	}
	if content, readErr := os.ReadFile(filepath.Join(root, "agents", "existing.yaml")); readErr != nil || string(content) != "user content" {
		t.Fatalf("collision changed existing file: %q (%v)", content, readErr)
	}
}

func TestCommitFilesWritesAgentEntrypointLastAndReportsPartialWrites(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeErr := errors.New("injected asset write failure")
	files := map[string]string{
		"agents/support/agent.yaml": "agent",
		"datasets/support.jsonl":    "dataset",
		"metric-sets/support.yaml":  "metric set",
	}
	var attempted []string
	result, err := commitFilesWithWriter(root, files, func(root, rel string, data []byte) error {
		attempted = append(attempted, rel)
		if rel == "metric-sets/support.yaml" {
			return writeErr
		}
		return writeTreeFile(root, rel, data)
	})
	if !errors.Is(err, writeErr) {
		t.Fatalf("commitFilesWithWriter() error = %v, want injected write failure", err)
	}
	if want := []string{"datasets/support.jsonl", "metric-sets/support.yaml"}; !reflect.DeepEqual(attempted, want) {
		t.Fatalf("write order = %v, want %v", attempted, want)
	}
	if want := []string{"datasets/support.jsonl"}; !reflect.DeepEqual(result.Wrote, want) {
		t.Fatalf("partial StageResult.Wrote = %v, want %v", result.Wrote, want)
	}
	if _, err := os.Stat(filepath.Join(root, "agents/support/agent.yaml")); !os.IsNotExist(err) {
		t.Fatalf("failed asset publication activated the agent entrypoint: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(root, "datasets/support.jsonl")); err != nil || string(body) != "dataset" {
		t.Fatalf("successful partial asset = %q, %v", body, err)
	}
}

func TestCommitFilesAcceptsIdenticalConcurrentWriteAndRetry(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const rel, body = "datasets/support.jsonl", "same content"
	writer := func(root, rel string, data []byte) error {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return err
		}
		return os.ErrExist
	}
	result, err := commitFilesWithWriter(root, map[string]string{rel: body}, writer)
	if err != nil || len(result.Wrote) != 0 || !reflect.DeepEqual(result.Identical, []string{rel}) {
		t.Fatalf("concurrent identical commit = %+v, %v", result, err)
	}
	result, err = commitFiles(root, map[string]string{rel: body})
	if err != nil || len(result.Wrote) != 0 || !reflect.DeepEqual(result.Identical, []string{rel}) {
		t.Fatalf("idempotent retry = %+v, %v", result, err)
	}
}

func TestCommitFilesRejectsCompetingDifferentFileOrSymlink(t *testing.T) {
	for _, tc := range []struct {
		name    string
		symlink bool
	}{
		{name: "different regular file"},
		{name: "symlink with identical target bytes", symlink: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			const rel, body = "datasets/support.jsonl", "candidate content"
			competitor := "competing content"
			if tc.symlink {
				competitor = body
			}
			writer := func(root, rel string, _ []byte) error {
				path := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					return err
				}
				if tc.symlink {
					target := filepath.Join(outside, "winner.jsonl")
					if err := os.WriteFile(target, []byte(competitor), 0o644); err != nil {
						return err
					}
					if err := os.Symlink(target, path); err != nil {
						return err
					}
				} else if err := os.WriteFile(path, []byte(competitor), 0o644); err != nil {
					return err
				}
				return os.ErrExist
			}
			result, err := commitFilesWithWriter(root, map[string]string{rel: body}, writer)
			if err == nil || len(result.Wrote) != 0 || len(result.Identical) != 0 {
				t.Fatalf("competing destination = %+v, %v; want rejection", result, err)
			}
			path := filepath.Join(root, filepath.FromSlash(rel))
			if tc.symlink {
				info, statErr := os.Lstat(path)
				if statErr != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("competing symlink changed: %v, %v", info, statErr)
				}
			} else if content, readErr := os.ReadFile(path); readErr != nil || string(content) != competitor {
				t.Fatalf("competing file changed to %q: %v", content, readErr)
			}
			if tc.symlink {
				content, readErr := os.ReadFile(filepath.Join(outside, "winner.jsonl"))
				if readErr != nil || string(content) != body {
					t.Fatalf("symlink target changed to %q: %v", content, readErr)
				}
			}
		})
	}
}

func TestStagingFailureReportsRetainedWrites(t *testing.T) {
	cause := errors.New("write failed")
	got := stagingFailureWithPartialWrites(cause, StageResult{Wrote: []string{"datasets/support.jsonl"}})
	for _, fragment := range []string{"write failed", "datasets/support.jsonl", "remain in place", "retry staging", "identical files are accepted"} {
		if !strings.Contains(got.Error(), fragment) {
			t.Errorf("staging failure %q does not include %q", got, fragment)
		}
	}
	if !errors.Is(got, cause) {
		t.Fatalf("wrapped staging error lost cause: %v", got)
	}
}

func TestStageRequiresPinnedExecutorBeforeWriting(t *testing.T) {
	repo := t.TempDir()
	result, err := Stage(repo, map[string]string{"agents/agent/agent.yaml": "content"}, "sh", nil)
	if err == nil || !strings.Contains(err.Error(), "pinned runner executor") || len(result.Wrote) != 0 {
		t.Fatalf("Stage() = %+v, %v; want missing pinned executor rejection", result, err)
	}
	entries, err := os.ReadDir(repo)
	if err != nil || len(entries) != 0 {
		t.Fatalf("rejected staging changed the repository: %v, %v", entries, err)
	}
}

func TestStageAllowsSymlinkedRepoPaths(t *testing.T) {
	for _, linkedRoot := range []bool{true, false} {
		name := "ancestor"
		if linkedRoot {
			name = "root"
		}
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			repo := filepath.Join(base, "workspace", "repo")
			if err := os.MkdirAll(repo, 0o755); err != nil {
				t.Fatal(err)
			}
			target := filepath.Dir(repo)
			if linkedRoot {
				target = repo
			}
			link := filepath.Join(base, "linked")
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("symlink creation unavailable: %v", err)
			}
			if !linkedRoot {
				link = filepath.Join(link, "repo")
			}
			const rel = "agents/agent/agent.yaml"
			const body = "validated content"
			run := func(_ string, args []string, _ []string, _ string) (CommandResult, error) {
				t.Helper()
				content, err := os.ReadFile(filepath.Join(args[len(args)-1], rel))
				if err != nil || string(content) != body {
					t.Fatalf("validator input = %q, %v", content, err)
				}
				return CommandResult{}, nil
			}
			result, err := Stage(link, map[string]string{rel: body}, "python", run)
			if err != nil || len(result.Wrote) != 1 || result.Wrote[0] != rel {
				t.Fatalf("Stage() = %+v, %v", result, err)
			}
			content, err := os.ReadFile(filepath.Join(repo, ".harness", "evals", rel))
			if err != nil || string(content) != body {
				t.Fatalf("staged content = %q, %v", content, err)
			}
			result, err = Stage(link, map[string]string{rel: body}, "python", run)
			if err != nil || len(result.Wrote) != 0 || len(result.Identical) != 1 || result.Identical[0] != rel {
				t.Fatalf("identical Stage() = %+v, %v", result, err)
			}
		})
	}
}

func TestStageRejectsSymlinksInsideRepoBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name, link, target string
		file               bool
		dangling           bool
	}{
		{name: "harness directory", link: ".harness"},
		{name: "evals directory", link: ".harness/evals"},
		{name: "nested directory outside repo", link: ".harness/evals/agents"},
		{name: "nested directory inside repo", link: ".harness/evals/agents", target: "internal"},
		{name: "identical file", link: ".harness/evals/agents/agent.yaml", file: true},
		{name: "dangling file", link: ".harness/evals/agents/agent.yaml", file: true, dangling: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			target := outside
			if tc.target != "" {
				target = filepath.Join(repo, tc.target)
				if err := os.MkdirAll(target, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tc.file {
				target = filepath.Join(outside, "agent.yaml")
				if !tc.dangling {
					if err := os.WriteFile(target, []byte("same content"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			link := filepath.Join(repo, tc.link)
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("symlink creation unavailable: %v", err)
			}
			snapshot := func(root string) string {
				t.Helper()
				var entries []string
				err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
					if err != nil {
						return err
					}
					entries = append(entries, path, entry.Type().String())
					if entry.Type().IsRegular() {
						body, err := os.ReadFile(path)
						if err != nil {
							return err
						}
						entries = append(entries, string(body))
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				return strings.Join(entries, "\x00")
			}
			repoBefore, outsideBefore := snapshot(repo), snapshot(outside)
			result, err := Stage(repo, map[string]string{
				"a-pending.yaml":    "must not write",
				"agents/agent.yaml": "same content",
			}, "python", func(string, []string, []string, string) (CommandResult, error) {
				return CommandResult{}, nil
			})
			if err == nil || !strings.Contains(err.Error(), "symlink") || len(result.Wrote) != 0 {
				t.Fatalf("Stage() = %+v, %v; want symlink rejection before writes", result, err)
			}
			if snapshot(repo) != repoBefore || snapshot(outside) != outsideBefore {
				t.Fatal("symlink rejection changed the repository or symlink target")
			}
		})
	}
}

func TestWriteTreeFileRejectsSymlinkedParent(t *testing.T) {
	// Check the fixture's symlink, not an ancestor of the OS temp directory.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "agents")); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	err = writeTreeFile(root, "agents/agent.yaml", []byte("must not write"))
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("writeTreeFile() error = %v, want symlink rejection", err)
	}
	if _, statErr := os.Stat(filepath.Join(outside, "agent.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("symlink target was written: %v", statErr)
	}
}

func TestStageFailureWithSDKLeavesExistingTreeValidAndNewAgentUnpublished(t *testing.T) {
	python := os.Getenv("AIEVALS_METRIC_CATALOG_PYTHON")
	if python == "" {
		t.Skip("set AIEVALS_METRIC_CATALOG_PYTHON to Python with harness-evals==0.29.4")
	}
	runPython := func(name string, args []string, _ []string, dir string) (CommandResult, error) {
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		if err != nil {
			return CommandResult{Code: 1, Stderr: string(output)}, nil
		}
		return CommandResult{}, nil
	}
	repo := t.TempDir()
	existing, err := sdkStageCandidateFiles(t, "existing-agent", "datasets/existing.jsonl", "metric-sets/existing.yaml", "existing-dataset")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Stage(repo, existing, python, runPython); err != nil {
		t.Fatalf("stage valid existing tree: %v", err)
	}
	candidate, err := sdkStageCandidateFiles(t, "new-agent", "datasets/new-agent.jsonl", "metric-sets/new-agent.yaml", "new-dataset")
	if err != nil {
		t.Fatal(err)
	}
	writeErr := errors.New("injected metric asset write failure")
	result, err := stageWithCommitWriter(repo, candidate, python, runPython, func(root, rel string, data []byte) error {
		if rel == "metric-sets/new-agent.yaml" {
			return writeErr
		}
		return writeTreeFile(root, rel, data)
	})
	if !errors.Is(err, writeErr) || !reflect.DeepEqual(result.Wrote, []string{"datasets/new-agent.jsonl"}) {
		t.Fatalf("failed Stage() = %+v, %v; want retained dataset and asset failure", result, err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".harness", "evals", "agents", "new-agent", "agent.yaml")); !os.IsNotExist(err) {
		t.Fatalf("failed asset publication left the new agent entrypoint: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".harness", "evals", "agents", "existing-agent", "agent.yaml")); err != nil {
		t.Fatalf("existing agent entrypoint was not preserved: %v", err)
	}
	args := ValidatorArgs(python, filepath.Join(repo, ".harness", "evals"))
	validated, err := runPython(args[0], args[1:], nil, repo)
	if err != nil || validated.Code != 0 {
		t.Fatalf("existing onboarding tree no longer validates after partial write: %+v, %v", validated, err)
	}
}

func TestStageValidatesCombinedOnboardingTreeWithSDK(t *testing.T) {
	python := os.Getenv("AIEVALS_METRIC_CATALOG_PYTHON")
	if python == "" {
		t.Skip("set AIEVALS_METRIC_CATALOG_PYTHON to Python with harness-evals==0.29.4")
	}
	runPython := func(name string, args []string, _ []string, dir string) (CommandResult, error) {
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		if err != nil {
			return CommandResult{Code: 1, Stderr: string(output)}, nil
		}
		return CommandResult{}, nil
	}
	for _, tc := range []struct {
		name        string
		candidateDS string
		wantError   bool
	}{
		{name: "duplicate identifier at another path", candidateDS: "datasets/other.jsonl", wantError: true},
		{name: "shared identifier and same path", candidateDS: "datasets/shared.jsonl"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			existing, err := sdkStageCandidateFiles(t, "existing-agent", "datasets/shared.jsonl", "metric-sets/existing.yaml", "shared-dataset")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Stage(repo, existing, python, runPython); err != nil {
				t.Fatalf("stage valid existing agent: %v", err)
			}
			candidate, err := sdkStageCandidateFiles(t, "new-agent", tc.candidateDS, "metric-sets/new.yaml", "shared-dataset")
			if err != nil {
				t.Fatal(err)
			}
			_, err = Stage(repo, candidate, python, runPython)
			if tc.wantError {
				if err == nil {
					t.Fatal("Stage() accepted separately valid agents with a duplicated dataset identifier")
				}
				if _, statErr := os.Stat(filepath.Join(repo, ".harness", "evals", "agents", "new-agent", "agent.yaml")); !os.IsNotExist(statErr) {
					t.Fatalf("rejected combined tree wrote the candidate agent: %v", statErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Stage() rejected a shared identifier at the same path: %v", err)
			}
		})
	}
}

func sdkStageCandidateFiles(t *testing.T, agent, dataset, metricSet, datasetID string) (map[string]string, error) {
	t.Helper()
	wire := cloneValue(CanonicalOnboardingV1Candidate()).(map[string]any)
	wire["identifier"] = agent
	wire["name"] = displayName(agent)
	wire["candidate"].(map[string]any)["id"] = agent
	eval := wire["evals"].([]any)[0].(map[string]any)
	eval["identifier"] = agent + "-eval"
	eval["name"] = displayName(agent)
	eval["dataset"] = dataset
	eval["dataset_identifier"] = datasetID
	eval["metric_set"] = metricSet
	suite := wire["suite"].(map[string]any)
	suite["identifier"] = agent + "-suite"
	suite["evals"] = []any{agent + "-eval"}
	wire["metrics"] = []any{map[string]any{"kind": "contains", "threshold": 0.8}}
	files, err := v1TreeFiles(Candidate{
		Wire: wire,
		Cases: []SampleCase{{
			ID: "case-1", Input: json.RawMessage(`{"text":"hello"}`), Expected: "world",
		}},
	}, map[string]MetricDefinition{"contains": {Type: "heuristic", Dimension: "correctness", Supported: true}})
	return files, err
}

func TestStageRejectsDifferingExistingCandidateBeforeValidation(t *testing.T) {
	repo := t.TempDir()
	evals := filepath.Join(repo, ".harness", "evals")
	if err := os.MkdirAll(filepath.Join(evals, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(evals, "agents", "existing.yaml"), []byte("existing"), 0o644); err != nil {
		t.Fatal(err)
	}
	called := false
	result, err := Stage(repo, map[string]string{
		"agents/existing.yaml": "candidate",
		"agents/new.yaml":      "new",
	}, "python", func(string, []string, []string, string) (CommandResult, error) {
		called = true
		return CommandResult{}, nil
	})
	if err == nil || called || len(result.Collisions) != 1 || result.Collisions[0] != "agents/existing.yaml" {
		t.Fatalf("Stage() = %+v, %v; validator called %v, want collision before validation", result, err, called)
	}
	if _, statErr := os.Stat(filepath.Join(evals, "agents", "new.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("collision wrote a different candidate file: %v", statErr)
	}
}

func TestStageRejectsUnsafeExistingTreeBeforeValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		create func(*testing.T, string)
	}{
		{
			name: "internal symlink",
			create: func(t *testing.T, path string) {
				t.Helper()
				if err := os.Symlink(t.TempDir(), path); err != nil {
					t.Skipf("symlink creation unavailable: %v", err)
				}
			},
		},
		{
			name: "special file",
			create: func(t *testing.T, path string) {
				t.Helper()
				if runtime.GOOS == "windows" {
					t.Skip("named pipes are unavailable in this test on Windows")
				}
				if err := exec.Command("mkfifo", path).Run(); err != nil {
					t.Skipf("cannot create named pipe: %v", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			unsafePath := filepath.Join(repo, ".harness", "evals", "agents", "unsafe")
			if err := os.MkdirAll(filepath.Dir(unsafePath), 0o755); err != nil {
				t.Fatal(err)
			}
			tc.create(t, unsafePath)
			called := false
			_, err := Stage(repo, map[string]string{"agents/new.yaml": "new"}, "python", func(string, []string, []string, string) (CommandResult, error) {
				called = true
				return CommandResult{}, nil
			})
			if err == nil || called {
				t.Fatalf("Stage() error = %v, validator called %v; want unsafe-tree rejection first", err, called)
			}
			if _, statErr := os.Stat(filepath.Join(repo, ".harness", "evals", "agents", "new.yaml")); !os.IsNotExist(statErr) {
				t.Fatalf("unsafe-tree rejection wrote a candidate file: %v", statErr)
			}
		})
	}
}

func TestWriteTreeFileDoesNotReplaceConcurrentWinner(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	ready := make(chan struct{}, 2)
	results := make(chan struct {
		body string
		err  error
	}, 2)
	for _, body := range []string{"first", "second"} {
		body := body
		go func() {
			ready <- struct{}{}
			<-start
			results <- struct {
				body string
				err  error
			}{body: body, err: writeTreeFile(root, "agents/winner.yaml", []byte(body))}
		}()
	}
	<-ready
	<-ready
	close(start)
	outcomes := []struct {
		body string
		err  error
	}{<-results, <-results}
	var successes int
	for _, outcome := range outcomes {
		if outcome.err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent publishers succeeded %d times, want exactly once: %+v", successes, outcomes)
	}
	content, err := os.ReadFile(filepath.Join(root, "agents", "winner.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "first" && string(content) != "second" {
		t.Fatalf("published content = %q, not one intact winner", content)
	}
}

func TestEmbeddedMetricValidationWithHarnessEvals0295(t *testing.T) {
	python := os.Getenv("AIEVALS_METRIC_CATALOG_PYTHON")
	if python == "" {
		t.Skip("set AIEVALS_METRIC_CATALOG_PYTHON to Python with harness-evals==0.29.5")
	}
	// Validate a minimal loaded tree with the SDK factory, no runner install required.
	const tree = `
from importlib.metadata import version
from types import SimpleNamespace as ns
import json
import sys
assert version("harness-evals") == "0.29.5"
metric = ns(module_path=None, config=json.loads(sys.argv[1]), kind="schema_validation",
            metric_type="heuristic", score_name="schema", threshold=0, dimension="correctness")
evaluation = ns(metric_set=ns(entries=[metric]))
tree = ns(agents={"agent": ns(evals={"eval": evaluation})})
`
	for _, tc := range []struct {
		name, config string
		wantError    bool
	}{
		{"with required schema", `{"options":{"schema":{"type":"object"}}}`, false},
		{"without required schema", `{}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(python, "-I", "-c", tree+metricValidationSnippet, tc.config)
			cmd.Env = []string{}
			output, err := cmd.CombinedOutput()
			if tc.wantError {
				if err == nil || !strings.Contains(string(output), "'schema'") {
					t.Fatalf("embedded validator did not report the missing schema: %v", err)
				}
			} else if err != nil {
				t.Fatalf("embedded validator rejected valid schema options: %v", err)
			}
		})
	}
}
