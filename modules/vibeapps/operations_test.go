// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/extractutil"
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

func TestRetryVibeTransientConflict(t *testing.T) {
	original := vibeConflictRetry
	defer func() { vibeConflictRetry = original }()
	vibeConflictRetry.interval = time.Millisecond
	vibeConflictRetry.attempts = 4
	vibeConflictRetry.sleep = func(context.Context, time.Duration) bool { return true }

	t.Run("generic conflict succeeds within the bound", func(t *testing.T) {
		calls := 0
		raw, err := retryVibeTransientConflict(context.Background(), &bytes.Buffer{}, func() (any, error) {
			calls++
			if calls < 3 {
				return nil, &ApiError{Status: http.StatusConflict, Code: "conflict", Message: "settling"}
			}
			return map[string]any{"id": "deployment"}, nil
		}, nil)
		if err != nil || calls != 3 || raw == nil {
			t.Fatalf("raw=%v calls=%d err=%v", raw, calls, err)
		}
	})

	t.Run("generic conflict stops at the bound", func(t *testing.T) {
		calls := 0
		_, err := retryVibeTransientConflict(context.Background(), &bytes.Buffer{}, func() (any, error) {
			calls++
			return nil, &ApiError{Status: http.StatusConflict, Code: "conflict", Message: "settling"}
		}, nil)
		if !isVibeErrorCode(err, "conflict") || calls != vibeConflictRetry.attempts {
			t.Fatalf("calls=%d err=%v", calls, err)
		}
	})

	t.Run("specific conflict is not retried", func(t *testing.T) {
		calls := 0
		_, err := retryVibeTransientConflict(context.Background(), &bytes.Buffer{}, func() (any, error) {
			calls++
			return nil, &ApiError{Status: http.StatusConflict, Code: "app_workflow_in_progress", Message: "busy"}
		}, nil)
		if !isVibeErrorCode(err, "app_workflow_in_progress") || calls != 1 {
			t.Fatalf("calls=%d err=%v", calls, err)
		}
	})

	t.Run("non-409 conflict code is not retried", func(t *testing.T) {
		calls := 0
		_, err := retryVibeTransientConflict(context.Background(), &bytes.Buffer{}, func() (any, error) {
			calls++
			return nil, &ApiError{Status: http.StatusInternalServerError, Code: "conflict", Message: "unexpected"}
		}, nil)
		if !isVibeErrorCode(err, "conflict") || calls != 1 {
			t.Fatalf("calls=%d err=%v", calls, err)
		}
	})
}

