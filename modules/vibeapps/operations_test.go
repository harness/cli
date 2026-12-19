// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/spec"
)

func vibeDeploymentFetchTestContext(kind string) *cmdctx.Ctx {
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
	version := map[string]any{"id": "version", "deploymentId": "deployment", "versionTag": "v1", "status": "SUCCEEDED"}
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

func TestFetchVibeDeploymentsFallbackFiltersKind(t *testing.T) {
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
	ctx := vibeDeploymentFetchTestContext("NEW_VERSION")
	page, err := fetchVibeDeployments(ctx, vibeDeploymentTestEndpoint(), 0, 20, nil, fetch, &bytes.Buffer{})
	if err != nil || len(page.Items) != 1 || page.Total != 1 {
		t.Fatalf("page=%v err=%v", page, err)
	}
	if page.Items[0].(map[string]any)["id"] != "new" {
		t.Fatalf("filtered row = %v", page.Items[0])
	}
}

func TestVibeVersionDeploymentRow(t *testing.T) {
	row := vibeVersionDeploymentRow("app", map[string]any{
		"id": "version", "deploymentId": "deployment", "onboardingId": "onboarding",
		"versionTag": "v2", "versionNumber": 2, "live": true, "preview": true, "status": "SUCCEEDED",
	})
	checks := map[string]any{"id": "deployment", "deploymentId": "deployment", "onboardingId": "onboarding", "versionTag": "v2", "live": true, "preview": true, "kind": "DEPLOY_VERSION"}
	for key, want := range checks {
		if got := row[key]; got != want {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
	onboarding := vibeVersionDeploymentRow("app", map[string]any{"id": "version", "onboardingId": "first", "versionTag": "v1"})
	if onboarding["id"] != "first" || onboarding["kind"] != "ONBOARDING" || onboarding["deploymentId"] != "" {
		t.Fatalf("onboarding-only row = %v", onboarding)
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
