// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/endpoint"
	"github.com/harness/cli/v3/pkg/registry"
	"github.com/harness/cli/v3/pkg/spec"
)

const (
	listVibeappDeploymentsFetchFnID   = "list_vibeapp_deployments"
	getVibeappOnboardingWorkflowID    = "get_vibeapp_onboarding"
	getVibeappDeploymentWorkflowID    = "get_vibeapp_deployment"
	decideVibeappOnboardingWorkflowID = "decide_vibeapp_onboarding"
	decideVibeappDeploymentWorkflowID = "decide_vibeapp_deployment"
	deploymentFallbackNoticeKey       = "_vibeapp_deployment_fallback_notice"
)

type vibePageFetchFn func(*cmdctx.Ctx, *spec.EndpointSpec, int, int, any) (*cmdctx.PageResult, error)

func vibeappDeploymentFetch(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, wantStart, wantCount int, cursor any) (*cmdctx.PageResult, error) {
	return fetchVibeDeployments(ctx, ep, wantStart, wantCount, cursor, endpoint.HTTPFetchFn, os.Stderr)
}

func fetchVibeDeployments(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, wantStart, wantCount int, cursor any, fetch vibePageFetchFn, noticeOut io.Writer) (*cmdctx.PageResult, error) {
	page, err := fetch(ctx, ep, wantStart, wantCount, cursor)
	if err == nil {
		return page, nil
	}
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusMethodNotAllowed {
		return nil, decodeVibeError(err)
	}
	if !cmdctx.GetBool(ctx.FlagValues, deploymentFallbackNoticeKey) {
		fmt.Fprintln(noticeOut, "Deployments list is unavailable (HTTP 405); showing version-derived onboarding and deployment rows.")
		ctx.FlagValues[deploymentFallbackNoticeKey] = true
	}

	fallback := *ep
	fallback.Path = spacePath(cmdctx.GetString(ctx.FlagValues, "space")) + "/apps/" + ctx.ParentId + "/versions"
	fallback.FetchFn = ""
	fallback.QueryParams = map[string]string{}
	for key, value := range ep.QueryParams {
		if key != "kind" {
			fallback.QueryParams[key] = value
		}
	}
	kind := cmdctx.GetString(ctx.FlagValues, "kind")
	if kind == "" {
		page, err = fetch(ctx, &fallback, wantStart, wantCount, cursor)
		if err != nil {
			return nil, decodeVibeError(err)
		}
		for i, item := range page.Items {
			page.Items[i] = vibeVersionDeploymentRow(ctx.ParentId, item)
		}
		return page, nil
	}

	var rows []any
	start := 0
	for {
		page, err = fetch(ctx, &fallback, start, 100, nil)
		if err != nil {
			return nil, decodeVibeError(err)
		}
		for _, item := range page.Items {
			row := vibeVersionDeploymentRow(ctx.ParentId, item)
			if row["kind"] == kind {
				rows = append(rows, row)
			}
		}
		if page.Last {
			break
		}
		next := page.StartOffset + len(page.Items)
		if next <= start {
			return nil, fmt.Errorf("version fallback paging stalled at offset %d", start)
		}
		start = next
	}
	end := min(wantStart+wantCount, len(rows))
	if wantStart > len(rows) {
		wantStart = len(rows)
	}
	return &cmdctx.PageResult{
		Raw: rows, Items: rows[wantStart:end], StartOffset: wantStart, Last: true,
		HasTotal: true, Total: int64(len(rows)),
	}, nil
}

