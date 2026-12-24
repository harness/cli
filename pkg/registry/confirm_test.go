// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"bytes"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/spec"
)

func setConfirmScopeTestAuth(t *testing.T, apiURL string) {
	t.Helper()
	clearPipelineAuthTestEnv(t)
	t.Setenv(hbase.EnvAPIKey, "pat.test-account.test-token.not-a-secret")
	t.Setenv(hbase.EnvAccount, "test-account")
	t.Setenv(hbase.EnvOrg, "org")
	t.Setenv(hbase.EnvProject, "proj")
	t.Setenv(hbase.EnvAPIURL, apiURL)
}

func confirmScopeResolverCommand(expression string) *spec.CommandSpec {
	return &spec.CommandSpec{
		Command:      "delete thing",
		Verb:         VerbDelete,
		Noun:         "thing",
		Module:       "test",
		ConfirmMode:  spec.ConfirmPrompt,
		ConfirmScope: expression,
		HandlerType:  spec.HandlerEndpoint,
		Flags: []spec.Flag{
			{Name: "environment", Default: "raw", FlagResolveFn: "test:confirm-environment"},
		},
		Endpoint: &spec.EndpointSpec{
			Method:      "DELETE",
			Path:        "/things/{{ctx.id}}",
			QueryParams: map[string]string{"environment": "flags.environment"},
		},
	}
}

