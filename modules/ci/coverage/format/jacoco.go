// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"encoding/xml"
	"io"
	"iter"
	"path"
	"strconv"
	"strings"

	"github.com/harness/cli/v3/modules/ci/coverage/repopath"
)

// jacocoParser decodes JaCoCo XML coverage reports.
type jacocoParser struct {
	project string
	err     error
}

func newJacocoParser() *jacocoParser {
	return &jacocoParser{}
}

func (p *jacocoParser) Err() error { return p.err }

func (p *jacocoParser) PathRules() repopath.Rules { return repopath.Rules{} }

// jacocoFile is the current <sourcefile>: its package path and where it may
// sit in the repository.
type jacocoFile struct {
	path string
	hint repopath.Hint
}

// sourceRootLayouts are the Maven and Gradle source roots, production before
// test. "" is the package path itself.
var sourceRootLayouts = []string{
	"",
	"src/main/java",
	"src/main/kotlin",
	"src/main/scala",
	"src/main/groovy",
	"src/test/java",
	"src/test/kotlin",
	"src/test/scala",
	"src/test/groovy",
}

// normalizeProject sanitizes a JaCoCo <report>/<group> name attribute
// into a path-safe qualifier, mapping Gradle's ":app:module" convention onto
// "app/module".
func normalizeProject(name string) string {
	if strings.Contains(name, " ") || repopath.HasParentTraversal(name) {
		return ""
	}
	name = strings.Trim(name, "/")
	name = strings.TrimPrefix(name, ":")
	return strings.ReplaceAll(name, ":", "/")
}

func currentQualifier(project string, groupStack []string) string {
	var nonEmpty []string
	for _, g := range groupStack {
		if g != "" {
			nonEmpty = append(nonEmpty, g)
		}
	}
	if len(nonEmpty) == 0 {
		return project
	}
	return path.Join(nonEmpty...)
}

func jacocoAttr(se xml.StartElement, name string) string {
	for _, a := range se.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func jacocoAtoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

func (p *jacocoParser) Parse(reader io.Reader) (iter.Seq[LineRecord], error) {
	p.project = ""
	p.err = nil
	return func(yield func(LineRecord) bool) {
		decoder := xml.NewDecoder(reader)
		var pkgName string
		var groupStack []string
		var current jacocoFile
		insideSourceFile := false

		for {
			tok, err := decoder.Token()
			if err == io.EOF {
				return
			}
			if err != nil {
				p.err = err
				return
			}
			switch se := tok.(type) {
			case xml.StartElement:
				switch se.Name.Local {
				case "report":
					p.project = normalizeProject(jacocoAttr(se, "name"))
				case "group":
					groupStack = append(groupStack, normalizeProject(jacocoAttr(se, "name")))
				case "package":
					pkgName = jacocoAttr(se, "name")
				case "sourcefile":
					insideSourceFile = true
					current = jacocoFile{
						path: repopath.Relative(path.Join(pkgName, jacocoAttr(se, "name"))),
						hint: repopath.Hint{Module: currentQualifier(p.project, groupStack), SourceRoots: sourceRootLayouts},
					}
				case "line":
					if !insideSourceFile || current.path == "" {
						continue
					}
					ln, ok := parseLineNumber(jacocoAttr(se, "nr"))
					if !ok {
						continue
					}
					mi := jacocoAtoi(jacocoAttr(se, "mi"))
					ci := jacocoAtoi(jacocoAttr(se, "ci"))
					mb := jacocoAtoi(jacocoAttr(se, "mb"))
					cb := jacocoAtoi(jacocoAttr(se, "cb"))
					if mi == 0 && ci == 0 && mb == 0 && cb == 0 {
						continue
					}
					var lineType LineType
					switch {
					case mb > 0 || cb > 0:
						switch {
						case cb == 0:
							lineType = LineUncovered
						case mb == 0:
							lineType = LineCovered
						default:
							lineType = LinePartial
						}
					case ci > 0 && mi == 0:
						lineType = LineCovered
					case ci == 0 && mi > 0:
						lineType = LineUncovered
					default:
						lineType = LinePartial
					}
					if !yield(LineRecord{
						FilePath:   current.path,
						LineNumber: ln,
						LineType:   lineType,
						PathHint:   current.hint,
					}) {
						return
					}
				}
			case xml.EndElement:
				switch se.Name.Local {
				case "sourcefile":
					insideSourceFile = false
					current = jacocoFile{}
				case "group":
					if len(groupStack) > 0 {
						groupStack = groupStack[:len(groupStack)-1]
					}
				}
			}
		}
	}, nil
}
