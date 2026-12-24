// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package analyze

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
	covfile "github.com/harness/cli/v3/modules/ci/coverage/file"
	"github.com/harness/cli/v3/modules/ci/coverage/format"
	"github.com/harness/cli/v3/modules/ci/coverage/repopath"
	"github.com/harness/cli/v3/pkg/console"
	"github.com/harness/cli/v3/pkg/hlog"
)

// fileStats is one source file's accumulated line counts.
type fileStats struct {
	FilePath   string
	Hits       int
	Partials   int
	Misses     int
	Percentage float64
	// Patch-specific statistics (only populated when analyzing with --patch)
	PatchHits       int
	PatchPartials   int
	PatchMisses     int
	PatchPercentage float64
}

// analysisStats is the merged result of analyzing one or more coverage files.
type analysisStats struct {
	Hits              int
	Partials          int
	Misses            int
	OverallPercentage float64
	Files             []fileStats
	ProcessedFiles    []covfile.File
	// Patch coverage statistics (only populated when --patch is used)
	PatchHits       int
	PatchPartials   int
	PatchMisses     int
	PatchPercentage float64
	HasPatchData    bool
}

func calcPercentage(hits, partials, misses int) float64 {
	total := hits + partials + misses
	if total == 0 {
		return 0
	}
	return float64(hits) / float64(total) * 100
}

// analyze parses files (or auto-discovers coverage reports when files
// is empty), optionally restricts to changed lines between base and head, and
// returns the merged per-file and overall statistics.
func analyze(files, excludePatterns []string, patch bool, base, head string) (*analysisStats, error) {
	hlog.Debug("running analyze for files", "files", files)

	compiledExcludes, err := compileCLIExcludePatterns(excludePatterns)
	if err != nil {
		return nil, err
	}
	exclusions := newPathExclusions(compiledExcludes)

	if patch && base == "" {
		base = detectBase()
	}
	if patch && base == "" {
		return nil, fmt.Errorf("--patch requires --base to be specified (or auto-detected from CI environment)")
	}

	lookupFiles, err := covfile.Lookup(files...)
	if err != nil {
		return nil, fmt.Errorf("failed to lookup coverage files: %w", err)
	}
	if len(lookupFiles) == 0 {
		return nil, fmt.Errorf("no coverage files found")
	}
	hlog.Info("found coverage file(s) to analyze", "count", len(lookupFiles))

	diffLines, err := loadDiffLines(base, head, patch)
	if err != nil {
		return nil, err
	}

	gitRoot, rootErr := env.RepositoryRoot()
	if rootErr != nil {
		hlog.Debug("git root not found; absolute coverage paths stay unresolved", "err", rootErr)
	}
	paths := repopath.Options{Tree: env.NewLazyTreeFromGit(), GitRoot: gitRoot, Patch: patch}
	coverage := format.NewCoverage()
	processed := make([]covfile.File, 0, len(lookupFiles))
	for _, fileInfo := range lookupFiles {
		hlog.Debug("processing coverage file", "path", fileInfo.Path, "format", fileInfo.Format)

		f, openErr := os.Open(fileInfo.Path)
		if openErr != nil {
			hlog.Warn("failed to open coverage file", "path", fileInfo.Path, "err", openErr)
			continue
		}
		resolution, readErr := readCoverageFile(coverage, fileInfo, f, paths, exclusions)
		_ = f.Close()
		resolution.Log(fileInfo.Path, "", readErr == nil)
		if readErr != nil {
			return nil, fmt.Errorf("failed to parse coverage file %s: %w", fileInfo.Path, readErr)
		}
		processed = append(processed, fileInfo)
	}

	coveredFiles := coverage.Files()
	exclusions.filterFiles(coveredFiles)
	stats := summarize(coveredFiles, diffLines)
	stats.ProcessedFiles = processed
	return stats, nil
}

