// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package file

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/harness/cli/v3/modules/ci/coverage/format"
	"github.com/harness/cli/v3/pkg/hlog"
)

// File is a discovered coverage report and its inferred format.
type File struct {
	Path     string
	Language string
	Format   string
}

// filePatterns is checked in order and the first match wins, so a name comes
// before any shorter pattern it ends with (scoverage.xml before coverage.xml).
var filePatterns = []struct {
	Pattern  string
	Language string
	Format   string
}{
	{"coverage.out", "Golang", format.FormatGo},
	{"cover.out", "Golang", format.FormatGo},
	{".cov", "Golang", format.FormatGo},
	{".out", "Golang", format.FormatGo},
	{"lcov.info", "JavaScript/TypeScript", format.FormatLCOV},
	{"coverage.info", "C/C++", format.FormatLCOV},
	{"jacoco.xml", "Java/Kotlin", format.FormatJacoco},
	{"jacocoTestReport.xml", "Java/Kotlin", format.FormatJacoco},
	{"jacocoReport.xml", "Java/Kotlin", format.FormatJacoco},
	{"clover.xml", "PHP/Java/JavaScript", format.FormatClover},
	{"scoverage.xml", "Scala", format.FormatCobertura},
	{"coverage.xml", "Python/C#/C++/JavaScript", format.FormatCobertura},
	{"cobertura.xml", "Java/Python/C++", format.FormatCobertura},
	{"coveralls.json", "JavaScript/TypeScript/Ruby/Python", format.FormatCoveralls},
	{"_tiRunner.json", "TI Runner", format.FormatTIRunner},
}

var errNotRegularFile = errors.New("not a regular file")

var formatLanguage = map[string]string{
	format.FormatGo:        "Golang",
	format.FormatLCOV:      "JavaScript/TypeScript/C/C++",
	format.FormatJacoco:    "Java/Kotlin",
	format.FormatClover:    "PHP/Java/JavaScript",
	format.FormatCobertura: "Java/Python/C#/C++/JavaScript/Scala",
	format.FormatCoveralls: "JavaScript/TypeScript/Ruby/Python",
	format.FormatTIRunner:  "TI Runner",
}

var searchDirs = []string{
	".",
	"coverage",
	"test",
	"tests",
	"jacoco",
	"build/reports/jacoco/test",
	"target/site/jacoco",
}

var ignoreFileNames = []string{
	"Dockerfile.coverage",
}

// skipDirs lists directories Lookup's recursive fallback never
// descends into: hidden dirs plus dependency/build output across Node, Go,
// Java/Kotlin, Python, Ruby, and C#/.NET toolchains.
var skipDirs = map[string]bool{
	".git":    true,
	".svn":    true,
	".hg":     true,
	".idea":   true,
	".vscode": true,

	"node_modules": true,

	"vendor": true,

	"target":  true,
	"build":   true,
	".gradle": true,

	"venv":          true,
	".venv":         true,
	"__pycache__":   true,
	".pytest_cache": true,
	".tox":          true,
	".mypy_cache":   true,

	".bundle": true,

	"bin": true,
	"obj": true,

	"dist":   true,
	"out":    true,
	".cache": true,
	".next":  true,
	".nuxt":  true,
}

