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

	if detectLCOV(data) {
		return FormatLCOV, nil
	}
	if detectGo(data) {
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
// Clover (coverage + generated), JaCoCo (report), Cobertura (coverage|scoverage).
func detectXML(data []byte) (string, bool) {
	root, ok := xmlRoot(data)
	if !ok {
		return "", false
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

func detectGo(data []byte) bool {
	if bytes.HasPrefix(bytes.TrimLeft(data, "\uFEFF"), []byte("mode: ")) {
		return true
	}
	line, _, _ := bytes.Cut(data, []byte("\n"))
	line = bytes.TrimSuffix(line, []byte("\r"))
	return bytes.Contains(line, []byte(".go:"))
}
