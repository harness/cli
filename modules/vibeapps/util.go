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

func isVibeErrorCode(err error, code string) bool {
	var apiErr *ApiError
	return errors.As(err, &apiErr) && apiErr.Code == code
}

// vibeConflictRetry bounds the retry of the generic 409 "conflict" that the
// service returns while the previous run is still settling (seen right after an
// onboarding approval and right after a deploy). Specific 409 codes such as
// deploy_in_progress are real conflicts and are never retried.
var vibeConflictRetry = struct {
	interval time.Duration
	attempts int
	sleep    func(context.Context, time.Duration) bool
}{interval: 5 * time.Second, attempts: 9, sleep: sleepForVibeRunPoll}

func retryVibeTransientConflict(ctx context.Context, out io.Writer, fn func() (any, error)) (any, error) {
	for attempt := 1; ; attempt++ {
		raw, err := fn()
		if err == nil || !isVibeErrorCode(err, "conflict") || attempt >= vibeConflictRetry.attempts {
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
