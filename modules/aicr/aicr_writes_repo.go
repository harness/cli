// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aicr

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/format"
	"github.com/harness/cli/v3/pkg/registry"
)

const (
	startAICRReviewWorkflowID        = "start_aicr_review"
	enableAICRRepositoryWorkflowID   = "enable_aicr_repository"
	disableAICRRepositoryWorkflowID  = "disable_aicr_repository"
	dismissAICRFindingWorkflowID     = "dismiss_aicr_finding"
	undoDismissAICRFindingWorkflowID = "undo_dismiss_aicr_finding"

	aicrRepoEnableTextFormatterID  = "aicr_repo_enable_text"
	aicrRepoDisableTextFormatterID = "aicr_repo_disable_text"
	aicrDismissTextFormatterID     = "aicr_dismiss_text"
	aicrUndoDismissTextFormatterID = "aicr_undo_dismiss_text"

	maxDismissNoteBytes = 1000
)

var dismissReasons = []string{"not_a_real_problem", "intended_behaviour", "accepted_risk"}

func registerAICRRepoWrites(reg registry.ModuleRegistrar) {
	reg.RegisterWorkflow(startAICRReviewWorkflowID, startAICRReviewWorkflow)
	reg.RegisterWorkflow(enableAICRRepositoryWorkflowID, enableAICRRepositoryWorkflow)
	reg.RegisterWorkflow(disableAICRRepositoryWorkflowID, disableAICRRepositoryWorkflow)
	reg.RegisterWorkflow(dismissAICRFindingWorkflowID, dismissAICRFindingWorkflow)
	reg.RegisterWorkflow(undoDismissAICRFindingWorkflowID, undoDismissAICRFindingWorkflow)

	reg.RegisterTextFormatter(aicrRepoEnableTextFormatterID, aicrRepoEnableTextFormatter)
	reg.RegisterTextFormatter(aicrRepoDisableTextFormatterID, aicrRepoDisableTextFormatter)
	reg.RegisterTextFormatter(aicrDismissTextFormatterID, aicrDismissTextFormatter)
	reg.RegisterTextFormatter(aicrUndoDismissTextFormatterID, aicrUndoDismissTextFormatter)
}

func aicrRepoEnableTextFormatter(w io.Writer, d cmdctx.DataAccessor) error {
	m := mapOf(d.GetData())
	fmt.Fprintln(w, "\nEnabled AI code review")
	format.WriteLabeledValues(w, []format.LabeledValue{
		{Label: "Repo", Value: str(m["repo_path"])},
		{Label: "Trigger Created", Value: str(m["trigger_created"])},
		{Label: "Setting Enabled", Value: str(m["setting_enabled"])},
		{Label: "Linked Repo", Value: str(m["linked_repo"])},
	})
	return nil
}

func aicrRepoDisableTextFormatter(w io.Writer, d cmdctx.DataAccessor) error {
	m := mapOf(d.GetData())
	fmt.Fprintln(w, "\nDisabled AI code review")
	items := []format.LabeledValue{{Label: "Repo", Value: str(m["repo_path"])}}
	if v, ok := m["ai_pullreq_review_enabled"]; ok {
		items = append(items, format.LabeledValue{Label: "AI Review Enabled", Value: str(v)})
	}
	format.WriteLabeledValues(w, items)
	return nil
}

func aicrDismissTextFormatter(w io.Writer, d cmdctx.DataAccessor) error {
	m := mapOf(d.GetData())
	fmt.Fprintln(w, "\nDismissed finding")
	items := []format.LabeledValue{
		{Label: "Finding Key", Value: str(m["finding_key"])},
		{Label: "Reason", Value: str(m["reason"])},
	}
	if note := str(m["note"]); note != "" {
		items = append(items, format.LabeledValue{Label: "Note", Value: note})
	}
	format.WriteLabeledValues(w, items)
	return nil
}

func aicrUndoDismissTextFormatter(w io.Writer, d cmdctx.DataAccessor) error {
	m := mapOf(d.GetData())
	fmt.Fprintln(w, "\nRestored finding")
	format.WriteLabeledValues(w, []format.LabeledValue{
		{Label: "Finding Key", Value: str(m["finding_key"])},
		{Label: "Dismissed", Value: str(m["dismissed"])},
	})
	return nil
}

