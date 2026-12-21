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

func TestFetchVibeDeploymentsFallback(t *testing.T) {
	version := map[string]any{"id": "version", "deploymentId": "deployment", "versionTag": "v1", "status": "SUCCEEDED", "live": true, "preview": false}
	tests := []struct {
		name          string
		realStatus    int
		wantPaths     []string
		wantErr       string
		wantNotice    bool
		wantItemCount int
	}{
		{name: "405 falls back", realStatus: http.StatusMethodNotAllowed, wantPaths: []string{"/deployments", "/vibe-mode/v2/vibe-spaces/space/apps/app/versions"}, wantNotice: true, wantItemCount: 1},
		{name: "200 uses real list", realStatus: http.StatusOK, wantPaths: []string{"/deployments"}, wantItemCount: 1},
		{name: "404 not masked", realStatus: http.StatusNotFound, wantPaths: []string{"/deployments"}, wantErr: "not_found: not_found message"},
		{name: "500 not masked", realStatus: http.StatusInternalServerError, wantPaths: []string{"/deployments"}, wantErr: "internal_error: internal_error message"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var paths []string
			fetch := func(_ *cmdctx.Ctx, ep *spec.EndpointSpec, start, _ int, _ any) (*cmdctx.PageResult, error) {
				paths = append(paths, ep.Path)
				if ep.Path == "/deployments" {
					if tt.realStatus != http.StatusOK {
						return nil, vibeDeploymentAPIError(tt.realStatus, map[int]string{http.StatusMethodNotAllowed: "method_not_allowed", http.StatusNotFound: "not_found", http.StatusInternalServerError: "internal_error"}[tt.realStatus])
					}
					return &cmdctx.PageResult{Items: []any{map[string]any{"id": "real"}}, StartOffset: start, Last: true, HasTotal: true, Total: 1}, nil
				}
				if !strings.HasSuffix(ep.Path, "/versions") {
					return nil, fmt.Errorf("unexpected path %s", ep.Path)
				}
				if _, present := ep.QueryParams["kind"]; present {
					t.Error("fallback sent deployment kind to versions endpoint")
				}
				return &cmdctx.PageResult{Items: []any{version}, StartOffset: start, Last: true, HasTotal: true, Total: 1}, nil
			}
			ctx := vibeDeploymentFetchTestContext("")
			var notice bytes.Buffer
			page, err := fetchVibeDeployments(ctx, vibeDeploymentTestEndpoint(), 0, 20, nil, fetch, &notice)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
			} else {
				if err != nil || len(page.Items) != tt.wantItemCount {
					t.Fatalf("page=%v err=%v", page, err)
				}
				if tt.realStatus == http.StatusMethodNotAllowed {
					row := page.Items[0].(map[string]any)
					if row["versionStatus"] != "SUCCEEDED" || row["live"] != true || row["preview"] != false {
						t.Fatalf("fallback version fields = %v", row)
					}
				}
			}
			if fmt.Sprint(paths) != fmt.Sprint(tt.wantPaths) {
				t.Errorf("paths = %v, want %v", paths, tt.wantPaths)
			}
			if got := notice.Len() > 0; got != tt.wantNotice {
				t.Errorf("notice present = %v, want %v: %s", got, tt.wantNotice, notice.String())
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
	page, err := fetchVibeDeployments(vibeDeploymentFetchTestContext(""), vibeDeploymentTestEndpoint(), 0, 20, nil, fetch, &bytes.Buffer{})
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

func TestFetchVibeDeploymentsFallbackNoticeAlways(t *testing.T) {
	ctx := vibeDeploymentFetchTestContext("")
	ctx.FormatFlags.Format = "json"
	fetch := func(_ *cmdctx.Ctx, ep *spec.EndpointSpec, start, _ int, _ any) (*cmdctx.PageResult, error) {
		if ep.Path == "/deployments" {
			return nil, vibeDeploymentAPIError(http.StatusMethodNotAllowed, "method_not_allowed")
		}
		return &cmdctx.PageResult{Items: []any{
			map[string]any{"id": "version", "deploymentId": "deployment", "status": "SUCCEEDED", "live": true, "preview": false},
		}, StartOffset: start, Last: true, HasTotal: true, Total: 1}, nil
	}
	for invocation := 1; invocation <= 2; invocation++ {
		var notice bytes.Buffer
		page, err := fetchVibeDeployments(ctx, vibeDeploymentTestEndpoint(), 0, 20, nil, fetch, &notice)
		if err != nil {
			t.Fatalf("invocation %d: %v", invocation, err)
		}
		if got := strings.Count(notice.String(), "Deployments list is unavailable (HTTP 405)"); got != 1 {
			t.Fatalf("invocation %d notice count = %d, output = %q", invocation, got, notice.String())
		}
		var stdout bytes.Buffer
		if err := json.NewEncoder(&stdout).Encode(page.Items); err != nil {
			t.Fatalf("encode JSON items: %v", err)
		}
		if !json.Valid(stdout.Bytes()) || strings.Contains(stdout.String(), "Deployments list is unavailable") {
			t.Fatalf("invocation %d JSON stdout = %q", invocation, stdout.String())
		}
	}
}

func TestFetchVibeDeploymentsFallbackFiltersKind(t *testing.T) {
	tests := []struct {
		name  string
		kinds []string
		want  []string
	}{
		{name: "lowercase", kinds: []string{"new_version"}, want: []string{"new"}},
		{name: "comma separated", kinds: []string{"new_version, deploy_version"}, want: []string{"new", "chosen"}},
		{name: "repeated and trimmed", kinds: []string{" NEW_VERSION ", "DEPLOY_VERSION"}, want: []string{"new", "chosen"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fetch := func(_ *cmdctx.Ctx, ep *spec.EndpointSpec, start, _ int, _ any) (*cmdctx.PageResult, error) {
				if ep.Path == "/deployments" {
					return nil, vibeDeploymentAPIError(http.StatusMethodNotAllowed, "method_not_allowed")
				}
				return &cmdctx.PageResult{Items: []any{
					map[string]any{"id": "v1", "deploymentId": "new", "versionTag": "v2"},
					map[string]any{"id": "v0", "deploymentId": "chosen", "onboardingId": "onboarding", "versionTag": "v1"},
					map[string]any{"id": "initial", "onboardingId": "first", "versionTag": "v0"},
				}, StartOffset: start, Last: true, HasTotal: true, Total: 3}, nil
			}
			ctx := vibeDeploymentFetchTestContext(tt.kinds)
			page, err := fetchVibeDeployments(ctx, vibeDeploymentTestEndpoint(), 0, 20, nil, fetch, &bytes.Buffer{})
			if err != nil || len(page.Items) != len(tt.want) || page.Total != int64(len(tt.want)) {
				t.Fatalf("page=%v err=%v", page, err)
			}
			for i, want := range tt.want {
				if got := page.Items[i].(map[string]any)["id"]; got != want {
					t.Errorf("row %d id = %v, want %s", i, got, want)
				}
			}
		})
	}
}

func TestFetchVibeDeploymentsFallbackOrderingAndPaging(t *testing.T) {
	versions := []any{
		map[string]any{"id": "v4", "deploymentId": "d4"},
		map[string]any{"id": "v3", "deploymentId": "d3"},
		map[string]any{"id": "v2", "deploymentId": "d2"},
		map[string]any{"id": "v1", "deploymentId": "d1"},
		map[string]any{"id": "v0", "deploymentId": "d0"},
	}
	tests := []struct {
		name       string
		order      string
		wantIDs    []string
		wantStarts []int
	}{
		{name: "newest first by default", wantIDs: []string{"d3", "d2"}, wantStarts: []int{1}},
		{name: "ascending reverses before paging", order: "asc", wantIDs: []string{"d1", "d2"}, wantStarts: []int{0, 2, 4}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var starts []int
			fetch := func(_ *cmdctx.Ctx, ep *spec.EndpointSpec, start, _ int, _ any) (*cmdctx.PageResult, error) {
				if ep.Path == "/deployments" {
					return nil, vibeDeploymentAPIError(http.StatusMethodNotAllowed, "method_not_allowed")
				}
				for _, key := range []string{"kind", "sortBy", "order"} {
					if _, present := ep.QueryParams[key]; present {
						t.Errorf("fallback sent %s to versions endpoint", key)
					}
				}
				starts = append(starts, start)
				end := min(start+2, len(versions))
				return &cmdctx.PageResult{
					Items: versions[start:end], StartOffset: start, Last: end == len(versions), HasTotal: true, Total: int64(len(versions)),
				}, nil
			}
			ctx := vibeDeploymentFetchTestContext([]string(nil))
			ctx.FlagValues["order"] = tt.order
			page, err := fetchVibeDeployments(ctx, vibeDeploymentTestEndpoint(), 1, 2, nil, fetch, &bytes.Buffer{})
			if err != nil || len(page.Items) != len(tt.wantIDs) || page.StartOffset != 1 || page.Total != 5 {
				t.Fatalf("page=%v err=%v", page, err)
			}
			for i, want := range tt.wantIDs {
				if got := page.Items[i].(map[string]any)["id"]; got != want {
					t.Errorf("row %d id = %v, want %s", i, got, want)
				}
			}
			if fmt.Sprint(starts) != fmt.Sprint(tt.wantStarts) {
				t.Errorf("fallback starts = %v, want %v", starts, tt.wantStarts)
			}
		})
	}
}

func TestVibeVersionDeploymentRow(t *testing.T) {
	row := vibeVersionDeploymentRow("app", map[string]any{
		"id": "version", "deploymentId": "deployment", "onboardingId": "onboarding",
		"versionTag": "v2", "versionNumber": 2, "live": true, "preview": true, "status": "SUCCEEDED",
		"createdBy": "version-author", "deploymentAuthor": "deployment-author",
	})
	checks := map[string]any{
		"id": "deployment", "deploymentId": "deployment", "onboardingId": "onboarding", "versionTag": "v2",
		"live": true, "preview": true, "kind": "DEPLOY_VERSION", "status": "", "versionStatus": "SUCCEEDED", "createdBy": "deployment-author",
	}
	for key, want := range checks {
		if got := row[key]; got != want {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
	onboarding := vibeVersionDeploymentRow("app", map[string]any{"id": "version", "onboardingId": "first", "versionTag": "v1", "createdBy": "onboarding-author"})
	if onboarding["id"] != "first" || onboarding["kind"] != "ONBOARDING" || onboarding["deploymentId"] != "" || onboarding["createdBy"] != "onboarding-author" {
		t.Fatalf("onboarding-only row = %v", onboarding)
	}
	missingAuthor := vibeVersionDeploymentRow("app", map[string]any{"id": "version", "deploymentId": "deployment", "createdBy": "version-author"})
	if missingAuthor["createdBy"] != "" {
		t.Fatalf("deployment used version author: %v", missingAuthor)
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
