// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"bufio"
	"errors"
	"io"
	"unicode/utf8"
)

// maxJSONDepth matches encoding/json's nesting limit.
const maxJSONDepth = 10000

var errJSONSyntax = errors.New("invalid JSON")

// detectCoverallsJSON reports whether the whole report is a single valid
// JSON object with a top-level source_files key. It validates byte by byte
// because encoding/json buffers whole tokens, so a huge string would make
// memory grow with the report.
func detectCoverallsJSON(br *bufio.Reader) bool {
	s := jsonScanner{br: br}
	if b, err := s.next(); err != nil || b != '{' {
		return false
	}
	if found, err := s.object(true); err != nil || !found {
		return false
	}
	// The Coveralls parser decodes only the first value, so trailing data
	// such as a second concatenated report would be silently dropped.
	_, err := s.next()
	return errors.Is(err, io.EOF)
}

type jsonScanner struct {
	br    *bufio.Reader
	depth int
}

func (s *jsonScanner) next() (byte, error) {
	for {
		b, err := s.br.ReadByte()
		if err != nil {
			return 0, err
		}
		switch b {
		case ' ', '\t', '\n', '\r':
			continue
		}
		return b, nil
	}
}

func (s *jsonScanner) value(b byte) error {
	switch {
	case b == '{':
		_, err := s.object(false)
		return err
	case b == '[':
		return s.array()
	case b == '"':
		_, err := s.string("")
		return err
	case b == 't':
		return s.literal("true")
	case b == 'f':
		return s.literal("false")
	case b == 'n':
		return s.literal("null")
	case b == '-' || isDigit(b):
		return s.number(b)
	}
	return errJSONSyntax
}

// object consumes an object after its '{'. With topLevel set it reports
// whether one of its keys decodes to source_files.
func (s *jsonScanner) object(topLevel bool) (bool, error) {
	if s.depth++; s.depth > maxJSONDepth {
		return false, errJSONSyntax
	}
	defer func() { s.depth-- }()

	want := ""
	if topLevel {
		want = "source_files"
	}
	found := false
	b, err := s.next()
	if err != nil {
		return false, err
	}
	if b == '}' {
		return false, nil
	}
	for {
		if b != '"' {
			return false, errJSONSyntax
		}
		isWant, err := s.string(want)
		if err != nil {
			return false, err
		}
		found = found || isWant
		if b, err = s.next(); err != nil {
			return false, err
		}
		if b != ':' {
			return false, errJSONSyntax
		}
		if b, err = s.next(); err != nil {
			return false, err
		}
		if err := s.value(b); err != nil {
			return false, err
		}
		if b, err = s.next(); err != nil {
			return false, err
		}
		switch b {
		case '}':
			return found, nil
		case ',':
			if b, err = s.next(); err != nil {
				return false, err
			}
		default:
			return false, errJSONSyntax
		}
	}
}

func (s *jsonScanner) array() error {
	if s.depth++; s.depth > maxJSONDepth {
		return errJSONSyntax
	}
	defer func() { s.depth-- }()

	b, err := s.next()
	if err != nil {
		return err
	}
	if b == ']' {
		return nil
	}
	for {
		if err := s.value(b); err != nil {
			return err
		}
		if b, err = s.next(); err != nil {
			return err
		}
		switch b {
		case ']':
			return nil
		case ',':
			if b, err = s.next(); err != nil {
				return err
			}
		default:
			return errJSONSyntax
		}
	}
}

// string consumes a string after its opening quote and reports whether its
// decoded value equals a non-empty want.
func (s *jsonScanner) string(want string) (bool, error) {
	n, matched := 0, want != ""
	for {
		b, err := s.br.ReadByte()
		if err != nil {
			return false, err
		}
		switch {
		case b == '"':
			return matched && n == len(want), nil
		case b < 0x20:
			return false, errJSONSyntax
		case b == '\\':
			if b, err = s.escape(); err != nil {
				return false, err
			}
		}
		if matched && (n >= len(want) || want[n] != b) {
			matched = false
		}
		n++
	}
}

// escape decodes the escape after a backslash. Non-ASCII code points come
// back as utf8.RuneSelf, which cannot match the ASCII keys we look for.
func (s *jsonScanner) escape() (byte, error) {
	b, err := s.br.ReadByte()
	if err != nil {
		return 0, err
	}
	switch b {
	case '"', '\\', '/':
		return b, nil
	case 'b':
		return '\b', nil
	case 'f':
		return '\f', nil
	case 'n':
		return '\n', nil
	case 'r':
		return '\r', nil
	case 't':
		return '\t', nil
	case 'u':
		var r rune
		for range 4 {
			h, err := s.br.ReadByte()
			if err != nil {
				return 0, err
			}
			d, ok := hexDigit(h)
			if !ok {
				return 0, errJSONSyntax
			}
			r = r<<4 | d
		}
		if r >= utf8.RuneSelf {
			return utf8.RuneSelf, nil
		}
		return byte(r), nil
	}
	return 0, errJSONSyntax
}

// literal consumes the rest of word after its already-read first byte.
func (s *jsonScanner) literal(word string) error {
	for i := 1; i < len(word); i++ {
		b, err := s.br.ReadByte()
		if err != nil {
			return err
		}
		if b != word[i] {
			return errJSONSyntax
		}
	}
	return nil
}

// number consumes a number whose first byte is b, leaving the byte after
// it unread.
func (s *jsonScanner) number(b byte) error {
	var err error
	if b == '-' {
		if b, err = s.br.ReadByte(); err != nil {
			return err
		}
	}
	switch {
	case b == '0':
		b, err = s.br.ReadByte()
	case b >= '1' && b <= '9':
		b, err = s.digits()
	default:
		return errJSONSyntax
	}
	if err != nil {
		return err
	}
	if b == '.' {
		if b, err = s.br.ReadByte(); err != nil {
			return err
		}
		if !isDigit(b) {
			return errJSONSyntax
		}
		if b, err = s.digits(); err != nil {
			return err
		}
	}
	if b == 'e' || b == 'E' {
		if b, err = s.br.ReadByte(); err != nil {
			return err
		}
		if b == '+' || b == '-' {
			if b, err = s.br.ReadByte(); err != nil {
				return err
			}
		}
		if !isDigit(b) {
			return errJSONSyntax
		}
		if _, err = s.digits(); err != nil {
			return err
		}
	}
	return s.br.UnreadByte()
}

// digits consumes the digits following an already-read digit and returns
// the first non-digit byte.
func (s *jsonScanner) digits() (byte, error) {
	for {
		b, err := s.br.ReadByte()
		if err != nil || !isDigit(b) {
			return b, err
		}
	}
}

func isDigit(b byte) bool {
	return '0' <= b && b <= '9'
}

func hexDigit(b byte) (rune, bool) {
	switch {
	case '0' <= b && b <= '9':
		return rune(b - '0'), true
	case 'a' <= b && b <= 'f':
		return rune(b-'a') + 10, true
	case 'A' <= b && b <= 'F':
		return rune(b-'A') + 10, true
	}
	return 0, false
}
