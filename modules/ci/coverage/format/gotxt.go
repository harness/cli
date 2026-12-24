// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"bufio"
	"fmt"
	"io"
	"iter"
	"maps"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/harness/cli/v3/modules/ci/coverage/repopath"
)

// gotxtParser decodes the text format `go test -coverprofile` produces.
type gotxtParser struct {
	err error
}

func newGotxtParser() *gotxtParser {
	return &gotxtParser{}
}

func (p *gotxtParser) Err() error { return p.err }

// PathRules stops at a Go module directory: an import path under it names
// the file exactly, so a suffix match elsewhere would be a different file.
func (p *gotxtParser) PathRules() repopath.Rules { return repopath.Rules{StopOnManifestMiss: true} }

var goProfileLineRe = regexp.MustCompile(`^(.+):(\d+)\.(\d+),(\d+)\.(\d+) (\d+) (\d+)$`)

type goBlock struct {
	startLine int
	startCol  int
	endLine   int
	endCol    int
	numStmt   int
	count     int
}

type goProfile struct {
	files  []string
	blocks map[string][]goBlock
}

type goBlocksByStart []goBlock

func (b goBlocksByStart) Len() int      { return len(b) }
func (b goBlocksByStart) Swap(i, j int) { b[i], b[j] = b[j], b[i] }
func (b goBlocksByStart) Less(i, j int) bool {
	return b[i].startLine < b[j].startLine || b[i].startLine == b[j].startLine && b[i].startCol < b[j].startCol
}

// mergeGoBlocks mirrors x/tools/cover: sort by start, then merge only adjacent
// identical spans, so the result depends on the same ordering HCli sees.
func mergeGoBlocks(blocks []goBlock, mode string) ([]goBlock, error) {
	sort.Sort(goBlocksByStart(blocks))
	j := 1
	for i := 1; i < len(blocks); i++ {
		b, last := blocks[i], &blocks[j-1]
		if b.startLine == last.startLine && b.startCol == last.startCol && b.endLine == last.endLine && b.endCol == last.endCol {
			if b.numStmt != last.numStmt {
				return nil, fmt.Errorf("inconsistent NumStmt: changed from %d to %d", last.numStmt, b.numStmt)
			}
			if mode == "set" {
				last.count |= b.count
			} else {
				last.count += b.count
			}
			continue
		}
		blocks[j] = b
		j++
	}
	if len(blocks) == 0 {
		return blocks, nil
	}
	return blocks[:j], nil
}

func (p *gotxtParser) Parse(reader io.Reader) (iter.Seq[LineRecord], error) {
	profile, err := readGoProfile(reader)
	if err != nil {
		p.err = err
		return func(func(LineRecord) bool) {}, nil
	}
	return func(yield func(LineRecord) bool) {
		for _, fileName := range profile.files {
			if !yieldGoFile(fileName, profile.blocks[fileName], yield) {
				return
			}
		}
	}, nil
}

// The whole profile is read first because merging needs every block.
func readGoProfile(reader io.Reader) (goProfile, error) {
	scanner := bufio.NewScanner(reader)
	profile := goProfile{blocks: make(map[string][]goBlock)}
	mode := ""
	for scanner.Scan() {
		line := scanner.Text()
		if mode == "" {
			const modePrefix = "mode: "
			if !strings.HasPrefix(line, modePrefix) || line == modePrefix {
				return goProfile{}, fmt.Errorf("bad mode line: %v", line)
			}
			mode = line[len(modePrefix):]
			continue
		}
		fileName, block, err := parseGoBlock(line)
		if err != nil {
			return goProfile{}, err
		}
		if _, seen := profile.blocks[fileName]; !seen {
			profile.files = append(profile.files, fileName)
		}
		profile.blocks[fileName] = append(profile.blocks[fileName], block)
	}
	if err := scanner.Err(); err != nil {
		return goProfile{}, err
	}

	sort.Strings(profile.files)
	for _, fileName := range profile.files {
		merged, err := mergeGoBlocks(profile.blocks[fileName], mode)
		if err != nil {
			return goProfile{}, err
		}
		profile.blocks[fileName] = merged
	}
	return profile, nil
}

// maxGoBlockLines is far above any real block, which spans one function body.
const maxGoBlockLines = 1 << 20

// parseGoBlock parses "file:startLine.startCol,endLine.endCol numStmt count".
func parseGoBlock(line string) (string, goBlock, error) {
	m := goProfileLineRe.FindStringSubmatch(line)
	if m == nil {
		return "", goBlock{}, fmt.Errorf("line %q doesn't match expected format", line)
	}
	var nums [6]int
	for i := range nums {
		n, err := strconv.Atoi(m[i+2])
		if err != nil {
			return "", goBlock{}, fmt.Errorf("line %q: %w", line, err)
		}
		nums[i] = n
	}
	// Bound the span so a malformed block cannot expand into millions of lines.
	start, end := int64(nums[0]), int64(nums[2])
	if start < 1 || end < start || end > math.MaxUint32 || end-start >= maxGoBlockLines {
		return "", goBlock{}, fmt.Errorf("line %q: invalid line range %d-%d", line, nums[0], nums[2])
	}
	return m[1], goBlock{
		startLine: nums[0],
		startCol:  nums[1],
		endLine:   nums[2],
		endCol:    nums[3],
		numStmt:   nums[4],
		count:     nums[5],
	}, nil
}

// A line some blocks ran and others did not is partial.
func yieldGoFile(fileName string, blocks []goBlock, yield func(LineRecord) bool) bool {
	type lineRuns struct{ covered, uncovered bool }
	runs := make(map[int]lineRuns)
	for _, block := range blocks {
		for line := block.startLine; line <= block.endLine; line++ {
			r := runs[line]
			if block.count > 0 {
				r.covered = true
			} else {
				r.uncovered = true
			}
			runs[line] = r
		}
	}

	for _, line := range slices.Sorted(maps.Keys(runs)) {
		lineType := LineUncovered
		switch r := runs[line]; {
		case r.covered && r.uncovered:
			lineType = LinePartial
		case r.covered:
			lineType = LineCovered
		}
		if !yield(LineRecord{FilePath: fileName, LineNumber: uint32(line), LineType: lineType}) {
			return false
		}
	}
	return true
}
