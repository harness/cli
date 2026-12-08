// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"strings"
	"testing"
	"testing/iotest"
)

func TestCoverageDetect(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "jacoco root report",
			content: `<report name="p"><package name="x"><sourcefile name="A.java"><line nr="1" mi="0" ci="1" mb="0" cb="0"/></sourcefile></package></report>`,
			want:    FormatJacoco,
		},
		{
			name:    "cobertura root coverage",
			content: `<coverage><packages><package><classes><class filename="a.go"><lines><line number="1" hits="1"/></lines></class></classes></package></packages></coverage>`,
			want:    FormatCobertura,
		},
		{
			name:    "scoverage root",
			content: `<scoverage><packages></packages></scoverage>`,
			want:    FormatCobertura,
		},
		{
			name:    "clover coverage with generated attr",
			content: `<coverage generated="123"><project><file name="a.php" path="a.php"><line num="1" type="stmt" count="1"/></file></project></coverage>`,
			want:    FormatClover,
		},
		{
			name:    "clover coverage with clover attr",
			content: `<coverage clover="4.0.0"><project><file name="a.php" path="a.php"><line num="1" type="stmt" count="1"/></file></project></coverage>`,
			want:    FormatClover,
		},
		{
			name:    "clover project child without attrs",
			content: `<coverage><project><file name="a.php" path="a.php"><line num="1" type="stmt" count="1"/></file></project></coverage>`,
			want:    FormatClover,
		},
		{
			name:    "clover file directly under coverage root",
			content: `<coverage><file name="foo.go"><line num="1" type="stmt" count="1"/></file></coverage>`,
			want:    FormatClover,
		},
		{
			name:    "lcov end_of_record",
			content: "SF:a.go\nDA:1,1\nend_of_record\n",
			want:    FormatLCOV,
		},
		{
			name:    "go mode header",
			content: "mode: set\nfoo.go:1.1,2.2 1 1\n",
			want:    FormatGo,
		},
		{
			name:    "go mode atomic no space after colon",
			content: "mode:atomic\nfoo.go:1.1,2.2 1 1\n",
			want:    FormatGo,
		},
		{
			name:    "coveralls source_files",
			content: `{"source_files":[{"name":"a.go","coverage":[1,null,0]}]}`,
			want:    FormatCoveralls,
		},
		{
			name:    "coveralls source_files after a value larger than the read buffer",
			content: `{"pad":"` + strings.Repeat("x", 2*detectChunkSize) + `","source_files":[]}`,
			want:    FormatCoveralls,
		},
		{
			name:    "xml declaration before jacoco root",
			content: `<?xml version="1.0"?><report name="p"></report>`,
			want:    FormatJacoco,
		},
		{
			name:    "bom prefixed jacoco",
			content: "\uFEFF<?xml version=\"1.0\"?><report name=\"p\"></report>",
			want:    FormatJacoco,
		},
		{
			name:    "bom prefixed go mode",
			content: "\uFEFFmode: set\nfoo.go:1.1,2.2 1 1\n",
			want:    FormatGo,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Detect(strings.NewReader(tt.content))
			if err != nil {
				t.Fatalf("Detect() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("Detect() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCoverageDetect_Unrecognized(t *testing.T) {
	for _, content := range []string{
		"",
		"   ",
		"not-a-report",
		`{"files":[]}`,
		`{"meta":{"source_files":[]}}`,
		`<root></root>`,
		"pkg/foo.go:1.1,2.2 1 1\n",
	} {
		if _, err := Detect(strings.NewReader(content)); err == nil {
			t.Errorf("Detect(%q) = nil error, want unrecognized", content)
		}
	}
}

func TestCoverageDetect_LCOVMarkerSplitAcrossReads(t *testing.T) {
	for _, content := range []string{
		"SF:a.go\nDA:1,1\nend_of_record\n",
		strings.Repeat("TN:\n", detectChunkSize/4) + "SF:a.go\nDA:1,1\nend_of_record\n",
	} {
		got, err := Detect(iotest.OneByteReader(strings.NewReader(content)))
		if err != nil {
			t.Fatalf("Detect() error = %v", err)
		}
		if got != FormatLCOV {
			t.Fatalf("Detect() = %q, want %q", got, FormatLCOV)
		}
	}
}

func TestCoverageDetect_CloverWinsOverCobertura(t *testing.T) {
	got, err := Detect(strings.NewReader(`<coverage generated="1"><project></project></coverage>`))
	if err != nil {
		t.Fatalf("Detect() error = %v", err)
	}
	if got != FormatClover {
		t.Fatalf("Detect() = %q, want %q", got, FormatClover)
	}

	got, err = Detect(strings.NewReader(`<coverage clover="3.2"><project></project></coverage>`))
	if err != nil {
		t.Fatalf("Detect() error = %v", err)
	}
	if got != FormatClover {
		t.Fatalf("Detect() = %q, want %q", got, FormatClover)
	}

	got, err = Detect(strings.NewReader(`<coverage><file name="a.php"><line num="1" type="stmt" count="1"/></file></coverage>`))
	if err != nil {
		t.Fatalf("Detect() error = %v", err)
	}
	if got != FormatClover {
		t.Fatalf("Detect() = %q, want %q", got, FormatClover)
	}

	got, err = Detect(strings.NewReader(`<coverage><packages></packages></coverage>`))
	if err != nil {
		t.Fatalf("Detect() error = %v", err)
	}
	if got != FormatCobertura {
		t.Fatalf("Detect() = %q, want %q", got, FormatCobertura)
	}
}
