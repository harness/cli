// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

const (
	vibeRunPollInterval               = 3 * time.Second
	vibeRunMaxPollErrors              = 3
	vibeRunMaxDecisionPolls           = 10
	getVibeappOnboardingLogWorkflowID = "get_vibeapp_onboarding_log"
	getVibeappDeploymentLogWorkflowID = "get_vibeapp_deployment_log"
)

type vibeRunOwner string

const (
	vibeRunOnboarding vibeRunOwner = "onboarding"
	vibeRunDeployment vibeRunOwner = "deployment"
)

func (o vibeRunOwner) pathSegment() string {
	return string(o) + "s"
}

func (o vibeRunOwner) noun() string {
	return "vibeapp_" + string(o)
}

type vibeFailure struct {
	ShortSummary string `json:"shortSummary"`
	SuggestedFix string `json:"suggestedFix"`
}

type vibeStageMessage struct {
	Content string `json:"content"`
}

type vibeRunStep struct {
	Key     string            `json:"key"`
	Label   string            `json:"label"`
	Status  string            `json:"status"`
	Message *vibeStageMessage `json:"message"`
}

type vibeSecurityScan struct {
	Status   string `json:"status"`
	Critical *int   `json:"critical"`
	High     *int   `json:"high"`
	Medium   *int   `json:"medium"`
	Low      *int   `json:"low"`
}

type vibeSecurityDetails struct {
	AwaitingApproval bool                        `json:"awaitingApproval"`
	Status           string                      `json:"status"`
	Scans            map[string]vibeSecurityScan `json:"scans"`
	SecretsFindings  *int                        `json:"secretsFindings"`
	Violations       []any                       `json:"violations"`
}

type vibeRunStage struct {
	Key     string              `json:"key"`
	Label   string              `json:"label"`
	Status  string              `json:"status"`
	Failure *vibeFailure        `json:"failure"`
	Message *vibeStageMessage   `json:"message"`
	Steps   []vibeRunStep       `json:"steps"`
	Details vibeSecurityDetails `json:"details"`
}

type vibeRunStatus struct {
	Status        string         `json:"status"`
	PreviewReady  bool           `json:"previewReady"`
	PreviewURL    string         `json:"previewUrl"`
	ProductionURL string         `json:"productionUrl"`
	Failure       *vibeFailure   `json:"failure"`
	Stages        []vibeRunStage `json:"stages"`
}

type vibeAppURLs struct {
	Preview    string
	Production string
}

type followVibeRunOptions struct {
	Wait     bool
	Interval time.Duration
	Out      io.Writer
	ErrOut   io.Writer

	statusFn   func(context.Context) (*vibeRunStatus, error)
	appURLsFn  func(context.Context) (*vibeAppURLs, error)
	sleepFn    func(context.Context, time.Duration) bool
	resultFn   func(*vibeRunFollowResult) error
	maxErrors  int
	afterGate  string
	staleLimit int
}

type vibeRunFollowResult struct {
	Owner         vibeRunOwner   `json:"owner"`
	AppID         string         `json:"appId"`
	RunID         string         `json:"runId"`
	Status        string         `json:"status"`
	Stages        []vibeRunStage `json:"stages"`
	PreviewReady  bool           `json:"previewReady"`
	PreviewURL    string         `json:"previewUrl,omitempty"`
	ProductionURL string         `json:"productionUrl,omitempty"`
	Failure       *vibeFailure   `json:"failure,omitempty"`
	WaitingGate   string         `json:"waitingGate,omitempty"`
	NextCommands  []string       `json:"nextCommands,omitempty"`
}

func vibeRunPath(spaceID, appID string, owner vibeRunOwner, runID string) string {
	return spacePath(spaceID) + "/apps/" + appID + "/" + owner.pathSegment() + "/" + runID
}

func vibeRunIDs(ctx *cmdctx.Ctx, owner vibeRunOwner) (string, string, error) {
	appID := ctx.Ids["app"]
	runID := ctx.Ids[string(owner)]
	if appID == "" || runID == "" {
		parts := strings.Split(ctx.Id, "/")
		if len(parts) == 2 {
			appID, runID = parts[0], parts[1]
		}
	}
	if appID == "" || runID == "" {
		return "", "", fmt.Errorf("expected <app-id>/<%s-id>", owner)
	}
	return appID, runID, nil
}

func fetchVibeRunStatus(ctx *cmdctx.Ctx, owner vibeRunOwner, appID, runID string) (*vibeRunStatus, error) {
	raw, err := getVibeJSON(ctx, vibeRunPath(cmdctx.GetString(ctx.FlagValues, "space"), appID, owner, runID)+"/status")
	if err != nil {
		return nil, err
	}
	var status vibeRunStatus
	if err := decodeInto(raw, &status); err != nil {
		return nil, fmt.Errorf("parsing %s status: %w", owner, err)
	}
	return &status, nil
}

