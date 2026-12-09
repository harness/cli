// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"errors"
	"io"
	"runtime"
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
		{"jacoco report root", `<report name="p"></report>`, FormatJacoco},
		{"jacoco after declaration, comment, and doctype", `<?xml version="1.0"?><!-- generated --><!DOCTYPE report PUBLIC "-//JACOCO//DTD Report 1.1//EN" "report.dtd"><report name="p"></report>`, FormatJacoco},
		{"clover coverage root with generated", `<coverage generated="123" clover="4.0.0"><project></project></coverage>`, FormatClover},
		{"cobertura coverage root without generated", `<coverage clover="4.0.0"><project></project></coverage>`, FormatCobertura},
		{"cobertura coverage root", `<coverage line-rate="1"><packages></packages></coverage>`, FormatCobertura},
		{"scoverage root", `<scoverage><packages></packages></scoverage>`, FormatCobertura},
		{"go mode header", "mode: set\nfoo.go:1.1,2.2 1 1\n", FormatGo},
		{"go mode header without space", "mode:atomic\nfoo.go:1.1,2.2 1 1\n", FormatGo},
		{"json object", `{"source_files":[]}`, FormatCoveralls},
		{"json object after leading space", "\n {\"files\":[]}", FormatCoveralls},
		{"lcov end_of_record", "SF:a.go\nDA:1,1\nend_of_record\n", FormatLCOV},
		{"lcov end_of_record with crlf", "SF:a.go\r\nDA:1,1\r\nend_of_record\r\n", FormatLCOV},
		{"lcov end_of_record after leading newline", "\nend_of_record\n", FormatLCOV},
		{"bom prefixed jacoco", "\uFEFF<?xml version=\"1.0\"?><report name=\"p\"></report>", FormatJacoco},
		{"bom prefixed go", "\uFEFFmode: set\nfoo.go:1.1,2.2 1 1\n", FormatGo},
		{"bom prefixed coveralls", "\uFEFF{\"source_files\":[]}", FormatCoveralls},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Detect(strings.NewReader(tt.content))
			if err != nil || got != tt.want {
				t.Fatalf("Detect() = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestCoverageDetect_Unrecognized(t *testing.T) {
	for _, content := range []string{
		"",
		"   ",
		"not-a-report",
		`[{"source_files":[]}]`,
		`<root></root>`,
		"SF:a.go\nDA:1,1\n",
		"end_of_record\n",
		"pkg/foo.go:1.1,2.2 1 1\n",
		"\nmode: set\nfoo.go:1.1,2.2 1 1\n",
		"  mode: set\nfoo.go:1.1,2.2 1 1\n",
	} {
		if _, err := Detect(strings.NewReader(content)); !errors.Is(err, ErrUnrecognizedFormat) {
			t.Errorf("Detect(%q) error = %v, want ErrUnrecognizedFormat", content, err)
		}
	}
}

func TestCoverageDetect_ReadErrorIsNotUnrecognized(t *testing.T) {
	errDisk := errors.New("input/output error")
	for _, prefix := range []string{"", "mo", "<cover", "SF:a.go\nDA:1,1\n"} {
		_, err := Detect(io.MultiReader(strings.NewReader(prefix), iotest.ErrReader(errDisk)))
		if !errors.Is(err, errDisk) || errors.Is(err, ErrUnrecognizedFormat) {
			t.Errorf("Detect(%q + read error) error = %v, want wrapped read error", prefix, err)
		}
	}
}

func TestCoverageSkipBOM_KeepsReadErrors(t *testing.T) {
	errDisk := errors.New("input/output error")
	for name, steps := range map[string]scriptedReader{
		"error on first read":       {{err: errDisk}},
		"error with first 3 bytes":  {{data: "SF:", err: errDisk}, {data: "a.go\n"}},
		"error after first 3 bytes": {{data: "SF:"}, {err: errDisk}, {data: "a.go\n"}},
	} {
		if _, err := io.ReadAll(skipBOM(&steps)); !errors.Is(err, errDisk) {
			t.Errorf("%s: ReadAll(skipBOM()) error = %v, want the read error", name, err)
		}
	}
}

type repeatByteReader byte

func (r repeatByteReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(r)
	}
	return len(p), nil
}

// TotalAlloc is process-wide, so this test is only reliable while no test
// in this package calls t.Parallel.
func TestCoverageDetect_HugeXMLCommentBeforeRootIsBounded(t *testing.T) {
	const padBytes = 64 << 20
	report := io.MultiReader(
		strings.NewReader("<!--"),
		io.LimitReader(repeatByteReader('x'), padBytes),
		strings.NewReader(`--><report name="p"></report>`),
	)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := Detect(report)
	runtime.ReadMemStats(&after)

	if !errors.Is(err, ErrUnrecognizedFormat) {
		t.Fatalf("Detect() error = %v, want ErrUnrecognizedFormat past the XML head limit", err)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 8*xmlHeadLimit {
		t.Fatalf("Detect() allocated %d bytes for a %d byte comment, want under %d", allocated, padBytes, 8*xmlHeadLimit)
	}
}

func TestCoverageDetect_LCOVMarkerSplitAcrossReads(t *testing.T) {
	for _, content := range []string{
		"SF:a.go\nDA:1,1\nend_of_record\n",
		strings.Repeat("TN:\n", detectChunkSize/4) + "SF:a.go\nDA:1,1\nend_of_record\n",
	} {
		got, err := Detect(iotest.OneByteReader(strings.NewReader(content)))
		if err != nil || got != FormatLCOV {
			t.Fatalf("Detect() = %q, %v; want %q", got, err, FormatLCOV)
		}
	}
}
