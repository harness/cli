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

type vibeRunStartResult struct {
	vibeRunFollowResult
	Started       bool   `json:"started"`
	ExistingRun   bool   `json:"existingRun"`
	FollowCommand string `json:"followCommand,omitempty"`
}

type vibeRunStartOptions struct {
	Out      io.Writer
	ErrOut   io.Writer
	resultFn func(*vibeRunStartResult) error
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
	return redeployVibeappWithWriters(ctx, os.Stdout, os.Stderr)
}

func redeployVibeappWithWriters(ctx *cmdctx.Ctx, out, errOut io.Writer) error {
	appID := ctx.Id
	spaceID := cmdctx.GetString(ctx.FlagValues, "space")
	jsonOutput := ctx.FormatFlags.Format == "json"
	retryOut := out
	if jsonOutput {
		retryOut = io.Discard
	}
	raw, err := retryVibeTransientConflict(ctx.Context, retryOut, func() (any, error) {
		return postVibeJSON(ctx, spacePath(spaceID)+"/apps/"+appID+"/versions", nil)
	}, vibeLatestRunFinished(ctx, spaceID, appID))
	if err != nil {
		return fmt.Errorf("redeploying app %s: %w", appID, err)
	}
	owner, runID, started, err := vibeRedeployRun(raw)
	if err != nil {
		return err
	}
	if !started && !jsonOutput {
		fmt.Fprintln(out, "the newest source version is already built or building")
	}
	return followStartedVibeDeploymentWithOptions(ctx, owner, appID, runID, started, vibeRunStartOptions{Out: out, ErrOut: errOut})
}

func rollbackVibeapp(ctx *cmdctx.Ctx) error {
	return rollbackVibeappWithWriters(ctx, os.Stdout, os.Stderr)
}

