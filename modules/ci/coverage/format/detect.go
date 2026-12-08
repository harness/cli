// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
)

const detectChunkSize = 64 << 10

// ErrUnrecognizedFormat means the report was read fully enough to decide
// but matched no supported format; other Detect errors are read failures.
var ErrUnrecognizedFormat = errors.New("unrecognized coverage report format")

var (
	utf8BOM         = []byte("\uFEFF")
	goModePrefix    = []byte("mode:")
	lcovRecordEnd   = []byte("\nend_of_record")
	lcovEndOfRecord = lcovRecordEnd[1:]
)

// Detect identifies the coverage report format from its contents, following
// the Codecov worker's rules (XML root element, Coveralls JSON key, Go mode
// header, LCOV end_of_record marker). The filename is never used. The report
// is streamed, so memory stays constant regardless of its size.
func Detect(r io.Reader) (string, error) {
	src := &readErrRecorder{r: r}
	format, ok := detect(bufio.NewReaderSize(src, detectChunkSize))
	if src.err != nil {
		return "", fmt.Errorf("reading coverage report: %w", src.err)
	}
	if !ok {
		return "", ErrUnrecognizedFormat
	}
	return format, nil
}

// readErrRecorder keeps the first non-EOF read error, because the XML
// decoder and the scanners below report read failures as non-matches.
type readErrRecorder struct {
	r   io.Reader
	err error
}

func (e *readErrRecorder) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && e.err == nil {
		e.err = err
	}
	return n, err
}

func detect(br *bufio.Reader) (string, bool) {
	discardBOM(br)
	// gotxtParser requires mode: at the very start, so don't skip space first.
	if head, _ := br.Peek(len(goModePrefix)); bytes.Equal(head, goModePrefix) {
		return FormatGo, true
	}
	if err := skipLeadingSpace(br); err != nil {
		return "", false
	}

	first, _ := br.Peek(1)
	switch first[0] {
	case '{':
		if detectCoverallsJSON(br) {
			return FormatCoveralls, true
		}
	case '<':
		return detectXML(br)
	case '[':
		// No supported format is a JSON array; skip the full LCOV scan.
	default:
		if containsLCOVRecord(br) {
			return FormatLCOV, true
		}
	}
	return "", false
}

func discardBOM(br *bufio.Reader) {
	if bom, _ := br.Peek(len(utf8BOM)); bytes.Equal(bom, utf8BOM) {
		_, _ = br.Discard(len(utf8BOM))
	}
}

func skipLeadingSpace(br *bufio.Reader) error {
	for {
		b, err := br.ReadByte()
		if err != nil {
			return err
		}
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		}
		return br.UnreadByte()
	}
}

// detectXML classifies by root element: <report> is JaCoCo; <coverage> is
// Clover when it carries a clover/generated attribute or a Clover-only first
// child, otherwise Cobertura; <scoverage> is Cobertura.
func detectXML(r io.Reader) (string, bool) {
	dec := xml.NewDecoder(r)
	root, ok := nextXMLStart(dec)
	if !ok {
		return "", false
	}
	switch root.Name.Local {
	case "coverage":
		if xmlAttr(root, "clover") != "" || xmlAttr(root, "generated") != "" {
			return FormatClover, true
		}
		if child, ok := nextXMLStart(dec); ok {
			switch child.Name.Local {
			case "project", "testproject", "file":
				return FormatClover, true
			}
		}
		return FormatCobertura, true
	case "report":
		return FormatJacoco, true
	case "scoverage":
		return FormatCobertura, true
	default:
		return "", false
	}
}

// nextXMLStart returns the next start element, or false if the current
// element closes first. Called right after the root start tag, that is the
// root's first child.
func nextXMLStart(dec *xml.Decoder) (xml.StartElement, bool) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return xml.StartElement{}, false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			return t, true
		case xml.EndElement:
			return xml.StartElement{}, false
		}
	}
}

func xmlAttr(start xml.StartElement, name string) string {
	for _, attr := range start.Attr {
		if attr.Name.Local == name {
			return attr.Value
		}
	}
	return ""
}

// containsLCOVRecord scans the whole report for an end_of_record marker,
// carrying the tail of each chunk so a marker split across reads matches.
func containsLCOVRecord(br *bufio.Reader) bool {
	if head, _ := br.Peek(len(lcovEndOfRecord)); bytes.Equal(head, lcovEndOfRecord) {
		return true
	}
	keep := len(lcovRecordEnd) - 1
	buf := make([]byte, detectChunkSize+keep)
	carried := 0
	for {
		n, err := br.Read(buf[carried:])
		window := buf[:carried+n]
		if bytes.Contains(window, lcovRecordEnd) {
			return true
		}
		if err != nil {
			return false
		}
		carried = min(keep, len(window))
		copy(buf, window[len(window)-carried:])
	}
}