func vibeVersionDeploymentRow(appID string, item any) map[string]any {
	var version struct {
		ID            string `json:"id"`
		VersionTag    string `json:"versionTag"`
		VersionNumber int    `json:"versionNumber"`
		Status        string `json:"status"`
		Live          bool   `json:"live"`
		Preview       bool   `json:"preview"`
		CommitSHA     string `json:"commitSha"`
		CreatedBy     string `json:"createdBy"`
		DeploymentID  string `json:"deploymentId"`
		OnboardingID  string `json:"onboardingId"`
		CreatedAt     string `json:"createdAt"`
	}
	_ = decodeInto(item, &version)
	id := version.DeploymentID
	kind := "NEW_VERSION"
	if version.OnboardingID != "" {
		kind = "DEPLOY_VERSION"
	}
	if id == "" {
		id = version.OnboardingID
		kind = "ONBOARDING"
	}
	return map[string]any{
		"id": id, "appId": appID, "kind": kind, "status": version.Status,
		"workloadVersionId": version.ID, "versionTag": version.VersionTag,
		"versionNumber": version.VersionNumber, "live": version.Live, "preview": version.Preview,
		"commitSha": version.CommitSHA, "createdBy": version.CreatedBy,
		"deploymentId": version.DeploymentID, "onboardingId": version.OnboardingID,
		"createdAt": version.CreatedAt,
	}
}

func getVibeappOnboardingItem(ctx *cmdctx.Ctx) (any, error) {
	return getVibeRunItem(ctx, vibeRunOnboarding)
}

func getVibeappDeploymentItem(ctx *cmdctx.Ctx) (any, error) {
	return getVibeRunItem(ctx, vibeRunDeployment)
}

func getVibeRunItem(ctx *cmdctx.Ctx, owner vibeRunOwner) (any, error) {
	appID, runID, err := vibeRunIDs(ctx, owner)
	if err != nil {
		return nil, err
	}
	base := vibeRunPath(cmdctx.GetString(ctx.FlagValues, "space"), appID, owner, runID)
	raw, err := getVibeJSON(ctx, base)
	if err != nil {
		return nil, err
	}
	status, err := getVibeJSON(ctx, base+"/status")
	if err != nil {
		return nil, err
	}
	item := map[string]any{}
	for key, value := range asMap(raw) {
		item[key] = value
	}
	statusMap := asMap(status)
	item["progressStatus"] = statusMap["status"]
	item["previewReady"] = statusMap["previewReady"]
	item["stages"] = statusMap["stages"]
	for _, key := range []string{"workloadVersionId", "versionTag", "versionNumber", "execution", "repository"} {
		if value, ok := statusMap[key]; ok {
			item[key] = value
		}
	}
	if item["failure"] == nil {
		item["failure"] = statusMap["failure"]
	}
	return item, nil
}

func getVibeappOnboardingWorkflow(ctx *cmdctx.Ctx) error {
	item, err := getVibeappOnboardingItem(ctx)
	if err != nil {
		return err
	}
	return registry.RenderSingleItem(ctx, &spec.EndpointSpec{ItemExpr: "it", YamlPickExpr: "it"}, item)
}

func getVibeappDeploymentWorkflow(ctx *cmdctx.Ctx) error {
	item, err := getVibeappDeploymentItem(ctx)
	if err != nil {
		return err
	}
	return registry.RenderSingleItem(ctx, &spec.EndpointSpec{ItemExpr: "it", YamlPickExpr: "it"}, item)
}

func decideVibeRun(ctx *cmdctx.Ctx, owner vibeRunOwner, decision string) error {
	gate := cmdctx.GetString(ctx.FlagValues, "gate")
	if gate != "publish" && gate != "security" {
		return fmt.Errorf("invalid --gate %q: use publish or security", gate)
	}
	appID, runID, err := vibeRunIDs(ctx, owner)
	if err != nil {
		return err
	}
	path := vibeRunPath(cmdctx.GetString(ctx.FlagValues, "space"), appID, owner, runID)
	if gate == "security" {
		path += "/security-approvals"
	} else {
		path += "/approvals"
	}
	if _, err := postVibeJSON(ctx, path, map[string]any{"decision": decision}); err != nil {
		if errors.Is(err, client.ErrRequestPreviewed) {
			return nil
		}
		return decodeVibeError(err)
	}
	fmt.Printf("%s recorded for %s %s at the %s gate.\n", decision, owner, runID, gate)
	return followVibeRun(ctx, owner, appID, runID, followVibeRunOptions{
		Wait: cmdctx.GetBool(ctx.FlagValues, "wait"), afterGate: gate,
	})
}
