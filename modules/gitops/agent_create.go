// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/console"
)

const createAgentWorkflowID = "gitops_agent_create"

func executeGitopsAgentCreate(ctx *cmdctx.Ctx) error {
	if err := validateAgentCreateInput(ctx); err != nil {
		return err
	}
	cs := ctx.Resolver.GetSpec("create", "gitops_agent")
	if cs == nil || cs.Endpoint == nil {
		return errors.New("no spec found for create gitops_agent")
	}
	result, err := ctx.Resolver.RunEndpoint(ctx, cs.Endpoint)
	if err != nil {
		return err
	}
	created, _ := result.(map[string]any)
	agentID, _ := created["identifier"].(string)
	if agentID == "" || cmdctx.GetBool(ctx.FlagValues, "no-install") {
		return nil
	}

	method := cmdctx.GetString(ctx.FlagValues, "install")
	if method == "" {
		apply := cmdctx.GetBool(ctx.FlagValues, "apply")
		if !shouldPromptAgentInstall(ctx) || (!apply && !console.PromptYesNo("Install the agent now?")) {
			return nil
		}
		def := "helm"
		if apply {
			def = "yaml"
		}
		answer, err := console.ReadPrompt("Install method ("+strings.Join(installMethodNames, "/")+")", def)
		if _, ok := installRoutes[answer]; err != nil || !ok {
			console.Warningf("Not installing: %q is not one of %s. Run: harness execute gitops_agent:install %s",
				answer, strings.Join(installMethodNames, ", "), agentID)
			return nil
		}
		method = answer
	}

	flags := maps.Clone(ctx.FlagValues)
	delete(flags, "file")
	flags["method"] = method
	if node, ok := created["disasterRecoveryNode"].(map[string]any); ok {
		if id, _ := node["identifier"].(string); id != "" {
			flags["dr-id"] = id
		}
	}
	ctx.FlagValues = flags
	ctx.Id = agentID
	return executeAgentInstall(ctx)
}

func validateAgentCreateInput(ctx *cmdctx.Ctx) error {
	if cmdctx.GetBool(ctx.FlagValues, "no-install") && cmdctx.GetString(ctx.FlagValues, "install") != "" {
		return errors.New("--install and --no-install cannot be combined")
	}
	if cmdctx.GetBool(ctx.FlagValues, "apply") && cmdctx.GetBool(ctx.FlagValues, "no-install") {
		return errors.New("--apply and --no-install cannot be combined")
	}
	if m := cmdctx.GetString(ctx.FlagValues, "install"); m != "" {
		if _, ok := installRoutes[m]; !ok {
			return fmt.Errorf("invalid --install %q: must be one of %s", m, strings.Join(installMethodNames, ", "))
		}
	}
	if cmdctx.GetBool(ctx.FlagValues, "apply") {
		m := cmdctx.GetString(ctx.FlagValues, "install")
		if m == "helm" || (m == "" && !shouldPromptAgentInstall(ctx)) {
			return errors.New("--apply requires --install yaml or --install operator (without --install, a terminal is needed to ask)")
		}
	}
	if cmdctx.GetString(ctx.FlagValues, "file") != "" {
		if len(ctx.SetArgs) > 0 {
			return errors.New("-f and --set cannot be combined: put every field in the file")
		}
		return nil
	}
	_, hasID := ctx.SetArgs["dr_id"]
	_, hasType := ctx.SetArgs["dr_type"]
	if hasID != hasType {
		return errors.New("--set dr_id and dr_type must be given together")
	}
	return nil
}

func shouldPromptAgentInstall(ctx *cmdctx.Ctx) bool {
	return console.IsBothTTY() && shouldPromptAutocreateWatch(ctx)
}
