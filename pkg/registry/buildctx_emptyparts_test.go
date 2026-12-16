// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/spec"
)

func TestBuildCtx_IdPartsRejectEmptyParts(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "twoparts", &spec.CommandSpec{IdParts: 2})
	cs := r.GetSpec(VerbExecute, "twoparts")
	cmd := buildWorkflowTestCmd(t, r, cs)

	for _, id := range []string{"repo/", "/12", "repo", "a//b"} {
		if _, err := buildCtx(cmd, cs, []string{id}, r); err == nil || !strings.Contains(err.Error(), "non-empty parts") {
			t.Errorf("id %q: err = %v, want non-empty parts error", id, err)
		}
	}
	ctx, err := buildCtx(cmd, cs, []string{"repo/12"}, r)
	if err != nil {
		t.Fatalf("repo/12: %v", err)
	}
	if len(ctx.IdParts) != 2 || ctx.IdParts[0] != "repo" || ctx.IdParts[1] != "12" {
		t.Errorf("IdParts = %v, want [repo 12]", ctx.IdParts)
	}
}

func TestBuildCtx_MultiFlagRejectsEmptyValues(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "multiflag", &spec.CommandSpec{
		Flags: []spec.Flag{
			{Name: "csv", IsMulti: true, CommaSeparated: true},
			{Name: "rep", IsMulti: true},
			{Name: "arr", IsArray: true},
		},
	})
	cs := r.GetSpec(VerbExecute, "multiflag")

	tests := []struct {
		name    string
		args    []string
		wantErr bool
	}{
		{"csv ok", []string{"--csv", "a,b"}, false},
		{"csv middle empty", []string{"--csv", "a,,b"}, true},
		{"csv trailing comma", []string{"--csv", "a,"}, true},
		{"repeated ok", []string{"--rep", "a", "--rep", "b"}, false},
		{"repeated empty", []string{"--rep", "a", "--rep", ""}, true},
		{"lone empty value ok", []string{"--rep", ""}, false},
		{"csv comma only", []string{"--csv", ","}, true},
		{"array flag still drops empties", []string{"--arr", "a,,b"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := buildWorkflowTestCmd(t, r, cs)
			if err := cmd.ParseFlags(tt.args); err != nil {
				t.Fatalf("ParseFlags: %v", err)
			}
			_, err := buildCtx(cmd, cs, []string{"my-id"}, r)
			if tt.wantErr != (err != nil && strings.Contains(err.Error(), "empty values")) {
				t.Fatalf("err = %v, wantErr = %v", err, tt.wantErr)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
