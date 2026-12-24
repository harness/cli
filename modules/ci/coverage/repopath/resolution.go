// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package repopath

import (
	"fmt"
	"strings"

	"github.com/harness/cli/v3/pkg/hlog"
)

// Resolution counts one report's path outcomes. The customer-visible
// summary is logged once; per-file detail stays at debug.
type Resolution struct {
	Exact    int
	Suffix   int
	NotFound int
	Basename int
	Dropped  int
	// Examples holds the first raw paths that did not match exactly.
	Examples []string
}

const exampleLimit = 5

// Log prints one line for this report's path outcomes.
// file is the coverage report. externalID is set once presign has returned one.
// succeeded is true only when this report finished. The reassurance that the
// upload continued is printed only then, and only when nothing was dropped.
// An all-exact report stays at debug. The resolver already warned on each
// dropped path as it dropped it.
func (p Resolution) Log(file, externalID string, succeeded bool) {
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
func (p Resolution) summary(file, externalID string, succeeded bool) (message string, quiet bool) {
	if p.Exact+p.Suffix+p.NotFound+p.Basename+p.Dropped == 0 {
		return "", true
	}
	exact := pathCount(p.Exact, "matched the repository exactly", "matched the repository exactly")
	if p.Suffix == 0 && p.NotFound == 0 && p.Basename == 0 && p.Dropped == 0 {
		return pathResolutionLine(file, externalID, exact), true
	}

	parts := []string{exact}
	if p.Suffix > 0 {
		parts = append(parts, pathCount(p.Suffix, "matched by path suffix", "matched by path suffix"))
	}
	if p.NotFound > 0 {
		parts = append(parts, pathCount(p.NotFound,
			"was not in the repository and was stored as reported",
			"were not in the repository and were stored as reported"))
	}
	if p.Basename > 0 {
		parts = append(parts, pathCount(p.Basename,
			"matched only by filename and was stored as reported",
			"matched only by filename and were stored as reported"))
	}
	if p.Dropped > 0 {
		parts = append(parts, pathCount(p.Dropped, "was dropped", "were dropped"))
	}
	message = pathResolutionLine(file, externalID, strings.Join(parts, ", "))
	if len(p.Examples) > 0 {
		message += ". Examples: " + strings.Join(p.Examples, ", ")
	}
	if succeeded && p.Dropped == 0 {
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

func (p *Resolution) noteExact() {
	p.Exact++
}

func (p *Resolution) noteSuffix(raw, resolved string) {
	p.Suffix++
	hlog.Debug("coverage path matched by unique suffix", "path", raw, "matched", resolved)
	p.noteExample(raw)
}

func (p *Resolution) noteNotFound(raw, stored string) {
	p.NotFound++
	hlog.Debug("coverage path was not found in the repository", "path", raw, "stored", stored)
	p.noteExample(raw)
}

func (p *Resolution) noteBasename(raw, matched, stored string) {
	p.Basename++
	hlog.Debug("coverage path matched by basename only; refusing unique-suffix match",
		"path", raw, "matched", matched, "stored", stored)
	p.noteExample(raw)
}

func (p *Resolution) noteDropped(raw string) {
	p.Dropped++
	p.noteExample(raw)
}

func (p *Resolution) noteExample(raw string) {
	if len(p.Examples) >= exampleLimit {
		return
	}
	p.Examples = append(p.Examples, raw)
}
