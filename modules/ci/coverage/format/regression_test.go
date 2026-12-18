// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/parquet-go/parquet-go"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
)

// The regression set records what Write uploads today for each sample report.
// Refactors must leave these snapshots unchanged unless a change is intended.
// Regenerate with: go test ./modules/ci/coverage/format -run TestCoverageRegression -update
var updateRegression = flag.Bool("update", false, "rewrite testdata/regression golden files")

const regressionDir = "testdata/regression"

// regressionExcludes are representative repository settings: a glob that
// drops whole files and a regex that breaks a JaCoCo path tie.
var regressionExcludes = []string{"generated/**", "regex:^svc/"}

// regressionBaseFiles are tracked in the base commit. Each holds 20 lines.
var regressionBaseFiles = []string{
	"app/calc.go",
	"generated/gen.go",
	"web/src/util.js",
	"py/pkg/mod.py",
	"lib/src/main/java/com/example/Foo.java",
	"svc/src/main/java/com/example/Foo.java",
	"svc/src/main/java/com/example/Bar.java",
	"php/src/Service.php",
	"php/vendor/lib/Dep.php",
	"rb/lib/thing.rb",
}

// regressionHeadEdits are the lines the head commit changes. app/new.go is
// added in the head commit, so every line of it is in the diff.
var regressionHeadEdits = map[string][]int{
	"app/calc.go":                            {3, 4},
	"generated/gen.go":                       {1},
	"web/src/util.js":                        {3},
	"py/pkg/mod.py":                          {2, 3},
	"lib/src/main/java/com/example/Foo.java": {3},
	"svc/src/main/java/com/example/Foo.java": {4},
	"svc/src/main/java/com/example/Bar.java": {3, 4},
	"php/src/Service.php":                    {3, 4},
	"rb/lib/thing.rb":                        {2},
}

var regressionSamples = []struct {
	format string
	file   string
}{
	{FormatGo, "go/basic.out"},
	{FormatLCOV, "lcov/basic.info"},
	{FormatLCOV, "lcov/unknown_path.info"},
	{FormatCobertura, "cobertura/basic.xml"},
	{FormatJacoco, "jacoco/basic.xml"},
	{FormatJacoco, "jacoco/ambiguous.xml"},
	{FormatClover, "clover/basic.xml"},
	{FormatCoveralls, "coveralls/basic.json"},
	{FormatTIRunner, "ti-runner/basic.json"},
}

var regressionModes = []struct {
	name     string
	patch    bool
	excludes []string
}{
	{"full", false, nil},
	{"full_excluded", false, regressionExcludes},
	{"patch", true, nil},
	{"patch_excluded", true, regressionExcludes},
}

// regressionSnapshot is one Write call, decoded. Columns comes from the file schema, not
// the struct tags the decoder uses, so a renamed column changes the golden.
type regressionSnapshot struct {
	Error       string              `json:"error,omitempty"`
	Format      string              `json:"format,omitempty"`
	Columns     []string            `json:"columns,omitempty"`
	SkippedKeys []string            `json:"skipped_keys,omitempty"`
	DiffByFile  map[string][]uint32 `json:"diff_by_file,omitempty"`
	Paths       regressionPaths     `json:"paths"`
	Lines       []regressionFile    `json:"lines,omitempty"`
	Units       []regressionUnit    `json:"units,omitempty"`
}

type regressionPaths struct {
	Exact    int      `json:"exact"`
	Suffix   int      `json:"suffix"`
	NotFound int      `json:"not_found"`
	Basename int      `json:"basename"`
	Dropped  int      `json:"dropped"`
	Examples []string `json:"examples,omitempty"`
}

type regressionFile struct {
	RepoRef   string   `json:"repo_ref"`
	Path      string   `json:"path"`
	Covered   []uint32 `json:"covered,omitempty"`
	Partial   []uint32 `json:"partial,omitempty"`
	Uncovered []uint32 `json:"uncovered,omitempty"`
	Diff      []uint32 `json:"diff,omitempty"`
}

type regressionUnit struct {
	RepoRef    string   `json:"repo_ref"`
	UnitKey    string   `json:"unit_key"`
	Path       string   `json:"path"`
	Hit        []uint32 `json:"hit"`
	Partial    []uint32 `json:"partial"`
	Executable []uint32 `json:"executable"`
}

func TestCoverageRegression(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	reports, err := filepath.Abs(regressionDir)
	if err != nil {
		t.Fatalf("resolve %s: %v", regressionDir, err)
	}
	repo, baseSHA := newRegressionRepo(t)
	t.Chdir(repo)

	for _, sample := range regressionSamples {
		t.Run(sample.file, func(t *testing.T) {
			report, err := os.ReadFile(filepath.Join(reports, sample.file))
			if err != nil {
				t.Fatalf("read sample: %v", err)
			}
			got := make(map[string]regressionSnapshot, len(regressionModes))
			for _, mode := range regressionModes {
				opts := []WriteOption{
					WithDiff(baseSHA, "HEAD"),
					WithHintDirs(repo),
					WithPathResolver(env.NewLazyTreeFromGit()),
					WithPatch(mode.patch),
					WithExclude(mode.excludes),
				}
				got[mode.name] = encodeRegressionSnapshot(t, sample.format, report, opts)
			}
			compareRegressionGolden(t, filepath.Join(reports, sample.file+".golden.json"), got)
		})
	}
}

