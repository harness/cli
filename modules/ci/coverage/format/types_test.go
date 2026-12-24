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

// scriptedReader returns one step at a time, retaining unread data when the
// caller's buffer is smaller than the step.
type scriptedReader []readStep

func (r *scriptedReader) Read(p []byte) (int, error) {
	if len(*r) == 0 {
		return 0, io.EOF
	}
	step := &(*r)[0]
	n := copy(p, step.data)
	step.data = step.data[n:]
	if step.data != "" {
		return n, nil
	}
	err := step.err
	*r = (*r)[1:]
	return n, err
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

func TestCoverageNewParser_ReadErrorFailsParse(t *testing.T) {
	errDisk := errors.New("input/output error")
	for formatName, report := range oneRecordReports {
		for name, steps := range map[string]scriptedReader{
			"error on first read":        {{err: errDisk}},
			"error with first 3 bytes":   {{data: report[:3], err: errDisk}, {data: report[3:]}},
			"error after first 3 bytes":  {{data: report[:3]}, {err: errDisk}, {data: report[3:]}},
			"error with the last bytes":  {{data: report[:3]}, {data: report[3:], err: errDisk}},
			"error after the last bytes": {{data: report[:3]}, {data: report[3:]}, {err: errDisk}},
		} {
			p, err := NewParser(formatName)
			if err != nil {
				t.Fatalf("NewParser(%q) error = %v", formatName, err)
			}
			if n, err := parseAll(p, &steps); err == nil {
				t.Errorf("%s, %s: Parse() = %d records, nil error; want a failure", formatName, name, n)
			}
		}
	}
}

func TestCoverageNewParser_ReadErrorBeatsParserError(t *testing.T) {
	errDisk := errors.New("input/output error")
	p, err := NewParser(FormatGo)
	if err != nil {
		t.Fatalf("NewParser() error = %v", err)
	}
	steps := scriptedReader{{data: "mod", err: errDisk}}
	if _, err := parseAll(p, &steps); !errors.Is(err, errDisk) {
		t.Errorf("Parse() error = %v, want the read error, not the missing mode: header", err)
	}
}

func TestCoverageNewParser_LaterReadErrorKeepsParserError(t *testing.T) {
	errDisk := errors.New("input/output error")
	p, err := NewParser(FormatGo)
	if err != nil {
		t.Fatalf("NewParser() error = %v", err)
	}
	steps := scriptedReader{{data: "bad header\n"}, {err: errDisk}}
	if _, err := parseAll(p, &steps); err == nil || errors.Is(err, errDisk) {
		t.Errorf("Parse() error = %v, want the bad mode line error", err)
	}
}

func TestCoverageNewParser_Latin1XMLDetectsAndParses(t *testing.T) {
	reports := map[string]string{
		FormatJacoco:    `<report name="caf` + "\xe9" + `"><package name="x"><sourcefile name="A.java"><line nr="1" mi="0" ci="1" mb="0" cb="0"/></sourcefile></package></report>`,
		FormatCobertura: `<coverage><packages><package name="caf` + "\xe9" + `"><classes><class filename="a.go"><lines><line number="1" hits="1"/></lines></class></classes></package></packages></coverage>`,
		FormatClover:    `<coverage generated="1"><project name="caf` + "\xe9" + `"><file name="a.php" path="a.php"><line num="1" type="stmt" count="1"/></file></project></coverage>`,
	}
	for wantFormat, body := range reports {
		content := `<?xml version="1.0" encoding="ISO-8859-1"?>` + body
		formatName, err := Detect(strings.NewReader(content))
		if err != nil || formatName != wantFormat {
			t.Fatalf("Detect() = %q, %v; want %q", formatName, err, wantFormat)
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

func TestParseLineNumber(t *testing.T) {
	tests := []struct {
		in     string
		want   uint32
		wantOK bool
	}{
		{in: "1", want: 1, wantOK: true},
		{in: "4294967295", want: 4294967295, wantOK: true},
		{in: "4294967296"},
		{in: "0"},
		{in: "-1"},
		{in: ""},
		{in: "undefined"},
	}
	for _, tt := range tests {
		got, ok := parseLineNumber(tt.in)
		if got != tt.want || ok != tt.wantOK {
			t.Errorf("parseLineNumber(%q) = %d, %v; want %d, %v", tt.in, got, ok, tt.want, tt.wantOK)
		}
	}
}
