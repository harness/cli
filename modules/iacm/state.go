// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package iacm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/console"
	"github.com/harness/cli/v3/pkg/logstream"
)

const (
	updateStateMoveHandlerID            = "update_state_move"
	updateStateReplaceProviderHandlerID = "update_state_replace_provider"
	deleteStateHandlerID                = "delete_state"
	createStateHandlerID                = "create_state"
)

// stateOperationExecution is the pipeline execution started to run a state
// operation. Nothing is persisted server-side: this execution, and its own
// terminal status, is the entire record of what ran.
type stateOperationExecution struct {
	PipelineIdentifier   string `json:"pipeline_identifier"`
	PipelineExecutionID  string `json:"pipeline_execution_id"`
	PipelineExecutionURL string `json:"pipeline_execution_url"`
}

// ---- handlers ----

func updateStateMoveHandler(ctx *cmdctx.Ctx) error {
	source := cmdctx.GetString(ctx.FlagValues, "source")
	destination := cmdctx.GetString(ctx.FlagValues, "destination")
	force := cmdctx.GetBool(ctx.FlagValues, "force")

	return runStateOperation(ctx, stateOperationRequest{
		opType:           "mv",
		args:             map[string]any{"source": source, "destination": destination},
		description:      fmt.Sprintf("Move %s to %s", source, destination),
		previewAddresses: []string{source},
		force:            force,
	})
}

func updateStateReplaceProviderHandler(ctx *cmdctx.Ctx) error {
	from := cmdctx.GetString(ctx.FlagValues, "from")
	to := cmdctx.GetString(ctx.FlagValues, "to")
	force := cmdctx.GetBool(ctx.FlagValues, "force")

	return runStateOperation(ctx, stateOperationRequest{
		opType:      "replace_provider",
		args:        map[string]any{"from": from, "to": to},
		description: fmt.Sprintf("Replace provider %s with %s across the workspace's state", from, to),
		force:       force,
	})
}

func deleteStateHandler(ctx *cmdctx.Ctx) error {
	addresses := cmdctx.GetStringSlice(ctx.FlagValues, "address")
	force := cmdctx.GetBool(ctx.FlagValues, "force")

	return runStateOperation(ctx, stateOperationRequest{
		opType:           "rm",
		args:             map[string]any{"addresses": addresses},
		description:      fmt.Sprintf("Remove %d resource(s) from state: %s", len(addresses), strings.Join(addresses, ", ")),
		previewAddresses: addresses,
		force:            force,
	})
}

func createStateHandler(ctx *cmdctx.Ctx) error {
	address := cmdctx.GetString(ctx.FlagValues, "address")
	resourceID := cmdctx.GetString(ctx.FlagValues, "resource-id")
	force := cmdctx.GetBool(ctx.FlagValues, "force")

	return runStateOperation(ctx, stateOperationRequest{
		opType:      "import",
		args:        map[string]any{"address": address, "resource_id": resourceID},
		description: fmt.Sprintf("Import %s into %s", resourceID, address),
		force:       force,
	})
}

// ---- shared orchestration ----

type stateOperationRequest struct {
	opType      string
	args        map[string]any
	description string
	// previewAddresses, when non-empty, are looked up against the workspace's
	// current state snapshot and printed before the confirmation prompt - rm
	// and mv act on resources that are already tracked, so showing what is
	// there (or warning that it is not) catches a typo before it reaches the
	// pipeline. import and replace_provider have no such "already there"
	// check to make (import's whole point is a resource not yet in state).
	previewAddresses []string
	force            bool
}

