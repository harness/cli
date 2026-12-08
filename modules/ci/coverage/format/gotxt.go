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
				return nil, fmt.Errorf("failed to parse go coverage file: inconsistent NumStmt: changed from %d to %d", last.numStmt, b.numStmt)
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
	scanner := bufio.NewScanner(reader)
	blocksByFile := make(map[string][]goBlock)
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
		}

		blocksByFile[fileName] = append(blocksByFile[fileName], goBlock{startLine: startLine, startCol: startCol, endLine: endLine, endCol: endCol, numStmt: numStmt, count: count})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	sort.Strings(fileOrder)
	for _, fileName := range fileOrder {
		merged, err := mergeGoBlocks(blocksByFile[fileName], mode)
		if err != nil {
			return nil, err
		}
		blocksByFile[fileName] = merged
	}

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
