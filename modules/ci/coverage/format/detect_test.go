// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"errors"
	"io"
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
		{"json number out of float64 range before source_files", `{"m":1e400,"source_files":[]}`, FormatCoveralls},
		{"json object after leading space", "\n {\"meta\":{\"a\":[1,{\"b\":null}]},\"source_files\":[]}", FormatCoveralls},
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
		`{"files":[]}`,
		`{"a":{"source_files":[]}}`,
		`{"a":"source_files"}`,
		`{"a":`,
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

func TestCoverageDetect_MarkerAfterLargeContent(t *testing.T) {
	const pad = 2 << 20
	for name, tt := range map[string]struct {
		prefix, suffix, want string
	}{
		"xml root after a large comment":    {"<!--", `--><report name="p"></report>`, FormatJacoco},
		"source_files after a large string": {`{"meta":"`, `","source_files":[]}`, FormatCoveralls},
	} {
		report := io.MultiReader(
			strings.NewReader(tt.prefix),
			io.LimitReader(repeatByteReader('x'), pad),
			strings.NewReader(tt.suffix),
		)
		if got, err := Detect(report); err != nil || got != tt.want {
			t.Errorf("%s: Detect() = %q, %v; want %q", name, got, err, tt.want)
		}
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
