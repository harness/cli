// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

func TestAgentUpdateFileMutations(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		want    []string
		wantErr string
	}{
		{"description and tags", "description: d\ntags:\n  b: \"2\"\n  a: \"1\"\n", []string{"description=d", "tags.a=1", "tags.b=2"}, ""},
		{"empty description is a clear", "description: \"\"\n", []string{"description="}, ""},
		{"create-only key", "description: d\nmetadata:\n  namespace: x\n", nil, "only accepts description and tags (got: [metadata])"},
		{"nothing to update", "{}\n", nil, "nothing to update"},
		{"non-string tag", "tags:\n  a: 1\n", nil, `tag "a" must be a string`},
		{"description not a string", "description: 5\n", nil, "description must be a string"},
		{"tags not a map", "tags:\n  - a\n", nil, "tags must be a map"},
		{"not an object", "- a\n- b\n", nil, "must be a YAML or JSON object"},
		{"json body", `{"description": "j"}`, []string{"description=j"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "a.yaml")
			if err := os.WriteFile(file, []byte(tt.body), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx := &cmdctx.Ctx{FlagValues: map[string]any{"file": file}}
			ops, err := agentUpdateFileMutations(ctx, file)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, op := range ops {
				got = append(got, op.Raw)
			}
			if strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("ops = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestExecuteGitopsAgentUpdate(t *testing.T) {
	write := func(t *testing.T, body string) string {
		file := filepath.Join(t.TempDir(), "a.yaml")
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	t.Run("file becomes set operations and the file flag is cleared", func(t *testing.T) {
		file := write(t, "description: d\ntags:\n  k: v\n")
		ctx := &cmdctx.Ctx{FlagValues: map[string]any{"file": file}}
		var sent []cmdctx.FieldMutation
		var sentFile any
		ctx.Resolver = withEndpoint(func(c *cmdctx.Ctx) (any, error) {
			sent, sentFile = c.MutationFlags, c.FlagValues["file"]
			return nil, nil
		})
		if err := executeGitopsAgentUpdate(ctx); err != nil {
			t.Fatal(err)
		}
		if len(sent) != 2 || sent[0].Raw != "description=d" || sent[1].Raw != "tags.k=v" || sentFile != "" {
			t.Errorf("endpoint got ops %v and file %v", sent, sentFile)
		}
	})
	t.Run("flags without a file reach the endpoint untouched", func(t *testing.T) {
		ops := []cmdctx.FieldMutation{setOp("description", "x")}
		ctx := &cmdctx.Ctx{FlagValues: map[string]any{}, MutationFlags: ops}
		var sent []cmdctx.FieldMutation
		ctx.Resolver = withEndpoint(func(c *cmdctx.Ctx) (any, error) { sent = c.MutationFlags; return nil, nil })
		if err := executeGitopsAgentUpdate(ctx); err != nil || len(sent) != 1 || sent[0].Raw != "description=x" {
			t.Errorf("err = %v, ops = %v", err, sent)
		}
	})
	t.Run("endpoint error is returned", func(t *testing.T) {
		ctx := &cmdctx.Ctx{FlagValues: map[string]any{}}
		ctx.Resolver = withEndpoint(func(*cmdctx.Ctx) (any, error) { return nil, errors.New("put failed") })
		if err := executeGitopsAgentUpdate(ctx); err == nil || err.Error() != "put failed" {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("missing spec", func(t *testing.T) {
		ctx := &cmdctx.Ctx{FlagValues: map[string]any{}, Resolver: endpointResolver{}}
		if err := executeGitopsAgentUpdate(ctx); err == nil || !strings.Contains(err.Error(), "no spec found for update gitops_agent") {
			t.Errorf("err = %v", err)
		}
	})
	for name, tc := range map[string]struct {
		body    string
		ops     []cmdctx.FieldMutation
		wantErr string
	}{
		"file with set or del": {"description: d\n", []cmdctx.FieldMutation{setOp("tags.a", "b")}, "cannot be combined"},
		"nothing to update":    {"{}\n", nil, "nothing to update"},
	} {
		t.Run(name+" never reaches the endpoint", func(t *testing.T) {
			ctx := &cmdctx.Ctx{FlagValues: map[string]any{"file": write(t, tc.body)}, MutationFlags: tc.ops}
			called := false
			ctx.Resolver = withEndpoint(func(*cmdctx.Ctx) (any, error) { called = true; return nil, nil })
			if err := executeGitopsAgentUpdate(ctx); err == nil || !strings.Contains(err.Error(), tc.wantErr) || called {
				t.Errorf("err = %v, endpoint called = %v", err, called)
			}
		})
	}
}
