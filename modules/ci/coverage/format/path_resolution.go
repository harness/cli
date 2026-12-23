// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"fmt"
	"strings"

	"github.com/harness/cli/v3/pkg/hlog"
)

// pathResolutionStats counts one report's path outcomes. The customer-visible
// summary is logged once; per-file detail stays at debug.
type pathResolutionStats struct {
	exact    int
	suffix   int
	notFound int
	basename int
	dropped  int
	examples []string
}

const pathResolutionExampleLimit = 5

// PathResolution is one report's path-resolution counts.
type PathResolution struct {
	stats pathResolutionStats
}

// Log prints one line for this report's path outcomes.
// file is the coverage report. externalID is set once presign has returned one.
// succeeded is true only when this report finished. The reassurance that the
// upload continued is printed only then, and only when nothing was dropped.
// An all-exact report stays at debug. Each dropped path is warned on its own line.
func (p PathResolution) Log(file, externalID string, succeeded bool) {
	message, quiet := p.summary(file, externalID, succeeded)
	switch {
	case message == "":
	case quiet:
		hlog.Debug(message)
	default:
		hlog.Info(message)
	}
}

// summary builds the Log line. quiet means it belongs at debug, not info.
func (p PathResolution) summary(file, externalID string, succeeded bool) (message string, quiet bool) {
	stats := p.stats
	if stats.exact+stats.suffix+stats.notFound+stats.basename+stats.dropped == 0 {
		return "", true
	}
	exact := pathCount(stats.exact, "matched the repository exactly", "matched the repository exactly")
	if stats.suffix == 0 && stats.notFound == 0 && stats.basename == 0 && stats.dropped == 0 {
		return pathResolutionLine(file, externalID, exact), true
	}

	parts := []string{exact}
	if stats.suffix > 0 {
		parts = append(parts, pathCount(stats.suffix, "matched by path suffix", "matched by path suffix"))
	}
	if stats.notFound > 0 {
		parts = append(parts, pathCount(stats.notFound,
			"was not in the repository and was stored as reported",
			"were not in the repository and were stored as reported"))
	}
	if stats.basename > 0 {
		parts = append(parts, pathCount(stats.basename,
			"matched only by filename and was stored as reported",
			"matched only by filename and were stored as reported"))
	}
	if stats.dropped > 0 {
		parts = append(parts, pathCount(stats.dropped, "was dropped", "were dropped"))
	}
	message = pathResolutionLine(file, externalID, strings.Join(parts, ", "))
	if len(stats.examples) > 0 {
		message += ". Examples: " + strings.Join(stats.examples, ", ")
	}
	if succeeded && stats.dropped == 0 {
		message += ". The coverage upload was not stopped because of these paths"
	}
	return message, false
}

func pathResolutionLine(file, externalID, body string) string {
	line := "Coverage file paths: "
	if file != "" {
		line += "file=" + file + " "
	}
	if externalID != "" {
		line += "external_id=" + externalID + " "
	}
	return line + body
}

func pathCount(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func (s *pathResolutionStats) noteExact() {
	s.exact++
}

func (s *pathResolutionStats) noteSuffix(raw, resolved string) {
	s.suffix++
	hlog.Debug("coverage path matched by unique suffix", "path", raw, "matched", resolved)
	s.noteExample(raw)
}

func (s *pathResolutionStats) noteNotFound(raw, stored string) {
	s.notFound++
	hlog.Debug("coverage path was not found in the repository", "path", raw, "stored", stored)
	s.noteExample(raw)
}

func (s *pathResolutionStats) noteBasename(raw, matched, stored string) {
	s.basename++
	hlog.Debug("coverage path matched by basename only; refusing unique-suffix match",
		"path", raw, "matched", matched, "stored", stored)
	s.noteExample(raw)
}

func (s *pathResolutionStats) noteDropped(raw string) {
	s.dropped++
	s.noteExample(raw)
}

func (s *pathResolutionStats) noteExample(raw string) {
	if len(s.examples) >= pathResolutionExampleLimit {
		return
	}
	s.examples = append(s.examples, raw)
}
