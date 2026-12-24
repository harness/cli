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

	"golang.org/x/text/encoding/ianaindex"
)

const detectChunkSize = 64 << 10

// ErrUnrecognizedFormat means the report was read but matched no supported
// format; other Detect errors are read failures.
var ErrUnrecognizedFormat = errors.New("unrecognized coverage report format")

var (
	utf8BOM         = []byte("\uFEFF")
	goModePrefix    = []byte("mode:")
	lcovRecordEnd   = []byte("\nend_of_record")
	lcovEndOfRecord = lcovRecordEnd[1:]
)

// Detect picks the parser for a report from its contents. It does not
// validate the report; a malformed one fails when parsed.
func Detect(r io.Reader) (string, error) {
	src := &readErrRecorder{r: r}
	format, ok := detect(skipBOM(src))
	if src.err != nil {
		return "", fmt.Errorf("reading coverage report: %w", src.err)
	}
	if !ok {
		return "", ErrUnrecognizedFormat
	}
	return format, nil
}

func detect(br *bufio.Reader) (string, bool) {
	// gotxtParser requires mode: at the very start, so don't skip space first.
	if head, _ := br.Peek(len(goModePrefix)); bytes.Equal(head, goModePrefix) {
		return FormatGo, true
	}
	afterNewline, err := skipLeadingSpace(br)
	if err != nil {
		return "", false
	}

	first, _ := br.Peek(1)
	switch first[0] {
	case '<':
		return detectXML(br)
	case '{':
		return FormatCoveralls, hasTopLevelSourceFiles(br)
	case '[':
		return "", false
	default:
		return FormatLCOV, containsLCOVRecord(br, afterNewline)
	}
}

// detectXML mirrors Codecov's root-element rules: Clover is
// <coverage generated=...> and must be checked before the Cobertura fallback
// (any other <coverage>, or <scoverage>); JaCoCo is <report>.
func detectXML(r io.Reader) (string, bool) {
	dec := newXMLDecoder(r)
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", false
		}
		root, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch root.Name.Local {
		case "coverage":
			if xmlAttr(root, "generated") != "" {
				return FormatClover, true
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
}

// newXMLDecoder must back Detect and every XML parser, so a report whose
// declared encoding Detect accepts is also readable by its parser.
func newXMLDecoder(r io.Reader) *xml.Decoder {
	dec := xml.NewDecoder(r)
	dec.CharsetReader = func(label string, in io.Reader) (io.Reader, error) {
		enc, err := ianaindex.IANA.Encoding(label)
		if err != nil {
			return nil, err
		}
		if enc == nil {
			return nil, fmt.Errorf("unsupported XML encoding %q", label)
		}
		return enc.NewDecoder().Reader(in), nil
	}
	return dec
}

// hasTopLevelSourceFiles matches Coveralls only on a top-level source_files
// key, never a nested one; it walks the token stream to avoid decoding values.
func hasTopLevelSourceFiles(r io.Reader) bool {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return false
		}
		if key == "source_files" {
			return true
		}
		if !skipJSONValue(dec) {
			return false
		}
	}
	return false
}

func skipJSONValue(dec *json.Decoder) bool {
	depth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
		if depth == 0 {
			return true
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

// containsLCOVRecord carries each chunk's tail so a marker split across reads
// matches. afterNewline reports whether the skipped leading space ended in '\n'.
func containsLCOVRecord(br *bufio.Reader, afterNewline bool) bool {
	if head, _ := br.Peek(len(lcovEndOfRecord)); afterNewline && bytes.Equal(head, lcovEndOfRecord) {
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

// skipLeadingSpace reports whether the last byte it skipped was '\n'.
func skipLeadingSpace(br *bufio.Reader) (bool, error) {
	afterNewline := false
	for {
		b, err := br.ReadByte()
		if err != nil {
			return false, err
		}
		switch b {
		case ' ', '\t', '\r':
			afterNewline = false
			continue
		case '\n':
			afterNewline = true
			continue
		}
		return afterNewline, br.UnreadByte()
	}
}

// skipBOM drops a leading UTF-8 BOM so Detect and NewParser see the same
// bytes. Peek can swallow a read error, so r must be a readErrRecorder.
func skipBOM(r *readErrRecorder) *bufio.Reader {
	br := bufio.NewReaderSize(r, detectChunkSize)
	if head, _ := br.Peek(len(utf8BOM)); bytes.Equal(head, utf8BOM) {
		_, _ = br.Discard(len(utf8BOM))
	}
	return br
}

// readErrRecorder keeps the first non-EOF read error, because the XML
// decoder and the LCOV scan report read failures as non-matches.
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
