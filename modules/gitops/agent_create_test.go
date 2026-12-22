// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/spec"
)

type endpointResolver struct {
	noopResolver
	cmd        *spec.CommandSpec
	run        func(*cmdctx.Ctx) (any, error)
	onEndpoint func(*spec.EndpointSpec)
}

func (r endpointResolver) GetSpec(verb, _ string) *spec.CommandSpec {
	if verb == "get" {
		getSpec := agentGetSpec("/gitops/api/v1/agents/{{ctx.id}}")
		getSpec.Endpoint.QueryParams = map[string]string{"drIdentifier": `flags["dr-id"]`}
		return getSpec
	}
	return r.cmd
}
func (r endpointResolver) RunEndpoint(ctx *cmdctx.Ctx, ep *spec.EndpointSpec) (any, error) {
	if r.onEndpoint != nil {
		r.onEndpoint(ep)
	}
	return r.run(ctx)
}

func withEndpoint(run func(*cmdctx.Ctx) (any, error)) endpointResolver {
	return endpointResolver{cmd: &spec.CommandSpec{Endpoint: &spec.EndpointSpec{}}, run: run}
}

func TestValidateAgentCreateInput(t *testing.T) {
	tests := []struct {
		name    string
		flags   map[string]any
		set     map[string]string
		wantErr string
	}{
		{"plain set", nil, map[string]string{"namespace": "argocd"}, ""},
		{"file only", map[string]any{"file": "a.yaml"}, nil, ""},
		{"file with set", map[string]any{"file": "a.yaml"}, map[string]string{"ha": "true"}, "cannot be combined"},
		{"dr pair", nil, map[string]string{"dr_id": "d", "dr_type": "primary"}, ""},
		{"dr_id alone", nil, map[string]string{"dr_id": "d"}, "given together"},
		{"dr_type alone", nil, map[string]string{"dr_type": "primary"}, "given together"},
		{"install and no-install", map[string]any{"install": "helm", "no-install": true}, nil, "cannot be combined"},
		{"unsupported install method", map[string]any{"install": "docker"}, nil, "invalid --install"},
		{"helm install", map[string]any{"install": "helm"}, nil, ""},
		{"yaml install", map[string]any{"install": "yaml"}, nil, ""},
		{"operator install", map[string]any{"install": "operator"}, nil, ""},
		{"apply with no-install", map[string]any{"apply": true, "no-install": true}, nil, "--apply and --no-install"},
		{"apply without install", map[string]any{"apply": true}, nil, "--apply requires"},
		{"apply with helm", map[string]any{"install": "helm", "apply": true}, nil, "--apply requires"},
		{"apply with yaml", map[string]any{"install": "yaml", "apply": true}, nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateAgentCreateInput(&cmdctx.Ctx{FlagValues: tt.flags, SetArgs: tt.set})
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestExecuteGitopsAgentCreate(t *testing.T) {
	created := map[string]any{"identifier": "new-agent", "disasterRecoveryNode": map[string]any{"identifier": "dr-1"}}
	tests := []struct {
		name         string
		resolver     endpointResolver
		flags        map[string]any
		wantErr      string
		wantInstalls int
	}{
		{"missing spec", endpointResolver{}, nil, "no spec found for create gitops_agent", 0},
		{"create error is returned, nothing installed", withEndpoint(func(*cmdctx.Ctx) (any, error) { return nil, errors.New("boom") }),
			map[string]any{"install": "yaml"}, "boom", 0},
		{"no-install stops after create", withEndpoint(func(*cmdctx.Ctx) (any, error) { return created, nil }),
			map[string]any{"no-install": true}, "", 0},
		{"response without an identifier (preview)", withEndpoint(func(*cmdctx.Ctx) (any, error) { return nil, nil }),
			map[string]any{"install": "yaml"}, "", 0},
		{"no flags and no terminal does not install", withEndpoint(func(*cmdctx.Ctx) (any, error) { return created, nil }), nil, "", 0},
		{"install hands the new agent and its DR node to install", withEndpoint(func(*cmdctx.Ctx) (any, error) { return created, nil }),
			map[string]any{"install": "yaml", "file": "create-body.yaml"}, "", 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var requests, bodies []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests = append(requests, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
				raw, _ := io.ReadAll(r.Body)
				bodies = append(bodies, string(raw))
				w.Header().Set("Content-Type", "application/json")
				w.Write(jsonOf(map[string]any{"metadata": map[string]any{"namespace": "ns"}, "value": "data\n"}))
			}))
			defer srv.Close()

			flags := map[string]any{"output_file": filepath.Join(t.TempDir(), "out.yaml")}
			for k, v := range tc.flags {
				flags[k] = v
			}
			ctx := newAgentCtx(flags, srv.URL)
			ctx.Id = "typed-by-user"
			ctx.Resolver = tc.resolver

			err := executeGitopsAgentCreate(ctx)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if len(requests) != tc.wantInstalls {
				t.Fatalf("install made %d requests %v, want %d", len(requests), requests, tc.wantInstalls)
			}
			if tc.wantInstalls == 0 {
				return
			}
			if !strings.HasPrefix(requests[0], "GET /gitops/api/v1/agents/new-agent?") || !strings.Contains(requests[0], "drIdentifier=dr-1") {
				t.Errorf("agent lookup = %q, want the new agent on its DR node", requests[0])
			}
			if !strings.Contains(requests[1], "/agents/new-agent/") ||
				!strings.Contains(bodies[1], `"agentIdentifier":"new-agent"`) || !strings.Contains(bodies[1], `"disasterRecoveryIdentifier":"dr-1"`) {
				t.Errorf("install request = %q %s, want the new agent and its DR node", requests[1], bodies[1])
			}
			if _, leaked := ctx.FlagValues["file"]; leaked {
				t.Error("the create -f body must not be passed on as install settings")
			}
			if _, err := os.Stat(flags["output_file"].(string)); err != nil {
				t.Errorf("install file was not written: %v", err)
			}
		})
	}
}
