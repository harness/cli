// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/spec"
)

func TestBuildCtx_AllowMultiId(t *testing.T) {
	r := New()
	registerWorkflowNoun(t, r, "multiid")
	r.RegisterWorkflow("test:multiid", func(*cmdctx.Ctx) error { return nil })
	cs := &spec.CommandSpec{
		Command: "delete multiid", Verb: VerbDelete, VerbHandler: VerbDelete, Noun: "multiid", Module: "test",
		HandlerType: spec.HandlerWorkflow, WorkflowID: "test:multiid", NoAuth: true, AllowMultiId: true,
	}
	if err := r.Register(cs); err != nil {
		t.Fatalf("Register: %v", err)
	}
	cmd := &cobra.Command{Use: cs.Command}
	r.bindWorkflowCmd(cmd, cs, func(*cmdctx.Ctx) error { return nil })

	tests := []struct {
		name     string
		args     []string
		wantList []string
		wantId   string
		wantErr  string
	}{
		{"one id", []string{"a"}, []string{"a"}, "a", ""},
		{"several ids keep duplicates", []string{"a", "b", "a"}, []string{"a", "b", "a"}, "a,b,a", ""},
		{"id with slash is passed through", []string{"x/y", "b"}, []string{"x/y", "b"}, "x/y,b", ""},
		{"empty element", []string{"a", ""}, nil, "", "ids must not be empty"},
		{"no ids", nil, nil, "", "requires a positional"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, err := buildCtx(cmd, cs, tt.args, r)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(ctx.IdList, tt.wantList) || ctx.Id != tt.wantId {
				t.Errorf("IdList = %v, Id = %q; want %v, %q", ctx.IdList, ctx.Id, tt.wantList, tt.wantId)
			}
		})
	}
}
