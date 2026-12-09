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

// xmlHeadLimit bounds how far into an XML report the root element may start.
// xml.Decoder buffers each whole token, so without a bound a huge comment
// before the root would be held in memory.
const xmlHeadLimit = 1 << 20

// ErrUnrecognizedFormat means the report was read but matched no supported
// format; other Detect errors are read failures.
var ErrUnrecognizedFormat = errors.New("unrecognized coverage report format")

var (
	utf8BOM         = []byte("\uFEFF")
	goModePrefix    = []byte("mode:")
	lcovRecordEnd   = []byte("\nend_of_record")
	lcovEndOfRecord = lcovRecordEnd[1:]
)

// Detect picks the parser for a report from its contents, following the
// Codecov worker's matching rules with two differences: a Go profile needs
// a leading mode: line (Codecov also accepts ".go:" in the first line), and
// any JSON object goes to the Coveralls parser, which applies the rest of
// Codecov's JSON rule. Detect only chooses a parser and does not validate the
// report; a malformed report fails when it is parsed. The filename is never
// used, and memory stays bounded regardless of the report's size.
func Detect(r io.Reader) (string, error) {
	src := &readErrRecorder{r: r}
	format, ok := detect(bufio.NewReaderSize(skipBOM(src), detectChunkSize))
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
		// Coveralls is the only supported JSON format; its parser rejects
		// anything but a single object with source_files.
		return FormatCoveralls, true
	case '[':
		return "", false
	default:
		return FormatLCOV, containsLCOVRecord(br, afterNewline)
	}
}

// detectXML applies Codecov's root-element rules, in its order: Clover is
// <coverage generated=...>, JaCoCo is <report>, Cobertura is any other
// <coverage> or <scoverage>.
func detectXML(r io.Reader) (string, bool) {
	dec := xml.NewDecoder(io.LimitReader(r, xmlHeadLimit))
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

func xmlAttr(start xml.StartElement, name string) string {
	for _, attr := range start.Attr {
		if attr.Name.Local == name {
			return attr.Value
		}
	}
	return ""
}

// containsLCOVRecord scans the rest of the report for "\nend_of_record",
// carrying the tail of each chunk so a marker split across reads matches.
// afterNewline reports whether the skipped leading space ended in '\n'.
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

// skipBOM drops a leading UTF-8 BOM. Detect and NewParser both use it so
// they always see the same bytes. It reads the first bytes itself because
// bufio.Reader.Peek clears a read error it returns, and io.ReadFull drops an
// error that arrives with the last byte it needs.
func skipBOM(r io.Reader) io.Reader {
	head := make([]byte, len(utf8BOM))
	n := 0
	var err error
	for n < len(head) && err == nil {
		var m int
		m, err = r.Read(head[n:])
		n += m
	}
	head = bytes.TrimPrefix(head[:n], utf8BOM)
	if err != nil && !errors.Is(err, io.EOF) {
		r = stickyErrReader{err}
	}
	return io.MultiReader(bytes.NewReader(head), r)
}

type stickyErrReader struct{ err error }

func (e stickyErrReader) Read([]byte) (int, error) { return 0, e.err }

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