func fetchVibeAppURLs(ctx *cmdctx.Ctx, appID string) (*vibeAppURLs, error) {
	raw, err := getVibeJSON(ctx, spacePath(cmdctx.GetString(ctx.FlagValues, "space"))+"/apps/"+appID)
	if err != nil {
		return nil, err
	}
	var app struct {
		PreviewURL    string `json:"previewUrl"`
		ProductionURL string `json:"productionUrl"`
	}
	if err := decodeInto(raw, &app); err != nil {
		return nil, fmt.Errorf("parsing app URLs: %w", err)
	}
	return &vibeAppURLs{Preview: app.PreviewURL, Production: app.ProductionURL}, nil
}

func followVibeRun(ctx *cmdctx.Ctx, owner vibeRunOwner, appID, runID string, opts followVibeRunOptions) (retErr error) {
	var finalResult *vibeRunFollowResult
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
		opts.Interval = vibeRunPollInterval
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.ErrOut == nil {
		opts.ErrOut = os.Stderr
	}
	if opts.maxErrors <= 0 {
		opts.maxErrors = vibeRunMaxPollErrors
	}
	if opts.staleLimit <= 0 {
		opts.staleLimit = vibeRunMaxDecisionPolls
	}
	if opts.statusFn == nil {
		opts.statusFn = func(context.Context) (*vibeRunStatus, error) {
			return fetchVibeRunStatus(ctx, owner, appID, runID)
		}
	}
	if opts.appURLsFn == nil {
		opts.appURLsFn = func(context.Context) (*vibeAppURLs, error) {
			return fetchVibeAppURLs(ctx, appID)
		}
	}
	if opts.sleepFn == nil {
		opts.sleepFn = sleepForVibeRunPoll
	}

	progressOut := opts.Out
	if opts.resultFn != nil {
		progressOut = io.Discard
	}
	printer := newVibeProgressPrinter(progressOut)
	consecutiveErrors := 0
	staleDecisionPolls := 0
	previewPrinted := false
	var urls *vibeAppURLs
	var latestStatus *vibeRunStatus

	for {
		status, err := opts.statusFn(ctx.Context)
		if ctx.Context.Err() != nil {
			finalResult = newVibeRunFollowResult(owner, appID, runID, latestStatus, urls, "", []string{vibeResumeCommand(owner, appID, runID)})
			if opts.resultFn == nil {
				printResumeVibeRun(opts.Out, owner, appID, runID)
			}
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
			printer.Print(status)
			if status.PreviewURL != "" || status.ProductionURL != "" {
				urls = &vibeAppURLs{Preview: status.PreviewURL, Production: status.ProductionURL}
			}
			if status.PreviewReady && !previewPrinted {
				if urls == nil {
					urls, err = opts.appURLsFn(ctx.Context)
					if err != nil {
						return decodeVibeError(err)
					}
				}
				if urls.Preview != "" {
					if opts.resultFn == nil {
						fmt.Fprintf(opts.Out, "Preview URL: %s\n", urls.Preview)
					}
					previewPrinted = true
				}
			}

			switch status.Status {
			case "SUCCESS":
				if urls == nil || urls.Production == "" {
					urls, err = opts.appURLsFn(ctx.Context)
					if err != nil {
						return decodeVibeError(err)
					}
				}
				finalResult = newVibeRunFollowResult(owner, appID, runID, status, urls, "", nil)
				if opts.resultFn == nil && urls.Production != "" {
					fmt.Fprintf(opts.Out, "Production URL: %s\n", urls.Production)
				}
				return nil
			case "FAILED":
				finalResult = newVibeRunFollowResult(owner, appID, runID, status, urls, "", nil)
				if opts.resultFn == nil {
					printVibeRunFailure(opts.ErrOut, status)
				}
				return fmt.Errorf("%s %s failed", owner, runID)
			case "PENDING", "RUNNING":
				opts.afterGate = ""
			case "WAITING":
				gate := vibeRunWaitingGate(status)
				if opts.afterGate != "" {
					if gate == opts.afterGate {
						staleDecisionPolls++
						if staleDecisionPolls >= opts.staleLimit {
							finalResult = newVibeRunFollowResult(owner, appID, runID, status, urls, gate, []string{vibeResumeCommand(owner, appID, runID)})
							return fmt.Errorf("decision was recorded, but %s %s is still WAITING at the %s gate; resume with 'harness get %s:log %s/%s --follow'", owner, runID, opts.afterGate, owner.noun(), appID, runID)
						}
						break
					}
					opts.afterGate = ""
				}
				if gate == "" {
					finalResult = newVibeRunFollowResult(owner, appID, runID, status, urls, "", nil)
					return fmt.Errorf("%s %s is WAITING without a recognizable approval gate (waiting stages: %s)", owner, runID, vibeWaitingStages(status))
				}
				if !opts.Wait {
					commands := vibeGateCommands(owner, appID, runID, gate)
					finalResult = newVibeRunFollowResult(owner, appID, runID, status, urls, gate, commands)
					if opts.resultFn == nil {
						printVibeGateCommands(opts.Out, owner, appID, runID, gate)
					}
					return nil
				}
			default:
				finalResult = newVibeRunFollowResult(owner, appID, runID, status, urls, "", nil)
				return fmt.Errorf("unknown %s %s status %q; expected PENDING, RUNNING, WAITING, SUCCESS, or FAILED", owner, runID, status.Status)
			}
		}

		if !opts.sleepFn(ctx.Context, opts.Interval) {
			finalResult = newVibeRunFollowResult(owner, appID, runID, latestStatus, urls, "", []string{vibeResumeCommand(owner, appID, runID)})
			if opts.resultFn == nil {
				printResumeVibeRun(opts.Out, owner, appID, runID)
			}
			return nil
		}
	}
}