func detectBase() string {
	vendor, err := env.Info()
	if err != nil {
		hlog.Debug("no CI vendor detected", "err", err)
		return ""
	}
	if base, err := vendor.Base(); err == nil && base != "" {
		hlog.Debug("auto-detected base branch from CI", "base", base)
		return base
	}
	if base, err := vendor.DefaultBranch(); err == nil && base != "" {
		hlog.Debug("using default branch as base", "base", base)
		return base
	}
	return ""
}

// A diff failure is an error only in patch mode.
func loadDiffLines(base, head string, patch bool) (map[string]map[uint32]bool, error) {
	if base == "" {
		return nil, nil
	}
	diffLines, err := env.ChangedLines(env.EnsureRefFetched(base), head)
	if err != nil {
		if patch {
			return nil, fmt.Errorf("failed to compute patch diff: %w", err)
		}
		hlog.Warn("failed to get diff lines, patch coverage will not be shown", "err", err)
		return nil, nil
	}
	hlog.Debug("found files with changes", "count", len(diffLines))
	return diffLines, nil
}

func readCoverageFile(
	coverage *format.Coverage,
	file covfile.File,
	reader io.Reader,
	paths repopath.Options,
	exclusions *pathExclusions,
) (repopath.Resolution, error) {
	parser, err := format.NewParser(file.Format)
	if err != nil {
		return repopath.Resolution{}, err
	}
	paths.HintDirs = []string{filepath.Dir(file.Path)}
	paths.Rules = parser.PathRules()
	resolver := repopath.NewResolver(paths)
	pathErrs, parseErr := coverage.ReadReport(parser, reader, resolver)
	if parseErr != nil {
		return resolver.Resolution(), fmt.Errorf("failed to parse %s coverage report: %w", file.Format, parseErr)
	}
	return resolver.Resolution(), repopath.JoinErrors(exclusions.filterPathErrors(pathErrs))
}

func summarize(files map[string]map[uint32]format.LineType, diffLines map[string]map[uint32]bool) *analysisStats {
	stats := &analysisStats{Files: make([]fileStats, 0, len(files)), HasPatchData: diffLines != nil}
	for path, lines := range files {
		file := fileStats{FilePath: path}
		for line, lineType := range lines {
			countLine(&file, lineType, diffLines[path][line])
		}
		file.Percentage = calcPercentage(file.Hits, file.Partials, file.Misses)
		file.PatchPercentage = calcPercentage(file.PatchHits, file.PatchPartials, file.PatchMisses)
		stats.Files = append(stats.Files, file)
		stats.Hits += file.Hits
		stats.Partials += file.Partials
		stats.Misses += file.Misses
		stats.PatchHits += file.PatchHits
		stats.PatchPartials += file.PatchPartials
		stats.PatchMisses += file.PatchMisses
	}
	stats.OverallPercentage = calcPercentage(stats.Hits, stats.Partials, stats.Misses)
	stats.PatchPercentage = calcPercentage(stats.PatchHits, stats.PatchPartials, stats.PatchMisses)

	slices.SortFunc(stats.Files, func(a, b fileStats) int {
		return cmp.Or(cmp.Compare(a.Percentage, b.Percentage), strings.Compare(a.FilePath, b.FilePath))
	})
	return stats
}

func countLine(stats *fileStats, lineType format.LineType, inPatch bool) {
	switch lineType {
	case format.LineCovered:
		stats.Hits++
		if inPatch {
			stats.PatchHits++
		}
	case format.LinePartial:
		stats.Partials++
		if inPatch {
			stats.PatchPartials++
		}
	default:
		stats.Misses++
		if inPatch {
			stats.PatchMisses++
		}
	}
}

