// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"errors"
	"fmt"
	"io"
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
)

type vibePageFetchFn func(*cmdctx.Ctx, *spec.EndpointSpec, int, int, any) (*cmdctx.PageResult, error)

func vibeappDeploymentFetch(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, wantStart, wantCount int, cursor any) (*cmdctx.PageResult, error) {
	return fetchVibeDeployments(ctx, ep, wantStart, wantCount, cursor, endpoint.HTTPFetchFn)
}

func fetchVibeDeployments(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, wantStart, wantCount int, cursor any, fetch vibePageFetchFn) (*cmdctx.PageResult, error) {
	page, err := fetch(ctx, ep, wantStart, wantCount, cursor)
	if err != nil {
		return nil, decodeVibeError(err)
	}
	if err := enrichVibeDeploymentsWithVersions(ctx, ep, page, fetch); err != nil {
		return nil, err
	}
	return page, nil
}

func vibeDeploymentVersionsEndpoint(ctx *cmdctx.Ctx, ep *spec.EndpointSpec) spec.EndpointSpec {
	versions := *ep
	versions.Path = spacePath(cmdctx.GetString(ctx.FlagValues, "space")) + "/apps/" + ctx.ParentId + "/versions"
	versions.FetchFn = ""
	versions.QueryParams = map[string]string{}
	for key, value := range ep.QueryParams {
		switch key {
		case "kind", "sortBy", "order":
		default:
			versions.QueryParams[key] = value
		}
	}
	return versions
}

func enrichVibeDeploymentsWithVersions(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, deployments *cmdctx.PageResult, fetch vibePageFetchFn) error {
	needed := map[string]struct{}{}
	for _, item := range deployments.Items {
		if versionID, _ := asMap(item)["workloadVersionId"].(string); versionID != "" {
			needed[versionID] = struct{}{}
		}
	}
	if len(needed) == 0 {
		return nil
	}

	versionsEndpoint := vibeDeploymentVersionsEndpoint(ctx, ep)
	versions := map[string]map[string]any{}
	for start := 0; len(versions) < len(needed); {
		page, err := fetch(ctx, &versionsEndpoint, start, 100, nil)
		if err != nil {
			return decodeVibeError(err)
		}
		for _, item := range page.Items {
			version := asMap(item)
			id, _ := version["id"].(string)
			if _, ok := needed[id]; ok {
				versions[id] = version
			}
		}
		if page.Last {
			break
		}
		next := page.StartOffset + len(page.Items)
		if next <= start {
			return fmt.Errorf("version enrichment paging stalled at offset %d", start)
		}
		start = next
	}

	for _, item := range deployments.Items {
		deployment := asMap(item)
		versionID, _ := deployment["workloadVersionId"].(string)
		version, ok := versions[versionID]
		if !ok {
			continue
		}
		deployment["versionStatus"] = version["status"]
		deployment["live"] = version["live"]
		deployment["preview"] = version["preview"]
	}
	return nil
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
	return registry.RenderSingleItem(ctx, &spec.EndpointSpec{
		ItemExpr: "it", YamlPickExpr: "it", TextFormatter: "vibeapps:" + vibeRunDetailFormatterID,
	}, item)
}

func getVibeappDeploymentWorkflow(ctx *cmdctx.Ctx) error {
	item, err := getVibeappDeploymentItem(ctx)
	if err != nil {
		return err
	}
	return registry.RenderSingleItem(ctx, &spec.EndpointSpec{
		ItemExpr: "it", YamlPickExpr: "it", TextFormatter: "vibeapps:" + vibeRunDetailFormatterID,
	}, item)
}

type vibeRunDecisionResult struct {
	*vibeRunFollowResult
	Decision string `json:"decision"`
	Gate     string `json:"gate"`
}

func decideVibeRun(ctx *cmdctx.Ctx, owner vibeRunOwner, decision string) error {
	return decideVibeRunWithWriters(ctx, owner, decision, os.Stdout, os.Stderr)
}

func decideVibeRunWithWriters(ctx *cmdctx.Ctx, owner vibeRunOwner, decision string, out, errOut io.Writer) error {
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
	opts := followVibeRunOptions{
		Wait: cmdctx.GetBool(ctx.FlagValues, "wait"), afterGate: gate, Out: out, ErrOut: errOut,
	}
	if ctx.FormatFlags.Format == "json" {
		opts.resultFn = func(result *vibeRunFollowResult) error {
			return writeVibeJSON(out, &vibeRunDecisionResult{vibeRunFollowResult: result, Decision: decision, Gate: gate})
		}
	} else {
		fmt.Fprintf(out, "%s recorded for %s %s at the %s gate.\n", decision, owner, runID, gate)
	}
	return followVibeRun(ctx, owner, appID, runID, opts)
}
