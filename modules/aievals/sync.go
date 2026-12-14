// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path"
	"strings"
	"unicode"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/registry"
	"github.com/harness/cli/v3/pkg/spec"
)

var agentRegistrationEndpoint = spec.EndpointSpec{
	Method:      http.MethodPost,
	Path:        "/gateway/ai-evals/api/v1/orgs/{{auth.org}}/projects/{{auth.project}}/git/register-agent",
	NoAccountID: true,
	RequestHeaders: map[string]string{
		"Harness-Account": "auth.account",
	},
	BodyParams: map[string]string{
		"git_source.connector_ref": `flags["connector-ref"]`,
		"git_source.repo":          `flags.repo`,
		"git_source.branch":        `flags.branch`,
		"git_source.file_path":     `flags.file`,
		"register_monitors":        `flags["register-monitors"]`,
	},
}

const agentOutcomeUnknown = "Registration outcome unknown; check registration before an explicit retry. Monitor enrollment was not requested; refresh status was not checked."

func registerAgentWorkflow(ctx *cmdctx.Ctx) error {
	return registerAgent(ctx, os.Stdout)
}

func registerAgent(ctx *cmdctx.Ctx, out io.Writer) error {
	for _, name := range []string{"register-monitors", "preview-request"} {
		if value, present := ctx.FlagValues[name]; present {
			if _, ok := value.(bool); !ok {
				return errors.New("Agent registration requires boolean monitor and preview flags.")
			}
		}
	}
	registerMonitors := cmdctx.GetBool(ctx.FlagValues, "register-monitors")
	monitorStatus := "Monitor enrollment was not requested"
	resultScope := "registration only; not monitor enrollment"
	outcomeUnknown := agentOutcomeUnknown
	if registerMonitors {
		monitorStatus = "Monitor source enrollment was requested"
		resultScope = "registration and monitor source enrollment"
		outcomeUnknown = "Registration outcome unknown; check registration before an explicit retry. " + monitorStatus + "; refresh status was not checked."
	}
	if ctx.Id != "" || ctx.ParentId != "" || len(ctx.Args) != 0 {
		return errors.New("Agent registration does not accept positional arguments.")
	}
	if ctx.FormatFlags.OutFile != "" || ctx.FormatFlags.Raw || (ctx.FormatFlags.Format != "" && ctx.FormatFlags.Format != "text" && ctx.FormatFlags.Format != "json") {
		return errors.New("Agent registration supports only text or JSON output to stdout.")
	}
	connector := cmdctx.GetString(ctx.FlagValues, "connector-ref")
	repo := cmdctx.GetString(ctx.FlagValues, "repo")
	branch := cmdctx.GetString(ctx.FlagValues, "branch")
	filePath := cmdctx.GetString(ctx.FlagValues, "file")
	if !safeCoordinate(connector) || !safeCoordinate(repo) || !safeBranch(branch) || !safeRepoPath(filePath) {
		return errors.New("Agent registration requires valid Git connector, repository, branch, and repository-relative file path.")
	}
	for _, name := range []string{"profile", "org", "project"} {
		if value, present := ctx.FlagValues[name]; present {
			if text, ok := value.(string); !ok || (ctx.ProvidedFlags[name] && strings.TrimSpace(text) == "") {
				return errors.New("Agent registration requires valid credentials and account, organization, and project scope.")
			}
		} else if ctx.ProvidedFlags[name] {
			return errors.New("Agent registration requires valid credentials and account, organization, and project scope.")
		}
	}
	profile := cmdctx.GetString(ctx.FlagValues, "profile")
	org := cmdctx.GetString(ctx.FlagValues, "org")
	project := cmdctx.GetString(ctx.FlagValues, "project")
	scoped := *ctx
	scoped.FlagValues = maps.Clone(ctx.FlagValues)
	if scoped.FlagValues == nil {
		scoped.FlagValues = make(map[string]any)
	}
	scoped.FlagValues["register-monitors"] = registerMonitors
	if scoped.Context == nil {
		scoped.Context = context.Background()
	}
	if scoped.Auth == nil || profile != "" {
		resolved, err := auth.ResolveWithOverrides(profile, org, project)
		if err != nil {
			return errors.New("Agent registration requires valid credentials and account, organization, and project scope.")
		}
		scoped.Auth = resolved
	} else {
		resolved := *scoped.Auth
		if org != "" {
			resolved.OrgID = org
		}
		if project != "" {
			resolved.ProjectID = project
		}
		scoped.Auth = &resolved
	}
	scope := scoped.ScopedAuth()
	if !safeScope(scope.AccountID) || !safeScope(scope.OrgID) || !safeScope(scope.ProjectID) {
		return errors.New("Agent registration requires valid account, organization, and project scope.")
	}
	if ctx.RequestPreview != nil || cmdctx.GetBool(ctx.FlagValues, "preview-request") {
		if ctx.RequestPreview != nil {
			out = ctx.RequestPreview
		}
		var err error
		if ctx.FormatFlags.Format == "json" {
			err = json.NewEncoder(out).Encode(struct {
				Status string `json:"status"`
				Detail string `json:"detail"`
			}{"preview", "Registration request preview (not sent). " + monitorStatus + "."})
		} else {
			_, err = io.WriteString(out, "Registration request preview (not sent). "+monitorStatus+".\n")
		}
		if err != nil {
			return errors.New("Unable to write registration preview.")
		}
		return nil
	}

	scoped.SensitiveHTTP = true
	result, err := registry.CallEndpoint(&scoped, &agentRegistrationEndpoint)
	if err != nil {
		if errors.Is(err, client.ErrSensitiveSSORefreshUnsupported) {
			return errors.New("Registration was not sent; refresh credentials first. Monitor enrollment was not requested; refresh status was not checked.")
		}
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Status >= 400 && apiErr.Status < 500 && apiErr.Status != http.StatusRequestTimeout {
			return fmt.Errorf("Registration failed (HTTP %d); %s; refresh status was not checked.", apiErr.Status, strings.ToLower(monitorStatus))
		}
		return errors.New(outcomeUnknown)
	}
	registered, failed, warnings, ok := agentRegistrationCounts(result)
	if !ok || (registered == 0 && failed == 0) {
		return errors.New(outcomeUnknown)
	}
	status := "registered"
	if failed > 0 {
		status = "partial_failure"
		if registered == 0 {
			status = "total_failure"
		}
	}
	if ctx.FormatFlags.Format == "json" {
		err = json.NewEncoder(out).Encode(struct {
			Status     string `json:"status"`
			Scope      string `json:"scope"`
			Registered int    `json:"registered_count"`
			Failed     int    `json:"failed_count"`
			Warnings   int    `json:"warning_count"`
			Refresh    string `json:"refresh_status"`
		}{status, resultScope, registered, failed, warnings, "not checked"})
	} else {
		_, err = fmt.Fprintf(out, "%s: %s; registered: %d, failed: %d, warnings: %d; refresh status was not checked.\n", resultScope, status, registered, failed, warnings)
	}
	if err != nil {
		return errors.New("Unable to write registration result; check registration before an explicit retry.")
	}
	if failed > 0 {
		if registered == 0 {
			return fmt.Errorf("Registration failed for all entities; %s; refresh status was not checked.", strings.ToLower(monitorStatus))
		}
		return fmt.Errorf("Registration partially failed; %s; refresh status was not checked.", strings.ToLower(monitorStatus))
	}
	return nil
}

