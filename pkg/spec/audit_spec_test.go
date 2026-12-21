// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package spec_test

import (
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/harness/cli/v3/pkg/exprenv"
	"github.com/harness/cli/v3/pkg/spec"
)

func TestAuditYamlFields(t *testing.T) {
	data, err := spec.Read("audit.spec.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Nouns []spec.NounDef `yaml:"nouns"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	var yamlNoun, eventNoun *spec.NounDef
	for i := range doc.Nouns {
		switch doc.Nouns[i].Noun {
		case "audit_yaml":
			yamlNoun = &doc.Nouns[i]
		case "audit_event":
			eventNoun = &doc.Nouns[i]
		}
	}
	if yamlNoun == nil || eventNoun == nil {
		t.Fatal("audit_yaml and audit_event nouns must both exist")
	}
	if yamlNoun.UrlPath != eventNoun.UrlPath || yamlNoun.UrlPath == "" {
		t.Errorf("audit_yaml url_path = %q, want %q: get audit_event --format json adds this link", yamlNoun.UrlPath, eventNoun.UrlPath)
	}
	expr := map[string]string{}
	for _, f := range yamlNoun.Fields {
		expr[f.ID] = f.Expr
	}

	str := func(s string) *string { return &s }
	tests := []struct {
		name             string
		old, new         *string
		wantOld, wantNew string
	}{
		{"update", str("a: 1\n"), str("a: 2\n"), "# Old YAML\na: 1\n", "# New YAML\na: 2\n"},
		{"create has no old yaml", nil, str("a: 2\n"), "", "# New YAML\na: 2\n"},
		{"delete has no new yaml", str("a: 1\n"), nil, "# Old YAML\na: 1\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			item := map[string]any{}
			if tt.old != nil {
				item["oldYaml"] = *tt.old
			}
			if tt.new != nil {
				item["newYaml"] = *tt.new
			}
			env := exprenv.BaseFuncs(false)
			env["it"] = item
			for id, want := range map[string]string{"old_yaml": tt.wantOld, "new_yaml": tt.wantNew} {
				got, err := exprenv.EvalExprAnyErr(env, expr[id])
				if err != nil || got != want {
					t.Errorf("%s = %q, %v; want %q", id, got, err, want)
				}
			}
		})
	}
}
