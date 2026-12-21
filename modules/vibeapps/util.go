// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

const vibeModePrefix = "/vibe-mode/v2"

func spacePath(spaceID string) string {
	path := vibeModePrefix + "/vibe-spaces"
	if spaceID != "" {
		path += "/" + spaceID
	}
	return path
}

type ApiError struct {
	Status    int    `json:"status"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"requestId"`
	Type      string `json:"type"`
	Hint      string `json:"-"`
}

func (e *ApiError) Error() string {
	message := e.Code + ": " + e.Message
	if e.RequestID != "" {
		message += " (" + e.RequestID + ")"
	}
	if e.Hint != "" {
		message += "\nhint: " + e.Hint
	}
	return message
}

var apiErrorHints = map[string]string{
	"space_not_active":         "wait for the Vibe space to become ACTIVE, then retry",
	"app_workflow_in_progress": "wait for the current app workflow to finish, then retry",
	"deploy_in_progress":       "wait for the current deployment to finish, then retry",
	"app_paused":               "resume the app before deploying",
	"upload_not_received":      "retry after the upload completes; upload the source again if the error persists",
	"version_in_progress":      "finish or resume the interrupted source upload before creating another version",
	"source_version_not_ready": "upload a new source version and fix any reported source errors before retrying",
	"source_type_mismatch":     "redeploy Git-sourced apps from their Git source; use a zip-sourced app for zip uploads",
	"app_already_in_state":     "no change is needed because the app is already in the requested state",
	"no_release_deployed":      "deploy the app before pausing, resuming, or scaling it",
	"invalid_size":             "use SMALL, MEDIUM, LARGE, or XLARGE",
	"size_exceeds_max":         "choose a smaller size or raise the space's max_resource_size setting",
	"version_not_deployable":   "choose a version that finished building and has a release tag; run 'harness list vibeapp_version <app-id>'",
	"no_rollback_target":       "deploy at least two successful versions before rolling back",
	"invalid_framework":        "use vite, nextjs, cra, sveltekit, or static",
	"database_not_supported":   "choose a database listed as supported by the app source summary",
	"approval_already_decided": "the gate already has the opposite decision; follow the run to see its outcome",
	"approval_not_pending":     "wait until the run is WAITING at the selected gate, then retry",
	"deployment_not_gated":     "follow the deployment and retry only while its selected gate is waiting",
}

func getVibeJSON(ctx *cmdctx.Ctx, path string) (any, error) {
	apiClient := client.New(ctx)
	apiClient.NoAccountID = true
	raw, _, err := apiClient.Get(path, nil)
	if err != nil {
		return nil, decodeVibeError(err)
	}
	return raw, nil
}

func postVibeJSON(ctx *cmdctx.Ctx, path string, body any) (any, error) {
	apiClient := client.New(ctx)
	apiClient.NoAccountID = true
	raw, _, err := apiClient.Post(path, nil, body)
	if err != nil {
		return nil, decodeVibeError(err)
	}
	return raw, nil
}

func patchVibeJSON(ctx *cmdctx.Ctx, path string, body any) (any, error) {
	apiClient := client.New(ctx)
	apiClient.NoAccountID = true
	raw, _, err := apiClient.Patch(path, nil, body)
	if err != nil {
		return nil, decodeVibeError(err)
	}
	return raw, nil
}

func isVibeErrorCode(err error, code string) bool {
	var apiErr *ApiError
	return errors.As(err, &apiErr) && apiErr.Code == code
}

// vibeConflictRetry bounds retries while the service settles the previous run.
var vibeConflictRetry = struct {
	interval time.Duration
	attempts int
	sleep    func(context.Context, time.Duration) bool
}{interval: 5 * time.Second, attempts: 9, sleep: sleepForVibeRunPoll}

type vibeRunFinishedCheck func() (bool, error)

