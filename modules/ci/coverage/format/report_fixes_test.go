// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/parquet-go/parquet-go"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
)

func TestCoverageReportFixPatterns(t *testing.T) {
	tests := []struct {
		name      string
		filename  string
		contents  string
		wantLines []uint32
		wantEOF   uint32
	}{
		{
			name:      "kotlin includes block comments and eof",
			filename:  "sample.kt",
			contents:  "{\nval x = 1\n/*\ninside\n*/\n}\nval z = 3\n",
			wantLines: []uint32{1, 3, 4, 5, 6},
			wantEOF:   7,
		},
		{
			name:      "go includes blank comments brackets and function braces",
			filename:  "sample.go",
			contents:  "\n// comment\nfunc {\n{\n)\n/*\ninside\n*/\npackage p\n",
			wantLines: []uint32{1, 2, 3, 4, 6, 7, 8},
		},
		{
			name:      "dart only fixes brackets",
			filename:  "sample.dart",
			contents:  "{\nvalue\n[\n]\n",
			wantLines: []uint32{1},
		},
		{
			name:      "php fixes lists and end brackets",
			filename:  "sample.php",
			contents:  "{\n[\n]\n);\n$value\n",
			wantLines: []uint32{1, 2, 3, 4},
		},
		{
			name:      "lcov markers exclude their range",
			filename:  "sample.cpp",
			contents:  "\n{\n// LCOV_EXCL_START\nignored\n// LCOV_EXCL_END\nint x;\n",
			wantLines: []uint32{1, 2, 3, 4, 5},
		},
		{
			name:     "empty kotlin file has zero eof",
			filename: "empty.kt",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), tt.filename)
			if err := os.WriteFile(filename, []byte(tt.contents), 0o644); err != nil {
				t.Fatal(err)
			}
			got := readReportFixes(filename, reportFixPatternsByExtension[path.Ext(tt.filename)])
			if got.eof != tt.wantEOF {
				t.Errorf("eof = %d, want %d", got.eof, tt.wantEOF)
			}
			var lines []uint32
			for line := range got.lines {
				lines = append(lines, line)
			}
			slices.Sort(lines)
			if !reflect.DeepEqual(lines, tt.wantLines) {
				t.Errorf("ignored lines = %v, want %v", lines, tt.wantLines)
			}
		})
	}
}

func TestCoverageReportFixPatterns_CPPFamilyAndInvalidInputs(t *testing.T) {
	for _, extension := range []string{".c", ".cpp", ".cxx", ".h", ".hpp", ".m", ".swift", ".vala"} {
		t.Run(extension, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "source"+extension)
			if err := os.WriteFile(filename, []byte("\n{}\nvalue\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			got := readReportFixes(filename, reportFixPatternsByExtension[extension])
			if _, ok := got.lines[1]; !ok {
				t.Error("blank line was not ignored")
			}
			if _, ok := got.lines[3]; ok {
				t.Error("executable line was ignored")
			}
		})
	}

	t.Run("invalid utf8 disables fixes for the file", func(t *testing.T) {
		filename := filepath.Join(t.TempDir(), "invalid.go")
		if err := os.WriteFile(filename, []byte{0xff, '\n', '{', '}'}, 0o644); err != nil {
			t.Fatal(err)
		}
		if got := readReportFixes(filename, reportFixPatternsByExtension[".go"]); len(got.lines) != 0 {
			t.Errorf("ignored lines = %v, want none", got.lines)
		}
	})

	t.Run("unsupported files are not read", func(t *testing.T) {
		fixer := newReportFixer(t.TempDir())
		if got := fixer.forFile("missing.py"); len(got.lines) != 0 {
			t.Errorf("ignored lines = %v, want none", got.lines)
		}
	})

	t.Run("lcov directives must start at the first character", func(t *testing.T) {
		filename := filepath.Join(t.TempDir(), "source.cpp")
		contents := "const char *s = \"// LCOV_EXCL_START\";\n" +
			"  // LCOV_EXCL_START\n" +
			"// LCOV_EXCL_START\nignored\n// LCOV_EXCL_STOP\n"
		if err := os.WriteFile(filename, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
		got := readReportFixes(filename, reportFixPatternsByExtension[".cpp"])
		_, line1Ignored := got.lines[1]
		_, line2Ignored := got.lines[2]
		if len(got.lines) != 3 || line1Ignored || line2Ignored {
			t.Errorf("ignored lines = %v, want only the directive range on lines 3-5", got.lines)
		}
	})

	t.Run("oversized files are skipped", func(t *testing.T) {
		filename := filepath.Join(t.TempDir(), "large.go")
		if err := os.WriteFile(filename, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(filename, maxReportFixSourceSize+1); err != nil {
			t.Fatal(err)
		}
		if got := readReportFixes(filename, reportFixPatternsByExtension[".go"]); len(got.lines) != 0 {
			t.Errorf("ignored lines = %v, want none", got.lines)
		}
	})
}

func TestCoverageWriteParquet_ReportFixesDefaultAndDisabled(t *testing.T) {
	withReportFixRepository(t, "pkg/file.go", "package pkg\n\n// comment\nfunc {\n}\nvar X = 1\n")
	input := "mode: set\npkg/file.go:1.1,6.1 1 1\n"
	tests := []struct {
		name      string
		opts      []WriteOption
		wantLines []uint32
	}{
		{name: "default enabled", wantLines: []uint32{1, 6}},
		{name: "explicitly disabled", opts: []WriteOption{WithReportFixes(false)}, wantLines: []uint32{1, 2, 3, 4, 5, 6}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			opts := append(tt.opts, WithPathResolver(env.NewTree([]string{"pkg/file.go"})))
			if _, err := Write("owner/repo", FormatGo, strings.NewReader(input), &buf, opts...); err != nil {
				t.Fatalf("Write: %v", err)
			}
			records := readReportFixLineRecords(t, buf.Bytes())
			var lines []uint32
			for _, record := range records {
				lines = append(lines, record.LineNumber)
			}
			if !reflect.DeepEqual(lines, tt.wantLines) {
				t.Errorf("output lines = %v, want %v", lines, tt.wantLines)
			}
		})
	}
}

func TestCoverageWriteTIRunner_ReportFixes(t *testing.T) {
	withReportFixRepository(t, "src/file.go", "package pkg\n\n// comment\nfunc {\n}\nvar X = 1\n")
	report := tiReportOf([2]string{"src/file.go", `{"line_numbers":[1,2,3,4,5,6],"covered_line_numbers":[1,2,3,4,5,6]}`})
	tests := []struct {
		name      string
		opts      []WriteOption
		wantLines []uint32
	}{
		{name: "default enabled", wantLines: []uint32{1, 6}},
		{name: "explicitly disabled", opts: []WriteOption{WithReportFixes(false)}, wantLines: []uint32{1, 2, 3, 4, 5, 6}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := append(tt.opts, WithPathResolver(env.NewTree([]string{"src/file.go"})))
			_, records, err := writeTI(t, report, opts...)
			if err != nil {
				t.Fatalf("Write: %v", err)
			}
			if len(records) != 1 {
				t.Fatalf("records = %d, want 1", len(records))
			}
			if !reflect.DeepEqual(records[0].ExecutableLines, tt.wantLines) ||
				!reflect.DeepEqual(records[0].HitLines, tt.wantLines) {
				t.Errorf("record = %+v, want lines %v", records[0], tt.wantLines)
			}
		})
	}
}

