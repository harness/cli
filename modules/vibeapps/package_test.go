// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestDeployPackaging(t *testing.T) {
	t.Run("always excluded", func(t *testing.T) {
		for _, path := range []string{".git", ".git/config", ".harness/vibeapp.yaml", "node_modules/pkg/index.js"} {
			if !isAlwaysExcluded(path) {
				t.Errorf("%q was not excluded", path)
			}
		}
		for _, path := range []string{"index.html", "src/node_modules.txt", ".harness-example/file"} {
			if isAlwaysExcluded(path) {
				t.Errorf("%q was unexpectedly excluded", path)
			}
		}
	})

	t.Run("git files and ignores", func(t *testing.T) {
		root := t.TempDir()
		if output, err := exec.Command("git", "init", "--quiet", root).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, output)
		}
		files := map[string]string{
			".gitignore":                   "ignored.txt\n",
			"tracked.txt":                  "tracked",
			"included.txt":                 "untracked",
			"ignored.txt":                  "ignored",
			"node_modules/pkg/index.js":    "dependency",
			".harness/vibeapp.yaml":        "app_id: test\n",
			"nested/untracked-ignored.log": "included unless ignored",
			"nested/another-included.file": "included",
		}
		for name, contents := range files {
			path := filepath.Join(root, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatalf("create parent for %s: %v", name, err)
			}
			if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
		}
		if output, err := exec.Command("git", "-C", root, "add", ".gitignore", "tracked.txt").CombinedOutput(); err != nil {
			t.Fatalf("git add: %v: %s", err, output)
		}
		got, err := gitDeployFiles(root)
		if err != nil {
			t.Fatalf("gitDeployFiles: %v", err)
		}
		sort.Strings(got)
		want := []string{".gitignore", "included.txt", "nested/another-included.file", "nested/untracked-ignored.log", "tracked.txt"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("files = %v, want %v", got, want)
		}
	})

	t.Run("empty file list", func(t *testing.T) {
		root := t.TempDir()
		if output, err := exec.Command("git", "init", "--quiet", root).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, output)
		}
		if _, err := computeDeployFileStats(root); err == nil || !strings.Contains(err.Error(), "no files to deploy") {
			t.Fatalf("error = %v, want empty file list error", err)
		}
	})

	t.Run("not a git repo", func(t *testing.T) {
		t.Chdir(t.TempDir())
		if _, err := gitProjectRoot(); err == nil || !strings.Contains(err.Error(), "not inside a git working tree") {
			t.Fatalf("error = %v, want git working tree error", err)
		}
	})
}
