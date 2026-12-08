// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"strings"
	"testing"
)

func TestCoverageNewParser_BOMPrefixedReportsDetectAndParse(t *testing.T) {
	for _, report := range []string{
		"mode: set\nexample.com/pkg/file.go:1.1,1.10 1 1\n",
		"SF:a.go\nDA:1,1\nend_of_record\n",
		`{"source_files":[{"name":"a.go","coverage":[1]}]}`,
		`<report name="p"><package name="x"><sourcefile name="A.java"><line nr="1" mi="0" ci="1" mb="0" cb="0"/></sourcefile></package></report>`,
		`<coverage><packages><package><classes><class filename="a.go"><lines><line number="1" hits="1"/></lines></class></classes></package></packages></coverage>`,
		`<coverage generated="1"><project><file name="a.php" path="a.php"><line num="1" type="stmt" count="1"/></file></project></coverage>`,
	} {
		content := "\uFEFF" + report
		formatName, err := Detect(strings.NewReader(content))
		if err != nil {
			t.Fatalf("Detect(%q) error = %v", content, err)
		}
		p, err := NewParser(formatName)
		if err != nil {
			t.Fatalf("NewParser(%q) error = %v", formatName, err)
		}
		seq, err := p.Parse(strings.NewReader(content))
		if err != nil {
			t.Fatalf("%s Parse() error = %v", formatName, err)
		}
		n := 0
		for range seq {
			n++
		}
		if p.Err() != nil || n != 1 {
			t.Errorf("%s Parse() = %d records, err %v; want 1 record", formatName, n, p.Err())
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
