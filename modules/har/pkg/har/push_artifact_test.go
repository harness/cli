// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

func TestSplitPatternRoot(t *testing.T) {
	tests := []struct {
		pattern, root, glob string
	}{
		{"*.jar", ".", "*.jar"},
		{"build/libs/**/*.jar", filepath.FromSlash("build/libs"), "**/*.jar"},
		{"build/v?/{a,b}.txt", "build", "v?/{a,b}.txt"},
		{"/tmp/out/*.bin", filepath.FromSlash("/tmp/out"), "*.bin"},
		{"/*.bin", filepath.FromSlash("/"), "*.bin"},
		{"dist/app.tgz", filepath.FromSlash("dist/app.tgz"), ""},
	}
	for _, tt := range tests {
		root, glob := splitPatternRoot(tt.pattern)
		require.Equal(t, tt.root, root, tt.pattern)
		require.Equal(t, tt.glob, glob, tt.pattern)
	}
}

func TestExpandSourcePattern(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"dist/a.jar", "dist/sub/b.jar", "dist/sub/c.txt", "dist/.hidden/d.jar", "dist/.env"} {
		p := filepath.Join(dir, filepath.FromSlash(f))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o644))
	}
	require.NoError(t, os.Symlink(filepath.Join(dir, "dist", "a.jar"), filepath.Join(dir, "dist", "link.jar")))
	require.NoError(t, os.Symlink(filepath.Join(dir, "gone.jar"), filepath.Join(dir, "dist", "broken.jar")))
	relPaths := func(pattern string, includeHidden bool) []string {
		files, err := expandSourcePattern(filepath.Join(dir, filepath.FromSlash(pattern)), includeHidden)
		require.NoError(t, err, pattern)
		var out []string
		for _, f := range files {
			out = append(out, f.relPath)
		}
		sort.Strings(out)
		return out
	}

	require.Equal(t, []string{"a.jar", "link.jar"}, relPaths("dist/*.jar", false),
		"a symlink to a file is uploaded, a broken one is skipped")
	require.Equal(t, []string{"a.jar", "link.jar", "sub/b.jar"}, relPaths("dist/**/*.jar", false))
	require.Equal(t, []string{".hidden/d.jar", "a.jar", "link.jar", "sub/b.jar"}, relPaths("dist/**/*.jar", true))
	require.Equal(t, []string{".env"}, relPaths("dist/.e*", false), "a pattern naming a dot-file still matches it")
	require.Equal(t, []string{"c.txt"}, relPaths("dist/sub/c.txt", false))
	require.Equal(t, []string{"sub/b.jar", "sub/c.txt"}, relPaths("dist/s*/*", false))
	require.Equal(t,
		[]string{"dist/a.jar", "dist/link.jar", "dist/sub/b.jar", "dist/sub/c.txt"}, relPaths("dist", false))

	_, err := expandSourcePattern(filepath.Join(dir, "missing.txt"), false)
	require.Error(t, err)
}

func TestExpandSourcePatternsFailsOnEmptyMatch(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.jar"), []byte("x"), 0o644))

	_, err := expandSourcePatterns([]string{filepath.Join(dir, "*.jar"), filepath.Join(dir, "*.tgz")}, false)
	require.ErrorContains(t, err, "*.tgz\" matched no files", "one empty pattern fails the whole push")
}

func TestPushArtifactRejectsUnsafeInput(t *testing.T) {
	err := pushArtifactHandler(&cmdctx.Ctx{Id: "reg", Args: []string{"  "}})
	require.ErrorContains(t, err, "must not be empty")

	for _, id := range []string{"reg/../x", "reg/a/./b", "reg/.."} {
		err := pushArtifactHandler(&cmdctx.Ctx{Id: id, Args: []string{"a.txt"}})
		require.ErrorContains(t, err, "'..' segments", id)
	}
}

func TestDedupeSourceFiles(t *testing.T) {
	files := []sourceFile{
		{localPath: "/s/a.txt", relPath: "a.txt"},
		{localPath: "/s/a.txt", relPath: "a.txt"},
		{localPath: "/s/a.txt", relPath: "s/a.txt"},
	}
	require.Equal(t, []sourceFile{files[0], files[2]}, dedupeSourceFiles(append([]sourceFile(nil), files...)),
		"the same file at a different relative path is a separate upload")
}

func TestFilterSourceFiles(t *testing.T) {
	files := []sourceFile{
		{relPath: "a.jar"}, {relPath: "sub/b.jar"}, {relPath: "sub/b-sources.jar"}, {relPath: "sub/c.txt"},
	}
	rel := func(fs []sourceFile) []string {
		var out []string
		for _, f := range fs {
			out = append(out, f.relPath)
		}
		return out
	}

	require.Equal(t, []string{"a.jar", "sub/b.jar", "sub/b-sources.jar"},
		rel(filterSourceFiles(files, []string{"*.jar"}, nil)), "no-slash include matches the file name in sub-dirs")
	require.Equal(t, []string{"sub/b.jar", "sub/b-sources.jar", "sub/c.txt"},
		rel(filterSourceFiles(files, []string{"sub/*"}, nil)), "include with a slash matches the whole path")
	require.Equal(t, []string{"a.jar", "sub/b.jar"},
		rel(filterSourceFiles(files, []string{"*.jar"}, []string{"*-sources.jar"})), "exclude wins over include")
	require.Equal(t, rel(files), rel(filterSourceFiles(files, nil, nil)))
}

func TestRawPusherPlanAndConflicts(t *testing.T) {
	files := []sourceFile{
		{localPath: "/src/a/x.bin", relPath: "a/x.bin"},
		{localPath: "/src/b/x.bin", relPath: "b/x.bin"},
		{localPath: "/src/y.bin", relPath: "y.bin"},
	}
	dests := func(jobs []pushJob) []string {
		var out []string
		for _, j := range jobs {
			out = append(out, j.destPath)
		}
		return out
	}

	jobs, err := (&rawPusher{opts: pusherOptions{destPrefix: "libs/v1"}}).plan(files)
	require.NoError(t, err)
	require.Equal(t, []string{"libs/v1/a/x.bin", "libs/v1/b/x.bin", "libs/v1/y.bin"}, dests(jobs))
	require.Empty(t, destConflicts(jobs))

	jobs, err = (&rawPusher{}).plan(files)
	require.NoError(t, err)
	require.Equal(t, []string{"a/x.bin", "b/x.bin", "y.bin"}, dests(jobs), "no prefix lands at the registry root")

	jobs, err = (&rawPusher{opts: pusherOptions{destPrefix: "libs", flatten: true}}).plan(files)
	require.NoError(t, err)
	require.Equal(t, []string{"libs/x.bin", "libs/x.bin", "libs/y.bin"}, dests(jobs))
	require.Equal(t,
		[]pushConflict{{DestPath: "libs/x.bin", LocalPaths: []string{"/src/a/x.bin", "/src/b/x.bin"}}},
		destConflicts(jobs))
}

func TestNewArtifactPusherRejectsOtherTypes(t *testing.T) {
	_, err := newArtifactPusher("MAVEN", pusherOptions{})
	require.ErrorContains(t, err, "push artifact:maven")
}
