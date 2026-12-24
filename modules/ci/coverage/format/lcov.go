// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"bufio"
	"fmt"
	"io"
	"iter"
	"math"
	"strconv"
	"strings"

	"github.com/harness/cli/v3/modules/ci/coverage/repopath"
)

// lcovParser decodes LCOV tracefiles (DA: line-hit records).
type lcovParser struct {
	err error
}

func newLcovParser() *lcovParser {
	return &lcovParser{}
}

func (p *lcovParser) Err() error { return p.err }

func (p *lcovParser) PathRules() repopath.Rules { return repopath.Rules{} }

func (p *lcovParser) Parse(reader io.Reader) (iter.Seq[LineRecord], error) {
	return func(yield func(LineRecord) bool) {
		scanner := bufio.NewScanner(reader)
		currFile := ""
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			switch {
			case strings.HasPrefix(line, "SF:"):
				currFile = strings.TrimPrefix(line, "SF:")
			case line == "end_of_record":
				currFile = ""
			case strings.HasPrefix(line, "DA:"):
				if currFile == "" {
					continue
				}
				lineNum, count, err := parseLcovLineData(strings.TrimPrefix(line, "DA:"))
				if err != nil {
					p.err = err
					return
				}
				if lineNum == 0 {
					continue
				}
				lineType := LineUncovered
				if count > 0 {
					lineType = LineCovered
				}
				if !yield(LineRecord{
					FilePath:   currFile,
					LineNumber: lineNum,
					LineType:   lineType,
				}) {
					return
				}
			}
		}
		if err := scanner.Err(); err != nil {
			p.err = fmt.Errorf("error reading lcov file: %w", err)
		}
	}, nil
}

// parseLcovLineData reads "<line>,<count>[,<checksum>]". The checksum is ignored.
// A line below 1 returns line 0, which Parse skips, as the other parsers do.
func parseLcovLineData(data string) (uint32, int, error) {
	parts := strings.Split(data, ",")
	if len(parts) != 2 && len(parts) != 3 {
		return 0, 0, fmt.Errorf("malformed DA line data: %q", data)
	}
	lineNum, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || lineNum > math.MaxUint32 {
		return 0, 0, fmt.Errorf("malformed DA line data: %q", data)
	}
	count, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, fmt.Errorf("malformed DA line data: %q", data)
	}
	if lineNum < 1 {
		return 0, count, nil
	}
	return uint32(lineNum), count, nil
}
