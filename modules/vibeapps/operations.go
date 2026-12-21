// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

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
	return fetchVibeDeployments(ctx, ep, wantStart, wantCount, cursor, endpoint.HTTPFetchFn, os.Stderr)
}

func fetchVibeDeployments(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, wantStart, wantCount int, cursor any, fetch vibePageFetchFn, noticeOut io.Writer) (*cmdctx.PageResult, error) {
	page, err := fetch(ctx, ep, wantStart, wantCount, cursor)
	if err == nil {
		if err := enrichVibeDeploymentsWithVersions(ctx, ep, page, fetch); err != nil {
			return nil, err
		}
		return page, nil
	}
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusMethodNotAllowed {
		return nil, decodeVibeError(err)
	}
	fmt.Fprintln(noticeOut, "Deployments list is unavailable (HTTP 405); showing version-derived onboarding and deployment rows.")

	fallback := vibeDeploymentVersionsEndpoint(ctx, ep)
	kinds := vibeDeploymentKindSet(cmdctx.GetStringSlice(ctx.FlagValues, "kind"))
	ascending := strings.EqualFold(strings.TrimSpace(cmdctx.GetString(ctx.FlagValues, "order")), "asc")
	if len(kinds) == 0 && !ascending {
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
			_, selected := kinds[row["kind"].(string)]
			if len(kinds) == 0 || selected {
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
	if ascending {
		for left, right := 0, len(rows)-1; left < right; left, right = left+1, right-1 {
			rows[left], rows[right] = rows[right], rows[left]
		}
	}
	wantStart = min(wantStart, len(rows))
	end := min(wantStart+wantCount, len(rows))
	return &cmdctx.PageResult{
		Raw: rows, Items: rows[wantStart:end], StartOffset: wantStart, Last: true,
		HasTotal: true, Total: int64(len(rows)),
	}, nil
}

func vibeDeploymentVersionsEndpoint(ctx *cmdctx.Ctx, ep *spec.EndpointSpec) spec.EndpointSpec {
	fallback := *ep
	fallback.Path = spacePath(cmdctx.GetString(ctx.FlagValues, "space")) + "/apps/" + ctx.ParentId + "/versions"
	fallback.FetchFn = ""
	fallback.QueryParams = map[string]string{}
	for key, value := range ep.QueryParams {
		switch key {
		case "kind", "sortBy", "order":
		default:
			fallback.QueryParams[key] = value
		}
	}
	return fallback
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

func vibeDeploymentKindSet(values []string) map[string]struct{} {
	kinds := map[string]struct{}{}
	for _, value := range values {
		for kind := range strings.SplitSeq(value, ",") {
			if kind = strings.ToUpper(strings.TrimSpace(kind)); kind != "" {
				kinds[kind] = struct{}{}
			}
		}
	}
	return kinds
}

func vibeVersionDeploymentRow(appID string, item any) map[string]any {
	var version struct {
		ID               string `json:"id"`
		VersionTag       string `json:"versionTag"`
		VersionNumber    int    `json:"versionNumber"`
		Status           string `json:"status"`
		Live             bool   `json:"live"`
		Preview          bool   `json:"preview"`
		CommitSHA        string `json:"commitSha"`
		CreatedBy        string `json:"createdBy"`
		DeploymentID     string `json:"deploymentId"`
		DeploymentAuthor string `json:"deploymentAuthor"`
		OnboardingID     string `json:"onboardingId"`
		CreatedAt        string `json:"createdAt"`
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
	author := version.CreatedBy
	if version.DeploymentID != "" {
		author = version.DeploymentAuthor
	}
	return map[string]any{
		"id": id, "appId": appID, "kind": kind, "status": "", "versionStatus": version.Status,
		"workloadVersionId": version.ID, "versionTag": version.VersionTag,
		"versionNumber": version.VersionNumber, "live": version.Live, "preview": version.Preview,
		"commitSha": version.CommitSHA, "createdBy": author,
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
