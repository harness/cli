// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"bufio"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
)

const detectChunkSize = 64 << 10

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
	br := bufio.NewReaderSize(r, detectChunkSize)
	if bom, _ := br.Peek(len(utf8BOM)); bytes.Equal(bom, utf8BOM) {
		_, _ = br.Discard(len(utf8BOM))
	}
	if err := skipLeadingSpace(br); err != nil {
		if errors.Is(err, io.EOF) {
			return "", fmt.Errorf("empty coverage report")
		}
		return "", fmt.Errorf("reading coverage report: %w", err)
	}

	head, _ := br.Peek(len(goModePrefix))
	switch {
	case head[0] == '{' || head[0] == '[':
		if format, ok := detectJSON(br); ok {
			return format, nil
		}
	case head[0] == '<':
		if format, ok := detectXML(br); ok {
			return format, nil
		}
	case bytes.HasPrefix(head, goModePrefix):
		return FormatGo, nil
	default:
		found, err := containsLCOVRecord(br)
		if err != nil {
			return "", fmt.Errorf("reading coverage report: %w", err)
		}
		if found {
			return FormatLCOV, nil
		}
	}
	return "", fmt.Errorf("unrecognized coverage report format")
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

// detectJSON walks top-level keys token by token so a Coveralls report is
// recognized without decoding the document into memory.
func detectJSON(r io.Reader) (string, bool) {
	dec := json.NewDecoder(r)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return "", false
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return "", false
		}
		if key == "source_files" {
			return FormatCoveralls, true
		}
		if err := skipJSONValue(dec); err != nil {
			return "", false
		}
	}
	return "", false
}

func skipJSONValue(dec *json.Decoder) error {
	depth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch tok {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return nil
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
func containsLCOVRecord(br *bufio.Reader) (bool, error) {
	if head, _ := br.Peek(len(lcovEndOfRecord)); bytes.Equal(head, lcovEndOfRecord) {
		return true, nil
	}
	keep := len(lcovRecordEnd) - 1
	buf := make([]byte, detectChunkSize+keep)
	carried := 0
	for {
		n, err := br.Read(buf[carried:])
		window := buf[:carried+n]
		if bytes.Contains(window, lcovRecordEnd) {
			return true, nil
		}
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		carried = min(keep, len(window))
		copy(buf, window[len(window)-carried:])
	}
}