// Lookup discovers coverage report files and picks each one's format from
// its contents. With explicit files it requires each to exist and skips
// those with an unrecognized format, erroring if none remain. With none, it
// searches searchDirs non-recursively, then those same dirs nested one level
// inside each top-level subdirectory (multi-module layouts), falling back to
// a full recursive walk only if both find no candidate.
func Lookup(files ...string) ([]File, error) {
	hlog.Debug("looking up coverage files", "explicit", files)

	var found []File
	var skipped []string

	checkCandidate := func(path string) error {
		if !isDiscoveryCandidate(path) {
			return nil
		}
		coverageFile, err := resolveCoverageFile(path)
		switch {
		case errors.Is(err, format.ErrUnrecognizedFormat), errors.Is(err, errNotRegularFile), errors.Is(err, fs.ErrNotExist):
			hlog.Warn("skipping coverage candidate", "path", path, "err", err)
			skipped = append(skipped, path)
			return nil
		case err != nil:
			return fmt.Errorf("reading coverage file %s: %w", path, err)
		}
		found = append(found, coverageFile)
		return nil
	}

	if len(files) > 0 {
		var missingFiles []string
		for _, file := range files {
			coverageFile, err := resolveCoverageFile(file)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				missingFiles = append(missingFiles, file)
			case errors.Is(err, format.ErrUnrecognizedFormat):
				hlog.Warn("skipping coverage file", "path", file, "err", err)
			case err != nil:
				return nil, fmt.Errorf("reading coverage file %s: %w", file, err)
			default:
				found = append(found, coverageFile)
			}
		}

		if len(missingFiles) > 0 {
			return nil, fmt.Errorf("coverage files not found: %v", missingFiles)
		}

		if len(found) == 0 {
			return nil, fmt.Errorf("no valid coverage files found in: %v", files)
		}

		logFoundFiles("", found)
		return found, nil
	}

	for _, dir := range searchDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("reading dir %s: %w", dir, err)
		}

		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if slices.Contains(ignoreFileNames, name) {
				continue
			}
			if err := checkCandidate(filepath.Join(dir, name)); err != nil {
				return nil, err
			}
		}
	}

	if len(found) == 0 {
		topEntries, err := os.ReadDir(".")
		if err == nil {
			for _, topEntry := range topEntries {
				if !topEntry.IsDir() || strings.HasPrefix(topEntry.Name(), ".") {
					continue
				}
				for _, subDir := range searchDirs {
					if subDir == "." {
						continue
					}
					moduleDir := filepath.Join(topEntry.Name(), subDir)
					entries, err := os.ReadDir(moduleDir)
					if err != nil {
						continue
					}
					for _, entry := range entries {
						if entry.IsDir() {
							continue
						}
						name := entry.Name()
						if slices.Contains(ignoreFileNames, name) {
							continue
						}
						if err := checkCandidate(filepath.Join(moduleDir, entry.Name())); err != nil {
							return nil, err
						}
					}
				}
			}
		}
	}

	if len(found) > 0 {
		logFoundFiles(" in common directories", found)
		return found, nil
	}
	if len(skipped) > 0 {
		return nil, fmt.Errorf("no valid coverage files found in common directories; skipped: %v", skipped)
	}

	hlog.Warn("no coverage files found in common directories, performing recursive search")

	err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			name := d.Name()
			if name != "." {
				if strings.HasPrefix(name, ".") || skipDirs[name] {
					return filepath.SkipDir
				}
			}
			return nil
		}

		name := d.Name()
		if slices.Contains(ignoreFileNames, name) {
			return nil
		}

		return checkCandidate(path)
	})
	if err != nil {
		return nil, fmt.Errorf("walking directory tree: %w", err)
	}

	if len(found) == 0 {
		return nil, errors.New("no coverage files found")
	}

	return found, nil
}

func resolveCoverageFile(path string) (File, error) {
	// Stat before Open: opening a FIFO without a writer blocks forever.
	info, err := os.Stat(path)
	if err != nil {
		return File{}, err
	}
	if !info.Mode().IsRegular() {
		return File{}, errNotRegularFile
	}
	f, err := os.Open(path)
	if err != nil {
		return File{}, err
	}
	defer func() { _ = f.Close() }()

	// These two are picked by name because their contents can't identify
	// them: TI Runner reports are JSON like Coveralls, and nyc writes an
	// empty lcov.info when nothing was instrumented.
	switch {
	case matchesFormatPattern(path, format.FormatTIRunner):
		return newFile(path, format.FormatTIRunner), nil
	case info.Size() == 0 && matchesFormatPattern(path, format.FormatLCOV):
		return newFile(path, format.FormatLCOV), nil
	}

	detected, err := format.Detect(f)
	if err != nil {
		return File{}, err
	}
	return newFile(path, detected), nil
}

func newFile(path, formatName string) File {
	language, ok := patternLanguage(path, formatName)
	if !ok {
		language = formatLanguage[formatName]
	}
	return File{Path: path, Language: language, Format: formatName}
}

func isDiscoveryCandidate(path string) bool {
	for _, meta := range filePatterns {
		if matchesFilePattern(path, meta.Pattern) {
			return true
		}
	}
	return false
}

func matchesFilePattern(path, pattern string) bool {
	return strings.HasSuffix(path, pattern) || filepath.Base(path) == pattern
}

func matchesFormatPattern(path, formatName string) bool {
	_, ok := patternLanguage(path, formatName)
	return ok
}

func patternLanguage(path, formatName string) (string, bool) {
	for _, meta := range filePatterns {
		if meta.Format == formatName && matchesFilePattern(path, meta.Pattern) {
			return meta.Language, true
		}
	}
	return "", false
}

func logFoundFiles(where string, found []File) {
	label := "coverage files"
	if len(found) == 1 {
		label = "coverage file"
	}
	parts := make([]string, len(found))
	for i, f := range found {
		parts[i] = f.Path + " format=" + f.Format
	}
	hlog.Info("Found " + label + where + ": " + strings.Join(parts, ", "))
}
