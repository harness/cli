// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/spec"
)

func TestAgentFieldTypes(t *testing.T) {
	set := func(key, val string) cmdctx.FieldMutation {
		return cmdctx.FieldMutation{Kind: cmdctx.MutationSet, Key: key, Value: val, HasValue: true}
	}
	tests := []struct {
		name    string
		fn      func(spec.FieldDef, any, cmdctx.FieldMutation) (any, bool, error)
		op      cmdctx.FieldMutation
		want    any
		wantErr bool
	}{
		{"openshift true", mutateOpenshift, set("openshift", "true"), "OPENSHIFT", false},
		{"openshift false", mutateOpenshift, set("openshift", "false"), "UNSET", false},
		{"openshift invalid", mutateOpenshift, set("openshift", "yes"), nil, true},
		{"openshift del", mutateOpenshift, cmdctx.FieldMutation{Kind: cmdctx.MutationDelete, Key: "openshift"}, nil, true},
		{"dr_type lowercase", mutateDRType, set("dr_type", "secondary"), "SECONDARY", false},
		{"dr_type invalid", mutateDRType, set("dr_type", "backup"), nil, true},
		{"dr_type del", mutateDRType, cmdctx.FieldMutation{Kind: cmdctx.MutationDelete, Key: "dr_type"}, nil, true},
		{"dr_type primary", mutateDRType, set("dr_type", "PRIMARY"), "PRIMARY", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, write, err := tt.fn(spec.FieldDef{}, nil, tt.op)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && (got != tt.want || !write) {
				t.Fatalf("got (%v, %v), want (%v, true)", got, write, tt.want)
			}
		})
	}
}