func rollbackVibeappWithWriters(ctx *cmdctx.Ctx, out, errOut io.Writer) error {
	appID := ctx.Id
	appPath := spacePath(cmdctx.GetString(ctx.FlagValues, "space")) + "/apps/" + appID
	retryOut := out
	if ctx.FormatFlags.Format == "json" {
		retryOut = io.Discard
	}
	raw, err := retryVibeTransientConflict(ctx.Context, retryOut, func() (any, error) {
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
	return followVibeDeploymentResponseWithOptions(ctx, appID, raw, vibeRunStartOptions{Out: out, ErrOut: errOut})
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
	return deployVibeappVersionWithWriters(ctx, os.Stdout, os.Stderr)
}

func deployVibeappVersionWithWriters(ctx *cmdctx.Ctx, out, errOut io.Writer) error {
	appID, versionID, err := vibeVersionDeployIDs(ctx)
	if err != nil {
		return err
	}
	path := spacePath(cmdctx.GetString(ctx.FlagValues, "space")) + "/apps/" + appID + "/deployments"
	retryOut := out
	if ctx.FormatFlags.Format == "json" {
		retryOut = io.Discard
	}
	raw, err := retryVibeTransientConflict(ctx.Context, retryOut, func() (any, error) {
		return postVibeJSON(ctx, path, map[string]any{"workloadVersionId": versionID})
	}, vibeLatestRunFinished(ctx, cmdctx.GetString(ctx.FlagValues, "space"), appID))
	if err != nil {
		return fmt.Errorf("deploying version %s: %w", versionID, err)
	}
	return followVibeDeploymentResponseWithOptions(ctx, appID, raw, vibeRunStartOptions{Out: out, ErrOut: errOut})
}

func followVibeDeploymentResponseWithOptions(ctx *cmdctx.Ctx, appID string, raw any, opts vibeRunStartOptions) error {
	var response struct {
		ID string `json:"id"`
	}
	if err := decodeInto(raw, &response); err != nil {
		return fmt.Errorf("parsing deployment response: %w", err)
	}
	if response.ID == "" {
		return fmt.Errorf("deployment response had no deployment id")
	}
	return followStartedVibeDeploymentWithOptions(ctx, vibeRunDeployment, appID, response.ID, true, opts)
}

func followStartedVibeDeploymentWithOptions(ctx *cmdctx.Ctx, owner vibeRunOwner, appID, runID string, started bool, opts vibeRunStartOptions) error {
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.ErrOut == nil {
		opts.ErrOut = os.Stderr
	}
	if ctx.FormatFlags.Format == "json" {
		newResult := func(result vibeRunFollowResult) *vibeRunStartResult {
			return &vibeRunStartResult{vibeRunFollowResult: result, Started: started, ExistingRun: !started}
		}
		if opts.resultFn == nil {
			opts.resultFn = func(result *vibeRunStartResult) error { return writeVibeJSON(opts.Out, result) }
		}
		if cmdctx.GetBool(ctx.FlagValues, "no-follow") {
			result := newResult(*newVibeRunFollowResult(owner, appID, runID, nil, nil, "", nil))
			result.FollowCommand = vibeResumeCommand(owner, appID, runID)
			return opts.resultFn(result)
		}
		return followVibeRun(ctx, owner, appID, runID, followVibeRunOptions{
			Wait: cmdctx.GetBool(ctx.FlagValues, "wait"), Out: opts.Out, ErrOut: opts.ErrOut,
			resultFn: func(result *vibeRunFollowResult) error { return opts.resultFn(newResult(*result)) },
		})
	}
	if started {
		fmt.Fprintf(opts.Out, "%s started: %s\n", owner.noun(), runID)
	} else {
		fmt.Fprintf(opts.Out, "following existing %s %s\n", owner, runID)
	}
	if cmdctx.GetBool(ctx.FlagValues, "no-follow") {
		fmt.Fprintf(opts.Out, "To follow:\nharness get %s:log %s/%s --follow\n", owner.noun(), appID, runID)
		return nil
	}
	return followVibeRun(ctx, owner, appID, runID, followVibeRunOptions{
		Wait: cmdctx.GetBool(ctx.FlagValues, "wait"), Out: opts.Out, ErrOut: opts.ErrOut,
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

type vibeWorkflowFollowResult struct {
	AppID              string              `json:"appId"`
	RunID              string              `json:"runId"`
	Status             string              `json:"status"`
	Stages             []vibeWorkflowStage `json:"stages"`
	CheckCommand       string              `json:"checkCommand,omitempty"`
	WorkflowStatusPath string              `json:"workflowStatusPath,omitempty"`
}

type vibeAppWorkflowResult struct {
	vibeWorkflowFollowResult
	Operation     string `json:"operation"`
	PreviewURL    string `json:"previewUrl,omitempty"`
	ProductionURL string `json:"productionUrl,omitempty"`
}

type followVibeWorkflowOptions struct {
	Interval time.Duration
	Out      io.Writer
	ErrOut   io.Writer
	MaxPolls int

	statusFn  func(context.Context) (*vibeWorkflowStatus, error)
	sleepFn   func(context.Context, time.Duration) bool
	resultFn  func(*vibeWorkflowFollowResult) error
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

func followVibeWorkflow(ctx *cmdctx.Ctx, appID, runID string, opts followVibeWorkflowOptions) (retErr error) {
	var finalResult *vibeWorkflowFollowResult
	if opts.resultFn != nil {
		defer func() {
			if finalResult == nil {
				return
			}
			if err := opts.resultFn(finalResult); retErr == nil && err != nil {
				retErr = err
			}
		}()
	}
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

	progressOut := opts.Out
	if opts.resultFn != nil {
		progressOut = io.Discard
	}
	lastStatus := ""
	stageStates := map[string]string{}
	consecutiveErrors := 0
	var latestStatus *vibeWorkflowStatus
	for poll := 1; poll <= opts.MaxPolls; poll++ {
		status, err := opts.statusFn(ctx.Context)
		if ctx.Context.Err() != nil {
			finalResult = newVibeWorkflowFollowResult(ctx, appID, runID, latestStatus, true)
			printVibeWorkflowCheck(progressOut, ctx, appID, runID)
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
			latestStatus = status
			consecutiveErrors = 0
			printVibeWorkflowProgress(progressOut, status, lastStatus, stageStates)
			lastStatus = status.Status
			switch status.Status {
			case "SUCCESS":
				finalResult = newVibeWorkflowFollowResult(ctx, appID, runID, status, false)
				fmt.Fprintf(progressOut, "Workflow %s succeeded.\n", runID)
				return nil
			case "FAILED":
				finalResult = newVibeWorkflowFollowResult(ctx, appID, runID, status, false)
				failed := failedVibeWorkflowStages(status)
				if len(failed) > 0 {
					return fmt.Errorf("workflow %s failed; failed stages: %s", runID, strings.Join(failed, ", "))
				}
				return fmt.Errorf("workflow %s failed", runID)
			case "RUNNING", "WAITING":
			default:
				finalResult = newVibeWorkflowFollowResult(ctx, appID, runID, status, false)
				return fmt.Errorf("unknown workflow %s status %q; expected RUNNING, WAITING, SUCCESS, or FAILED", runID, status.Status)
			}
		}
		if !opts.sleepFn(ctx.Context, opts.Interval) {
			finalResult = newVibeWorkflowFollowResult(ctx, appID, runID, latestStatus, true)
			printVibeWorkflowCheck(progressOut, ctx, appID, runID)
			return nil
		}
	}
	finalResult = newVibeWorkflowFollowResult(ctx, appID, runID, latestStatus, true)
	printVibeWorkflowCheck(progressOut, ctx, appID, runID)
	return fmt.Errorf("stopped watching workflow %s after %d status checks", runID, opts.MaxPolls)
}

func newVibeWorkflowFollowResult(ctx *cmdctx.Ctx, appID, runID string, status *vibeWorkflowStatus, check bool) *vibeWorkflowFollowResult {
	if status == nil {
		status = &vibeWorkflowStatus{}
	}
	result := &vibeWorkflowFollowResult{AppID: appID, RunID: runID, Status: status.Status, Stages: status.Stages}
	if result.Stages == nil {
		result.Stages = []vibeWorkflowStage{}
	}
	if check {
		result.CheckCommand = vibeWorkflowCheckCommand(ctx, appID)
		result.WorkflowStatusPath = vibeWorkflowPath(cmdctx.GetString(ctx.FlagValues, "space"), runID)
	}
	return result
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

func vibeWorkflowCheckCommand(ctx *cmdctx.Ctx, appID string) string {
	return fmt.Sprintf("harness get vibeapp %s --space %s", appID, cmdctx.GetString(ctx.FlagValues, "space"))
}

func printVibeWorkflowCheck(out io.Writer, ctx *cmdctx.Ctx, appID, runID string) {
	spaceID := cmdctx.GetString(ctx.FlagValues, "space")
	fmt.Fprintf(out, "Check workflow %s with GET %s\n", runID, vibeWorkflowPath(spaceID, runID))
	fmt.Fprintf(out, "Check the app with:\n%s\n", vibeWorkflowCheckCommand(ctx, appID))
}

func runVibeAppWorkflowWithWriters(ctx *cmdctx.Ctx, operation string, body any, patch, retrySettling bool, out, errOut io.Writer) error {
	appID := ctx.Id
	spaceID := cmdctx.GetString(ctx.FlagValues, "space")
	path := spacePath(spaceID) + "/apps/" + appID + "/" + operation
	request := func() (any, error) {
		if patch {
			return patchVibeJSON(ctx, path, body)
		}
		return postVibeJSON(ctx, path, body)
	}
	jsonOutput := ctx.FormatFlags.Format == "json"
	retryOut := out
	if jsonOutput {
		retryOut = io.Discard
	}
	var raw any
	var err error
	if retrySettling {
		raw, err = retryVibeTransientConflict(ctx.Context, retryOut, request, vibeLatestRunFinished(ctx, spaceID, appID))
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
	noFollow := cmdctx.GetBool(ctx.FlagValues, "no-follow")
	if jsonOutput && noFollow {
		return writeVibeJSON(out, &vibeAppWorkflowResult{
			vibeWorkflowFollowResult: *newVibeWorkflowFollowResult(ctx, appID, response.ID, nil, true), Operation: operation,
		})
	}
	if !jsonOutput {
		fmt.Fprintf(out, "%s workflow started: %s\n", operation, response.ID)
	}
	if noFollow {
		printVibeWorkflowCheck(out, ctx, appID, response.ID)
		return nil
	}
	followOpts := followVibeWorkflowOptions{Out: out, ErrOut: errOut}
	var followed *vibeWorkflowFollowResult
	if jsonOutput {
		followOpts.resultFn = func(result *vibeWorkflowFollowResult) error {
			followed = result
			return nil
		}
	}
	followErr := followVibeWorkflow(ctx, appID, response.ID, followOpts)
	if jsonOutput {
		if followed == nil {
			return followErr
		}
		result := &vibeAppWorkflowResult{vibeWorkflowFollowResult: *followed, Operation: operation}
		if followErr == nil && operation == "subdomain" {
			subdomain := cmdctx.GetString(ctx.FlagValues, "subdomain")
			app, err := waitForUpdatedVibeappSubdomainURLs(ctx, appID, subdomain, 0, nil, nil)
			if err != nil {
				followErr = err
			} else {
				result.PreviewURL = app.PreviewURL
				result.ProductionURL = app.ProductionURL
			}
		}
		if err := writeVibeJSON(out, result); followErr == nil && err != nil {
			followErr = err
		}
		return followErr
	}
	if followErr != nil {
		return followErr
	}
	if operation == "subdomain" {
		subdomain := cmdctx.GetString(ctx.FlagValues, "subdomain")
		return printUpdatedVibeappSubdomainURLs(ctx, appID, subdomain, out, 0, nil, nil)
	}
	return nil
}

func printUpdatedVibeappSubdomainURLs(ctx *cmdctx.Ctx, appID, subdomain string, out io.Writer, maxPolls int,
	sleepFn func(context.Context, time.Duration) bool, fetchFn func() (*vibeappDetail, error)) error {
	app, err := waitForUpdatedVibeappSubdomainURLs(ctx, appID, subdomain, maxPolls, sleepFn, fetchFn)
	if err != nil {
		return err
	}
	writeVibeLabeledValues(out, []format.LabeledValue{
		{Label: "Preview URL", Value: app.PreviewURL},
		{Label: "Production URL", Value: app.ProductionURL},
	})
	return nil
}

func waitForUpdatedVibeappSubdomainURLs(ctx *cmdctx.Ctx, appID, subdomain string, maxPolls int,
	sleepFn func(context.Context, time.Duration) bool, fetchFn func() (*vibeappDetail, error)) (*vibeappDetail, error) {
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
			return nil, err
		}
		if app == nil {
			return nil, fmt.Errorf("vibe app %s not found after its subdomain change", appID)
		}
		if vibeURLHasSubdomain(app.ProductionURL, subdomain) {
			return app, nil
		}
		if poll+1 < maxPolls && !sleepFn(ctx.Context, vibeWorkflowPollInterval) {
			break
		}
	}
	return nil, fmt.Errorf("subdomain workflow succeeded, but the app URLs have not updated yet; check with 'harness get vibeapp %s'", appID)
}

func vibeURLHasSubdomain(rawURL, subdomain string) bool {
	parsed, err := url.Parse(rawURL)
	return err == nil && strings.HasPrefix(parsed.Hostname(), subdomain+"-")
}

func pauseVibeapp(ctx *cmdctx.Ctx) error {
	return pauseVibeappWithWriters(ctx, os.Stdout, os.Stderr)
}

func pauseVibeappWithWriters(ctx *cmdctx.Ctx, out, errOut io.Writer) error {
	return runVibeAppWorkflowWithWriters(ctx, "pause", nil, false, true, out, errOut)
}

func resumeVibeapp(ctx *cmdctx.Ctx) error {
	return resumeVibeappWithWriters(ctx, os.Stdout, os.Stderr)
}

func resumeVibeappWithWriters(ctx *cmdctx.Ctx, out, errOut io.Writer) error {
	return runVibeAppWorkflowWithWriters(ctx, "resume", nil, false, true, out, errOut)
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
	return scaleVibeappWithWriters(ctx, os.Stdout, os.Stderr)
}

func scaleVibeappWithWriters(ctx *cmdctx.Ctx, out, errOut io.Writer) error {
	size, err := normalizeVibeAppSize(cmdctx.GetString(ctx.FlagValues, "size"))
	if err != nil {
		return err
	}
	return runVibeAppWorkflowWithWriters(ctx, "scale", map[string]any{"size": size}, false, true, out, errOut)
}

func updateVibeappSubdomain(ctx *cmdctx.Ctx) error {
	return updateVibeappSubdomainWithWriters(ctx, os.Stdout, os.Stderr)
}

func updateVibeappSubdomainWithWriters(ctx *cmdctx.Ctx, out, errOut io.Writer) error {
	subdomain := cmdctx.GetString(ctx.FlagValues, "subdomain")
	return runVibeAppWorkflowWithWriters(ctx, "subdomain", map[string]any{"subdomain": subdomain}, true, false, out, errOut)
}
