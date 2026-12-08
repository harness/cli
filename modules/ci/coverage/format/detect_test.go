// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"bufio"
	"encoding/json"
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
			name:    "coveralls source_files after escaped quote and backslash in values",
			content: `{"a":"x\"y","b":"\\","c":{"d":"}"},"source_files":[]}`,
			want:    FormatCoveralls,
		},
		{
			name:    "coveralls key spelled with a unicode escape",
			content: `{"source\u005ffiles":[]}`,
			want:    FormatCoveralls,
		},
		{
			name:    "xml declaration before jacoco root",
			content: `<?xml version="1.0"?><report name="p"></report>`,
			want:    FormatJacoco,
		},
		{
			name:    "comment and doctype before jacoco root",
			content: `<?xml version="1.0"?><!-- generated --><!DOCTYPE report PUBLIC "-//JACOCO//DTD Report 1.1//EN" "report.dtd"><report name="p"></report>`,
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
		`{"name":"source_files"}`,
		`[{"source_files":[]}]`,
		`{"meta": ,"source_files":[]}`,
		`{"source_files":[{"name":"a.go","coverage":[1,`,
		`{"source_files":[]}{"source_files":[]}`,
		`<root></root>`,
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
	for _, prefix := range []string{"", `{"a":"x`, "<cover", "SF:a.go\nDA:1,1\n"} {
		_, err := Detect(io.MultiReader(strings.NewReader(prefix), iotest.ErrReader(errDisk)))
		if !errors.Is(err, errDisk) || errors.Is(err, ErrUnrecognizedFormat) {
			t.Errorf("Detect(%q + read error) error = %v, want wrapped read error", prefix, err)
		}
	}
}

// Like Codecov's orjson.loads check, detection must accept exactly the
// documents json.Unmarshal decodes as one object with a source_files key.
func FuzzCoverageDetectCoverallsJSONMatchesEncodingJSON(f *testing.F) {
	for _, seed := range []string{
		`{"source_files":[{"name":"a.go","coverage":[1,null,0]}]}`,
		`{"source\u005ffiles":[]}`,
		`{"meta": ,"source_files":[]}`,
		`{"source_files":[{"na`,
		`{"a":-0.5e+3,"b":[true,false,null,{}],"source_files":"x\"\\\/\b\f\n\r\t\u00e9"}`,
		`{"a":01,"source_files":[]}`,
		`{"a":1.,"source_files":[]}`,
		`{"a":"` + "\x01" + `","source_files":[]}`,
		`{"meta":{"source_files":[]}}`,
		`{"source_files":[]} trailing`,
		`{"source_files":[]}{"source_files":[]}`,
		"{\"source_files\":[]}\n\t ",
		`{"source_files":[],}`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, in string) {
		if !strings.HasPrefix(in, "{") {
			t.Skip()
		}
		var obj map[string]json.RawMessage
		hasKey := false
		if err := json.Unmarshal([]byte(in), &obj); err == nil {
			_, hasKey = obj["source_files"]
		}
		if got := detectCoverallsJSON(bufio.NewReader(strings.NewReader(in))); got != hasKey {
			t.Fatalf("detectCoverallsJSON(%q) = %v, encoding/json says %v", in, got, hasKey)
		}
	})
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
func TestCoverageDetect_HugeJSONStringUsesConstantMemory(t *testing.T) {
	const padBytes = 64 << 20
	report := io.MultiReader(
		strings.NewReader(`{"pad":"`),
		io.LimitReader(repeatByteReader('x'), padBytes),
		strings.NewReader(`","source_files":[]}`),
	)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, err := Detect(report)
	runtime.ReadMemStats(&after)

	if err != nil || got != FormatCoveralls {
		t.Fatalf("Detect() = %q, %v, want %q", got, err, FormatCoveralls)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 1<<20 {
		t.Fatalf("Detect() allocated %d bytes for a %d byte string, want under 1 MiB", allocated, padBytes)
	}
}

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
		if err != nil {
			t.Fatalf("Detect() error = %v", err)
		}
		if got != FormatLCOV {
			t.Fatalf("Detect() = %q, want %q", got, FormatLCOV)
		}
	}
}