func retryVibeTransientConflict(ctx context.Context, out io.Writer, fn func() (any, error), latestRunFinished vibeRunFinishedCheck) (any, error) {
	for attempt := 1; ; attempt++ {
		raw, err := fn()
		if err == nil || attempt >= vibeConflictRetry.attempts {
			return raw, err
		}
		var apiErr *ApiError
		transient := errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict && apiErr.Code == "conflict"
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict && apiErr.Code == "deploy_in_progress" && latestRunFinished != nil {
			finished, checkErr := latestRunFinished()
			transient = checkErr == nil && finished
		}
		if !transient {
			return raw, err
		}
		if attempt == 1 {
			fmt.Fprintln(out, "the previous run is still settling; retrying...")
		}
		if !vibeConflictRetry.sleep(ctx, vibeConflictRetry.interval) {
			return raw, err
		}
	}
}

func vibeLatestRunFinished(ctx *cmdctx.Ctx, spaceID, appID string) vibeRunFinishedCheck {
	return func() (bool, error) {
		apiClient := client.New(ctx)
		apiClient.NoAccountID = true
		raw, _, err := apiClient.Get(spacePath(spaceID)+"/apps/"+appID+"/versions", map[string]string{"size": "1"})
		if err != nil {
			return false, decodeVibeError(err)
		}
		var page struct {
			Content []struct {
				DeploymentID string `json:"deploymentId"`
				OnboardingID string `json:"onboardingId"`
			} `json:"content"`
		}
		if err := decodeInto(raw, &page); err != nil {
			return false, fmt.Errorf("parsing latest version: %w", err)
		}
		if len(page.Content) == 0 {
			return false, fmt.Errorf("latest version was not returned")
		}
		latest := page.Content[0]
		owner, runID := vibeRunDeployment, latest.DeploymentID
		if runID == "" {
			owner, runID = vibeRunOnboarding, latest.OnboardingID
		}
		if runID == "" {
			return false, fmt.Errorf("latest version has no deployment or onboarding id")
		}
		raw, err = getVibeJSON(ctx, vibeRunPath(spaceID, appID, owner, runID)+"/status")
		if err != nil {
			return false, err
		}
		var status struct {
			Status string `json:"status"`
		}
		if err := decodeInto(raw, &status); err != nil {
			return false, fmt.Errorf("parsing latest run status: %w", err)
		}
		return status.Status == "SUCCESS" || status.Status == "FAILED", nil
	}
}

func decodeVibeError(err error) error {
	var clientErr *client.APIError
	if !errors.As(err, &clientErr) {
		return err
	}
	var apiErr ApiError
	if json.Unmarshal(clientErr.Body, &apiErr) != nil || apiErr.Code == "" || apiErr.Message == "" {
		return err
	}
	apiErr.Hint = apiErrorHints[apiErr.Code]
	if clientErr.Status == http.StatusBadRequest && apiErr.Code == "invalid_request" && strings.Contains(clientErr.URL, "/subdomain") {
		apiErr.Hint = "use a lowercase DNS label starting with a letter, at most 26 characters, with only letters, digits, and hyphens"
	}
	if clientErr.Status == http.StatusForbidden && strings.Contains(clientErr.URL, "/security-approvals") {
		apiErr.Hint = "security gate decisions require the core_account_edit permission"
	}
	return &apiErr
}

// decodeInto re-marshals a generically-decoded API response (map[string]any, as
// returned by pkg/client) into a concrete struct, so callers get typed field access.
func decodeInto(raw any, out any) error {
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// vibeappUIURL builds the Vibe UI link for a Vibe App, e.g.
// "https://<host>/ng/account/<account>/all/vibe-mode/rvc/apps/<app-id>". Not
// org/project-scoped. Empty if ctx.Auth has no UI URL (e.g. PAT auth without an
// SSO-derived subdomain).
func vibeappUIURL(ctx *cmdctx.Ctx, appID string) string {
	base := ctx.Auth.UIUrl
	if base == "" {
		base = ctx.Auth.APIUrl
	}
	if base == "" || ctx.Auth.AccountID == "" {
		return ""
	}
	return strings.TrimSuffix(base, "/") + "/ng/account/" + ctx.Auth.AccountID + "/all/vibe-mode/rvc/apps/" + appID
}
