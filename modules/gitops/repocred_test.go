// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"reflect"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/spec"
)

type nounResolver struct{ noopResolver }

func (nounResolver) GetNoun(string) *spec.NounDef {
	return &spec.NounDef{Fields: []spec.FieldDef{
		{ID: "url", MutablePath: "url"},
		{ID: "enable_oci", MutablePath: "enableOCI"},
		{ID: "identifier"},
	}}
}

func TestRepoCredUpdateMask(t *testing.T) {
	tests := []struct {
		name string
		ctx  cmdctx.Ctx
		want []string
	}{
		{"set maps field ids to API paths", cmdctx.Ctx{SetArgs: map[string]string{"enable_oci": "true", "url": "x"}}, []string{"enableOCI", "url"}},
		{"del is masked too", cmdctx.Ctx{DelArgs: []string{"url"}}, []string{"url"}},
		{"set and del of one field collapse", cmdctx.Ctx{SetArgs: map[string]string{"url": "x"}, DelArgs: []string{"url"}}, []string{"url"}},
		{"captured flags take precedence", cmdctx.Ctx{
			SetArgs:               map[string]string{"url": "x"},
			MutationOrderCaptured: true,
			MutationFlags:         []cmdctx.FieldMutation{{Kind: cmdctx.MutationSet, Key: "enable_oci"}},
		}, []string{"enableOCI"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := tc.ctx
			ctx.Resolver = nounResolver{}
			got, err := repoCredUpdateMask(&ctx, map[string]any{"creds": map[string]any{}})
			if err != nil {
				t.Fatal(err)
			}
			body := got.(map[string]any)
			if _, ok := body["creds"]; !ok {
				t.Fatalf("creds dropped from body: %v", body)
			}
			paths := body["updateMask"].(map[string]any)["paths"]
			if !reflect.DeepEqual(paths, tc.want) {
				t.Fatalf("paths = %v, want %v", paths, tc.want)
			}
		})
	}
}

func TestRepoCredUpdateMask_RejectsEmptyMask(t *testing.T) {
	for name, set := range map[string]map[string]string{"no mutation": nil, "read-only field only": {"identifier": "x"}} {
		t.Run(name, func(t *testing.T) {
			ctx := cmdctx.Ctx{Resolver: nounResolver{}, SetArgs: set}
			if _, err := repoCredUpdateMask(&ctx, map[string]any{"creds": map[string]any{}}); err == nil {
				t.Fatal("want an error: an empty mask could update every field, including the masked secrets")
			}
		})
	}
}

func TestRepoCredUpdateRejectsFileWithMutation(t *testing.T) {
	file := map[string]any{"file": "creds.yaml"}
	tests := []struct {
		name string
		ctx  cmdctx.Ctx
	}{
		{"file with set", cmdctx.Ctx{FlagValues: file, SetArgs: map[string]string{"username": "bot"}}},
		{"file with del", cmdctx.Ctx{FlagValues: file, DelArgs: []string{"password"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := executeGitopsRepoCredUpdate(&tt.ctx); err == nil {
				t.Fatal("want error, got nil")
			}
		})
	}
}
