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
	lcovEndOfRecord = []byte("end_of_record")
	lcovRecordEnd   = []byte("\nend_of_record")
)

// Detect identifies the coverage report format from its contents.
// Matching follows the Codecov worker approach: inspect the whole report
// body (XML root tag with extra checks, JSON keys, or text markers) and pick
// the first supported format that matches. The filename is never used.
// The report is streamed, so memory stays constant regardless of its size.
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
	if bom, _ := br.Peek(len(utf8BOM)); bytes.Equal(bom, utf8BOM) {
		_, _ = br.Discard(len(utf8BOM))
	}
	if err := skipLeadingSpace(br); err != nil {
		return "", false
	}

	head, _ := br.Peek(len(goModePrefix))
	switch {
	case head[0] == '{':
		if detectCoverallsJSON(br) {
			return FormatCoveralls, true
		}
	case head[0] == '<':
		return detectXML(br)
	case bytes.HasPrefix(head, goModePrefix):
		return FormatGo, true
	case head[0] != '[':
		if containsLCOVRecord(br) {
			return FormatLCOV, true
		}
	}
	return "", false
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

// detectCoverallsJSON scans top-level object keys for source_files byte by
// byte. encoding/json buffers each whole string token, so a huge string
// value before the key would make memory grow with the report.
func detectCoverallsJSON(br *bufio.Reader) bool {
	if b, err := br.ReadByte(); err != nil || b != '{' {
		return false
	}
	depth, expectKey := 1, true
	for {
		b, err := br.ReadByte()
		if err != nil {
			return false
		}
		switch b {
		case '"':
			want := ""
			if depth == 1 && expectKey {
				want = "source_files"
			}
			matched, err := scanJSONString(br, want)
			if err != nil {
				return false
			}
			if matched && want != "" {
				return true
			}
			if depth == 1 {
				expectKey = false
			}
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				return false
			}
		case ',':
			if depth == 1 {
				expectKey = true
			}
		}
	}
}

// scanJSONString consumes a string body up to its closing quote and reports
// whether it equals want verbatim; escaped strings never match.
func scanJSONString(br *bufio.Reader, want string) (bool, error) {
	n, matched := 0, true
	for {
		b, err := br.ReadByte()
		if err != nil {
			return false, err
		}
		switch b {
		case '"':
			return matched && n == len(want), nil
		case '\\':
			matched = false
			if _, err := br.ReadByte(); err != nil {
				return false, err
			}
		default:
			if n >= len(want) || want[n] != b {
				matched = false
			}
			n++
		}
	}
}

// detectXML walks parsers in Codecov order for the formats we support:
// Clover (coverage + clover/generated marker or <project>/<file> child),
// JaCoCo (report), Cobertura (coverage|scoverage with packages/sources shape).
func detectXML(r io.Reader) (string, bool) {
	dec := xml.NewDecoder(r)
	root, ok := nextXMLStart(dec)
	if !ok {
		return "", false
	}
	switch root.Name.Local {
	case "coverage":
		// Codecov-style: clover= selects Clover; PHPUnit/OpenClover also set
		// generated=. A bare <project> child is Clover's document shape;
		// <packages>/<sources> is Cobertura's.
		if xmlAttr(root, "clover") != "" || xmlAttr(root, "generated") != "" {
			return FormatClover, true
		}
		if child, ok := nextXMLStart(dec); ok {
			switch child.Name.Local {
			case "project", "file":
				// Clover may nest files under <project> or place <file>
				// directly under <coverage> (see cloverParser).
				return FormatClover, true
			case "packages", "sources":
				return FormatCobertura, true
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
