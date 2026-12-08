// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"errors"
	"io"
	"strings"
	"testing"
)

var oneRecordReports = map[string]string{
	FormatGo:        "mode: set\nexample.com/pkg/file.go:1.1,1.10 1 1\n",
	FormatLCOV:      "SF:a.go\nDA:1,1\nend_of_record\n",
	FormatCoveralls: `{"source_files":[{"name":"a.go","coverage":[1]}]}`,
	FormatJacoco:    `<report name="p"><package name="x"><sourcefile name="A.java"><line nr="1" mi="0" ci="1" mb="0" cb="0"/></sourcefile></package></report>`,
	FormatCobertura: `<coverage><packages><package><classes><class filename="a.go"><lines><line number="1" hits="1"/></lines></class></classes></package></packages></coverage>`,
	FormatClover:    `<coverage generated="1"><project><file name="a.php" path="a.php"><line num="1" type="stmt" count="1"/></file></project></coverage>`,
}

type readStep struct {
	data string
	err  error
}

// scriptedReader returns one step per Read, then EOF, so an error dropped by
// a buffering layer would look like a shorter or empty report.
type scriptedReader []readStep

func (r *scriptedReader) Read(p []byte) (int, error) {
	if len(*r) == 0 {
		return 0, io.EOF
	}
	step := (*r)[0]
	*r = (*r)[1:]
	return copy(p, step.data), step.err
}

func parseAll(p Parser, r io.Reader) (int, error) {
	seq, err := p.Parse(r)
	if err != nil {
		return 0, err
	}
	n := 0
	for range seq {
		n++
	}
	return n, p.Err()
}

func TestCoverageNewParser_SurfacesReadErrorAtStart(t *testing.T) {
	errDisk := errors.New("input/output error")
	for formatName, report := range oneRecordReports {
		for name, steps := range map[string]scriptedReader{
			"error on first read":       {{err: errDisk}},
			"error with first 3 bytes":  {{data: report[:3], err: errDisk}, {data: report[3:]}},
			"error after first 3 bytes": {{data: report[:3]}, {err: errDisk}, {data: report[3:]}},
		} {
			p, err := NewParser(formatName)
			if err != nil {
				t.Fatalf("NewParser(%q) error = %v", formatName, err)
			}
			if _, err := parseAll(p, &steps); !errors.Is(err, errDisk) {
				t.Errorf("%s, %s: Parse() error = %v, want the read error", formatName, name, err)
			}
		}
	}
}

func TestCoverageNewParser_ReadErrorBeatsTruncatedLastLine(t *testing.T) {
	errDisk := errors.New("input/output error")
	for formatName, steps := range map[string]scriptedReader{
		FormatGo:   {{data: "mode: set\nfoo.go:1.1,2.2 1 1\n"}, {data: "foo.go:1.1,3", err: errDisk}},
		FormatLCOV: {{data: "SF:a.go\nDA:1,1\n"}, {data: "DA:2", err: errDisk}},
	} {
		p, err := NewParser(formatName)
		if err != nil {
			t.Fatalf("NewParser(%q) error = %v", formatName, err)
		}
		if _, err := parseAll(p, &steps); !errors.Is(err, errDisk) {
			t.Errorf("%s Parse() error = %v, want the read error", formatName, err)
		}
	}
}

func TestCoverageNewParser_BOMPrefixedReportsDetectAndParse(t *testing.T) {
	for wantFormat, report := range oneRecordReports {
		content := "\uFEFF" + report
		formatName, err := Detect(strings.NewReader(content))
		if err != nil || formatName != wantFormat {
			t.Fatalf("Detect(%q) = %q, %v; want %q", content, formatName, err, wantFormat)
		}
		p, err := NewParser(formatName)
		if err != nil {
			t.Fatalf("NewParser(%q) error = %v", formatName, err)
		}
		if n, err := parseAll(p, strings.NewReader(content)); err != nil || n != 1 {
			t.Errorf("%s Parse() = %d records, err %v; want 1 record", formatName, n, err)
		}
	}
}

func TestNewCoverageParser(t *testing.T) {
	for _, format := range []string{
		FormatGo, FormatLCOV, FormatJacoco,
		FormatClover, FormatCobertura, FormatCoveralls,
	} {
		if _, err := NewParser(format); err != nil {
			t.Errorf("NewParser(%q) = %v, want nil error", format, err)
		}
	}

	for _, format := range []string{"unknown", ""} {
		if _, err := NewParser(format); err == nil {
			t.Errorf("NewParser(%q) = nil error, want error", format)
		}
	}
}