func safeScope(value string) bool {
	if value == "" || value == "." || value == ".." {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

func safeCoordinate(value string) bool {
	if value == "" || strings.TrimSpace(value) != value {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || !unicode.IsPrint(r) || r == '\\' {
			return false
		}
	}
	return true
}

func safeBranch(value string) bool {
	if !safeCoordinate(value) || strings.HasPrefix(value, "-") || strings.HasSuffix(value, ".") || strings.Contains(value, "..") || strings.Contains(value, "@{") || value == "@" || strings.ContainsAny(value, " ~^:?*[") {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func safeRepoPath(value string) bool {
	if !safeCoordinate(value) || strings.HasPrefix(value, "/") || strings.Contains(value, ":") || path.Clean(value) != value {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func agentRegistrationCounts(value any) (int, int, int, bool) {
	result, ok := value.(map[string]any)
	if !ok {
		return 0, 0, 0, false
	}
	name, ok := result["agent_name"].(string)
	if !ok || !meaningfulEntityString(name) || result["monitor_plan"] != nil {
		return 0, 0, 0, false
	}
	registered, ok1 := result["registered_entities"].([]any)
	failed, ok2 := result["failed_entities"].([]any)
	warnings, ok3 := result["warnings"].([]any)
	if !ok1 || !ok2 || !ok3 {
		return 0, 0, 0, false
	}
	for _, item := range registered {
		entity, ok := item.(map[string]any)
		if !ok || !hasStringFields(entity, "entity_type", "entity_id", "name", "file_path") {
			return 0, 0, 0, false
		}
		switch entity["entity_type"] {
		case "target", "dataset", "metric_set", "eval", "suite":
		default:
			return 0, 0, 0, false
		}
		if _, ok := entity["created"].(bool); !ok {
			return 0, 0, 0, false
		}
	}
	for _, item := range failed {
		entity, ok := item.(map[string]any)
		if !ok || !hasStringFields(entity, "entity_type", "file_path", "reason") {
			return 0, 0, 0, false
		}
		if entity["entity_type"] != "eval" && entity["entity_type"] != "suite" {
			return 0, 0, 0, false
		}
	}
	for _, warning := range warnings {
		if _, ok := warning.(string); !ok {
			return 0, 0, 0, false
		}
	}
	return len(registered), len(failed), len(warnings), true
}

func hasStringFields(value map[string]any, fields ...string) bool {
	for _, field := range fields {
		text, ok := value[field].(string)
		if !ok || !meaningfulEntityString(text) {
			return false
		}
	}
	return true
}

func meaningfulEntityString(value string) bool {
	if strings.TrimSpace(value) == "" {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}
