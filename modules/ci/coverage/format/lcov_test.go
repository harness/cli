// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"errors"
	"strings"
	"testing"
)

func TestCoverageLcovParser_ParseSingleFile(t *testing.T) {
	input := `SF:foo.go
DA:1,1
DA:2,0
DA:3,1
end_of_record
`
	records := collectCoverageLcov(t, input)
	want := map[uint32]LineType{1: LineCovered, 2: LineUncovered, 3: LineCovered}
	if len(records) != len(want) {
		t.Fatalf("got %d records, want %d", len(records), len(want))
	}
	for _, r := range records {
		if r.FilePath != "foo.go" {
			t.Errorf("FilePath = %q, want %q", r.FilePath, "foo.go")
		}
		if lt, ok := want[r.LineNumber]; !ok || lt != r.LineType {
			t.Errorf("line %d LineType = %v, want %v", r.LineNumber, r.LineType, want[r.LineNumber])
		}
	}
}

func TestCoverageLcovParser_ParseMultipleFiles(t *testing.T) {
	input := `SF:a.go
DA:1,1
end_of_record
SF:b.go
DA:1,0
end_of_record
`
	records := collectCoverageLcov(t, input)
	if len(records) != 2 {
		t.Fatalf("got %d records, want 2", len(records))
	}
	if records[0].FilePath != "a.go" || records[1].FilePath != "b.go" {
		t.Errorf("records = %+v, want files a.go then b.go", records)
	}
}

func TestCoverageLcovParser_ParseNoEndOfRecord(t *testing.T) {
	input := "SF:a.go\nDA:1,1\n"
	records := collectCoverageLcov(t, input)
	if len(records) != 1 || records[0].FilePath != "a.go" {
		t.Fatalf("records = %+v, want 1 record for a.go", records)
	}
}

func TestCoverageLcovParser_ParseEmptyFile(t *testing.T) {
	records := collectCoverageLcov(t, "")
	if len(records) != 0 {
		t.Fatalf("records = %+v, want none", records)
	}
}

func TestCoverageLcovParser_ParseEmptyLines(t *testing.T) {
	input := "SF:a.go\n\nDA:1,1\n\nend_of_record\n"
	records := collectCoverageLcov(t, input)
	if len(records) != 1 {
		t.Fatalf("got %d records, want 1", len(records))
	}
}

func TestCoverageLcovParser_IgnoreOtherFields(t *testing.T) {
	input := `SF:a.go
FN:1,myFunc
FNDA:1,myFunc
FNF:1
FNH:1
BRF:0
BRH:0
DA:1,1
end_of_record
`
	records := collectCoverageLcov(t, input)
	if len(records) != 1 || records[0].LineNumber != 1 {
		t.Fatalf("records = %+v, want 1 record for line 1", records)
	}
}

func TestCoverageLcovParser_ParseDAWithoutSF(t *testing.T) {
	input := `DA:1,1
SF:a.go
DA:2,1
end_of_record
`
	records := collectCoverageLcov(t, input)
	if len(records) != 1 || records[0].LineNumber != 2 {
		t.Fatalf("records = %+v, want only line 2 attributed to a.go", records)
	}
}

func TestCoverageLcovParser_Parse_MalformedDALine(t *testing.T) {
	input := "SF:a.go\nDA:bad\nend_of_record\n"
	p := newLcovParser()
	seq, err := p.Parse(strings.NewReader(input))
	if err != nil {
		t.Fatalf("Parse() error = %v, want nil top-level error", err)
	}
	for range seq {
	}
	if p.Err() == nil {
		t.Fatal("Err() = nil, want error after malformed DA line")
	}
}

// errReader fails on the first Read, simulating a mid-file I/O failure.
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestCoverageLcovParser_Parse_ScannerErrorIsSurfaced(t *testing.T) {
	wantErr := errors.New("boom")
	p := newLcovParser()
	seq, err := p.Parse(errReader{err: wantErr})
	if err != nil {
		t.Fatalf("Parse() error = %v, want nil top-level error", err)
	}
	for range seq {
	}
	if p.Err() == nil || !errors.Is(p.Err(), wantErr) {
		t.Fatalf("Err() = %v, want it to wrap %v", p.Err(), wantErr)
	}
}

func TestCoverageLcovParser_SkipsLinesBelowOne(t *testing.T) {
	input := "SF:a.go\nDA:0,1\nDA:-1,1\nDA:2,1\nend_of_record\n"
	records := collectCoverageLcov(t, input)
	if len(records) != 1 || records[0].LineNumber != 2 {
		t.Fatalf("records = %+v, want only line 2", records)
	}
}

func TestCoverageParseLcovLineData_InvalidFormat(t *testing.T) {
	cases := []string{"42", "42,5,abc,7", "", "abc,5", "42,abc", "4294967296,1"}
	for _, c := range cases {
		if _, _, err := parseLcovLineData(c); err == nil {
			t.Errorf("parseLcovLineData(%q) = nil error, want error", c)
		}
	}
}

func TestCoverageParseLcovLineData_Valid(t *testing.T) {
	tests := []struct {
		data      string
		wantLine  uint32
		wantCount int
	}{
		{data: "42,5", wantLine: 42, wantCount: 5},
		{data: "42,0,PKs1XyXUnl5bGdm6dYFUjA", wantLine: 42, wantCount: 0},
		{data: "1000000,999999", wantLine: 1000000, wantCount: 999999},
		{data: "0,1", wantLine: 0, wantCount: 1},
		{data: "-1,1", wantLine: 0, wantCount: 1},
	}
	for _, tt := range tests {
		ln, count, err := parseLcovLineData(tt.data)
		if err != nil || ln != tt.wantLine || count != tt.wantCount {
			t.Errorf("parseLcovLineData(%q) = (%d, %d, %v), want (%d, %d, nil)",
				tt.data, ln, count, err, tt.wantLine, tt.wantCount)
		}
	}
}

func collectCoverageLcov(t *testing.T, input string) []LineRecord {
	t.Helper()
	p := newLcovParser()
	seq, err := p.Parse(strings.NewReader(input))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	var records []LineRecord
	for r := range seq {
		records = append(records, r)
	}
	if err := p.Err(); err != nil {
		t.Fatalf("Err() = %v, want nil", err)
	}
	return records
}

func TestCoverageLcovParser_ParseTrimsLineWhitespace(t *testing.T) {
	input := "SF:foo.go  \r\nDA:1,1\r\n  DA:2,0\t\r\nend_of_record\r\n"
	records := collectCoverageLcov(t, input)
	if len(records) != 2 {
		t.Fatalf("got %d records, want 2: %+v", len(records), records)
	}
	for _, r := range records {
		if r.FilePath != "foo.go" {
			t.Errorf("FilePath = %q, want %q", r.FilePath, "foo.go")
		}
	}
	if records[0].LineType != LineCovered || records[1].LineType != LineUncovered {
		t.Errorf("line types = %v, %v; want covered, uncovered", records[0].LineType, records[1].LineType)
	}
}
