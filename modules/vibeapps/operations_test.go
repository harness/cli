// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/spec"
)

func vibeDeploymentFetchTestContext(kind any) *cmdctx.Ctx {
	return &cmdctx.Ctx{ParentId: "app", FlagValues: map[string]any{"space": "space", "kind": kind}}
}

func vibeDeploymentTestEndpoint() *spec.EndpointSpec {
	return &spec.EndpointSpec{
		Path: "/deployments", QueryParams: map[string]string{"kind": "kind"},
	}
}

func vibeDeploymentAPIError(status int, code string) error {
	return &client.APIError{Status: status, Msg: code, Body: []byte(fmt.Sprintf(`{"status":%d,"code":%q,"message":%q}`, status, code, code+" message"))}
}

func TestFetchVibeDeployments(t *testing.T) {
	tests := []struct {
		name          string
		realStatus    int
		wantErr       string
		wantItemCount int
	}{
		{name: "200 uses real list", realStatus: http.StatusOK, wantItemCount: 1},
		{name: "405 not masked", realStatus: http.StatusMethodNotAllowed, wantErr: "method_not_allowed: method_not_allowed message"},
		{name: "404 not masked", realStatus: http.StatusNotFound, wantErr: "not_found: not_found message"},
		{name: "500 not masked", realStatus: http.StatusInternalServerError, wantErr: "internal_error: internal_error message"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var paths []string
			fetch := func(_ *cmdctx.Ctx, ep *spec.EndpointSpec, start, _ int, _ any) (*cmdctx.PageResult, error) {
				paths = append(paths, ep.Path)
				if tt.realStatus != http.StatusOK {
					return nil, vibeDeploymentAPIError(tt.realStatus, map[int]string{http.StatusMethodNotAllowed: "method_not_allowed", http.StatusNotFound: "not_found", http.StatusInternalServerError: "internal_error"}[tt.realStatus])
				}
				return &cmdctx.PageResult{Items: []any{map[string]any{"id": "real"}}, StartOffset: start, Last: true, HasTotal: true, Total: 1}, nil
			}
			page, err := fetchVibeDeployments(vibeDeploymentFetchTestContext(""), vibeDeploymentTestEndpoint(), 0, 20, nil, fetch)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
			} else if err != nil || len(page.Items) != tt.wantItemCount {
				t.Fatalf("page=%v err=%v", page, err)
			}
			if fmt.Sprint(paths) != fmt.Sprint([]string{"/deployments"}) {
				t.Errorf("paths = %v, want only /deployments", paths)
			}
		})
	}
}

func TestFetchVibeDeploymentsEnrichesRealRows(t *testing.T) {
	var paths []string
	fetch := func(_ *cmdctx.Ctx, ep *spec.EndpointSpec, start, _ int, _ any) (*cmdctx.PageResult, error) {
		paths = append(paths, ep.Path)
		if ep.Path == "/deployments" {
			return &cmdctx.PageResult{Items: []any{
				map[string]any{"id": "deployment", "workloadVersionId": "version", "status": "SUCCESS"},
				map[string]any{"id": "older", "workloadVersionId": "missing", "status": "FAILED"},
			}, StartOffset: start, Last: true, HasTotal: true, Total: 2}, nil
		}
		return &cmdctx.PageResult{Items: []any{
			map[string]any{"id": "version", "status": "SUCCEEDED", "live": true, "preview": false},
		}, StartOffset: start, Last: true, HasTotal: true, Total: 1}, nil
	}
	page, err := fetchVibeDeployments(vibeDeploymentFetchTestContext(""), vibeDeploymentTestEndpoint(), 0, 20, nil, fetch)
	if err != nil {
		t.Fatalf("fetch real deployments: %v", err)
	}
	row := page.Items[0].(map[string]any)
	if row["status"] != "SUCCESS" || row["versionStatus"] != "SUCCEEDED" || row["live"] != true || row["preview"] != false {
		t.Fatalf("enriched deployment = %v", row)
	}
	missing := page.Items[1].(map[string]any)
	for _, key := range []string{"versionStatus", "live", "preview"} {
		if _, present := missing[key]; present {
			t.Errorf("missing version invented %s: %v", key, missing[key])
		}
	}
	if len(paths) != 2 || paths[0] != "/deployments" || !strings.HasSuffix(paths[1], "/versions") {
		t.Fatalf("request paths = %v", paths)
	}
}

