// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"os"
	"os/exec"
	"path/filepath"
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

func TestEmbeddedMetricValidationWithHarnessEvals0294(t *testing.T) {
	python := os.Getenv("AIEVALS_METRIC_CATALOG_PYTHON")
	if python == "" {
		t.Skip("set AIEVALS_METRIC_CATALOG_PYTHON to Python with harness-evals==0.29.4")
	}
	// Validate a minimal loaded tree with the SDK factory, no runner install required.
	const tree = `
from importlib.metadata import version
from types import SimpleNamespace as ns
import json
import sys
assert version("harness-evals") == "0.29.4"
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