func codeSettingsGeneralPath(repo string) string {
	return "/gateway/code/api/v1/repos/" + escapeRepoPath(repo) + "/+/settings/general"
}

func aicrPRIDs(ctx *cmdctx.Ctx) (repo, pr string, err error) {
	if err := aicrIDsValidator(ctx, cmdctx.EndpointRequest{}); err != nil {
		return "", "", err
	}
	return ctx.Ids["repo_path"], ctx.Ids["pr_number"], nil
}

func startAICRReviewWorkflow(ctx *cmdctx.Ctx) error {
	repo, pr, err := aicrPRIDs(ctx)
	if err != nil {
		return err
	}
	c := client.New(ctx)
	settings, _, err := c.Get(codeSettingsGeneralPath(repo), nil)
	if err != nil && !isNotFound(err) {
		return err
	}
	// Only an explicit false blocks the start; anything else is left to the backend.
	if enabled, ok := mapOf(settings)["ai_pullreq_review_enabled"].(bool); err == nil && ok && !enabled {
		return aicrNotEnabledError(repo)
	}
	raw, _, err := c.Post("/gateway/aicr/api/v1/pullreqs/"+pr+"/review/start", map[string]string{"repo_path": repo}, nil)
	if isNotFound(err) {
		err = fmt.Errorf("cannot start a review for %s: %w", repo, err)
	}
	return finishWrite(ctx, "execute", "aicr_review:start", raw, projectReviewStatus, err)
}

func enableAICRRepositoryWorkflow(ctx *cmdctx.Ctx) error {
	rp, err := splitRepoPath(ctx.Ids["repo_path"])
	if err != nil {
		return err
	}
	body := map[string]any{
		"type":         "harness_code",
		"repositories": []any{map[string]any{"repo_path": rp.Full}},
	}
	raw, _, err := client.New(ctx).Post("/gateway/aicr/api/v2/onboard", map[string]string{"space_path": rp.SpacePath}, body)
	var result map[string]any
	if err == nil {
		var warning string
		if result, warning, err = checkOnboardResult(rp.Full, raw); warning != "" {
			fmt.Fprintln(os.Stderr, "warning: "+warning)
		}
	}
	return finishWrite(ctx, "update", "aicr_repository:enable", result, nil, err)
}

// checkOnboardResult validates the per-repository outcome of /v2/onboard, which
// answers 200 even when a repository failed.
func checkOnboardResult(repo string, raw any) (map[string]any, string, error) {
	repos, _ := mapOf(raw)["repositories"].([]any)
	if len(repos) == 0 {
		return nil, "", fmt.Errorf("enabling AI code review for %s returned no repository result", repo)
	}
	var entry map[string]any
	for _, r := range repos {
		e, ok := r.(map[string]any)
		if !ok {
			return nil, "", fmt.Errorf("enabling AI code review for %s returned a malformed repository result", repo)
		}
		if e["repo_path"] == repo {
			entry = e
		}
	}
	if entry == nil {
		return nil, "", fmt.Errorf("enabling AI code review for %s returned a result for a different repository", repo)
	}
	if msg, _ := entry["error"].(string); msg != "" {
		return nil, "", fmt.Errorf("enabling AI code review for %s failed: %s", repo, msg)
	}
	result := pick(entry, "repo_path", "trigger_created", "setting_enabled", "linked_repo")
	if enabled, _ := entry["setting_enabled"].(bool); !enabled {
		return result, fmt.Sprintf("the review setting for %s was not turned on, so reviews will not start; re-run `harness update aicr_repository:enable %s` or check with `harness get repo_settings:general`", repo, repo), nil
	}
	return result, "", nil
}

