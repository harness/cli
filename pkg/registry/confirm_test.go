// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"bytes"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/spec"
)

func TestRunConfirmGateScopeText(t *testing.T) {
	tests := []struct {
		name       string
		mode       string
		expression string
		answer     string
		want       string
	}{
		{
			name:   "prompt unset",
			mode:   spec.ConfirmPrompt,
			answer: "y\n",
			want:   "Deleting \"item-1\" — are you sure? [y/N]: \n",
		},
		{
			name:       "prompt empty",
			mode:       spec.ConfirmPrompt,
			expression: `''`,
			answer:     "y\n",
			want:       "Deleting \"item-1\" — are you sure? [y/N]: \n",
		},
		{
			name:       "prompt scoped",
			mode:       spec.ConfirmPrompt,
			expression: `"environment " + flags.env`,
			answer:     "y\n",
			want:       "Deleting \"item-1\" in environment prod — are you sure? [y/N]: \n",
		},
		{
			name:   "confirm id unset",
			mode:   spec.ConfirmID,
			answer: "item-1\n",
			want:   "Deleting thing \"item-1\"\nWARNING: this action is not recoverable.\nType \"item-1\" to confirm: \n",
		},
		{
			name:       "confirm id empty",
			mode:       spec.ConfirmID,
			expression: `''`,
			answer:     "item-1\n",
			want:       "Deleting thing \"item-1\"\nWARNING: this action is not recoverable.\nType \"item-1\" to confirm: \n",
		},
		{
			name:       "confirm id scoped",
			mode:       spec.ConfirmID,
			expression: `"environment " + flags.env`,
			answer:     "item-1\n",
			want:       "Deleting thing \"item-1\" in environment prod\nWARNING: this action is not recoverable.\nType \"item-1\" to confirm: \n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &cmdctx.Ctx{FlagValues: map[string]any{"env": "prod"}}
			scope, err := evaluateConfirmScope(ctx, tt.expression)
			if err != nil {
				t.Fatalf("evaluateConfirmScope: %v", err)
			}
			var stderr bytes.Buffer
			err = runConfirmGateIO(tt.mode, VerbDelete, "thing", "item-1", scope, true, false, strings.NewReader(tt.answer), &stderr)
			if err != nil {
				t.Fatalf("runConfirmGateIO: %v", err)
			}
			if got := stderr.String(); got != tt.want {
				t.Fatalf("confirmation text = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEvaluateConfirmScopeUsesCommandLevel(t *testing.T) {
	r := New()
	if err := r.RegisterNoun(spec.NounDef{Noun: "thing", MultiLevel: true}); err != nil {
		t.Fatal(err)
	}
	cs := &spec.CommandSpec{
		Command:      "delete thing",
		Verb:         VerbDelete,
		Noun:         "thing",
		Module:       "test",
		NoAuth:       true,
		ConfirmMode:  spec.ConfirmPrompt,
		ConfirmScope: "auth.scope",
		HandlerType:  spec.HandlerEndpoint,
		Endpoint:     &spec.EndpointSpec{Method: "DELETE", Path: "/things/{{ctx.id}}"},
	}
	if err := r.Register(cs); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		level string
		want  string
	}{
		{level: "project", want: "acct/org/proj"},
		{level: "org", want: "acct/org"},
		{level: "account", want: "acct"},
	} {
		t.Run(tt.level, func(t *testing.T) {
			cmd := r.buildCmd(cs)
			if err := cmd.ParseFlags([]string{"--level", tt.level}); err != nil {
				t.Fatal(err)
			}
			ctx, err := buildCtx(cmd, cs, []string{"item-1"}, r)
			if err != nil {
				t.Fatal(err)
			}
			ctx.Auth = testAuth("")
			got, err := evaluateConfirmScope(ctx, cs.ConfirmScope)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("scope = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRunEndpointConfirmScopeErrorAndForce(t *testing.T) {
	clearPipelineAuthTestEnv(t)
	t.Setenv(hbase.EnvAPIKey, "pat.test-account.test-token.not-a-secret")
	t.Setenv(hbase.EnvAccount, "test-account")
	t.Setenv(hbase.EnvOrg, "org")
	t.Setenv(hbase.EnvProject, "proj")

	for _, tt := range []struct {
		name  string
		force bool
	}{
		{name: "evaluation failure stops before request"},
		{name: "force skips evaluation", force: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv, requests := sequenceServer(t, []string{`{}`})
			t.Setenv(hbase.EnvAPIURL, srv.URL)
			r := New()
			if err := r.RegisterNoun(spec.NounDef{Noun: "thing"}); err != nil {
				t.Fatal(err)
			}
			cs := &spec.CommandSpec{
				Command:      "delete thing",
				Verb:         VerbDelete,
				Noun:         "thing",
				Module:       "test",
				ConfirmMode:  spec.ConfirmPrompt,
				ConfirmScope: "unknownConfirmScopeName",
				HandlerType:  spec.HandlerEndpoint,
				Endpoint:     &spec.EndpointSpec{Method: "DELETE", Path: "/things/{{ctx.id}}"},
			}
			if err := r.Register(cs); err != nil {
				t.Fatal(err)
			}
			cmd := r.buildCmd(cs)
			if tt.force {
				if err := cmd.ParseFlags([]string{"--force"}); err != nil {
					t.Fatal(err)
				}
			}
			err := r.runEndpointCmd(cmd, cs, []string{"item-1"})
			if tt.force {
				if err != nil {
					t.Fatalf("forced command failed: %v", err)
				}
				if len(*requests) != 1 {
					t.Fatalf("requests = %d, want 1", len(*requests))
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "Evaluating confirm_scope") {
				t.Fatalf("error = %v, want confirm_scope evaluation failure", err)
			}
			if len(*requests) != 0 {
				t.Fatalf("requests = %d, want 0 after evaluation failure", len(*requests))
			}
		})
	}
}
