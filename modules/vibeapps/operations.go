// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/endpoint"
	"github.com/harness/cli/v3/pkg/format"
	"github.com/harness/cli/v3/pkg/registry"
	"github.com/harness/cli/v3/pkg/spec"
)

const (
	listVibeappDeploymentsFetchFnID   = "list_vibeapp_deployments"
	getVibeappOnboardingWorkflowID    = "get_vibeapp_onboarding"
	getVibeappDeploymentWorkflowID    = "get_vibeapp_deployment"
	decideVibeappOnboardingWorkflowID = "decide_vibeapp_onboarding"
	decideVibeappDeploymentWorkflowID = "decide_vibeapp_deployment"
	redeployVibeappWorkflowID         = "redeploy_vibeapp"
	rollbackVibeappWorkflowID         = "rollback_vibeapp"
	deployVibeappVersionWorkflowID    = "deploy_vibeapp_version"
	pauseVibeappWorkflowID            = "pause_vibeapp"
	resumeVibeappWorkflowID           = "resume_vibeapp"
	scaleVibeappWorkflowID            = "scale_vibeapp"
	updateVibeappSubdomainWorkflowID  = "update_vibeapp_subdomain"
	updatedVibeAppDetailFormatterID   = "vibeapp_updated_detail"

	vibeWorkflowPollInterval = 3 * time.Second
	vibeWorkflowMaxPolls     = 600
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

func formatUpdatedVibeAppDetail(w io.Writer, d cmdctx.DataAccessor) error {
	fmt.Fprintf(w, "\nUpdated Vibe App %s\n", d.GetString("it.id"))
	return formatVibeAppDetail(w, d)
}

func vibeappOperationWorkflow(ctx *cmdctx.Ctx, operation func() error) error {
	err := operation()
	if errors.Is(err, client.ErrRequestPreviewed) {
		return nil
	}
	return err
}

type vibeRedeployResponse struct {
	Started      bool   `json:"started"`
	DeploymentID string `json:"deploymentId"`
	Version      struct {
		OnboardingID string `json:"onboardingId"`
	} `json:"version"`
}

func vibeRedeployRun(raw any) (vibeRunOwner, string, bool, error) {
	var response vibeRedeployResponse
	if err := decodeInto(raw, &response); err != nil {
		return "", "", false, fmt.Errorf("parsing redeploy response: %w", err)
	}
	owner := vibeRunDeployment
	runID := response.DeploymentID
	if !response.Started && runID == "" {
		owner = vibeRunOnboarding
		runID = response.Version.OnboardingID
	}
	if runID == "" {
		return "", "", false, fmt.Errorf("redeploy response had no deployment or existing onboarding id")
	}
	return owner, runID, response.Started, nil
}

func redeployVibeapp(ctx *cmdctx.Ctx) error {
	appID := ctx.Id
	spaceID := cmdctx.GetString(ctx.FlagValues, "space")
	raw, err := retryVibeTransientConflict(ctx.Context, os.Stdout, func() (any, error) {
		return postVibeJSON(ctx, spacePath(spaceID)+"/apps/"+appID+"/versions", nil)
	}, vibeLatestRunFinished(ctx, spaceID, appID))
	if err != nil {
		return fmt.Errorf("redeploying app %s: %w", appID, err)
	}
	owner, runID, started, err := vibeRedeployRun(raw)
	if err != nil {
		return err
	}
	if !started {
		fmt.Fprintln(os.Stdout, "the newest source version is already built or building")
	}
	return followStartedVibeDeployment(ctx, owner, appID, runID, started)
}

func rollbackVibeapp(ctx *cmdctx.Ctx) error {
	appID := ctx.Id
	appPath := spacePath(cmdctx.GetString(ctx.FlagValues, "space")) + "/apps/" + appID
	raw, err := retryVibeTransientConflict(ctx.Context, os.Stdout, func() (any, error) {
		raw, err := postVibeJSON(ctx, appPath+"/deployments/rollback", nil)
		// Right after a deploy the service briefly reports no_rollback_target even
		// though two successful versions exist; report that as a transient conflict.
		var apiErr *ApiError
		if errors.As(err, &apiErr) && apiErr.Code == "no_rollback_target" && vibeHasRollbackCandidate(ctx, appPath) {
			return nil, &ApiError{Status: http.StatusConflict, Code: "conflict", RequestID: apiErr.RequestID,
				Message: "a successful earlier version exists, but the previous deploy is still settling", Hint: "retry the rollback in a minute"}
		}
		return raw, err
	}, vibeLatestRunFinished(ctx, cmdctx.GetString(ctx.FlagValues, "space"), appID))
	if err != nil {
		return fmt.Errorf("rolling back app %s: %w", appID, err)
	}
	return followVibeDeploymentResponse(ctx, appID, raw)
}

// vibeHasRollbackCandidate reports whether a successful version other than the
// live one exists, which is what the service's rollback target lookup needs.
func vibeHasRollbackCandidate(ctx *cmdctx.Ctx, appPath string) bool {
	apiClient := client.New(ctx)
	apiClient.NoAccountID = true
	raw, _, err := apiClient.Get(appPath+"/versions", map[string]string{"size": "100"})
	if err != nil {
		return false
	}
	var page struct {
		Content []struct {
			Status string `json:"status"`
			Live   bool   `json:"live"`
		} `json:"content"`
	}
	if decodeInto(raw, &page) != nil {
		return false
	}
	for _, version := range page.Content {
		if version.Status == "SUCCEEDED" && !version.Live {
			return true
		}
	}
	return false
}

func vibeVersionDeployIDs(ctx *cmdctx.Ctx) (string, string, error) {
	appID := ctx.Ids["app"]
	versionID := ctx.Ids["version"]
	if appID == "" || versionID == "" {
		parts := strings.Split(ctx.Id, "/")
		if len(parts) == 2 {
			appID, versionID = parts[0], parts[1]
		}
	}
	if appID == "" || versionID == "" {
		return "", "", fmt.Errorf("expected <app-id>/<version-id>")
	}
	return appID, versionID, nil
}

func deployVibeappVersion(ctx *cmdctx.Ctx) error {
	appID, versionID, err := vibeVersionDeployIDs(ctx)
	if err != nil {
		return err
	}
	path := spacePath(cmdctx.GetString(ctx.FlagValues, "space")) + "/apps/" + appID + "/deployments"
	raw, err := retryVibeTransientConflict(ctx.Context, os.Stdout, func() (any, error) {
		return postVibeJSON(ctx, path, map[string]any{"workloadVersionId": versionID})
	}, vibeLatestRunFinished(ctx, cmdctx.GetString(ctx.FlagValues, "space"), appID))
	if err != nil {
		return fmt.Errorf("deploying version %s: %w", versionID, err)
	}
	return followVibeDeploymentResponse(ctx, appID, raw)
}

func followVibeDeploymentResponse(ctx *cmdctx.Ctx, appID string, raw any) error {
	var response struct {
		ID string `json:"id"`
	}
	if err := decodeInto(raw, &response); err != nil {
		return fmt.Errorf("parsing deployment response: %w", err)
	}
	if response.ID == "" {
		return fmt.Errorf("deployment response had no deployment id")
	}
	return followStartedVibeDeployment(ctx, vibeRunDeployment, appID, response.ID, true)
}

func followStartedVibeDeployment(ctx *cmdctx.Ctx, owner vibeRunOwner, appID, runID string, started bool) error {
	if started {
		fmt.Printf("%s started: %s\n", owner.noun(), runID)
	} else {
		fmt.Printf("following existing %s %s\n", owner, runID)
	}
	if cmdctx.GetBool(ctx.FlagValues, "no-follow") {
		fmt.Printf("To follow:\nharness get %s:log %s/%s --follow\n", owner.noun(), appID, runID)
		return nil
	}
	return followVibeRun(ctx, owner, appID, runID, followVibeRunOptions{
		Wait: cmdctx.GetBool(ctx.FlagValues, "wait"),
	})
}

type vibeWorkflowStage struct {
	Key   string `json:"key"`
	State string `json:"state"`
}

type vibeWorkflowStatus struct {
	ID           string              `json:"id"`
	WorkflowName string              `json:"workflowName"`
	WorkflowType string              `json:"workflowType"`
	Status       string              `json:"status"`
	Stages       []vibeWorkflowStage `json:"stages"`
}

type followVibeWorkflowOptions struct {
	Interval time.Duration
	Out      io.Writer
	ErrOut   io.Writer
	MaxPolls int

	statusFn  func(context.Context) (*vibeWorkflowStatus, error)
	sleepFn   func(context.Context, time.Duration) bool
	maxErrors int
}

func vibeWorkflowPath(spaceID, runID string) string {
	return spacePath(spaceID) + "/workflow/" + runID + "/status"
}

func fetchVibeWorkflowStatus(ctx *cmdctx.Ctx, runID string) (*vibeWorkflowStatus, error) {
	raw, err := getVibeJSON(ctx, vibeWorkflowPath(cmdctx.GetString(ctx.FlagValues, "space"), runID))
	if err != nil {
		return nil, err
	}
	var status vibeWorkflowStatus
	if err := decodeInto(raw, &status); err != nil {
		return nil, fmt.Errorf("parsing workflow status: %w", err)
	}
	return &status, nil
}

func followVibeWorkflow(ctx *cmdctx.Ctx, appID, runID string, opts followVibeWorkflowOptions) error {
	if opts.Interval <= 0 {
		opts.Interval = vibeWorkflowPollInterval
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.ErrOut == nil {
		opts.ErrOut = os.Stderr
	}
	if opts.MaxPolls <= 0 {
		opts.MaxPolls = vibeWorkflowMaxPolls
	}
	if opts.maxErrors <= 0 {
		opts.maxErrors = vibeRunMaxPollErrors
	}
	if opts.statusFn == nil {
		opts.statusFn = func(context.Context) (*vibeWorkflowStatus, error) {
			return fetchVibeWorkflowStatus(ctx, runID)
		}
	}
	if opts.sleepFn == nil {
		opts.sleepFn = sleepForVibeRunPoll
	}

	lastStatus := ""
	stageStates := map[string]string{}
	consecutiveErrors := 0
	for poll := 1; poll <= opts.MaxPolls; poll++ {
		status, err := opts.statusFn(ctx.Context)
		if ctx.Context.Err() != nil {
			printVibeWorkflowCheck(opts.Out, ctx, appID, runID)
			return nil
		}
		if err != nil {
			err = decodeVibeError(err)
			if !isTransientVibePollError(err) || consecutiveErrors+1 >= opts.maxErrors {
				return err
			}
			consecutiveErrors++
			fmt.Fprintf(opts.ErrOut, "temporary status poll error (%d/%d): %v\n", consecutiveErrors, opts.maxErrors, err)
		} else {
			consecutiveErrors = 0
			printVibeWorkflowProgress(opts.Out, status, lastStatus, stageStates)
			lastStatus = status.Status
			switch status.Status {
			case "SUCCESS":
				fmt.Fprintf(opts.Out, "Workflow %s succeeded.\n", runID)
				return nil
			case "FAILED":
				failed := failedVibeWorkflowStages(status)
				if len(failed) > 0 {
					return fmt.Errorf("workflow %s failed; failed stages: %s", runID, strings.Join(failed, ", "))
				}
				return fmt.Errorf("workflow %s failed", runID)
			case "RUNNING", "WAITING":
			default:
				return fmt.Errorf("unknown workflow %s status %q; expected RUNNING, WAITING, SUCCESS, or FAILED", runID, status.Status)
			}
		}
		if !opts.sleepFn(ctx.Context, opts.Interval) {
			printVibeWorkflowCheck(opts.Out, ctx, appID, runID)
			return nil
		}
	}
	printVibeWorkflowCheck(opts.Out, ctx, appID, runID)
	return fmt.Errorf("stopped watching workflow %s after %d status checks", runID, opts.MaxPolls)
}

func printVibeWorkflowProgress(out io.Writer, status *vibeWorkflowStatus, lastStatus string, stageStates map[string]string) {
	if status.Status != lastStatus {
		fmt.Fprintf(out, "Workflow status: %s\n", status.Status)
	}
	stages := append([]vibeWorkflowStage(nil), status.Stages...)
	sort.Slice(stages, func(i, j int) bool { return stages[i].Key < stages[j].Key })
	for _, stage := range stages {
		if stageStates[stage.Key] != stage.State {
			fmt.Fprintf(out, "%s: %s\n", stage.Key, stage.State)
			stageStates[stage.Key] = stage.State
		}
	}
}

func failedVibeWorkflowStages(status *vibeWorkflowStatus) []string {
	var failed []string
	for _, stage := range status.Stages {
		if stage.State == "FAILED" {
			failed = append(failed, stage.Key)
		}
	}
	sort.Strings(failed)
	return failed
}

func printVibeWorkflowCheck(out io.Writer, ctx *cmdctx.Ctx, appID, runID string) {
	spaceID := cmdctx.GetString(ctx.FlagValues, "space")
	fmt.Fprintf(out, "Check workflow %s with GET %s\n", runID, vibeWorkflowPath(spaceID, runID))
	fmt.Fprintf(out, "Check the app with:\nharness get vibeapp %s --space %s\n", appID, spaceID)
}

func runVibeAppWorkflow(ctx *cmdctx.Ctx, operation string, body any, patch, retrySettling bool) error {
	appID := ctx.Id
	spaceID := cmdctx.GetString(ctx.FlagValues, "space")
	path := spacePath(spaceID) + "/apps/" + appID + "/" + operation
	request := func() (any, error) {
		if patch {
			return patchVibeJSON(ctx, path, body)
		}
		return postVibeJSON(ctx, path, body)
	}
	var raw any
	var err error
	if retrySettling {
		raw, err = retryVibeTransientConflict(ctx.Context, os.Stdout, request, vibeLatestRunFinished(ctx, spaceID, appID))
	} else {
		raw, err = request()
	}
	if err != nil {
		return fmt.Errorf("starting %s for app %s: %w", operation, appID, err)
	}
	var response struct {
		ID string `json:"id"`
	}
	if err := decodeInto(raw, &response); err != nil {
		return fmt.Errorf("parsing %s response: %w", operation, err)
	}
	if response.ID == "" {
		return fmt.Errorf("%s response had no workflow run id", operation)
	}
	fmt.Printf("%s workflow started: %s\n", operation, response.ID)
	if cmdctx.GetBool(ctx.FlagValues, "no-follow") {
		printVibeWorkflowCheck(os.Stdout, ctx, appID, response.ID)
		return nil
	}
	if err := followVibeWorkflow(ctx, appID, response.ID, followVibeWorkflowOptions{}); err != nil {
		return err
	}
	if operation == "subdomain" {
		subdomain := cmdctx.GetString(ctx.FlagValues, "subdomain")
		return printUpdatedVibeappSubdomainURLs(ctx, appID, subdomain, os.Stdout, 0, nil, nil)
	}
	return nil
}

func printUpdatedVibeappSubdomainURLs(ctx *cmdctx.Ctx, appID, subdomain string, out io.Writer, maxPolls int,
	sleepFn func(context.Context, time.Duration) bool, fetchFn func() (*vibeappDetail, error)) error {
	if maxPolls <= 0 {
		maxPolls = 40
	}
	if sleepFn == nil {
		sleepFn = sleepForVibeRunPoll
	}
	if fetchFn == nil {
		fetchFn = func() (*vibeappDetail, error) {
			return getVibeappByID(ctx, cmdctx.GetString(ctx.FlagValues, "space"), appID)
		}
	}
	for poll := 0; poll < maxPolls; poll++ {
		app, err := fetchFn()
		if err != nil {
			return err
		}
		if app == nil {
			return fmt.Errorf("vibe app %s not found after its subdomain change", appID)
		}
		if vibeURLHasSubdomain(app.ProductionURL, subdomain) {
			writeVibeLabeledValues(out, []format.LabeledValue{
				{Label: "Preview URL", Value: app.PreviewURL},
				{Label: "Production URL", Value: app.ProductionURL},
			})
			return nil
		}
		if poll+1 < maxPolls && !sleepFn(ctx.Context, vibeWorkflowPollInterval) {
			break
		}
	}
	return fmt.Errorf("subdomain workflow succeeded, but the app URLs have not updated yet; check with 'harness get vibeapp %s'", appID)
}

func vibeURLHasSubdomain(rawURL, subdomain string) bool {
	parsed, err := url.Parse(rawURL)
	return err == nil && strings.HasPrefix(parsed.Hostname(), subdomain+"-")
}

func pauseVibeapp(ctx *cmdctx.Ctx) error {
	return runVibeAppWorkflow(ctx, "pause", nil, false, true)
}

func resumeVibeapp(ctx *cmdctx.Ctx) error {
	return runVibeAppWorkflow(ctx, "resume", nil, false, true)
}

func normalizeVibeAppSize(size string) (string, error) {
	size = strings.ToUpper(strings.TrimSpace(size))
	switch size {
	case "SMALL", "MEDIUM", "LARGE", "XLARGE":
		return size, nil
	default:
		return "", fmt.Errorf("invalid --size %q: use SMALL, MEDIUM, LARGE, or XLARGE", size)
	}
}

func scaleVibeapp(ctx *cmdctx.Ctx) error {
	size, err := normalizeVibeAppSize(cmdctx.GetString(ctx.FlagValues, "size"))
	if err != nil {
		return err
	}
	return runVibeAppWorkflow(ctx, "scale", map[string]any{"size": size}, false, true)
}

func updateVibeappSubdomain(ctx *cmdctx.Ctx) error {
	subdomain := cmdctx.GetString(ctx.FlagValues, "subdomain")
	return runVibeAppWorkflow(ctx, "subdomain", map[string]any{"subdomain": subdomain}, true, false)
}