func TestFollowVibeWorkflow(t *testing.T) {
	tests := []struct {
		name       string
		statuses   []vibeWorkflowStatus
		wantErr    string
		wantOutput string
	}{
		{
			name: "running then success", statuses: []vibeWorkflowStatus{{Status: "RUNNING"}, {Status: "SUCCESS"}},
			wantOutput: "Workflow run succeeded.",
		},
		{
			name: "failed stage explains failure", statuses: []vibeWorkflowStatus{{
				Status: "FAILED", Stages: []vibeWorkflowStage{{Key: "change_domain", State: "FAILED"}},
			}},
			wantErr: "change_domain", wantOutput: "change_domain: FAILED",
		},
		{name: "unknown status", statuses: []vibeWorkflowStatus{{Status: "CANCELED"}}, wantErr: `unknown workflow run status "CANCELED"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &cmdctx.Ctx{Context: context.Background(), FlagValues: map[string]any{"space": "space"}}
			calls := 0
			var out bytes.Buffer
			err := followVibeWorkflow(ctx, "app", "run", followVibeWorkflowOptions{
				Out: &out, ErrOut: &out,
				statusFn: func(context.Context) (*vibeWorkflowStatus, error) {
					status := tt.statuses[min(calls, len(tt.statuses)-1)]
					calls++
					return &status, nil
				},
				sleepFn: func(context.Context, time.Duration) bool { return true },
			})
			if tt.wantErr == "" && err != nil {
				t.Fatalf("error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
			if !strings.Contains(out.String(), tt.wantOutput) {
				t.Fatalf("output = %q, want %q", out.String(), tt.wantOutput)
			}
		})
	}

	t.Run("cancel prints how to check", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		commandCtx := &cmdctx.Ctx{Context: ctx, FlagValues: map[string]any{"space": "space"}}
		var out bytes.Buffer
		err := followVibeWorkflow(commandCtx, "app", "run", followVibeWorkflowOptions{
			Out: &out, ErrOut: &out,
			statusFn: func(context.Context) (*vibeWorkflowStatus, error) {
				cancel()
				return &vibeWorkflowStatus{Status: "RUNNING"}, nil
			},
		})
		if err != nil || !strings.Contains(out.String(), "GET /vibe-mode/v2/vibe-spaces/space/workflow/run/status") {
			t.Fatalf("output=%q err=%v", out.String(), err)
		}
	})

	t.Run("running status is bounded", func(t *testing.T) {
		ctx := &cmdctx.Ctx{Context: context.Background(), FlagValues: map[string]any{"space": "space"}}
		err := followVibeWorkflow(ctx, "app", "run", followVibeWorkflowOptions{
			Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}, MaxPolls: 2,
			statusFn: func(context.Context) (*vibeWorkflowStatus, error) { return &vibeWorkflowStatus{Status: "RUNNING"}, nil },
			sleepFn:  func(context.Context, time.Duration) bool { return true },
		})
		if err == nil || !strings.Contains(err.Error(), "after 2 status checks") {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestPrintUpdatedVibeappSubdomainURLs(t *testing.T) {
	ctx := &cmdctx.Ctx{Context: context.Background(), FlagValues: map[string]any{"space": "space"}}
	calls := 0
	var out bytes.Buffer
	err := printUpdatedVibeappSubdomainURLs(ctx, "app", "new-label", &out, 3,
		func(context.Context, time.Duration) bool { return true }, func() (*vibeappDetail, error) {
			calls++
			if calls == 1 {
				return &vibeappDetail{ProductionURL: "https://old-label.example.invalid"}, nil
			}
			return &vibeappDetail{
				PreviewURL: "https://new-label-preview-slug.example.invalid", ProductionURL: "https://new-label-slug.example.invalid",
			}, nil
		})
	if err != nil || calls != 2 || !strings.Contains(out.String(), "https://new-label-slug.example.invalid") {
		t.Fatalf("calls=%d output=%q err=%v", calls, out.String(), err)
	}

	out.Reset()
	err = printUpdatedVibeappSubdomainURLs(ctx, "app", "new-label", &out, 1, nil,
		func() (*vibeappDetail, error) {
			return &vibeappDetail{ProductionURL: "https://new-label-slug.example.invalid"}, nil
		})
	if err != nil || strings.Contains(out.String(), "Preview URL:") || !strings.Contains(out.String(), "Production URL:") {
		t.Fatalf("output with no preview URL = %q, err = %v", out.String(), err)
	}
	assertCleanVibeText(t, out.String())

	err = printUpdatedVibeappSubdomainURLs(ctx, "app", "new-label", &bytes.Buffer{}, 1, nil,
		func() (*vibeappDetail, error) {
			return &vibeappDetail{ProductionURL: "https://old-label.example.invalid"}, nil
		})
	if err == nil || !strings.Contains(err.Error(), "have not updated yet") {
		t.Fatalf("stale URL error = %v", err)
	}
}

func TestFormatUpdatedVibeAppDetail(t *testing.T) {
	item := map[string]any{"id": "app", "name": "Renamed", "description": "", "size": "", "source": map[string]any{"branch": "main"}}
	var out bytes.Buffer
	if err := formatUpdatedVibeAppDetail(&out, extractutil.MakeDataAccessor(nil, item)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Updated Vibe App app") || !strings.Contains(out.String(), "Source Branch:") {
		t.Fatalf("updated app output is incomplete:\n%s", out.String())
	}
	for _, absent := range []string{"Description:", "Size:"} {
		if strings.Contains(out.String(), absent) {
			t.Errorf("updated app output contains empty field %q:\n%s", absent, out.String())
		}
	}
	assertCleanVibeText(t, out.String())
}

func TestNormalizeVibeAppSize(t *testing.T) {
	for _, size := range []string{"SMALL", "MEDIUM", "LARGE", "XLARGE"} {
		if got, err := normalizeVibeAppSize(strings.ToLower(size)); err != nil || got != size {
			t.Errorf("normalize(%q) = %q, %v", size, got, err)
		}
	}
	for _, size := range []string{"", "HUGE", "smallish"} {
		if _, err := normalizeVibeAppSize(size); err == nil || !strings.Contains(err.Error(), "use SMALL, MEDIUM, LARGE, or XLARGE") {
			t.Errorf("normalize(%q) error = %v", size, err)
		}
	}
}

func TestVibeVersionDeployIDsAndError(t *testing.T) {
	ctx := &cmdctx.Ctx{Ids: map[string]string{"app": "app", "version": "workload-version"}}
	appID, versionID, err := vibeVersionDeployIDs(ctx)
	if err != nil || appID != "app" || versionID != "workload-version" {
		t.Fatalf("app=%q version=%q err=%v", appID, versionID, err)
	}
	ctx = &cmdctx.Ctx{Id: "other-app/other-version"}
	appID, versionID, err = vibeVersionDeployIDs(ctx)
	if err != nil || appID != "other-app" || versionID != "other-version" {
		t.Fatalf("fallback app=%q version=%q err=%v", appID, versionID, err)
	}

	err = decodeVibeError(vibeDeploymentAPIError(http.StatusConflict, "version_not_deployable"))
	if !isVibeErrorCode(err, "version_not_deployable") || !strings.Contains(err.Error(), "finished building") || !strings.Contains(err.Error(), "list vibeapp_version") {
		t.Fatalf("unbuilt version error = %v", err)
	}
}

func TestDeployVibeappVersionRetriesFinishedPreviousRun(t *testing.T) {
	saved := vibeConflictRetry
	t.Cleanup(func() { vibeConflictRetry = saved })
	vibeConflictRetry.attempts = 3
	vibeConflictRetry.sleep = func(context.Context, time.Duration) bool { return true }

	base := spacePath("space") + "/apps/app"
	deploys, statusChecks := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == base+"/deployments":
			deploys++
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["workloadVersionId"] != "version" {
				t.Errorf("deployment body=%v err=%v", body, err)
			}
			if deploys == 1 {
				writeDeployTestError(t, w, http.StatusConflict, "deploy_in_progress", "previous run is settling")
				return
			}
			writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "new-deployment"})
		case r.Method == http.MethodGet && r.URL.Path == base+"/versions":
			writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"content": []any{map[string]any{"deploymentId": "previous-deployment"}}})
		case r.Method == http.MethodGet && r.URL.Path == base+"/deployments/previous-deployment/status":
			statusChecks++
			writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"status": "SUCCESS"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			writeDeployTestError(t, w, http.StatusNotFound, "not_found", "unexpected")
		}
	}))
	t.Cleanup(server.Close)
	ctx := deployTestContext(server.URL)
	ctx.Id = "app/version"
	ctx.Ids = map[string]string{"app": "app", "version": "version"}
	if err := deployVibeappVersion(ctx); err != nil {
		t.Fatalf("deploy version: %v", err)
	}
	if deploys != 2 || statusChecks != 1 {
		t.Fatalf("deploys=%d status checks=%d, want 2 and 1", deploys, statusChecks)
	}
}

func TestVibeRedeployRun(t *testing.T) {
	owner, runID, started, err := vibeRedeployRun(map[string]any{"started": true, "deploymentId": "new-deployment"})
	if err != nil || owner != vibeRunDeployment || runID != "new-deployment" || !started {
		t.Fatalf("started owner=%q run=%q started=%v err=%v", owner, runID, started, err)
	}
	owner, runID, started, err = vibeRedeployRun(map[string]any{
		"started": false, "version": map[string]any{"onboardingId": "existing-onboarding"},
	})
	if err != nil || owner != vibeRunOnboarding || runID != "existing-onboarding" || started {
		t.Fatalf("existing owner=%q run=%q started=%v err=%v", owner, runID, started, err)
	}
	if _, _, _, err := vibeRedeployRun(map[string]any{"started": false}); err == nil {
		t.Fatal("missing existing run id was accepted")
	}
}

func TestRollbackVibeappRetriesStaleNoRollbackTarget(t *testing.T) {
	original := vibeConflictRetry
	defer func() { vibeConflictRetry = original }()
	vibeConflictRetry.attempts = 3
	vibeConflictRetry.sleep = func(context.Context, time.Duration) bool { return true }

	for _, tt := range []struct {
		name          string
		versions      []map[string]any
		wantRollbacks int
		wantErr       string
	}{
		{
			name:          "earlier successful version exists",
			versions:      []map[string]any{{"status": "SUCCEEDED", "live": true}, {"status": "SUCCEEDED", "live": false}},
			wantRollbacks: 2,
		},
		{
			name:          "only the live version succeeded",
			versions:      []map[string]any{{"status": "SUCCEEDED", "live": true}, {"status": "FAILED", "live": false}},
			wantRollbacks: 1, wantErr: "no_rollback_target",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rollbacks := 0
			base := spacePath("space") + "/apps/app"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == base+"/deployments/rollback":
					rollbacks++
					if rollbacks == 1 {
						writeDeployTestError(t, w, http.StatusConflict, "no_rollback_target", "There is no earlier successful version to roll back to.")
						return
					}
					writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "rollback-deployment"})
				case r.Method == http.MethodGet && r.URL.Path == base+"/versions":
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"content": tt.versions})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			ctx := spaceTestContext(server.URL, "org", "project")
			ctx.Id = "app"
			ctx.FlagValues = map[string]any{"space": "space", "no-follow": true}
			err := rollbackVibeapp(ctx)
			if rollbacks != tt.wantRollbacks {
				t.Fatalf("rollback calls = %d, want %d", rollbacks, tt.wantRollbacks)
			}
			if tt.wantErr == "" && err != nil {
				t.Fatalf("rollback: %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func decodePullTestApp(t *testing.T, response string) *vibeappDetail {
	t.Helper()
	var app vibeappDetail
	if err := json.Unmarshal([]byte(response), &app); err != nil {
		t.Fatalf("decode AppDetailResponse: %v", err)
	}
	return &app
}

func pullTestContext(dest, apiURL string) *cmdctx.Ctx {
	ctx := spaceTestContext(apiURL, "org", "project")
	ctx.Id = "app"
	ctx.Args = []string{dest}
	ctx.FlagValues = map[string]any{"space": "space"}
	return ctx
}

func TestSubdomainErrorHint(t *testing.T) {
	err := decodeVibeError(&client.APIError{Status: http.StatusBadRequest, URL: "https://api.example.test/apps/app/subdomain",
		Body: []byte(`{"code":"invalid_request","message":"The request is invalid.","requestId":"req"}`)})
	if err == nil || !strings.Contains(err.Error(), "lowercase DNS label") || !strings.Contains(err.Error(), "26 characters") {
		t.Fatalf("subdomain error = %v, want DNS-label hint", err)
	}
}

func TestPullVibeappSuccessMessage(t *testing.T) {
	const repositoryURL = "https://git.example.test/repository.git"
	app := decodePullTestApp(t, fmt.Sprintf(`{"id":"app","repositoryUrl":null,"source":{"id":"source","repositoryUrl":%q,"origin":"git"}}`, repositoryURL))
	dest := filepath.Join(t.TempDir(), "clone")
	var out bytes.Buffer
	err := pullVibeapp(pullTestContext(dest, "https://api.example.test"), pullVibeappOptions{
		out:      &out,
		fetchApp: func(*cmdctx.Ctx, string) (*vibeappDetail, error) { return app, nil },
		clone:    func(_ *cmdctx.Ctx, _, _ string, _ []string) error { return os.MkdirAll(dest, 0o755) },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Cloned " + repositoryURL + " into " + dest, "Wrote " + vibeappLinkFile, "execute vibeapp:deploy"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("pull output %q missing %q", out.String(), want)
		}
	}
}

func TestPullVibeapp(t *testing.T) {
	t.Run("empty repository URLs", func(t *testing.T) {
		app := decodePullTestApp(t, `{"id":"app","source":{"id":"source","origin":"zip"}}`)
		_, err := validateVibeappForPull(app, "app")
		if err == nil || !strings.Contains(err.Error(), "repositoryUrl or source.repositoryUrl") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("Harness Code page resolves repository scope", func(t *testing.T) {
		repo, org, project, ok, err := parseHarnessCodePage("https://api.example.test/ng/account/account/all/code/orgs/org/projects/project/repos/repo")
		if err != nil || !ok || repo != "repo" || org != "org" || project != "project" {
			t.Fatalf("repo=%q org=%q project=%q ok=%v err=%v", repo, org, project, ok, err)
		}
		if _, _, _, ok, err := parseHarnessCodePage("https://git.example.test/repo.git"); err != nil || ok {
			t.Fatalf("direct git URL ok=%v err=%v", ok, err)
		}
	})

	for _, tt := range []struct {
		name        string
		appResponse string
		gitHost     string
		wantCreds   bool
		wantRepo    string
	}{
		{
			name: "Harness Code mirror is preferred over a public source",
			appResponse: `{"id":"app","repositoryUrl":"%s/ng/account/account/all/code/orgs/org/projects/project/repos/mirror",` +
				`"source":{"id":"source","repositoryUrl":"https://git.example.test/original.git","origin":"git"}}`,
			wantRepo: "mirror", wantCreds: true,
		},
		{
			name: "imported Harness Code source resolves its UI URL",
			appResponse: `{"id":"app","repositoryUrl":null,"source":{"id":"source",` +
				`"repositoryUrl":"%s/ng/account/account/all/code/orgs/org/projects/project/repos/imported","origin":"harness_code"}}`,
			wantRepo: "imported", wantCreds: true,
		},
		{
			name: "https git host returned by the Code API gets credentials",
			appResponse: `{"id":"app","repositoryUrl":null,"source":{"id":"source",` +
				`"repositoryUrl":"%s/ng/account/account/all/code/orgs/org/projects/project/repos/imported","origin":"harness_code"}}`,
			wantRepo: "imported", gitHost: "https://git.example.test/repository.git", wantCreds: true,
		},
		{
			name: "plain http git host returned by the Code API gets no credentials",
			appResponse: `{"id":"app","repositoryUrl":null,"source":{"id":"source",` +
				`"repositoryUrl":"%s/ng/account/account/all/code/orgs/org/projects/project/repos/imported","origin":"harness_code"}}`,
			wantRepo: "imported", gitHost: "http://git.example.test/repository.git", wantCreds: false,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gitURL := ""
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/code/api/v1/repos/"+tt.wantRepo || r.URL.Query().Get("orgIdentifier") != "org" || r.URL.Query().Get("projectIdentifier") != "project" {
					t.Errorf("unexpected repository request: %s?%s", r.URL.Path, r.URL.RawQuery)
				}
				writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"git_url": gitURL})
			}))
			defer server.Close()
			gitURL = server.URL + "/git/repository.git"
			if tt.gitHost != "" {
				gitURL = tt.gitHost
			}
			app := decodePullTestApp(t, fmt.Sprintf(tt.appResponse, server.URL))
			ctx := pullTestContext(filepath.Join(t.TempDir(), "clone"), server.URL)
			clonedURL, credentialURL := "", "unset"
			err := pullVibeapp(ctx, pullVibeappOptions{
				fetchApp: func(*cmdctx.Ctx, string) (*vibeappDetail, error) { return app, nil },
				clone: func(_ *cmdctx.Ctx, cloneURL, credURL string, args []string) error {
					clonedURL, credentialURL = cloneURL, credURL
					return os.MkdirAll(args[3], 0o755)
				},
			})
			if err != nil || clonedURL != gitURL {
				t.Fatalf("clone URL=%q err=%v", clonedURL, err)
			}
			wantCredentialURL := ""
			if tt.wantCreds {
				wantCredentialURL = gitURL
			}
			if credentialURL != wantCredentialURL {
				t.Fatalf("credential URL=%q, want %q", credentialURL, wantCredentialURL)
			}
		})
	}

	t.Run("default destination uses the resolved git URL", func(t *testing.T) {
		t.Chdir(t.TempDir())
		gitURL := ""
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"git_url": gitURL})
		}))
		defer server.Close()
		gitURL = server.URL + "/git/resolved-name.git"
		app := decodePullTestApp(t, fmt.Sprintf(`{"id":"app","repositoryUrl":%q,"source":{"id":"source","origin":"git"}}`, server.URL+"/ng/account/account/all/code/orgs/org/projects/project/repos/ui-name"))
		ctx := pullTestContext("", server.URL)
		ctx.Args = nil
		var gotArgs []string
		err := pullVibeapp(ctx, pullVibeappOptions{
			fetchApp: func(*cmdctx.Ctx, string) (*vibeappDetail, error) { return app, nil },
			clone: func(_ *cmdctx.Ctx, _, _ string, args []string) error {
				gotArgs = append([]string(nil), args...)
				return os.MkdirAll("resolved-name", 0o755)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		wantArgs := []string{"clone", "--", gitURL, "resolved-name"}
		if strings.Join(gotArgs, "\n") != strings.Join(wantArgs, "\n") {
			t.Fatalf("clone args = %v, want %v", gotArgs, wantArgs)
		}
		link, err := loadVibeappLink("resolved-name")
		if err != nil || link == nil || link.AppID != "app" {
			t.Fatalf("link = %+v, err = %v", link, err)
		}
	})

	t.Run("option-like git URL is rejected", func(t *testing.T) {
		app := decodePullTestApp(t, `{"id":"app","repositoryUrl":null,"source":{"id":"source","repositoryUrl":"--upload-pack=unexpected","origin":"git"}}`)
		cloned := false
		err := pullVibeapp(pullTestContext(filepath.Join(t.TempDir(), "clone"), "https://api.example.test"), pullVibeappOptions{
			fetchApp: func(*cmdctx.Ctx, string) (*vibeappDetail, error) { return app, nil },
			clone: func(*cmdctx.Ctx, string, string, []string) error {
				cloned = true
				return nil
			},
		})
		if err == nil || !strings.Contains(err.Error(), "URLs starting with '-' are not allowed") || cloned {
			t.Fatalf("cloned = %v, err = %v", cloned, err)
		}
	})

	for _, tt := range []struct {
		name, origin string
	}{
		{name: "public Git source", origin: "git"},
		{name: "SCM Git source", origin: "github"},
	} {
		t.Run(tt.name+" clones without Harness credentials", func(t *testing.T) {
			const repositoryURL = "https://git.example.test/repository.git"
			app := decodePullTestApp(t, fmt.Sprintf(`{"id":"app","repositoryUrl":null,"source":{"id":"source","repositoryUrl":%q,"origin":%q}}`, repositoryURL, tt.origin))
			dest := filepath.Join(t.TempDir(), "clone")
			ctx := pullTestContext(dest, "https://api.example.test")
			ctx.Auth.PATToken = ""
			err := pullVibeapp(ctx, pullVibeappOptions{
				fetchApp: func(*cmdctx.Ctx, string) (*vibeappDetail, error) { return app, nil },
				clone: func(_ *cmdctx.Ctx, cloneURL, credURL string, args []string) error {
					if cloneURL != repositoryURL || credURL != "" || len(args) != 4 || args[0] != "clone" || args[1] != "--" || args[2] != repositoryURL || args[3] != dest {
						t.Fatalf("clone URL=%q credential URL=%q args=%v", cloneURL, credURL, args)
					}
					return os.MkdirAll(dest, 0o755)
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			link, err := loadVibeappLink(dest)
			if err != nil || link == nil || link.SpaceID != "space" || link.AppID != "app" || link.SourceID != "source" {
				t.Fatalf("link=%+v err=%v", link, err)
			}
		})
	}

	t.Run("nonempty destination is preserved", func(t *testing.T) {
		app := decodePullTestApp(t, `{"id":"app","repositoryUrl":null,"source":{"id":"source","repositoryUrl":"https://git.example.test/repository.git","origin":"git"}}`)
		dest := t.TempDir()
		keep := filepath.Join(dest, "keep")
		if err := os.WriteFile(keep, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
		cloned := false
		err := pullVibeapp(pullTestContext(dest, "https://api.example.test"), pullVibeappOptions{
			fetchApp: func(*cmdctx.Ctx, string) (*vibeappDetail, error) { return app, nil },
			clone: func(*cmdctx.Ctx, string, string, []string) error {
				cloned = true
				return nil
			},
		})
		data, readErr := os.ReadFile(keep)
		if err == nil || !strings.Contains(err.Error(), "already exists and is not empty") || !strings.Contains(err.Error(), "choose a new or empty directory") || cloned || readErr != nil || string(data) != "data" {
			t.Fatalf("cloned=%v err=%v kept=%q readErr=%v", cloned, err, data, readErr)
		}
	})
}

func TestPullVibeappGitCredentials(t *testing.T) {
	ctx := spaceTestContext("https://api.example.test", "org", "project")
	ctx.Auth.PATToken = ""
	env, err := gitEnvironment(ctx, "")
	if err != nil {
		t.Fatalf("anonymous git environment: %v", err)
	}
	for _, value := range env {
		if strings.HasPrefix(value, "GIT_CONFIG_VALUE_0=Authorization:") {
			t.Fatalf("anonymous git environment contains Harness authorization")
		}
	}

	if _, err := gitEnvironment(ctx, "https://api.example.test/git/repository.git"); err == nil || !strings.Contains(err.Error(), "requires PAT-based auth") {
		t.Fatalf("Harness Code clone without PAT error = %v", err)
	}
	ctx.Auth.Email = "test-user"
	ctx.Auth.PATToken = "placeholder"
	env, err = gitEnvironment(ctx, "https://api.example.test/git/repository.git")
	if err != nil {
		t.Fatal(err)
	}
	values := strings.Join(env, "\n")
	if !strings.Contains(values, "GIT_CONFIG_KEY_0=http.https://api.example.test/.extraheader") || !strings.Contains(values, "GIT_CONFIG_VALUE_0=Authorization: Basic ") {
		t.Fatalf("Harness Code git environment lacks scoped basic auth")
	}
}

func TestPullVibeappFailureCleanup(t *testing.T) {
	for _, preexisting := range []bool{false, true} {
		for _, failure := range []string{"clone", "link"} {
			t.Run(fmt.Sprintf("%s failure preexisting=%t", failure, preexisting), func(t *testing.T) {
				app := decodePullTestApp(t, `{"id":"app","repositoryUrl":null,"source":{"id":"source","repositoryUrl":"https://git.example.test/repository.git","origin":"git"}}`)
				dest := filepath.Join(t.TempDir(), "clone")
				if preexisting {
					if err := os.Mkdir(dest, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				err := pullVibeapp(pullTestContext(dest, "https://api.example.test"), pullVibeappOptions{
					fetchApp: func(*cmdctx.Ctx, string) (*vibeappDetail, error) { return app, nil },
					clone: func(_ *cmdctx.Ctx, _, _ string, _ []string) error {
						if err := os.MkdirAll(dest, 0o755); err != nil {
							return err
						}
						if err := os.WriteFile(filepath.Join(dest, "cloned-file"), []byte("clone"), 0o600); err != nil {
							return err
						}
						if failure == "clone" {
							return fmt.Errorf("clone failed")
						}
						return os.WriteFile(filepath.Join(dest, ".harness"), []byte("blocks link directory"), 0o600)
					},
				})
				if err == nil {
					t.Fatal("pull succeeded, want failure")
				}
				entries, readErr := os.ReadDir(dest)
				if preexisting {
					if readErr != nil || len(entries) != 0 {
						t.Fatalf("pre-existing destination entries=%v readErr=%v", entries, readErr)
					}
				} else if !os.IsNotExist(readErr) {
					t.Fatalf("new destination still exists: entries=%v readErr=%v", entries, readErr)
				}
			})
		}
	}
}

func runVibeDeploymentOperationForTest(ctx *cmdctx.Ctx, operation string, out, errOut *bytes.Buffer) error {
	switch operation {
	case "redeploy", "redeploy-existing":
		return redeployVibeappWithWriters(ctx, out, errOut)
	case "rollback":
		return rollbackVibeappWithWriters(ctx, out, errOut)
	case "version-deploy":
		return deployVibeappVersionWithWriters(ctx, out, errOut)
	default:
		panic("unknown test operation " + operation)
	}
}

func TestVibeDeploymentOperationsJSON(t *testing.T) {
	for _, operation := range []string{"redeploy", "redeploy-existing", "rollback", "version-deploy"} {
		for _, mode := range []string{"no-follow", "SUCCESS", "WAITING", "FAILED"} {
			t.Run(operation+"/"+mode, func(t *testing.T) {
				owner := vibeRunDeployment
				started := true
				if operation == "redeploy-existing" {
					owner = vibeRunOnboarding
					started = false
				}
				base := spacePath("space") + "/apps/app"
				statusPath := vibeRunPath("space", "app", owner, "run") + "/status"
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case base + "/versions":
						if operation != "redeploy" && operation != "redeploy-existing" {
							t.Errorf("unexpected versions request for %s", operation)
						}
						response := map[string]any{"started": true, "deploymentId": "run"}
						if operation == "redeploy-existing" {
							response = map[string]any{"started": false, "version": map[string]any{"onboardingId": "run"}}
						}
						writeDeployTestJSON(t, w, http.StatusAccepted, response)
					case base + "/deployments/rollback":
						if operation != "rollback" {
							t.Errorf("unexpected rollback request for %s", operation)
						}
						writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "run"})
					case base + "/deployments":
						if operation != "version-deploy" {
							t.Errorf("unexpected deployment request for %s", operation)
						}
						var body map[string]any
						if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["workloadVersionId"] != "version" {
							t.Errorf("version deployment body=%v err=%v", body, err)
						}
						writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "run"})
					case statusPath:
						stageKey := "PUBLISH"
						if mode == "WAITING" {
							stageKey = "PUBLISH_GATE"
						}
						response := map[string]any{
							"status": mode, "stages": []any{map[string]any{"key": stageKey, "status": mode}},
						}
						switch mode {
						case "FAILED":
							response["failure"] = map[string]any{"shortSummary": "publish failed", "suggestedFix": "fix it"}
						case "SUCCESS":
							response["productionUrl"] = "https://example.invalid/production"
						}
						writeDeployTestJSON(t, w, http.StatusOK, response)
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						writeDeployTestError(t, w, http.StatusNotFound, "not_found", "unexpected")
					}
				}))
				t.Cleanup(server.Close)
				ctx := deployTestContext(server.URL)
				ctx.Id = "app"
				if operation == "version-deploy" {
					ctx.Id = "app/version"
					ctx.Ids = map[string]string{"app": "app", "version": "version"}
				}
				ctx.FlagValues["space"] = "space"
				ctx.FlagValues["no-follow"] = mode == "no-follow"
				ctx.FormatFlags.Format = "json"
				var out, errOut bytes.Buffer
				err := runVibeDeploymentOperationForTest(ctx, operation, &out, &errOut)
				if (err != nil) != (mode == "FAILED") {
					t.Fatalf("error=%v, mode=%s, output=%s", err, mode, out.String())
				}
				result := decodeDeployTestJSON(t, out.String())
				for key, want := range map[string]string{"owner": string(owner), "appId": "app", "runId": "run"} {
					requireDeployTestJSONString(t, result, key, want)
				}
				if result["started"] != started || result["existingRun"] != !started {
					t.Errorf("start markers = started %#v existingRun %#v", result["started"], result["existingRun"])
				}
				if mode == "no-follow" {
					requireDeployTestJSONString(t, result, "followCommand", vibeResumeCommand(owner, "app", "run"))
					requireDeployTestJSONString(t, result, "status", "")
				} else {
					requireDeployTestJSONString(t, result, "status", mode)
					if stages, ok := result["stages"].([]any); !ok || len(stages) != 1 {
						t.Errorf("stages = %#v", result["stages"])
					}
				}
				if mode == "WAITING" {
					requireDeployTestJSONString(t, result, "waitingGate", "publish")
					if commands, ok := result["nextCommands"].([]any); !ok || len(commands) != 2 {
						t.Errorf("nextCommands = %#v", result["nextCommands"])
					}
				}
				if mode == "FAILED" {
					failure, ok := result["failure"].(map[string]any)
					if !ok || failure["shortSummary"] != "publish failed" || failure["suggestedFix"] != "fix it" {
						t.Errorf("failure = %#v", result["failure"])
					}
				}
				if mode == "SUCCESS" {
					requireDeployTestJSONString(t, result, "productionUrl", "https://example.invalid/production")
				}
				if errOut.Len() != 0 {
					t.Errorf("unexpected stderr: %s", errOut.String())
				}
			})
		}
	}
}

func TestVibeDeploymentOperationsNoFollowText(t *testing.T) {
	for _, operation := range []string{"redeploy", "redeploy-existing", "rollback", "version-deploy"} {
		t.Run(operation, func(t *testing.T) {
			base := spacePath("space") + "/apps/app"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case base + "/versions":
					response := map[string]any{"started": true, "deploymentId": "run"}
					if operation == "redeploy-existing" {
						response = map[string]any{"started": false, "version": map[string]any{"onboardingId": "run"}}
					}
					writeDeployTestJSON(t, w, http.StatusAccepted, response)
				case base + "/deployments/rollback", base + "/deployments":
					writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "run"})
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			}))
			t.Cleanup(server.Close)
			ctx := deployTestContext(server.URL)
			ctx.Id = "app"
			if operation == "version-deploy" {
				ctx.Id = "app/version"
				ctx.Ids = map[string]string{"app": "app", "version": "version"}
			}
			ctx.FlagValues["space"] = "space"
			ctx.FlagValues["no-follow"] = true
			var out, errOut bytes.Buffer
			if err := runVibeDeploymentOperationForTest(ctx, operation, &out, &errOut); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), "run") || !strings.Contains(out.String(), "To follow:\nharness get vibeapp_") {
				t.Errorf("text output changed: %q", out.String())
			}
		})
	}
}

func runVibeAppOperationForTest(ctx *cmdctx.Ctx, operation string, out, errOut *bytes.Buffer) error {
	switch operation {
	case "pause":
		return pauseVibeappWithWriters(ctx, out, errOut)
	case "resume":
		return resumeVibeappWithWriters(ctx, out, errOut)
	case "scale":
		return scaleVibeappWithWriters(ctx, out, errOut)
	case "subdomain":
		return updateVibeappSubdomainWithWriters(ctx, out, errOut)
	default:
		panic("unknown test operation " + operation)
	}
}

func TestVibeAppWorkflowOperationsJSON(t *testing.T) {
	tests := []struct {
		operation string
		noFollow  bool
		status    string
		wantErr   string
	}{
		{operation: "pause", noFollow: true},
		{operation: "resume", noFollow: true},
		{operation: "scale", noFollow: true},
		{operation: "subdomain", noFollow: true},
		{operation: "pause", status: "SUCCESS"},
		{operation: "resume", status: "FAILED", wantErr: "workflow workflow failed"},
		{operation: "scale", status: "CANCELED", wantErr: `unknown workflow workflow status "CANCELED"`},
		{operation: "subdomain", status: "SUCCESS"},
	}
	for _, test := range tests {
		name := test.operation + "/" + test.status
		if test.noFollow {
			name = test.operation + "/no-follow"
		}
		t.Run(name, func(t *testing.T) {
			base := spacePath("space") + "/apps/app"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case base + "/" + test.operation:
					if test.operation == "subdomain" && r.Method != http.MethodPatch {
						t.Errorf("subdomain method = %s", r.Method)
					}
					if test.operation != "subdomain" && r.Method != http.MethodPost {
						t.Errorf("%s method = %s", test.operation, r.Method)
					}
					writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "workflow"})
				case vibeWorkflowPath("space", "workflow"):
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{
						"status": test.status, "stages": []any{map[string]any{"key": test.operation, "state": test.status}},
					})
				case base:
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{
						"id": "app", "previewUrl": "https://new-label-preview.example.invalid", "productionUrl": "https://new-label-production.example.invalid",
					})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					writeDeployTestError(t, w, http.StatusNotFound, "not_found", "unexpected")
				}
			}))
			t.Cleanup(server.Close)
			ctx := deployTestContext(server.URL)
			ctx.Id = "app"
			ctx.FlagValues["space"] = "space"
			ctx.FlagValues["no-follow"] = test.noFollow
			ctx.FlagValues["size"] = "LARGE"
			ctx.FlagValues["subdomain"] = "new-label"
			ctx.FormatFlags.Format = "json"
			var out, errOut bytes.Buffer
			err := runVibeAppOperationForTest(ctx, test.operation, &out, &errOut)
			if test.wantErr == "" && err != nil {
				t.Fatalf("operation: %v; output=%s", err, out.String())
			}
			if test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("error = %v, want %q", err, test.wantErr)
			}
			result := decodeDeployTestJSON(t, out.String())
			for key, want := range map[string]string{"operation": test.operation, "appId": "app", "runId": "workflow"} {
				requireDeployTestJSONString(t, result, key, want)
			}
			if test.noFollow {
				requireDeployTestJSONString(t, result, "checkCommand", "harness get vibeapp app --space space")
				requireDeployTestJSONString(t, result, "workflowStatusPath", vibeWorkflowPath("space", "workflow"))
				requireDeployTestJSONString(t, result, "status", "")
			} else {
				requireDeployTestJSONString(t, result, "status", test.status)
				if stages, ok := result["stages"].([]any); !ok || len(stages) != 1 {
					t.Errorf("stages = %#v", result["stages"])
				}
			}
			if test.operation == "subdomain" && !test.noFollow {
				requireDeployTestJSONString(t, result, "previewUrl", "https://new-label-preview.example.invalid")
				requireDeployTestJSONString(t, result, "productionUrl", "https://new-label-production.example.invalid")
			}
		})
	}
}

func TestVibeAppWorkflowOperationsNoFollowText(t *testing.T) {
	for _, operation := range []string{"pause", "resume", "scale", "subdomain"} {
		t.Run(operation, func(t *testing.T) {
			base := spacePath("space") + "/apps/app"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != base+"/"+operation {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "workflow"})
			}))
			t.Cleanup(server.Close)
			ctx := deployTestContext(server.URL)
			ctx.Id = "app"
			ctx.FlagValues["space"] = "space"
			ctx.FlagValues["no-follow"] = true
			ctx.FlagValues["size"] = "SMALL"
			ctx.FlagValues["subdomain"] = "new-label"
			var out, errOut bytes.Buffer
			if err := runVibeAppOperationForTest(ctx, operation, &out, &errOut); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{operation + " workflow started: workflow", "Check workflow workflow with GET", "harness get vibeapp app --space space"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("text output %q missing %q", out.String(), want)
				}
			}
		})
	}
}

func TestPullVibeappJSON(t *testing.T) {
	const repositoryURL = "https://git.example.test/repository.git"
	app := decodePullTestApp(t, fmt.Sprintf(`{"id":"app","repositoryUrl":null,"source":{"id":"source","repositoryUrl":%q,"origin":"git"}}`, repositoryURL))
	dest := filepath.Join(t.TempDir(), "clone")
	ctx := pullTestContext(dest, "https://api.example.test")
	ctx.FormatFlags.Format = "json"
	var out bytes.Buffer
	err := pullVibeapp(ctx, pullVibeappOptions{
		out:      &out,
		fetchApp: func(*cmdctx.Ctx, string) (*vibeappDetail, error) { return app, nil },
		clone:    func(_ *cmdctx.Ctx, _, _ string, _ []string) error { return os.MkdirAll(dest, 0o755) },
	})
	if err != nil {
		t.Fatal(err)
	}
	result := decodeDeployTestJSON(t, out.String())
	for key, want := range map[string]string{
		"appId": "app", "repository": repositoryURL, "destination": dest,
		"linkFile": filepath.Join(dest, vibeappLinkFile), "nextDeployCommand": "harness execute vibeapp:deploy",
	} {
		requireDeployTestJSONString(t, result, key, want)
	}
	if _, err := os.Stat(filepath.Join(dest, vibeappLinkFile)); err != nil {
		t.Fatalf("link file: %v", err)
	}

	nonempty := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonempty, "keep"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx = pullTestContext(nonempty, "https://api.example.test")
	ctx.FormatFlags.Format = "json"
	out.Reset()
	err = pullVibeapp(ctx, pullVibeappOptions{out: &out, fetchApp: func(*cmdctx.Ctx, string) (*vibeappDetail, error) { return app, nil }})
	if err == nil || !strings.Contains(err.Error(), "already exists and is not empty") || out.Len() != 0 {
		t.Fatalf("pull error = %v, output = %q", err, out.String())
	}
}
