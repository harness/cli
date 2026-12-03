// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestSCSCommandFieldsResolveOnTheirNoun(t *testing.T) {
	data, err := Read("scs.spec.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Nouns []struct {
			Noun   string `yaml:"noun"`
			Fields []struct {
				ID string `yaml:"id"`
			} `yaml:"fields"`
		} `yaml:"nouns"`
		Commands []struct {
			Command  string `yaml:"command"`
			Noun     string `yaml:"noun"`
			Endpoint struct {
				Columns      []string `yaml:"columns"`
				FieldsSubset []string `yaml:"fields_subset"`
			} `yaml:"endpoint"`
		} `yaml:"commands"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	fields := map[string]map[string]int{}
	for _, n := range doc.Nouns {
		if fields[n.Noun] != nil {
			t.Errorf("noun %q is declared twice", n.Noun)
		}
		fields[n.Noun] = map[string]int{}
		for _, f := range n.Fields {
			fields[n.Noun][f.ID]++
			if fields[n.Noun][f.ID] > 1 {
				t.Errorf("noun %q declares field %q twice", n.Noun, f.ID)
			}
		}
	}
	for _, c := range doc.Commands {
		for _, id := range append(append([]string{}, c.Endpoint.Columns...), c.Endpoint.FieldsSubset...) {
			if fields[c.Noun][id] == 0 {
				t.Errorf("%s: field %q is not declared on noun %q", c.Command, id, c.Noun)
			}
		}
	}
}