func TestCoverageReportFixer_FilterDiffByFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file.go"), []byte("package pkg\n\n// comment\nvar X = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fixer := newReportFixer(dir)
	got := fixer.filterDiffByFile(map[string][]uint32{"file.go": {1, 2, 3, 4}})
	if want := []uint32{1, 4}; !reflect.DeepEqual(got["file.go"], want) {
		t.Errorf("diff lines = %v, want %v", got["file.go"], want)
	}
}

func TestCoverageWriteTIRunner_ReportFixesDiffByFile(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test.com",
		)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	run("init", "-q", "-b", "main")
	filename := filepath.Join(dir, "src/untested.go")
	if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte("package pkg\nvar X = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "src/untested.go")
	run("commit", "-m", "base")
	baseCmd := exec.Command("git", "rev-parse", "HEAD")
	baseCmd.Dir = dir
	baseOutput, err := baseCmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	baseSHA := strings.TrimSpace(string(baseOutput))
	if err := os.WriteFile(filename, []byte("package pkg\n\n// comment\nvar X = 1\nvar Y = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "src/untested.go")
	run("commit", "-m", "add source lines")
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name      string
		opts      []WriteOption
		wantLines []uint32
	}{
		{name: "default enabled", wantLines: []uint32{5}},
		{name: "explicitly disabled", opts: []WriteOption{WithReportFixes(false)}, wantLines: []uint32{2, 3, 5}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := append(tt.opts,
				WithPatch(true),
				WithDiff(baseSHA, "HEAD"),
				WithPathResolver(env.NewTree([]string{"src/untested.go"})),
			)
			enc, _, err := writeTI(t, `{"tests":[]}`, opts...)
			if err != nil {
				t.Fatalf("Write: %v", err)
			}
			if got := enc.DiffByFile["src/untested.go"]; !reflect.DeepEqual(got, tt.wantLines) {
				t.Errorf("diff lines = %v, want %v", got, tt.wantLines)
			}
		})
	}
}

func withReportFixRepository(t *testing.T, filename, contents string) {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, output)
	}
	fullPath := filepath.Join(dir, filename)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullPath, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
}

func readReportFixLineRecords(t *testing.T, data []byte) []LineRecord {
	t.Helper()
	reader := parquet.NewGenericReader[LineRecord](bytes.NewReader(data))
	defer func() { _ = reader.Close() }()
	var records []LineRecord
	buffer := make([]LineRecord, 100)
	for {
		n, err := reader.Read(buffer)
		records = append(records, buffer[:n]...)
		if errors.Is(err, io.EOF) {
			return records
		}
		if err != nil {
			t.Fatalf("read parquet: %v", err)
		}
	}
}