// displayStats prints a colored terminal summary of stats.
func displayStats(stats *analysisStats) {
	fmt.Println()
	fmt.Println(console.WithBoldColor(console.ColorCyan, "Coverage Report Summary"))
	fmt.Println(strings.Repeat("=", 80))

	if len(stats.ProcessedFiles) == 1 {
		fileInfo := stats.ProcessedFiles[0]
		fmt.Printf("File:     %s\n", console.WithColor(console.ColorCyan, fileInfo.Path))
		fmt.Printf("Format:   %s\n", console.WithColor(console.ColorCyan, fileInfo.Format))
		fmt.Printf("Language: %s\n", console.WithColor(console.ColorCyan, fileInfo.Language))
	} else {
		fmt.Printf("Processed Files: %s\n", console.WithColor(console.ColorCyan, strconv.Itoa(len(stats.ProcessedFiles))))
		for i, fileInfo := range stats.ProcessedFiles {
			fmt.Printf("  %d. %s (%s - %s)\n", i+1,
				console.WithColor(console.ColorCyan, fileInfo.Path),
				console.WithColor(console.ColorCyan, fileInfo.Format),
				console.WithColor(console.ColorCyan, fileInfo.Language))
		}
	}
	fmt.Println()

	fmt.Println(console.WithBold("Overall Coverage:"))
	fmt.Printf("  Hits:      %s\n", console.WithColor(console.ColorGreen, strconv.Itoa(stats.Hits)))
	fmt.Printf("  Partials:  %s\n", console.WithColor(console.ColorYellow, strconv.Itoa(stats.Partials)))
	fmt.Printf("  Misses:    %s\n", console.WithColor(console.ColorRed, strconv.Itoa(stats.Misses)))
	fmt.Printf("  Coverage:  %s\n", console.WithColor(getPercentageColor(stats.OverallPercentage), fmt.Sprintf("%.2f%%", stats.OverallPercentage)))
	fmt.Println()

	if stats.HasPatchData {
		fmt.Println(console.WithBold("Patch Coverage:"))
		fmt.Printf("  Hits:      %s\n", console.WithColor(console.ColorGreen, strconv.Itoa(stats.PatchHits)))
		fmt.Printf("  Partials:  %s\n", console.WithColor(console.ColorYellow, strconv.Itoa(stats.PatchPartials)))
		fmt.Printf("  Misses:    %s\n", console.WithColor(console.ColorRed, strconv.Itoa(stats.PatchMisses)))
		patchTotal := stats.PatchHits + stats.PatchPartials + stats.PatchMisses
		if patchTotal == 0 {
			fmt.Printf("  Coverage:  %s\n", console.WithColor(console.ColorYellow, "N/A (no new lines in diff)"))
		} else {
			fmt.Printf("  Coverage:  %s\n", console.WithColor(getPercentageColor(stats.PatchPercentage), fmt.Sprintf("%.2f%%", stats.PatchPercentage)))
		}
		fmt.Println()
	}

	if len(stats.Files) > 0 {
		if stats.HasPatchData {
			displayPatchFileTable(stats.Files)
		} else {
			displayFileTable(stats.Files)
		}
	}

	fmt.Println()
}

func displayFileTable(files []fileStats) {
	fmt.Println(console.WithBold("Coverage by File:"))

	const tableWidth = 90
	fmt.Println(strings.Repeat("-", tableWidth))
	fmt.Printf("%s %s %s %s %s\n",
		padRight(console.WithBold("File"), 45),
		padRight(console.WithBold("Hits"), 8),
		padRight(console.WithBold("Partials"), 10),
		padRight(console.WithBold("Misses"), 8),
		padRight(console.WithBold("Coverage"), 10),
	)
	fmt.Println(strings.Repeat("-", tableWidth))

	for _, fileStat := range files {
		displayPath := fileStat.FilePath
		if len(displayPath) > 43 {
			displayPath = "..." + displayPath[len(displayPath)-40:]
		}
		fmt.Printf("%s %s %s %s %s\n",
			padRight(displayPath, 45),
			padRight(console.WithColor(console.ColorGreen, strconv.Itoa(fileStat.Hits)), 8),
			padRight(console.WithColor(console.ColorYellow, strconv.Itoa(fileStat.Partials)), 10),
			padRight(console.WithColor(console.ColorRed, strconv.Itoa(fileStat.Misses)), 8),
			padRight(console.WithColor(getPercentageColor(fileStat.Percentage), fmt.Sprintf("%.2f%%", fileStat.Percentage)), 10),
		)
	}
	fmt.Println(strings.Repeat("-", tableWidth))
}

