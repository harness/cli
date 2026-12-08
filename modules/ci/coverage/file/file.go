// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package file

import (
	"errors"
	"fmt"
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

// discoveryPatterns lists well-known report basenames/suffixes used only to
// find candidate paths during auto-discovery. Format selection always reads
// file contents (see resolveCoverageFile); TI Runner and empty LCOV files are
// the filename-only exceptions because their contents can't identify them.
var discoveryPatterns = []string{
	"coverage.out",
	"cover.out",
	".cov",
	".out",
	"lcov.info",
	"coverage.info",
	"jacoco.xml",
	"jacocoTestReport.xml",
	"jacocoReport.xml",
	"clover.xml",
	"coverage.xml",
	"cobertura.xml",
	"scoverage.xml",
	"coveralls.json",
	"_tiRunner.json",
}

// Reports this large typically need more memory to parse than the 500Mi
// default Kubernetes CI step limit.
const largeReportWarnBytes = 100 << 20

var formatLanguage = map[string]string{
	format.FormatGo:        "Golang",
	format.FormatLCOV:      "LCOV",
	format.FormatJacoco:    "Java/Kotlin",
	format.FormatClover:    "PHP/Java/JavaScript",
	format.FormatCobertura: "Cobertura",
	format.FormatCoveralls: "Coveralls",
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

// Lookup discovers coverage report files. With explicit files it
// validates each exists and recognizes the report from its contents
// (or a TI Runner filename), erroring otherwise. With none, it searches
// searchDirs non-recursively, then those same dirs nested one level
// inside each top-level subdirectory (multi-module layouts), falling
// back to a full recursive walk only if both find nothing. Auto-discovery
// still uses well-known names to locate candidates; parser selection for
// every accepted path is content-based.
func Lookup(files ...string) ([]File, error) {
	hlog.Debug("looking up coverage files", "explicit", files)

	var found []File

	checkCandidate := func(path string) {
		if !isDiscoveryCandidate(path) {
			return
		}
		coverageFile, ok, err := resolveCoverageFile(path)
		if err != nil {
			hlog.Warn("skipping coverage candidate", "path", path, "err", err)
			return
		}
		if ok {
			found = append(found, coverageFile)
		}
	}

	if len(files) > 0 {
		var missingFiles []string
		for _, file := range files {
			if _, err := os.Stat(file); os.IsNotExist(err) {
				missingFiles = append(missingFiles, file)
				continue
			}
			coverageFile, ok, err := resolveCoverageFile(file)
			if err != nil {
				return nil, fmt.Errorf("reading coverage file %s: %w", file, err)
			}
			if ok {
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
			checkCandidate(filepath.Join(dir, name))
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
						checkCandidate(filepath.Join(moduleDir, entry.Name()))
					}
				}
			}
		}
	}

	if len(found) > 0 {
		logFoundFiles(" in common directories", found)
		return found, nil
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

		checkCandidate(path)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walking directory tree: %w", err)
	}

	if len(found) == 0 {
		return nil, errors.New("no coverage files found")
	}

	return found, nil
}

func resolveCoverageFile(path string) (File, bool, error) {
	// Stat before Open: opening a FIFO without a writer blocks forever.
	info, err := os.Stat(path)
	if err != nil {
		return File{}, false, err
	}
	if !info.Mode().IsRegular() {
		return File{}, false, fmt.Errorf("not a regular file")
	}
	// nyc and similar tools write an empty lcov.info when nothing was
	// instrumented; with no contents to detect, fall back to the name.
	if info.Size() == 0 && isLCOVName(path) {
		return File{
			Path:     path,
			Language: languageFor(format.FormatLCOV),
			Format:   format.FormatLCOV,
		}, true, nil
	}

	f, err := os.Open(path)
	if err != nil {
		return File{}, false, err
	}
	detected, err := format.Detect(f)
	_ = f.Close()
	if err != nil && !errors.Is(err, format.ErrUnrecognizedFormat) {
		return File{}, false, err
	}
	if err == nil {
		if info.Size() >= largeReportWarnBytes {
			hlog.Warn("large coverage report; if the step is OOM-killed, raise its memory limit",
				"path", path, "size_mib", info.Size()>>20)
		}
		return File{
			Path:     path,
			Language: languageFor(detected),
			Format:   detected,
		}, true, nil
	}

	if isTIRunnerName(path) {
		return File{
			Path:     path,
			Language: formatLanguage[format.FormatTIRunner],
			Format:   format.FormatTIRunner,
		}, true, nil
	}

	return File{}, false, nil
}

func isDiscoveryCandidate(path string) bool {
	base := filepath.Base(path)
	for _, pattern := range discoveryPatterns {
		if strings.HasSuffix(path, pattern) || base == pattern {
			return true
		}
	}
	return false
}

func isLCOVName(path string) bool {
	base := filepath.Base(path)
	return strings.HasSuffix(base, "lcov.info") || strings.HasSuffix(base, "coverage.info")
}

func isTIRunnerName(path string) bool {
	base := filepath.Base(path)
	return base == "_tiRunner.json" || strings.HasSuffix(base, "_tiRunner.json")
}

func languageFor(formatName string) string {
	if language, ok := formatLanguage[formatName]; ok {
		return language
	}
	return formatName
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