func TestDecideVibeRunRejectsInvalidGate(t *testing.T) {
	ctx := &cmdctx.Ctx{
		Id: "app/run", Ids: map[string]string{"app": "app", "deployment": "run"},
		FlagValues: map[string]any{"space": "space", "gate": "other"},
	}
	if err := decideVibeRun(ctx, vibeRunDeployment, "APPROVED"); err == nil || !strings.Contains(err.Error(), "use publish or security") {
		t.Fatalf("error = %v", err)
	}
}

func TestDecideVibeRunJSON(t *testing.T) {
	tests := []struct {
		name       string
		owner      vibeRunOwner
		decision   string
		gate       string
		wantStatus string
		wantError  bool
	}{
		{name: "onboarding approve publish", owner: vibeRunOnboarding, decision: "APPROVED", gate: "publish", wantStatus: "SUCCESS"},
		{name: "onboarding reject security", owner: vibeRunOnboarding, decision: "REJECTED", gate: "security", wantStatus: "FAILED", wantError: true},
		{name: "deployment approve security", owner: vibeRunDeployment, decision: "APPROVED", gate: "security", wantStatus: "SUCCESS"},
		{name: "deployment reject publish", owner: vibeRunDeployment, decision: "REJECTED", gate: "publish", wantStatus: "FAILED", wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := vibeRunPath("space", "app", tt.owner, "run")
			decisionPath := base + "/approvals"
			if tt.gate == "security" {
				decisionPath = base + "/security-approvals"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case decisionPath:
					if r.Method != http.MethodPost {
						t.Errorf("decision method = %s", r.Method)
					}
					var body map[string]string
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Errorf("decode decision: %v", err)
					}
					if body["decision"] != tt.decision {
						t.Errorf("decision body = %v", body)
					}
					if err := json.NewEncoder(w).Encode(map[string]any{"status": "WAITING"}); err != nil {
						t.Errorf("encode decision: %v", err)
					}
				case base + "/status":
					status := map[string]any{
						"status": tt.wantStatus,
						"stages": []any{map[string]any{"key": "PUBLISH", "label": "Publish", "status": tt.wantStatus, "steps": []any{}}},
					}
					if tt.wantStatus == "SUCCESS" {
						status["productionUrl"] = "https://production.example.test"
					} else {
						status["failure"] = map[string]any{"shortSummary": "gate rejected"}
					}
					if err := json.NewEncoder(w).Encode(status); err != nil {
						t.Errorf("encode status: %v", err)
					}
				default:
					http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)

			ctx := spaceTestContext(server.URL, "", "")
			ctx.Id = "app/run"
			ctx.Ids = map[string]string{"app": "app", string(tt.owner): "run"}
			ctx.FlagValues = map[string]any{"space": "space", "gate": tt.gate}
			ctx.FormatFlags.Format = "json"
			var out bytes.Buffer
			err := decideVibeRunWithWriters(ctx, tt.owner, tt.decision, &out, &bytes.Buffer{})
			if (err != nil) != tt.wantError {
				t.Fatalf("decision error = %v, wantError = %v; output = %s", err, tt.wantError, out.String())
			}
			var document map[string]any
			if err := json.Unmarshal(out.Bytes(), &document); err != nil {
				t.Fatalf("decision output is not one JSON document: %v\n%s", err, out.String())
			}
			if document["decision"] != tt.decision || document["gate"] != tt.gate || document["owner"] != string(tt.owner) ||
				document["appId"] != "app" || document["runId"] != "run" || document["status"] != tt.wantStatus {
				t.Fatalf("decision result = %v", document)
			}
			if stages, _ := document["stages"].([]any); len(stages) != 1 {
				t.Fatalf("decision stages = %v", document["stages"])
			}
			if tt.wantError {
				failure, _ := document["failure"].(map[string]any)
				if failure["shortSummary"] != "gate rejected" {
					t.Fatalf("decision failure = %v", document)
				}
			} else if document["productionUrl"] != "https://production.example.test" {
				t.Fatalf("decision production URL = %v", document)
			}

			if tt.name == "onboarding approve publish" {
				ctx.FormatFlags.Format = ""
				out.Reset()
				if err := decideVibeRunWithWriters(ctx, tt.owner, tt.decision, &out, &bytes.Buffer{}); err != nil {
					t.Fatalf("default text decision: %v", err)
				}
				for _, want := range []string{"APPROVED recorded for onboarding run at the publish gate.", "PUBLISH: SUCCESS", "Production URL: https://production.example.test"} {
					if !strings.Contains(out.String(), want) {
						t.Errorf("default text missing %q: %s", want, out.String())
					}
				}
			}
		})
	}
}
