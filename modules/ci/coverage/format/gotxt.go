// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"bufio"
	"fmt"
	"io"
	"iter"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// gotxtParser decodes the text format `go test -coverprofile` produces.
type gotxtParser struct{}

func newGotxtParser() *gotxtParser {
	return &gotxtParser{}
}

func (p *gotxtParser) Err() error { return nil }

var goProfileLineRe = regexp.MustCompile(`^(.+):(\d+)\.(\d+),(\d+)\.(\d+) (\d+) (\d+)$`)

type goBlock struct {
	startLine int
	startCol  int
	endLine   int
	endCol    int
	numStmt   int
	count     int
}

type goBlockKey struct {
	startLine, startCol, endLine, endCol int
}

func (p *gotxtParser) Parse(reader io.Reader) (iter.Seq[LineRecord], error) {
	scanner := bufio.NewScanner(reader)
	blocksByFile := make(map[string][]goBlock)
	blockIndexByFile := make(map[string]map[goBlockKey]int)
	var fileOrder []string
	seenFile := make(map[string]bool)
	mode := ""

	for scanner.Scan() {
		line := scanner.Text()
		if mode == "" {
			const modePrefix = "mode: "
			if !strings.HasPrefix(line, modePrefix) || line == modePrefix {
				return nil, fmt.Errorf("failed to parse go coverage file: bad mode line: %v", line)
			}
			mode = line[len(modePrefix):]
			continue
		}
		m := goProfileLineRe.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("failed to parse go coverage file: line %q doesn't match expected format", line)
		}
		var nums [6]int
		for i := range nums {
			n, err := strconv.Atoi(m[i+2])
			if err != nil {
				return nil, fmt.Errorf("failed to parse go coverage file: line %q: %w", line, err)
			}
			nums[i] = n
		}
		fileName := m[1]
		startLine, startCol, endLine, endCol, numStmt, count := nums[0], nums[1], nums[2], nums[3], nums[4], nums[5]
		if !seenFile[fileName] {
			seenFile[fileName] = true
			fileOrder = append(fileOrder, fileName)
			blockIndexByFile[fileName] = make(map[goBlockKey]int)
		}

		key := goBlockKey{startLine, startCol, endLine, endCol}
		if idx, ok := blockIndexByFile[fileName][key]; ok {
			existing := &blocksByFile[fileName][idx]
			if existing.numStmt != numStmt {
				return nil, fmt.Errorf("failed to parse go coverage file: inconsistent NumStmt: changed from %d to %d", existing.numStmt, numStmt)
			}
			if mode == "set" {
				if count > 0 {
					existing.count = 1
				}
			} else {
				existing.count += count
			}
			continue
		}
		blockIndexByFile[fileName][key] = len(blocksByFile[fileName])
		blocksByFile[fileName] = append(blocksByFile[fileName], goBlock{startLine: startLine, startCol: startCol, endLine: endLine, endCol: endCol, numStmt: numStmt, count: count})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	sort.Strings(fileOrder)

	return func(yield func(LineRecord) bool) {
		for _, fileName := range fileOrder {
			lineCounts := make(map[int][]int)
			for _, block := range blocksByFile[fileName] {
				for line := block.startLine; line <= block.endLine; line++ {
					lineCounts[line] = append(lineCounts[line], block.count)
				}
			}
			lines := make([]int, 0, len(lineCounts))
			for line := range lineCounts {
				lines = append(lines, line)
			}
			sort.Ints(lines)
			for _, line := range lines {
				hasCovered := false
				hasUncovered := false
				for _, count := range lineCounts[line] {
					if count > 0 {
						hasCovered = true
					} else {
						hasUncovered = true
					}
				}
				lineType := LineUncovered
				switch {
				case hasCovered && hasUncovered:
					lineType = LinePartial
				case hasCovered:
					lineType = LineCovered
				}
				if !yield(LineRecord{
					FilePath:   fileName,
					LineNumber: uint32(line),
					LineType:   lineType,
				}) {
					return
				}
			}
		}
	}, nil
}