func registerConfirmScopeCommand(t *testing.T, r *Registry, cs *spec.CommandSpec) {
	t.Helper()
	if err := r.RegisterNoun(spec.NounDef{Noun: "thing"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(cs); err != nil {
		t.Fatal(err)
	}
}

func registerConfirmScopeResolver(r *Registry, calls *int, resolverErr error) {
	r.RegisterFlagResolveFn("test:confirm-environment", func(_ *cmdctx.Ctx, _ string) (*cmdctx.FlagResolveResult, error) {
		*calls++
		if resolverErr != nil {
			return nil, resolverErr
		}
		return &cmdctx.FlagResolveResult{Value: "resolved"}, nil
	})
}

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

func TestRunEndpointConfirmScopeResolverOrdering(t *testing.T) {
	for _, tt := range []struct {
		name              string
		expression        string
		force             bool
		preview           bool
		wantResolverCalls int
		wantRequests      int
		wantErr           string
	}{
		{
			name:       "evaluation failure skips resolver and request",
			expression: "unknownConfirmScopeName",
			wantErr:    "evaluating confirm_scope",
		},
		{
			name:              "force skips evaluation but resolves and executes",
			expression:        "unknownConfirmScopeName",
			force:             true,
			wantResolverCalls: 1,
			wantRequests:      1,
		},
		{
			name:              "preview skips evaluation but still resolves",
			expression:        "unknownConfirmScopeName",
			preview:           true,
			wantResolverCalls: 1,
		},
		{
			name:              "valid scope resolves before confirmation gate",
			expression:        `"environment " + flags.environment`,
			wantResolverCalls: 1,
			wantErr:           "stdin is not a terminal",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv, requests := sequenceServer(t, []string{`{}`})
			setConfirmScopeTestAuth(t, srv.URL)
			r := New()
			resolverCalls := 0
			registerConfirmScopeResolver(r, &resolverCalls, nil)
			cs := confirmScopeResolverCommand(tt.expression)
			registerConfirmScopeCommand(t, r, cs)
			cmd := r.buildCmd(cs)
			if tt.force {
				if err := cmd.ParseFlags([]string{"--force"}); err != nil {
					t.Fatal(err)
				}
			}
			if tt.preview {
				if err := cmd.ParseFlags([]string{"--preview-request"}); err != nil {
					t.Fatal(err)
				}
				cmd.SetOut(&bytes.Buffer{})
			}
			err := r.runEndpointCmd(cmd, cs, []string{"item-1"})
			if tt.wantErr == "" && err != nil {
				t.Fatalf("runEndpointCmd: %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
			if resolverCalls != tt.wantResolverCalls {
				t.Fatalf("resolver calls = %d, want %d", resolverCalls, tt.wantResolverCalls)
			}
			if len(*requests) != tt.wantRequests {
				t.Fatalf("requests = %d, want %d", len(*requests), tt.wantRequests)
			}
			if tt.force {
				query, err := url.ParseQuery((*requests)[0].rawQuery)
				if err != nil || query.Get("environment") != "resolved" {
					t.Fatalf("request query = %q, want resolved flag", (*requests)[0].rawQuery)
				}
			}
		})
	}
}

func TestConfirmScopeRawValueThenResolverExecution(t *testing.T) {
	srv, requests := sequenceServer(t, []string{`{}`})
	setConfirmScopeTestAuth(t, srv.URL)
	r := New()
	resolverCalls := 0
	registerConfirmScopeResolver(r, &resolverCalls, nil)
	cs := confirmScopeResolverCommand(`"environment " + flags.environment`)
	registerConfirmScopeCommand(t, r, cs)

	scope := ""
	ctx, err := buildCtxWithPreResolve(r.buildCmd(cs), cs, []string{"item-1"}, r, func(ctx *cmdctx.Ctx) error {
		var err error
		scope, err = evaluateConfirmScope(ctx, cs.ConfirmScope)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ctx.CancelFn(nil) })
	if scope != "environment raw" {
		t.Fatalf("scope = %q, want raw flag value", scope)
	}
	if resolverCalls != 1 || ctx.FlagValues["environment"] != "resolved" {
		t.Fatalf("resolver calls = %d, flag = %v; want resolved once", resolverCalls, ctx.FlagValues["environment"])
	}

	var stderr bytes.Buffer
	if err := runConfirmGateIO(cs.ConfirmMode, cs.Verb, cs.Noun, ctx.Id, scope, true, false, strings.NewReader("y\n"), &stderr); err != nil {
		t.Fatal(err)
	}
	wantPrompt := "Deleting \"item-1\" in environment raw — are you sure? [y/N]: \n"
	if stderr.String() != wantPrompt {
		t.Fatalf("prompt = %q, want %q", stderr.String(), wantPrompt)
	}
	if _, err := RunEndpoint(ctx, cs.Endpoint); err != nil {
		t.Fatal(err)
	}
	if len(*requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(*requests))
	}
	query, err := url.ParseQuery((*requests)[0].rawQuery)
	if err != nil || query.Get("environment") != "resolved" {
		t.Fatalf("request query = %q, want resolved flag", (*requests)[0].rawQuery)
	}
}

func TestBuildCtxWithPreResolveCancelsOnErrors(t *testing.T) {
	for _, tt := range []struct {
		name              string
		resolverErr       error
		required          bool
		wantResolverCalls int
		wantErr           string
	}{
		{name: "callback", wantErr: "callback stopped"},
		{name: "resolver", resolverErr: errors.New("resolver stopped"), wantResolverCalls: 1, wantErr: "resolver stopped"},
		{name: "required flag", required: true, wantResolverCalls: 1, wantErr: "flag --required_flag is required"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv, requests := sequenceServer(t, nil)
			setConfirmScopeTestAuth(t, srv.URL)
			r := New()
			resolverCalls := 0
			registerConfirmScopeResolver(r, &resolverCalls, tt.resolverErr)
			cs := confirmScopeResolverCommand(`''`)
			if tt.required {
				cs.Flags = append(cs.Flags, spec.Flag{Name: "required_flag", Required: true})
			}
			registerConfirmScopeCommand(t, r, cs)

			var owned *cmdctx.Ctx
			_, err := buildCtxWithPreResolve(r.buildCmd(cs), cs, []string{"item-1"}, r, func(ctx *cmdctx.Ctx) error {
				owned = ctx
				if tt.name == "callback" {
					return errors.New(tt.wantErr)
				}
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
			if owned == nil {
				t.Fatal("callback did not receive the owned context")
			}
			select {
			case <-owned.Context.Done():
			default:
				t.Fatal("owned context was not cancelled")
			}
			if resolverCalls != tt.wantResolverCalls {
				t.Fatalf("resolver calls = %d, want %d", resolverCalls, tt.wantResolverCalls)
			}
			if len(*requests) != 0 {
				t.Fatalf("requests = %d, want 0", len(*requests))
			}
		})
	}
}