func displayPatchFileTable(files []fileStats) {
	filteredFiles := make([]fileStats, 0, len(files))
	for _, f := range files {
		if f.PatchHits+f.PatchPartials+f.PatchMisses > 0 {
			filteredFiles = append(filteredFiles, f)
		}
	}

	fmt.Println(console.WithBold("Coverage by File (patch files only):"))

	if len(filteredFiles) == 0 {
		fmt.Println("  No changed files with coverable lines found in diff")
		return
	}

	const tableWidth = 110
	fmt.Println(strings.Repeat("-", tableWidth))
	fmt.Printf("%s %s %s %s %s %s %s %s %s\n",
		padRight(console.WithBold("File"), 35),
		padRight(console.WithBold("Hits"), 7),
		padRight(console.WithBold("Partials"), 10),
		padRight(console.WithBold("Misses"), 8),
		padRight(console.WithBold("Cov%"), 8),
		padRight(console.WithBold("PHits"), 7),
		padRight(console.WithBold("PPartials"), 11),
		padRight(console.WithBold("PMisses"), 9),
		padRight(console.WithBold("PCov%"), 8),
	)
	fmt.Println(strings.Repeat("-", tableWidth))

	for _, fileStat := range filteredFiles {
		displayPath := fileStat.FilePath
		if len(displayPath) > 33 {
			displayPath = "..." + displayPath[len(displayPath)-30:]
		}
		patchTotal := fileStat.PatchHits + fileStat.PatchPartials + fileStat.PatchMisses
		pCovStr := console.WithColor(console.ColorBrightBlack, "-")
		if patchTotal > 0 {
			pCovStr = console.WithColor(getPercentageColor(fileStat.PatchPercentage), fmt.Sprintf("%.0f%%", fileStat.PatchPercentage))
		}
		fmt.Printf("%s %s %s %s %s %s %s %s %s\n",
			padRight(displayPath, 35),
			padRight(console.WithColor(console.ColorGreen, strconv.Itoa(fileStat.Hits)), 7),
			padRight(console.WithColor(console.ColorYellow, strconv.Itoa(fileStat.Partials)), 10),
			padRight(console.WithColor(console.ColorRed, strconv.Itoa(fileStat.Misses)), 8),
			padRight(console.WithColor(getPercentageColor(fileStat.Percentage), fmt.Sprintf("%.0f%%", fileStat.Percentage)), 8),
			padRight(console.WithColor(console.ColorGreen, strconv.Itoa(fileStat.PatchHits)), 7),
			padRight(console.WithColor(console.ColorYellow, strconv.Itoa(fileStat.PatchPartials)), 11),
			padRight(console.WithColor(console.ColorRed, strconv.Itoa(fileStat.PatchMisses)), 9),
			padRight(pCovStr, 8),
		)
	}
	fmt.Println(strings.Repeat("-", tableWidth))
}

// getPercentageColor buckets a coverage percentage into a display color: >=80 green, >=50 yellow, else red.
func getPercentageColor(percentage float64) console.Color {
	switch {
	case percentage >= 80:
		return console.ColorGreen
	case percentage >= 50:
		return console.ColorYellow
	default:
		return console.ColorRed
	}
}

// padRight pads s to width, accounting for ANSI color codes so colored strings still align.
func padRight(s string, width int) string {
	visualWidth := len(console.StripANSI(s))
	if visualWidth >= width {
		return s
	}
	return s + strings.Repeat(" ", width-visualWidth)
}
