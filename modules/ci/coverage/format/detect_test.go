// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import "testing"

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
			name:    "go first line path",
			content: "pkg/foo.go:1.1,2.2 1 1\n",
			want:    FormatGo,
		},
		{
			name:    "coveralls source_files",
			content: `{"source_files":[{"name":"a.go","coverage":[1,null,0]}]}`,
			want:    FormatCoveralls,
		},
		{
			name:    "xml declaration before jacoco root",
			content: `<?xml version="1.0"?><report name="p"></report>`,
			want:    FormatJacoco,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Detect([]byte(tt.content))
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
	for _, content := range []string{"", "   ", "not-a-report", `{"files":[]}`, `<root></root>`} {
		if _, err := Detect([]byte(content)); err == nil {
			t.Errorf("Detect(%q) = nil error, want unrecognized", content)
		}
	}
}

func TestCoverageDetect_CloverWinsOverCoberturaWhenGeneratedPresent(t *testing.T) {
	// Both Clover and Cobertura use a <coverage> root; generated selects Clover.
	got, err := Detect([]byte(`<coverage generated="1"><project></project></coverage>`))
	if err != nil {
		t.Fatalf("Detect() error = %v", err)
	}
	if got != FormatClover {
		t.Fatalf("Detect() = %q, want %q", got, FormatClover)
	}

	got, err = Detect([]byte(`<coverage><packages></packages></coverage>`))
	if err != nil {
		t.Fatalf("Detect() error = %v", err)
	}
	if got != FormatCobertura {
		t.Fatalf("Detect() = %q, want %q", got, FormatCobertura)
	}
}
