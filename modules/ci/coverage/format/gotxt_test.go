// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"strings"
	"testing"
)

func TestCoverageGotxtParser_Err(t *testing.T) {
	p := newGotxtParser()
	if err := p.Err(); err != nil {
		t.Fatalf("Err() = %v, want nil", err)
	}
}

func TestCoverageGotxtParser_Parse(t *testing.T) {
	input := `mode: set
example.com/pkg/file.go:3.14,5.2 1 1
example.com/pkg/file.go:7.14,9.2 1 0
`
	p := newGotxtParser()
	seq, err := p.Parse(strings.NewReader(input))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	var records []LineRecord
	for r := range seq {
		records = append(records, r)
	}
	want := map[uint32]LineType{
		3: LineCovered, 4: LineCovered, 5: LineCovered,
		7: LineUncovered, 8: LineUncovered, 9: LineUncovered,
	}
	if len(records) != len(want) {
		t.Fatalf("got %d records, want %d (each block expanded to every line it spans)", len(records), len(want))
	}
	for _, r := range records {
		if r.FilePath != "example.com/pkg/file.go" {
			t.Errorf("record has FilePath %q, want example.com/pkg/file.go: %+v", r.FilePath, r)
		}
		lt, ok := want[r.LineNumber]
		if !ok {
			t.Errorf("unexpected line number in record: %+v", r)
			continue
		}
		if r.LineType != lt {
			t.Errorf("line %d LineType = %v, want %v", r.LineNumber, r.LineType, lt)
		}
	}
}

func TestCoverageGotxtParser_Parse_InvalidInput(t *testing.T) {
	p := newGotxtParser()
	if _, err := p.Parse(strings.NewReader("not a coverage profile")); err == nil {
		t.Fatal("Parse() error = nil, want error")
	}
}

func TestCoverageGotxtParser_MergesDuplicateSetModeBlocks(t *testing.T) {
	input := `mode: set
example.com/pkg/file.go:3.14,5.2 1 0
example.com/pkg/file.go:3.14,5.2 1 1
`
	p := newGotxtParser()
	seq, err := p.Parse(strings.NewReader(input))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	var records []LineRecord
	for r := range seq {
		records = append(records, r)
	}
	for _, r := range records {
		if r.LineType != LineCovered {
			t.Errorf("line %d LineType = %v, want Covered (duplicate block OR'd under set mode)", r.LineNumber, r.LineType)
		}
	}
}

func TestCoverageGotxtParser_MergesDuplicateCountModeBlocks(t *testing.T) {
	input := `mode: count
example.com/pkg/file.go:3.14,5.2 1 2
example.com/pkg/file.go:3.14,5.2 1 3
`
	p := newGotxtParser()
	seq, err := p.Parse(strings.NewReader(input))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	for r := range seq {
		if r.LineType != LineCovered {
			t.Errorf("line %d LineType = %v, want Covered (summed counts stay positive)", r.LineNumber, r.LineType)
		}
	}
}

func collectGotxt(t *testing.T, input string) ([]LineRecord, error) {
	t.Helper()
	seq, err := newGotxtParser().Parse(strings.NewReader(input))
	if err != nil {
		return nil, err
	}
	var records []LineRecord
	for r := range seq {
		records = append(records, r)
	}
	return records, nil
}

func TestCoverageGotxtParser_SameStartDifferentEndIsAccepted(t *testing.T) {
	records, err := collectGotxt(t, "mode: set\na.go:3.14,5.2 1 1\na.go:3.14,9.2 1 0\n")
	if err != nil {
		t.Fatalf("Parse() error = %v, want nil", err)
	}
	if len(records) != 7 || records[0].LineType != LinePartial {
		t.Fatalf("records = %+v, want lines 3-9 with line 3 partial", records)
	}
}

func TestCoverageGotxtParser_FilesEmittedInSortedOrder(t *testing.T) {
	records, err := collectGotxt(t, "mode: set\nb.go:1.1,1.2 1 1\na.go:1.1,1.2 1 1\n")
	if err != nil || len(records) != 2 || records[0].FilePath != "a.go" || records[1].FilePath != "b.go" {
		t.Fatalf("records = %+v, err = %v, want a.go then b.go", records, err)
	}
}

func TestCoverageGotxtParser_StrictInput(t *testing.T) {
	tests := map[string]string{
		"blank line":           "mode: set\n\na.go:1.1,1.2 1 1\n",
		"mode without space":   "mode:set\na.go:1.1,1.2 1 1\n",
		"empty mode":           "mode: \na.go:1.1,1.2 1 1\n",
		"inconsistent NumStmt": "mode: set\na.go:1.1,1.2 1 1\na.go:1.1,1.2 2 1\n",
	}
	for name, input := range tests {
		if _, err := collectGotxt(t, input); err == nil {
			t.Errorf("%s: Parse() error = nil, want error", name)
		}
	}
}

func TestCoverageGotxtParser_EmptyInputYieldsNothing(t *testing.T) {
	records, err := collectGotxt(t, "")
	if err != nil || len(records) != 0 {
		t.Fatalf("records = %+v, err = %v, want none and no error", records, err)
	}
}

func TestCoverageGotxtParser_OnlyAdjacentIdenticalBlocksMerge(t *testing.T) {
	records, err := collectGotxt(t, "mode: set\na.go:3.1,5.2 1 0\na.go:3.1,9.2 1 1\na.go:3.1,5.2 1 1\n")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(records) != 7 || records[0].LineType != LinePartial || records[3].LineType != LineCovered {
		t.Fatalf("records = %+v, want lines 3-5 partial and 6-9 covered", records)
	}
	if _, err := collectGotxt(t, "mode: set\na.go:3.1,5.2 1 1\na.go:3.1,9.2 1 1\na.go:3.1,5.2 2 1\n"); err != nil {
		t.Fatalf("separated identical spans with different NumStmt: error = %v, want nil", err)
	}
}