func runStateOperation(ctx *cmdctx.Ctx, req stateOperationRequest) error {
	workspaceID, orgID, projectID, err := resolveStateWorkspace(ctx)
	if err != nil {
		return err
	}
	a := ctx.Auth

	bgCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigs
		fmt.Println("\nInterrupted. Cleaning up...")
		cancel()
	}()

	// Fail before anything runs: --ui needs a terminal, and a run started by
	// a command that cannot show it would be left unwatched.
	if err := requireTTYForUI(ctx); err != nil {
		return err
	}

	hc := &http.Client{Timeout: 60 * time.Second}

	if len(req.previewAddresses) > 0 {
		if err := previewStateAddresses(ctx, req.previewAddresses); err != nil {
			return err
		}
	}

	fmt.Println(req.description)
	if !req.force && !console.PromptYesNo("Do you want to continue?") {
		return errors.New("canceled")
	}

	fmt.Println("Creating state operation...")
	op, err := createStateOperation(bgCtx, hc, a, orgID, projectID, workspaceID, req.opType, req.args)
	if err != nil {
		return fmt.Errorf("creating state operation: %w", err)
	}

	execURL := op.PipelineExecutionURL
	if execURL != "" {
		if !strings.HasPrefix(execURL, "http") {
			execURL = "https://" + execURL
		}
		fmt.Printf("Pipeline execution: %s\n", execURL)
	}

	if cmdctx.GetBool(ctx.FlagValues, "ui") {
		return openLogViewer(ctx, op.PipelineIdentifier, op.PipelineExecutionID)
	}

	if !cmdctx.GetBool(ctx.FlagValues, "follow") {
		fmt.Printf("State operation started. Watch the logs with: harness get execution_log %s/%s --follow\n",
			op.PipelineIdentifier, op.PipelineExecutionID)
		return nil
	}

	fmt.Println("\n=== Pipeline Execution Logs ===")
	// Same follower execute pipeline uses: nil keeps the pipeline module's base skip set.
	return logstream.FollowMulti(ctx, op.PipelineExecutionID, "", "", logstream.MultiStyleMarkers, nil)
}

// rememberedStateWorkspace is the workspace the running command resolved. The
// interactive list view opens each row through get state with fresh flags, so
// it needs the workspace the list was resolved with.
var rememberedStateWorkspace string

// resolveStateWorkspace returns the workspace and scope for a state command.
// The commands are no_auth so that org and project from
// .harness/workspace.yaml count before scope is validated; this resolves auth
// itself, as the plan commands do.
func resolveStateWorkspace(ctx *cmdctx.Ctx) (workspaceID, orgID, projectID string, err error) {
	workspaceID = cmdctx.GetString(ctx.FlagValues, "workspace")
	if workspaceID == "" {
		workspaceID = rememberedStateWorkspace
	}

	var cfg *workspaceConfig
	if workspaceID == "" {
		if _, statErr := os.Stat(filepath.Join(".harness", "workspace.yaml")); os.IsNotExist(statErr) {
			return "", "", "", errors.New("workspace is required: pass --workspace <id> or add .harness/workspace.yaml")
		}
		cfg, err = loadWorkspaceConfig()
		if err != nil {
			return "", "", "", err
		}
		workspaceID = cfg.Workspace
		if workspaceID == "" {
			return "", "", "", errors.New("workspace is required: pass --workspace <id> or set workspace_id in .harness/workspace.yaml")
		}
		fmt.Fprintf(os.Stderr, "Using workspace from .harness/workspace.yaml: %s\n", workspaceID)
	}

	if ctx.Auth == nil {
		a, err := resolveWorkspaceAuth(ctx, cfg)
		if err != nil {
			return "", "", "", err
		}
		ctx.Auth = a
	}
	rememberedStateWorkspace = workspaceID
	return workspaceID, ctx.Auth.OrgID, ctx.Auth.ProjectID, nil
}

// ---- API helpers ----

// previewStateAddresses prints the resources a move or remove will touch.
// It reads the same workspace resources list as list state and get state.
func previewStateAddresses(ctx *cmdctx.Ctx, addresses []string) error {
	entries, err := loadStateEntries(ctx)
	if err != nil {
		return fmt.Errorf("checking current state: %w", err)
	}
	for _, addr := range addresses {
		found := false
		for _, e := range entries {
			if !matchesStateAddress(e.address, addr) {
				continue
			}
			found = true
			fmt.Printf("  %s (%s)\n", e.address, e.res.Type)
		}
		if !found {
			fmt.Printf("warning: no resource matching %q found in the current state\n", addr)
		}
	}
	return nil
}

// matchesStateAddress reports whether Terraform would act on address when
// given target: the address itself, each indexed instance of it, and
// everything beneath it when it names a module or resource. A sibling that
// only shares a name prefix, such as web_old for web, is not a match.
func matchesStateAddress(address, target string) bool {
	return address == target ||
		strings.HasPrefix(address, target+"[") ||
		strings.HasPrefix(address, target+".")
}

func createStateOperation(ctx context.Context, hc *http.Client, a *auth.ResolvedAuth, org, project, workspaceID, opType string, args map[string]any) (*stateOperationExecution, error) {
	path := fmt.Sprintf("/gateway/iacm/api/orgs/%s/projects/%s/workspaces/%s/state-operations", org, project, workspaceID)
	body := map[string]any{"operation": map[string]any{"type": opType, "value": args}}
	var exec stateOperationExecution
	if err := doIACM(ctx, hc, a, "POST", path, body, &exec); err != nil {
		return nil, err
	}
	return &exec, nil
}
