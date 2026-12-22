// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"errors"
	"reflect"
	"strings"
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

func TestRunFileOrMutationUpdate(t *testing.T) {
	updates := map[string]func(*cmdctx.Ctx) error{
		"gitops_repocred":     executeGitopsRepoCredUpdate,
		"gitops_argo_project": executeGitopsArgoProjectUpdate,
	}
	for noun, update := range updates {
		t.Run(noun, func(t *testing.T) {
			shared := &spec.EndpointSpec{Method: "PUT"}
			var got *spec.EndpointSpec
			resolver := func() endpointResolver {
				r := withEndpoint(func(*cmdctx.Ctx) (any, error) { return nil, nil })
				r.cmd.Endpoint = shared
				r.onEndpoint = func(ep *spec.EndpointSpec) { got = ep }
				return r
			}

			got = nil
			if err := update(&cmdctx.Ctx{FlagValues: map[string]any{}, Resolver: resolver(), SetArgs: map[string]string{"description": "x"}}); err != nil {
				t.Fatal(err)
			}
			if got != shared || got.FileBody != "" {
				t.Errorf("--set must run the spec's own endpoint unchanged, got %+v", got)
			}

			got = nil
			if err := update(&cmdctx.Ctx{FlagValues: map[string]any{"file": "a.yaml"}, Resolver: resolver()}); err != nil {
				t.Fatal(err)
			}
			if got == nil || got.FileBody != spec.FileBodyOptional {
				t.Errorf("-f must run the endpoint with an optional file body, got %+v", got)
			}
			if got == shared || shared.FileBody != "" {
				t.Errorf("-f must not change the shared spec: file body is now %q", shared.FileBody)
			}

			if err := update(&cmdctx.Ctx{FlagValues: map[string]any{"file": "a.yaml"}, DelArgs: []string{"x"}, Resolver: resolver()}); err == nil ||
				!strings.Contains(err.Error(), "cannot be combined") {
				t.Errorf("-f with --del: err = %v", err)
			}

			got = nil
			if err := update(&cmdctx.Ctx{FlagValues: map[string]any{}, Resolver: resolver()}); err == nil ||
				!strings.Contains(err.Error(), "nothing to update") || got != nil {
				t.Errorf("no --set, --del or -f: err = %v, endpoint called = %v", err, got != nil)
			}
			ordered := &cmdctx.Ctx{FlagValues: map[string]any{}, Resolver: resolver(), MutationFlags: []cmdctx.FieldMutation{setOp("description", "x")}}
			if err := update(ordered); err != nil || got == nil {
				t.Errorf("ordered mutation flags alone must reach the endpoint: err = %v", err)
			}

			missing := cmdctx.Ctx{FlagValues: map[string]any{}, Resolver: endpointResolver{}, SetArgs: map[string]string{"description": "x"}}
			if err := update(&missing); err == nil || !strings.Contains(err.Error(), "no spec found for update "+noun) {
				t.Errorf("missing spec: err = %v", err)
			}

			failing := withEndpoint(func(*cmdctx.Ctx) (any, error) { return nil, errors.New("put failed") })
			if err := update(&cmdctx.Ctx{FlagValues: map[string]any{}, Resolver: failing, SetArgs: map[string]string{"description": "x"}}); err == nil || err.Error() != "put failed" {
				t.Errorf("endpoint error: err = %v", err)
			}
		})
	}
}