func disableAICRRepositoryWorkflow(ctx *cmdctx.Ctx) error {
	rp, err := splitRepoPath(ctx.Ids["repo_path"])
	if err != nil {
		return err
	}
	if err := repoExists(ctx, rp.Full); errors.Is(err, errNoRepository) {
		return fmt.Errorf("%s is not a Harness Code repository", rp.Full)
	} else if err != nil {
		return err
	}
	raw, _, err := client.New(ctx).Patch(codeSettingsGeneralPath(rp.Full), nil, map[string]any{"ai_pullreq_review_enabled": false})
	result := map[string]any{"repo_path": rp.Full}
	if err == nil {
		var confirmed bool
		if confirmed, err = checkDisableResult(rp.Full, raw); confirmed {
			result["ai_pullreq_review_enabled"] = false
			fmt.Fprintln(os.Stderr, "review triggers removed; configuration, rules and history are kept")
		} else if err == nil {
			fmt.Fprintln(os.Stderr, "warning: result unknown; check with harness get repo_settings:general "+rp.Full)
		}
	}
	return finishWrite(ctx, "update", "aicr_repository:disable", result, nil, err)
}

func checkDisableResult(repo string, raw any) (confirmed bool, err error) {
	enabled, ok := mapOf(raw)["ai_pullreq_review_enabled"].(bool)
	if ok && enabled {
		return false, fmt.Errorf("disable did not take effect for %s", repo)
	}
	return ok, nil
}

// validateFindingKey rejects empty and dot path segments so url.PathEscape cannot
// produce a /../ traversal segment inside the finding URL.
func validateFindingKey(key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", errors.New("--key must not be empty")
	}
	if key == "." || key == ".." {
		return "", fmt.Errorf("invalid --key %q: must not be . or ..", key)
	}
	return key, nil
}

// validateDismissInput limits the note by bytes, as the backend does, not characters.
func validateDismissInput(key, reason, note string) (string, string, error) {
	key, err := validateFindingKey(key)
	if err != nil {
		return "", "", err
	}
	if !slices.Contains(dismissReasons, reason) {
		return "", "", fmt.Errorf("--reason must be one of %s, got %q", strings.Join(dismissReasons, ", "), reason)
	}
	note = strings.TrimSpace(note)
	if len(note) > maxDismissNoteBytes {
		return "", "", fmt.Errorf("--note must be at most %d bytes, got %d", maxDismissNoteBytes, len(note))
	}
	return key, note, nil
}

func aicrFindingPath(pr, key, action string) string {
	return "/gateway/aicr/api/v1/pullreqs/" + pr + "/findings/" + url.PathEscape(key) + "/" + action
}

func dismissAICRFindingWorkflow(ctx *cmdctx.Ctx) error {
	repo, pr, err := aicrPRIDs(ctx)
	if err != nil {
		return err
	}
	reason := cmdctx.GetString(ctx.FlagValues, "reason")
	key, note, err := validateDismissInput(cmdctx.GetString(ctx.FlagValues, "key"), reason, cmdctx.GetString(ctx.FlagValues, "note"))
	if err != nil {
		return err
	}
	body := map[string]any{"reason": reason}
	if note != "" {
		body["note"] = note
	}
	raw, _, err := client.New(ctx).Post(aicrFindingPath(pr, key, "dismiss"), map[string]string{"repo_path": repo}, body)
	if e := apiError(err); e != nil && e.Status == http.StatusConflict && strings.Contains(strings.ToLower(e.Msg), "already dismissed") {
		err = fmt.Errorf("finding %s is already dismissed", key)
	}
	return finishWrite(ctx, "update", "aicr_finding:dismiss", raw, func(v any) any {
		return pick(mapOf(v), "finding_key", "reason", "note", "dismissed")
	}, err)
}

func undoDismissAICRFindingWorkflow(ctx *cmdctx.Ctx) error {
	repo, pr, err := aicrPRIDs(ctx)
	if err != nil {
		return err
	}
	key, err := validateFindingKey(cmdctx.GetString(ctx.FlagValues, "key"))
	if err != nil {
		return err
	}
	_, _, err = client.New(ctx).Post(aicrFindingPath(pr, key, "undo"), map[string]string{"repo_path": repo}, nil)
	if e := apiError(err); e != nil && e.Status == http.StatusNotFound && strings.Contains(strings.ToLower(e.Msg), "is not dismissed") {
		err = fmt.Errorf("finding %s is not dismissed", key)
	}
	if err == nil {
		fmt.Fprintf(os.Stderr, "Restored finding %s; grade, verdict and gates are recalculated right away.\n", key)
	}
	return finishWrite(ctx, "update", "aicr_finding:undo_dismiss", map[string]any{"finding_key": key, "dismissed": false}, nil, err)
}
