// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

type reportFixPatterns struct {
	withoutReason []*regexp.Regexp
	withReason    []*regexp.Regexp
	eof           bool
}

type reportFixes struct {
	lines map[uint32]struct{}
	eof   uint32
}

var (
	emptyLineRegex     = regexp.MustCompile(`^\s*$`)
	commentRegex       = regexp.MustCompile(`^\s*\/\/.*$`)
	bracketRegex       = regexp.MustCompile(`^\s*[\{\}]\s*(\/\/.*)?$`)
	listRegex          = regexp.MustCompile(`^\s*[\]\[]\s*(\/\/.*)?$`)
	parenthesisRegex   = regexp.MustCompile(`^\s*[\(\)]\s*(\/\/.*)?$`)
	goFunctionRegex    = regexp.MustCompile(`^\s*func\s*[\{]\s*(\/\/.*)?$`)
	phpEndBracketRegex = regexp.MustCompile(`^\s*\);\s*(\/\/.*)?$`)
	commentBlockRegex  = regexp.MustCompile(`^\s*(\/\*|\*\/)\s*$`)
	lcovExcludeRegex   = regexp.MustCompile(`^\/\/ LCOV_EXCL`)
)

var reportFixPatternsByExtension = map[string]reportFixPatterns{
	".kt": {
		withoutReason: []*regexp.Regexp{bracketRegex, parenthesisRegex},
		withReason:    []*regexp.Regexp{commentBlockRegex},
		eof:           true,
	},
	".go": {
		withoutReason: []*regexp.Regexp{emptyLineRegex, commentRegex, bracketRegex, goFunctionRegex},
		withReason:    []*regexp.Regexp{commentBlockRegex},
	},
	".dart": {
		withoutReason: []*regexp.Regexp{bracketRegex},
	},
	".php": {
		withoutReason: []*regexp.Regexp{bracketRegex, listRegex, phpEndBracketRegex},
	},
	".c":     cppSwiftValaReportFixPatterns(),
	".cpp":   cppSwiftValaReportFixPatterns(),
	".cxx":   cppSwiftValaReportFixPatterns(),
	".h":     cppSwiftValaReportFixPatterns(),
	".hpp":   cppSwiftValaReportFixPatterns(),
	".m":     cppSwiftValaReportFixPatterns(),
	".swift": cppSwiftValaReportFixPatterns(),
	".vala":  cppSwiftValaReportFixPatterns(),
}

func cppSwiftValaReportFixPatterns() reportFixPatterns {
	return reportFixPatterns{
		withoutReason: []*regexp.Regexp{emptyLineRegex, bracketRegex},
		withReason:    []*regexp.Regexp{lcovExcludeRegex},
	}
}

const maxReportFixSourceSize = 64 << 20

type reportFixer struct {
	root  string
	cache map[string]reportFixes
}

func newReportFixer(root string) *reportFixer {
	if root == "" {
		return nil
	}
	return &reportFixer{root: root, cache: make(map[string]reportFixes)}
}

func (f *reportFixer) ignore(repoPath string, line uint32) bool {
	if f == nil {
		return false
	}
	fixes := f.forFile(repoPath)
	if fixes.eof > 0 && line > fixes.eof {
		return true
	}
	_, ignored := fixes.lines[line]
	return ignored
}

func (f *reportFixer) forFile(repoPath string) reportFixes {
	if f == nil {
		return reportFixes{}
	}
	if fixes, ok := f.cache[repoPath]; ok {
		return fixes
	}

	patterns, supported := reportFixPatternsByExtension[path.Ext(repoPath)]
	if !supported || filepath.IsAbs(repoPath) {
		return reportFixes{}
	}
	clean := filepath.Clean(filepath.FromSlash(repoPath))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return reportFixes{}
	}
	fixes := readReportFixes(filepath.Join(f.root, clean), patterns)
	f.cache[repoPath] = fixes
	return fixes
}

func readReportFixes(filename string, patterns reportFixPatterns) reportFixes {
	info, err := os.Stat(filename)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxReportFixSourceSize {
		return reportFixes{}
	}
	data, err := os.ReadFile(filename)
	if err != nil || !utf8.Valid(data) {
		return reportFixes{}
	}

	lines := splitSourceLines(string(data))
	fixes := reportFixes{lines: make(map[uint32]struct{})}
	var starts, stops []uint32
	for i, line := range lines {
		lineNumber := uint32(i + 1)
		switch {
		case matchesAnyReportFixPattern(line, patterns.withReason):
			fixes.lines[lineNumber] = struct{}{}
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "/*") || strings.Contains(trimmed, "LCOV_EXCL_START") {
				starts = append(starts, lineNumber)
			} else if strings.HasSuffix(trimmed, "*/") ||
				strings.Contains(trimmed, "LCOV_EXCL_STOP") || strings.Contains(trimmed, "LCOV_EXCL_END") {
				stops = append(stops, lineNumber)
			}
		case matchesAnyReportFixPattern(line, patterns.withoutReason):
			fixes.lines[lineNumber] = struct{}{}
		}
	}
	for i := 0; i < len(starts) && i < len(stops); i++ {
		for line := starts[i] + 1; line < stops[i]; line++ {
			fixes.lines[line] = struct{}{}
		}
	}
	if patterns.eof {
		fixes.eof = uint32(len(lines))
	}
	return fixes
}

func splitSourceLines(contents string) []string {
	if contents == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(contents, "\n"), "\n")
}

func matchesAnyReportFixPattern(line string, patterns []*regexp.Regexp) bool {
	for _, pattern := range patterns {
		if pattern.MatchString(line) {
			return true
		}
	}
	return false
}

func (f *reportFixer) filterUnitRecord(record UnitCoverageRecord) UnitCoverageRecord {
	fixes := f.forFile(record.FilePath)
	record.HitLines = filterReportFixedLines(record.HitLines, fixes)
	record.PartialLines = filterReportFixedLines(record.PartialLines, fixes)
	record.ExecutableLines = filterReportFixedLines(record.ExecutableLines, fixes)
	return record
}

func filterReportFixedLines(lines []uint32, fixes reportFixes) []uint32 {
	if len(lines) == 0 || len(fixes.lines) == 0 && fixes.eof == 0 {
		return lines
	}
	filtered := make([]uint32, 0, len(lines))
	for _, line := range lines {
		if fixes.eof > 0 && line > fixes.eof {
			continue
		}
		if _, ignored := fixes.lines[line]; ignored {
			continue
		}
		filtered = append(filtered, line)
	}
	return filtered
}

func (f *reportFixer) filterDiffByFile(diffByFile map[string][]uint32) map[string][]uint32 {
	if f == nil {
		return diffByFile
	}
	filtered := make(map[string][]uint32, len(diffByFile))
	for filePath, lines := range diffByFile {
		kept := filterReportFixedLines(lines, f.forFile(filePath))
		if len(kept) > 0 {
			filtered[filePath] = kept
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	return filtered
}
