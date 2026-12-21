// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package env

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCoverageParseDiff_MultiFileMultiHunk(t *testing.T) {
	diff := `diff --git a/foo.go b/foo.go
index 0000000..1111111 100644
--- a/foo.go
+++ b/foo.go
@@ -1,0 +2,3 @@
+line2
+line3
+line4
@@ -10 +12 @@
-old
+new
diff --git a/bar.go b/bar.go
index 0000000..2222222 100644
--- /dev/null
+++ b/bar.go
@@ -0,0 +1 @@
+hello
`
	result, err := parseDiff(diff)
	if err != nil {
		t.Fatalf("parseDiff() error = %v", err)
	}
	wantFoo := map[uint32]bool{2: true, 3: true, 4: true, 12: true}
	for line, want := range wantFoo {
		if result["foo.go"][line] != want {
			t.Errorf("foo.go line %d = %v, want %v", line, result["foo.go"][line], want)
		}
	}
	if len(result["foo.go"]) != len(wantFoo) {
		t.Errorf("foo.go changed lines = %v, want %v", result["foo.go"], wantFoo)
	}
	if !result["bar.go"][1] {
		t.Errorf("bar.go line 1 not marked changed")
	}
}

func TestCoverageParseDiff_EmptyDiffReturnsEmptyMap(t *testing.T) {
	result, err := parseDiff("")
	if err != nil {
		t.Fatalf("parseDiff() error = %v", err)
	}
	if len(result) != 0 {
		t.Fatalf("result = %v, want empty map for an empty diff", result)
	}
}

func TestCoverageParseDiff_EqualCountHunk(t *testing.T) {
	diff := `diff --git a/foo.go b/foo.go
index 0000000..1111111 100644
--- a/foo.go
+++ b/foo.go
@@ -5,3 +5,3 @@
-a
-b
-c
+x
+y
+z
`
	result, err := parseDiff(diff)
	if err != nil {
		t.Fatalf("parseDiff() error = %v", err)
	}
	want := map[uint32]bool{5: true, 6: true, 7: true}
	for line, w := range want {
		if result["foo.go"][line] != w {
			t.Errorf("foo.go line %d = %v, want %v", line, result["foo.go"][line], w)
		}
	}
	if len(result["foo.go"]) != len(want) {
		t.Errorf("foo.go changed lines = %v, want %v", result["foo.go"], want)
	}
}

func TestCoverageParseDiff_Cases(t *testing.T) {
	tests := []struct {
		name    string
		diff    string
		want    map[string]map[uint32]bool
		wantErr bool
	}{
		{
			name: "deleted file has no entry",
			diff: "diff --git a/old.go b/old.go\ndeleted file mode 100644\n--- a/old.go\n+++ /dev/null\n" +
				"@@ -1,2 +0,0 @@\n-a\n-b\n",
			want: map[string]map[uint32]bool{},
		},
		{
			name: "added line starting with ++ stays in its file",
			diff: "diff --git a/foo.go b/foo.go\n--- a/foo.go\n+++ b/foo.go\n@@ -1,0 +2,2 @@\n+++ x\n+y\n",
			want: map[string]map[uint32]bool{"foo.go": {2: true, 3: true}},
		},
		{
			name: "pure deletion marks no lines",
			diff: "diff --git a/foo.go b/foo.go\n--- a/foo.go\n+++ b/foo.go\n@@ -4,2 +3,0 @@\n-a\n-b\n",
			want: map[string]map[uint32]bool{"foo.go": {}},
		},
		{
			name: "path with a space has its trailing tab dropped",
			diff: "diff --git a/my file.go b/my file.go\n--- a/my file.go\t\n+++ b/my file.go\t\n@@ -1 +1 @@\n-a\n+b\n",
			want: map[string]map[uint32]bool{"my file.go": {1: true}},
		},
		{
			name: "quoted path is unquoted",
			diff: "diff --git \"a/caf\\303\\251.go\" \"b/caf\\303\\251.go\"\n--- \"a/caf\\303\\251.go\"\n" +
				"+++ \"b/caf\\303\\251.go\"\n@@ -1 +1 @@\n-a\n+b\n",
			want: map[string]map[uint32]bool{"café.go": {1: true}},
		},
		{
			name:    "malformed new range",
			diff:    "diff --git a/foo.go b/foo.go\n--- a/foo.go\n+++ b/foo.go\n@@ -1 +x,2 @@\n+a\n",
			wantErr: true,
		},
		{
			name:    "missing new range",
			diff:    "diff --git a/foo.go b/foo.go\n--- a/foo.go\n+++ b/foo.go\n@@ -1 @@\n+a\n",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseDiff(tt.diff)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseDiff() = %v, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseDiff() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("parseDiff() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCoverageGetMergeBase_InvalidRefErrors(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	cmd := exec.Command("git", "init", "-b", "main")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}

	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(oldWD) }()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	if _, err := GetMergeBase("does-not-exist", "HEAD"); err == nil {
		t.Fatal("GetMergeBase() error = nil, want error for a nonexistent ref")
	}
}

func TestCoverageChangedLines_SameRevisionShortCircuits(t *testing.T) {
	result, err := ChangedLines("abc123", "abc123")
	if err != nil {
		t.Fatalf("ChangedLines() error = %v", err)
	}
	if len(result) != 0 {
		t.Fatalf("result = %v, want empty map when base == head", result)
	}
}

func TestCoverageChangedLines_EmptyBaseRevIsError(t *testing.T) {
	if _, err := ChangedLines("", "HEAD"); err == nil {
		t.Fatal("ChangedLines() error = nil, want error for empty baseRev")
	}
}

func TestCoverageChangedLines_AgainstRealRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	run("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "foo.go"), []byte("package foo\n\nfunc A() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "foo.go")
	run("commit", "-m", "base")

	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = dir
	baseSHA, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "foo.go"), []byte("package foo\n\nfunc A() {}\n\nfunc B() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "foo.go")
	run("commit", "-m", "add B")

	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(oldWD) }()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	result, err := ChangedLines(string(trimNewline(baseSHA)), "HEAD")
	if err != nil {
		t.Fatalf("ChangedLines() error = %v", err)
	}
	if !result["foo.go"][5] {
		t.Fatalf("result = %v, want foo.go line 5 (func B) marked changed", result)
	}
}

// The repo's own config overrides the TestMain isolation, the way a user's config would.
func TestCoverageChangedLines_IgnoresUserDiffConfig(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	for _, kv := range [][2]string{
		{"color.ui", "always"},
		{"diff.noprefix", "true"},
		{"diff.relative", "true"},
		{"diff.external", "false"},
		{"core.quotePath", "true"},
	} {
		runGit(t, dir, "config", kv[0], kv[1])
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := []string{"top.go", "my file.go", "café.go"}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("a\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "base")
	baseSHA := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("a\nb\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, dir, "commit", "-am", "add b")
	// diff.relative only drops files outside the working directory.
	t.Chdir(filepath.Join(dir, "sub"))

	got, err := ChangedLines(baseSHA, "HEAD")
	if err != nil {
		t.Fatalf("ChangedLines() error = %v", err)
	}
	want := map[string]map[uint32]bool{}
	for _, name := range files {
		want[name] = map[uint32]bool{2: true}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ChangedLines() = %v, want %v", got, want)
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func trimNewline(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}