func encodeRegressionSnapshot(t *testing.T, format string, report []byte, opts []WriteOption) regressionSnapshot {
	t.Helper()
	var buf bytes.Buffer
	result, err := Write("owner/repo", format, bytes.NewReader(report), &buf, opts...)
	snapshot := regressionSnapshot{Paths: regressionPathsOf(result.Paths)}
	if err != nil {
		snapshot.Error = err.Error()
		return snapshot
	}
	snapshot.Format = result.Format
	snapshot.SkippedKeys = result.SkippedKeys
	snapshot.DiffByFile = result.DiffByFile

	data := bytes.NewReader(buf.Bytes())
	file, err := parquet.OpenFile(data, data.Size())
	if err != nil {
		t.Fatalf("open parquet output: %v", err)
	}
	for _, path := range file.Schema().Columns() {
		snapshot.Columns = append(snapshot.Columns, strings.Join(path, "."))
	}
	switch result.Format {
	case formatParquet:
		records, err := readRegressionLineRecords(data)
		if err != nil {
			t.Fatalf("decode parquet output: %v", err)
		}
		snapshot.Lines = groupRegressionLines(records)
	case formatParquetBitmap:
		records, err := readUnitCoverageRecords(data)
		if err != nil {
			t.Fatalf("decode parquet-bitmap output: %v", err)
		}
		snapshot.Units = regressionUnitsOf(records)
	default:
		t.Fatalf("unexpected output format %q", result.Format)
	}
	return snapshot
}

func compareRegressionGolden(t *testing.T, path string, got map[string]regressionSnapshot) {
	t.Helper()
	encoded, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatalf("encode snapshot: %v", err)
	}
	encoded = append(encoded, '\n')
	if *updateRegression {
		if err := os.WriteFile(path, encoded, 0o644); err != nil {
			t.Fatalf("write golden: %v", err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with -update to create it): %v", err)
	}
	if !bytes.Equal(encoded, want) {
		t.Errorf("output differs from %s; if the change is intended, rerun with -update\ngot:\n%s", path, encoded)
	}
}

// newRegressionRepo builds a two-commit repository and returns its path and base commit.
func newRegressionRepo(t *testing.T) (dir, baseSHA string) {
	t.Helper()
	dir = t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	git("init", "-q", "-b", "main")
	writeRegressionFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.22\n")
	for _, file := range regressionBaseFiles {
		writeRegressionFile(t, dir, file, regressionSource(nil))
	}
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	baseSHA = git("rev-parse", "HEAD")

	for file, lines := range regressionHeadEdits {
		writeRegressionFile(t, dir, file, regressionSource(lines))
	}
	writeRegressionFile(t, dir, "app/new.go", regressionSource(nil))
	git("add", "-A")
	git("commit", "-q", "-m", "head")
	return dir, baseSHA
}

func writeRegressionFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", rel, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// regressionSource returns 20 numbered lines, marking changed as edited.
func regressionSource(changed []int) string {
	var b strings.Builder
	for line := 1; line <= 20; line++ {
		if slices.Contains(changed, line) {
			fmt.Fprintf(&b, "line %d changed\n", line)
			continue
		}
		fmt.Fprintf(&b, "line %d\n", line)
	}
	return b.String()
}

func regressionPathsOf(p PathResolution) regressionPaths {
	return regressionPaths{
		Exact:    p.stats.exact,
		Suffix:   p.stats.suffix,
		NotFound: p.stats.notFound,
		Basename: p.stats.basename,
		Dropped:  p.stats.dropped,
		Examples: p.stats.examples,
	}
}

func readRegressionLineRecords(r io.ReaderAt) ([]LineRecord, error) {
	reader := parquet.NewGenericReader[LineRecord](r)
	defer func() { _ = reader.Close() }()

	var records []LineRecord
	buf := make([]LineRecord, 1024)
	for {
		n, err := reader.Read(buf)
		records = append(records, buf[:n]...)
		if errors.Is(err, io.EOF) || (err == nil && n == 0) {
			return records, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read parquet records: %w", err)
		}
	}
}

// groupRegressionLines folds line rows into one entry per file, sorted by path.
func groupRegressionLines(records []LineRecord) []regressionFile {
	byPath := make(map[string]*regressionFile)
	for _, r := range records {
		file, ok := byPath[r.FilePath]
		if !ok {
			file = &regressionFile{RepoRef: r.RepoRef, Path: r.FilePath}
			byPath[r.FilePath] = file
		}
		switch r.LineType {
		case LineCovered:
			file.Covered = append(file.Covered, r.LineNumber)
		case LinePartial:
			file.Partial = append(file.Partial, r.LineNumber)
		default:
			file.Uncovered = append(file.Uncovered, r.LineNumber)
		}
		if r.Diff {
			file.Diff = append(file.Diff, r.LineNumber)
		}
	}
	files := make([]regressionFile, 0, len(byPath))
	for _, file := range byPath {
		for _, lines := range [][]uint32{file.Covered, file.Partial, file.Uncovered, file.Diff} {
			slices.Sort(lines)
		}
		files = append(files, *file)
	}
	slices.SortFunc(files, func(a, b regressionFile) int { return strings.Compare(a.Path, b.Path) })
	return files
}

func regressionUnitsOf(records []UnitCoverageRecord) []regressionUnit {
	units := make([]regressionUnit, 0, len(records))
	for _, r := range records {
		units = append(units, regressionUnit{
			RepoRef:    r.RepoRef,
			UnitKey:    r.UnitKey,
			Path:       r.FilePath,
			Hit:        r.HitLines,
			Partial:    r.PartialLines,
			Executable: r.ExecutableLines,
		})
	}
	return units
}
