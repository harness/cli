// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package fme

import (
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

func TestValidateSegmentDefinition(t *testing.T) {
	rb := map[string]string{"segment_type": "RULE_BASED"}
	std := map[string]string{"segment_type": ""}
	tests := []struct {
		name    string
		flags   map[string]any
		req     cmdctx.EndpointRequest
		wantErr string
	}{
		{"create standard description", nil, cmdctx.EndpointRequest{Method: "POST", QueryParams: std, Body: map[string]any{"description": "d"}}, ""},
		{"create rule based shell", nil, cmdctx.EndpointRequest{Method: "POST", QueryParams: rb, Body: map[string]any{"title": "t"}}, ""},
		{"create rule based description", nil, cmdctx.EndpointRequest{Method: "POST", QueryParams: rb, Body: map[string]any{"description": "d"}}, "no description"},
		{"create rule based rules", nil, cmdctx.EndpointRequest{Method: "POST", QueryParams: rb, Body: `{"rules":[]}`}, "not accepted on create"},
		{"create standard excluded keys", nil, cmdctx.EndpointRequest{Method: "POST", QueryParams: std, Body: `{"excludedKeys":["a"]}`}, "not accepted on create"},
		{"file with description", map[string]any{"file": "b.json", "description": "d"}, cmdctx.EndpointRequest{Method: "POST", QueryParams: std, Body: `{}`}, "--description cannot be combined with -f"},
		{"patch standard description", nil, cmdctx.EndpointRequest{Method: "PATCH", QueryParams: std, Body: `{"description":"d"}`}, ""},
		{"patch rule based lists", nil, cmdctx.EndpointRequest{Method: "PATCH", QueryParams: rb, Body: `{"rules":[],"excludedKeys":["a"],"excludedSegments":[]}`}, ""},
		{"patch rule based yaml", nil, cmdctx.EndpointRequest{Method: "PATCH", QueryParams: rb, Body: "excludedKeys:\n  - a\n"}, ""},
		{"patch rule based description", nil, cmdctx.EndpointRequest{Method: "PATCH", QueryParams: rb, Body: `{"description":"d"}`}, "no description"},
		{"patch standard rules", nil, cmdctx.EndpointRequest{Method: "PATCH", QueryParams: std, Body: `{"rules":[]}`}, `"rules" only applies`},
		{"patch standard excluded keys", nil, cmdctx.EndpointRequest{Method: "PATCH", Body: `{"excludedKeys":["a"]}`}, `"excludedKeys" only applies`},
		{"patch standard excluded segments", nil, cmdctx.EndpointRequest{Method: "PATCH", Body: `{"excludedSegments":[]}`}, `"excludedSegments" only applies`},
		{"segment type is case insensitive", nil, cmdctx.EndpointRequest{Method: "PATCH", QueryParams: map[string]string{"segment_type": "rule_based"}, Body: `{"rules":[]}`}, ""},
		{"file with title", map[string]any{"file": "b.json", "title": "t"}, cmdctx.EndpointRequest{Method: "PATCH", QueryParams: rb, Body: `{"rules":[]}`}, "--title cannot be combined with -f"},
		{"file with comment", map[string]any{"file": "b.json", "comment": "c"}, cmdctx.EndpointRequest{Method: "PATCH", QueryParams: rb, Body: `{"rules":[]}`}, "--comment cannot be combined with -f"},
		{"surrogate escape in json", nil, cmdctx.EndpointRequest{Method: "PATCH", QueryParams: rb, Body: `{"comment":"\uD83D\uDE00","rules":[]}`}, ""},
		{"title without file", map[string]any{"title": "t"}, cmdctx.EndpointRequest{Method: "POST", QueryParams: rb, Body: map[string]any{"title": "t"}}, ""},
		{"file only", map[string]any{"file": "b.json"}, cmdctx.EndpointRequest{Method: "PATCH", QueryParams: rb, Body: `{"title":"t","rules":[]}`}, ""},
		{"empty body", nil, cmdctx.EndpointRequest{Method: "POST", QueryParams: rb}, ""},
		{"unparseable file body", nil, cmdctx.EndpointRequest{Method: "PATCH", QueryParams: rb, Body: "{not: [valid"}, "could not parse"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &cmdctx.Ctx{FlagValues: tt.flags}
			err := validateSegmentDefinition(ctx, tt.req)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateSegmentDefinitionFileWithMutation(t *testing.T) {
	ctx := &cmdctx.Ctx{
		FlagValues:    map[string]any{"file": "b.json"},
		MutationFlags: []cmdctx.FieldMutation{{Kind: cmdctx.MutationSet, Raw: "excluded_keys.a"}},
	}
	err := validateSegmentDefinition(ctx, cmdctx.EndpointRequest{
		Method: "PATCH", QueryParams: map[string]string{"segment_type": "RULE_BASED"}, Body: `{"rules":[]}`,
	})
	if err == nil || !strings.Contains(err.Error(), "--set, --add and --del cannot be combined with -f") {
		t.Fatalf("err = %v, want mutation/-f conflict", err)
	}
}