func newVibeRunFollowResult(owner vibeRunOwner, appID, runID string, status *vibeRunStatus, urls *vibeAppURLs, gate string, nextCommands []string) *vibeRunFollowResult {
	if status == nil {
		status = &vibeRunStatus{}
	}
	result := &vibeRunFollowResult{
		Owner: owner, AppID: appID, RunID: runID, Status: status.Status, Stages: status.Stages,
		PreviewReady: status.PreviewReady, PreviewURL: status.PreviewURL, ProductionURL: status.ProductionURL,
		Failure: vibeRunFailure(status), WaitingGate: gate, NextCommands: nextCommands,
	}
	if result.Stages == nil {
		result.Stages = []vibeRunStage{}
	}
	if urls != nil {
		if urls.Preview != "" {
			result.PreviewURL = urls.Preview
		}
		if urls.Production != "" {
			result.ProductionURL = urls.Production
		}
	}
	return result
}

func sleepForVibeRunPoll(ctx context.Context, interval time.Duration) bool {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func vibeWaitingStages(status *vibeRunStatus) string {
	var keys []string
	for _, stage := range status.Stages {
		if stage.Status == "WAITING" {
			keys = append(keys, stage.Key)
		}
	}
	if len(keys) == 0 {
		return "none"
	}
	return strings.Join(keys, ", ")
}

func isTransientVibePollError(err error) bool {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status >= http.StatusInternalServerError
	}
	var vibeErr *ApiError
	if errors.As(err, &vibeErr) {
		return vibeErr.Status >= http.StatusInternalServerError
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

type vibeProgressPrinter struct {
	out      io.Writer
	first    bool
	stages   map[string]string
	steps    map[string]string
	messages map[string]string
	stepMsgs map[string]string
}

func newVibeProgressPrinter(out io.Writer) *vibeProgressPrinter {
	return &vibeProgressPrinter{
		out: out, first: true, stages: map[string]string{}, steps: map[string]string{},
		messages: map[string]string{}, stepMsgs: map[string]string{},
	}
}

func (p *vibeProgressPrinter) Print(status *vibeRunStatus) {
	for _, stage := range status.Stages {
		previous, seen := p.stages[stage.Key]
		if p.first || !seen || previous != stage.Status {
			fmt.Fprintf(p.out, "%s: %s\n", stage.Key, stage.Status)
		}
		p.stages[stage.Key] = stage.Status
		if stage.Message != nil && stage.Message.Content != "" && (p.first || p.messages[stage.Key] != stage.Message.Content) {
			fmt.Fprintf(p.out, "  %s\n", stage.Message.Content)
		}
		if stage.Message != nil {
			p.messages[stage.Key] = stage.Message.Content
		}
		for _, step := range stage.Steps {
			key := stage.Key + "/" + step.Key
			previous, seen := p.steps[key]
			if p.first || !seen || previous != step.Status {
				fmt.Fprintf(p.out, "  %s: %s\n", step.Key, step.Status)
			}
			p.steps[key] = step.Status
			if step.Message != nil && step.Message.Content != "" && (p.first || p.stepMsgs[key] != step.Message.Content) {
				fmt.Fprintf(p.out, "    %s\n", step.Message.Content)
			}
			if step.Message != nil {
				p.stepMsgs[key] = step.Message.Content
			}
		}
	}
	p.first = false
}

func vibeRunWaitingGate(status *vibeRunStatus) string {
	if status.Status != "WAITING" {
		return ""
	}
	for _, stage := range status.Stages {
		if stage.Status != "WAITING" {
			continue
		}
		switch stage.Key {
		case "PUBLISH_GATE":
			return "publish"
		case "SECURITY":
			if stage.Details.AwaitingApproval {
				return "security"
			}
		}
	}
	return ""
}

func printVibeGateCommands(out io.Writer, owner vibeRunOwner, appID, runID, gate string) {
	fmt.Fprintf(out, "Waiting at the %s gate.\n", gate)
	for _, command := range vibeGateCommands(owner, appID, runID, gate) {
		fmt.Fprintln(out, command)
	}
}

func vibeGateCommands(owner vibeRunOwner, appID, runID, gate string) []string {
	gateFlag := ""
	if gate == "security" {
		gateFlag = " --gate security"
	}
	return []string{
		fmt.Sprintf("harness execute %s:approve %s/%s%s", owner.noun(), appID, runID, gateFlag),
		fmt.Sprintf("harness execute %s:reject %s/%s%s", owner.noun(), appID, runID, gateFlag),
	}
}

func vibeResumeCommand(owner vibeRunOwner, appID, runID string) string {
	return fmt.Sprintf("harness get %s:log %s/%s --follow", owner.noun(), appID, runID)
}

func printResumeVibeRun(out io.Writer, owner vibeRunOwner, appID, runID string) {
	fmt.Fprintf(out, "Stopped watching %s %s. Resume with:\n%s\n", owner, runID, vibeResumeCommand(owner, appID, runID))
}

func vibeRunFailure(status *vibeRunStatus) *vibeFailure {
	if status.Failure != nil {
		return status.Failure
	}
	for _, stage := range status.Stages {
		if stage.Failure != nil {
			return stage.Failure
		}
	}
	return nil
}

func printVibeRunFailure(out io.Writer, status *vibeRunStatus) {
	failure := vibeRunFailure(status)
	if failure != nil {
		if failure.ShortSummary != "" {
			fmt.Fprintf(out, "Failure: %s\n", failure.ShortSummary)
		}
		if failure.SuggestedFix != "" {
			fmt.Fprintf(out, "Suggested fix: %s\n", failure.SuggestedFix)
		}
	}
}

type vibeStageLogs struct {
	Status string   `json:"status"`
	Lines  []string `json:"lines"`
}

type vibeStageLogResult struct {
	Owner  vibeRunOwner `json:"owner"`
	AppID  string       `json:"appId"`
	RunID  string       `json:"runId"`
	Stage  string       `json:"stage"`
	Status string       `json:"status"`
	Log    string       `json:"log"`
}

type vibeLogsDownload struct {
	Link    string `json:"link,omitempty"`
	Status  string `json:"status"`
	Expires string `json:"expires,omitempty"`
}

type vibeLogDownloadResult struct {
	Owner   vibeRunOwner `json:"owner"`
	AppID   string       `json:"appId"`
	RunID   string       `json:"runId"`
	Stage   string       `json:"stage,omitempty"`
	Status  string       `json:"status"`
	Link    string       `json:"link,omitempty"`
	Expires string       `json:"expires,omitempty"`
}

func vibeRunLogWorkflow(ctx *cmdctx.Ctx, owner vibeRunOwner) error {
	return vibeRunLogWorkflowWithWriters(ctx, owner, os.Stdout, os.Stderr)
}

func vibeRunLogWorkflowWithWriters(ctx *cmdctx.Ctx, owner vibeRunOwner, out, errOut io.Writer) error {
	appID, runID, err := vibeRunIDs(ctx, owner)
	if err != nil {
		return err
	}
	jsonOutput := ctx.FormatFlags.Format == "json"
	follow := cmdctx.GetBool(ctx.FlagValues, "follow")
	download := cmdctx.GetBool(ctx.FlagValues, "download")
	stage := cmdctx.GetString(ctx.FlagValues, "stage")
	if follow && (download || stage != "") {
		return fmt.Errorf("--follow cannot be combined with --stage or --download")
	}
	if follow {
		opts := followVibeRunOptions{
			Wait: cmdctx.GetBool(ctx.FlagValues, "wait"), Out: out, ErrOut: errOut,
		}
		if jsonOutput {
			opts.resultFn = func(result *vibeRunFollowResult) error {
				return writeVibeJSON(out, result)
			}
		}
		return followVibeRun(ctx, owner, appID, runID, opts)
	}
	if !download && stage == "" {
		return fmt.Errorf("specify --stage to read stage logs, --download for an archive, or --follow to watch progress")
	}
	if stage != "" {
		if err := validateVibeRunLogStage(owner, stage); err != nil {
			return err
		}
	}

	base := vibeRunPath(cmdctx.GetString(ctx.FlagValues, "space"), appID, owner, runID)
	if download {
		path := base + "/logs/download"
		if stage != "" {
			path = base + "/stage/" + stage + "/logs/download"
		}
		raw, err := getVibeJSON(ctx, path)
		if err != nil {
			return vibeLogError(ctx, appID, err)
		}
		var response vibeLogsDownload
		if err := decodeInto(raw, &response); err != nil {
			return fmt.Errorf("parsing log download response: %w", err)
		}
		normalizeVibeLogExpiry(&response)
		if jsonOutput {
			return writeVibeJSON(out, &vibeLogDownloadResult{
				Owner: owner, AppID: appID, RunID: runID, Stage: stage,
				Status: response.Status, Link: response.Link, Expires: response.Expires,
			})
		}
		writeVibeLogDownload(out, &response)
		return nil
	}

	raw, err := getVibeJSON(ctx, base+"/stage/"+stage+"/logs")
	if err != nil {
		return vibeLogError(ctx, appID, err)
	}
	var logs vibeStageLogs
	if err := decodeInto(raw, &logs); err != nil {
		return fmt.Errorf("parsing stage logs: %w", err)
	}
	lines := logs.Lines
	if jsonOutput || !ctx.IsPty {
		lines = make([]string, len(logs.Lines))
		for i, line := range logs.Lines {
			lines[i] = stripANSI(line)
		}
	}
	if jsonOutput {
		return writeVibeJSON(out, &vibeStageLogResult{
			Owner: owner, AppID: appID, RunID: runID, Stage: stage, Status: logs.Status, Log: strings.Join(lines, "\n"),
		})
	}
	fmt.Fprintf(out, "Stage status: %s\n", logs.Status)
	for _, line := range lines {
		fmt.Fprintln(out, line)
	}
	if len(lines) == 0 {
		fmt.Fprintln(out, "No log lines are available for this stage.")
	}
	return nil
}

func writeVibeJSON(out io.Writer, value any) error {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("formatting output: %w", err)
	}
	_, err = fmt.Fprintln(out, string(encoded))
	return err
}

func normalizeVibeLogExpiry(response *vibeLogsDownload) {
	expires, err := time.Parse(time.RFC3339Nano, response.Expires)
	if err == nil && expires.IsZero() {
		response.Expires = ""
	}
}

func validateVibeRunLogStage(owner vibeRunOwner, stage string) error {
	allowed := "BUILD, PREVIEW, SECURITY, PUBLISH, or PUBLISH_GATE"
	valid := stage == "BUILD" || stage == "PREVIEW" || stage == "SECURITY" || stage == "PUBLISH" || stage == "PUBLISH_GATE"
	if owner == vibeRunOnboarding {
		allowed = "BUILD, PREVIEW, SECURITY, PUBLISH, PUBLISH_GATE, or PROVISION"
		valid = valid || stage == "PROVISION"
	}
	if !valid {
		return fmt.Errorf("invalid --stage %q for %s logs: use %s", stage, owner, allowed)
	}
	return nil
}

func vibeLogError(ctx *cmdctx.Ctx, appID string, err error) error {
	decoded := decodeVibeError(err)
	var apiErr *ApiError
	if errors.As(decoded, &apiErr) && apiErr.Status == http.StatusBadGateway && apiErr.Code == "upstream_rejected" {
		message := "logs are not available for this authentication type yet"
		if uiURL := vibeappUIURL(ctx, appID); uiURL != "" {
			message += "; view them in the Vibe UI: " + uiURL
		}
		return errors.New(message)
	}
	return decoded
}

func writeVibeLogDownload(out io.Writer, response *vibeLogsDownload) {
	fmt.Fprintf(out, "Download status: %s\n", response.Status)
	if response.Link != "" {
		fmt.Fprintf(out, "Download URL: %s\n", response.Link)
	}
	if response.Expires != "" {
		fmt.Fprintf(out, "Expires: %s\n", response.Expires)
	}
	switch response.Status {
	case "queued":
		fmt.Fprintln(out, "The log archive is still being prepared; retry the download shortly.")
	case "not_available":
		fmt.Fprintln(out, "No log archive is available: gate stages have no pipeline logs, and steps that have not run produce no logs.")
	}
}
