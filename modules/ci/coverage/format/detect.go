// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
)

// Detect identifies the coverage report format from file contents.
// Matching follows the Codecov worker approach: inspect the report body
// (XML root tag with extra checks, JSON keys, or text markers) and pick
// the first supported format that matches. The filename is never used.
func Detect(data []byte) (string, error) {
	data = bytes.TrimPrefix(data, []byte("\uFEFF"))
	if len(bytes.TrimSpace(data)) == 0 {
		return "", fmt.Errorf("empty coverage report")
	}

	trimmed := bytes.TrimLeft(data, " \t\r\n")
	if len(trimmed) == 0 {
		return "", fmt.Errorf("empty coverage report")
	}

	switch trimmed[0] {
	case '{', '[':
		if format, ok := detectJSON(trimmed); ok {
			return format, nil
		}
	case '<':
		if format, ok := detectXML(trimmed); ok {
			return format, nil
		}
	}

	if detectLCOV(trimmed) {
		return FormatLCOV, nil
	}
	if detectGo(trimmed) {
		return FormatGo, nil
	}
	return "", fmt.Errorf("unrecognized coverage report format")
}

func detectJSON(data []byte) (string, bool) {
	var payload any
	if err := json.Unmarshal(data, &payload); err != nil {
		return "", false
	}
	obj, ok := payload.(map[string]any)
	if !ok {
		return "", false
	}
	if _, ok := obj["source_files"]; ok {
		return FormatCoveralls, true
	}
	return "", false
}

// detectXML walks parsers in Codecov order for the formats we support:
// Clover (coverage + clover/generated marker or <project> child), JaCoCo
// (report), Cobertura (coverage|scoverage with packages/sources shape).
func detectXML(data []byte) (string, bool) {
	root, ok := xmlRoot(data)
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
		if child, ok := xmlFirstElementChild(data); ok {
			switch child {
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

func xmlRoot(data []byte) (xml.StartElement, bool) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := decoder.Token()
		if err != nil {
			return xml.StartElement{}, false
		}
		if start, ok := tok.(xml.StartElement); ok {
			return start, true
		}
	}
}

// xmlFirstElementChild returns the local name of the first element nested
// directly under the document root (skipping the root start tag itself).
func xmlFirstElementChild(data []byte) (string, bool) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	depth := 0
	for {
		tok, err := decoder.Token()
		if err != nil {
			return "", false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 1 {
				return t.Name.Local, true
			}
			depth++
		case xml.EndElement:
			depth--
			if depth < 0 {
				return "", false
			}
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

func detectLCOV(data []byte) bool {
	return bytes.Contains(data, []byte("\nend_of_record")) ||
		bytes.HasPrefix(data, []byte("end_of_record")) ||
		bytes.Contains(data, []byte("\r\nend_of_record"))
}

// detectGo matches go test -coverprofile output the same way gotxtParser
// does: the first non-empty line must start with "mode:".
func detectGo(data []byte) bool {
	line, _, _ := bytes.Cut(data, []byte("\n"))
	line = bytes.TrimSuffix(line, []byte("\r"))
	return bytes.HasPrefix(line, []byte("mode:"))
}
