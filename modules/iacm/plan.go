// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package iacm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/console"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/logstream"
)

const executeWorkspaceHandlerID = "execute_workspace"
const executeWorkspaceSynthHandlerID = "execute_workspace_synth"
const executeWorkspaceDiffHandlerID = "execute_workspace_diff"

// Remote execution operations. plan is the Terraform/OpenTofu default;
// synth and diff run the awscdk workspace's default pipeline of that name.
const (
	operationPlan  = "plan"
	operationSynth = "synth"
	operationDiff  = "diff"
)

// workspaceConfig mirrors the .harness/workspace.yaml file.
type workspaceConfig struct {
	Org       string `yaml:"org_id"`
	Project   string `yaml:"project_id"`
	Workspace string `yaml:"workspace_id"`
}

type workspace struct {
	Account          string                              `json:"account"`
	Org              string                              `json:"org"`
	Project          string                              `json:"project"`
	Identifier       string                              `json:"identifier"`
	RepositoryPath   string                              `json:"repository_path,omitempty"`
	DefaultPipelines map[string]*defaultPipelineOverride `json:"default_pipelines"`
}

type defaultPipelineOverride struct {
	ProjectPipeline   *string `json:"project_pipeline,omitempty"`
	WorkspacePipeline *string `json:"workspace_pipeline,omitempty"`
}

type remoteExecution struct {
	ID                   string `json:"id"`
	PipelineExecutionID  string `json:"pipeline_execution_id"`
	PipelineExecutionURL string `json:"pipeline_execution_url"`
}

type iacmAPIError struct {
	Message string `json:"message"`
}

func (e *iacmAPIError) Error() string { return e.Message }

// ---- handler ----

func executeWorkspaceHandler(ctx *cmdctx.Ctx) error {
	return runWorkspaceExecution(ctx, operationPlan)
}

func executeWorkspaceSynthHandler(ctx *cmdctx.Ctx) error {
	return runWorkspaceExecution(ctx, operationSynth)
}

func executeWorkspaceDiffHandler(ctx *cmdctx.Ctx) error {
	return runWorkspaceExecution(ctx, operationDiff)
}

func runWorkspaceExecution(ctx *cmdctx.Ctx, operation string) error {
	workspaceID := ctx.Id
	var cfg *workspaceConfig
	if workspaceID == "" {
		var err error
		cfg, err = loadWorkspaceConfig()
		if err != nil {
			return err
		}
		workspaceID = cfg.Workspace
		fmt.Printf("Using workspace from .harness/workspace.yaml: %s\n", workspaceID)
	}
	if workspaceID == "" {
		return errors.New("workspace-id is required (pass as argument or set in .harness/workspace.yaml)")
	}

	a, err := resolveWorkspaceAuth(ctx, cfg)
	if err != nil {
		return err
	}
	ctx.Auth = a
	orgID, projectID := a.OrgID, a.ProjectID

	// Fail before the source is zipped and uploaded.
	if err := requireTTYForUI(ctx); err != nil {
		return err
	}

	targets := cmdctx.GetStringSlice(ctx.FlagValues, "target")
	replacements := cmdctx.GetStringSlice(ctx.FlagValues, "replace")
	force := cmdctx.GetBool(ctx.FlagValues, "force")

	bgCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigs
		fmt.Println("\nInterrupted. Cleaning up...")
		cancel()
	}()

	hc := &http.Client{Timeout: 60 * time.Second}
	return executePlan(bgCtx, ctx, hc, a, orgID, projectID, workspaceID, operation, targets, replacements, force)
}

func loadWorkspaceConfig() (*workspaceConfig, error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("getting working directory: %w", err)
	}
	data, err := os.ReadFile(filepath.Join(wd, ".harness", "workspace.yaml"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, errors.New("workspace not found: pass a <workspace-id> argument or add .harness/workspace.yaml")
		}
		return nil, fmt.Errorf("reading workspace config: %w", err)
	}
	var cfg workspaceConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing workspace config: %w", err)
	}
	return &cfg, nil
}

func executePlan(
	bgCtx context.Context,
	cmdCtx *cmdctx.Ctx,
	hc *http.Client,
	a *auth.ResolvedAuth,
	orgID, projectID, workspaceID, operation string,
	targets, replacements []string,
	force bool,
) error {
	fmt.Println("Fetching workspace information...")
	ws, err := getWorkspace(bgCtx, hc, a, orgID, projectID, workspaceID)
	if err != nil {
		return fmt.Errorf("fetching workspace: %w", err)
	}
	fmt.Printf("Workspace found: %s\n", ws.Identifier)

	defaultPipeline, err := getDefaultPipeline(ws.DefaultPipelines, operation)
	if err != nil {
		return err
	}
	fmt.Printf("Default pipeline: %s\n", defaultPipeline)

	wd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("getting working directory: %w", err)
	}
	repoRoot, warning, err := resolveRepoRoot(wd, ws)
	if err != nil {
		return err
	}
	fmt.Println(warning)

	if !force && !console.PromptYesNo("Do you want to continue?") {
		return errors.New("canceled")
	}

	fmt.Println("Zipping source code...")
	zipData, err := zipSourceCode(repoRoot, operation)
	if err != nil {
		return fmt.Errorf("zipping source code: %w", err)
	}
	fmt.Printf("Source code zipped (%d bytes)\n", len(zipData))

	customArgs := map[string][]string{}
	if len(targets) > 0 {
		customArgs["target"] = targets
	}
	if len(replacements) > 0 {
		customArgs["replace"] = replacements
	}

	fmt.Println("Creating remote execution...")
	exec, err := createRemoteExecution(bgCtx, hc, a, orgID, projectID, workspaceID, customArgs)
	if err != nil {
		return fmt.Errorf("creating remote execution: %w", err)
	}

	fmt.Println("Uploading source code...")
	exec, err = uploadRemoteExecution(bgCtx, hc, a, orgID, projectID, workspaceID, exec.ID, zipData)
	if err != nil {
		return fmt.Errorf("uploading source code: %w", err)
	}

	fmt.Println("Triggering pipeline execution...")
	exec, err = triggerRemoteExecution(bgCtx, hc, a, orgID, projectID, workspaceID, exec.ID, operation)
	if err != nil {
		return fmt.Errorf("triggering execution: %w", err)
	}
	execURL := iacmExecutionURL(a, orgID, projectID, defaultPipeline, exec.PipelineExecutionID)
	if execURL == "" {
		// Fall back to whatever the API returned if we lack the pieces to build our own link.
		execURL = exec.PipelineExecutionURL
		if execURL != "" && !strings.HasPrefix(execURL, "http") {
			execURL = "https://" + execURL
		}
	}
	fmt.Printf("Pipeline execution: %s\n", execURL)

	if cmdctx.GetBool(cmdCtx.FlagValues, "ui") {
		return openLogViewer(cmdCtx, defaultPipeline, exec.PipelineExecutionID)
	}
	fmt.Println("\n=== Pipeline Execution Logs ===")
	return logstream.FollowMulti(cmdCtx, exec.PipelineExecutionID, "", "", logstream.MultiStyleMarkers, map[string]bool{
		"IACMIntegrationStageStepPMS": true,
		"IACMPrepareExecution":        true,
	})
}

// ---- API helpers ----

func apiURL(a *auth.ResolvedAuth, path string) string {
	return a.APIUrl + path
}

// iacmExecutionURL builds a module-scoped IaCM execution link directly, since the
// pipeline_execution_url returned by the remote-executions API points at the unified
// pipeline view instead of the IaCM module view (PL-75485). Returns "" if any required
// piece is missing, so callers can fall back to the API-provided URL.
func iacmExecutionURL(a *auth.ResolvedAuth, org, project, pipelineID, executionID string) string {
	if a == nil || a.AccountID == "" || pipelineID == "" || executionID == "" {
		return ""
	}
	uiBase := a.UIUrl
	if uiBase == "" {
		uiBase = a.APIUrl
	}
	if uiBase == "" {
		return ""
	}
	return fmt.Sprintf("%s/ng/account/%s/module/iacm/orgs/%s/projects/%s/pipelines/%s/deployments/%s/pipeline",
		strings.TrimRight(uiBase, "/"), a.AccountID, org, project, pipelineID, executionID)
}

func doIACM(ctx context.Context, hc *http.Client, a *auth.ResolvedAuth, method, path string, body any, out any) error {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, apiURL(a, path), bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("x-api-key", a.PATToken)
	req.Header.Set("harness-account", a.AccountID)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiErr iacmAPIError
		if json.Unmarshal(respBody, &apiErr) == nil && apiErr.Message != "" {
			return fmt.Errorf("API error %d: %s", resp.StatusCode, apiErr.Message)
		}
		return fmt.Errorf("API error %d: %s", resp.StatusCode, string(respBody))
	}
	if out != nil && len(respBody) > 0 {
		return json.Unmarshal(respBody, out)
	}
	return nil
}

func getWorkspace(ctx context.Context, hc *http.Client, a *auth.ResolvedAuth, org, project, workspaceID string) (*workspace, error) {
	path := fmt.Sprintf("/gateway/iacm/api/orgs/%s/projects/%s/workspaces/%s", org, project, workspaceID)
	var ws workspace
	if err := doIACM(ctx, hc, a, "GET", path, nil, &ws); err != nil {
		return nil, err
	}
	return &ws, nil
}

func createRemoteExecution(ctx context.Context, hc *http.Client, a *auth.ResolvedAuth, org, project, workspaceID string, customArgs map[string][]string) (*remoteExecution, error) {
	path := fmt.Sprintf("/gateway/iacm/api/orgs/%s/projects/%s/workspaces/%s/remote-executions", org, project, workspaceID)
	body := map[string]any{"custom_arguments": customArgs}
	var exec remoteExecution
	if err := doIACM(ctx, hc, a, "POST", path, body, &exec); err != nil {
		return nil, err
	}
	return &exec, nil
}

func uploadRemoteExecution(ctx context.Context, hc *http.Client, a *auth.ResolvedAuth, org, project, workspaceID, execID string, data []byte) (*remoteExecution, error) {
	path := fmt.Sprintf("/gateway/iacm/api/orgs/%s/projects/%s/workspaces/%s/remote-executions/%s/upload", org, project, workspaceID, execID)

	h := sha256.New()
	h.Write(data)
	checksum := fmt.Sprintf("sha256=%x", h.Sum(nil))

	req, err := http.NewRequestWithContext(ctx, "POST", apiURL(a, path), bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-api-key", a.PATToken)
	req.Header.Set("harness-account", a.AccountID)
	req.Header.Set("Content-Digest", checksum)
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("upload error %d: %s", resp.StatusCode, string(body))
	}
	var exec remoteExecution
	if err := json.Unmarshal(body, &exec); err != nil {
		return nil, err
	}
	return &exec, nil
}

// resolveWorkspaceAuth resolves auth itself (the commands are no_auth) so that
// org and project from .harness/workspace.yaml count before scope is validated.
func resolveWorkspaceAuth(ctx *cmdctx.Ctx, cfg *workspaceConfig) (*auth.ResolvedAuth, error) {
	a, err := auth.LoadWithOverrides(
		cmdctx.GetString(ctx.FlagValues, "profile"),
		cmdctx.GetString(ctx.FlagValues, "org"),
		cmdctx.GetString(ctx.FlagValues, "project"),
	)
	if err != nil {
		return nil, err
	}
	applyWorkspaceScope(a, cfg)
	if err := requireWorkspaceScope(a, cfg != nil); err != nil {
		return nil, err
	}
	if err := auth.Validate(a); err != nil {
		return nil, err
	}
	return a, nil
}

func requireWorkspaceScope(a *auth.ResolvedAuth, readWorkspaceFile bool) error {
	var missing []string
	if a.OrgID == "" {
		missing = append(missing, "org")
	}
	if a.ProjectID == "" {
		missing = append(missing, "project")
	}
	if len(missing) == 0 {
		return nil
	}
	hint := fmt.Sprintf("pass --org/--project, set %s/%s, or run 'harness auth setscope'", hbase.EnvOrg, hbase.EnvProject)
	if readWorkspaceFile {
		hint = "set org_id/project_id in .harness/workspace.yaml, " + hint
	}
	return fmt.Errorf("%s not set: %s", strings.Join(missing, " and "), hint)
}

// applyWorkspaceScope copies org and project from the workspace file onto the
// auth used by later calls, including the log viewer. A local copy would start
// the run in one scope and then ask for its logs in another.
func applyWorkspaceScope(a *auth.ResolvedAuth, cfg *workspaceConfig) (orgID, projectID string) {
	if a == nil {
		return "", ""
	}
	orgID, projectID = a.OrgID, a.ProjectID
	if cfg == nil {
		return orgID, projectID
	}
	if cfg.Org != "" {
		a.OrgID = cfg.Org
		orgID = cfg.Org
	}
	if cfg.Project != "" {
		a.ProjectID = cfg.Project
		projectID = cfg.Project
	}
	return orgID, projectID
}

// remoteExecutionExecutePath is the execute call. plan is the server default
// for Terraform and OpenTofu, so that query is omitted and older servers keep
// working. synth and diff must name the operation.
func remoteExecutionExecutePath(org, project, workspaceID, execID, operation string) string {
	path := fmt.Sprintf("/gateway/iacm/api/orgs/%s/projects/%s/workspaces/%s/remote-executions/%s/execute", org, project, workspaceID, execID)
	if operation != operationPlan {
		path += "?operation=" + url.QueryEscape(operation)
	}
	return path
}

func triggerRemoteExecution(ctx context.Context, hc *http.Client, a *auth.ResolvedAuth, org, project, workspaceID, execID, operation string) (*remoteExecution, error) {
	path := remoteExecutionExecutePath(org, project, workspaceID, execID, operation)
	var exec remoteExecution
	if err := doIACM(ctx, hc, a, "POST", path, nil, &exec); err != nil {
		return nil, err
	}
	return &exec, nil
}

// ---- workspace helpers ----

func getDefaultPipeline(pipelines map[string]*defaultPipelineOverride, operation string) (string, error) {
	noPipeline := fmt.Errorf("workspace has no default pipeline configured for '%s'", operation)
	dp, ok := pipelines[operation]
	if !ok || dp == nil {
		return "", noPipeline
	}
	if dp.WorkspacePipeline != nil {
		return *dp.WorkspacePipeline, nil
	}
	if dp.ProjectPipeline != nil {
		return *dp.ProjectPipeline, nil
	}
	return "", noPipeline
}

func resolveRepoRoot(wd string, ws *workspace) (string, string, error) {
	if ws.RepositoryPath == "" {
		return wd, fmt.Sprintf("No folder path configured; uploading: %s", wd), nil
	}
	repoPath := filepath.Clean(ws.RepositoryPath)
	cleanWD := filepath.Clean(wd)

	if strings.HasSuffix(cleanWD, repoPath) {
		root := filepath.Clean(strings.TrimSuffix(cleanWD, ws.RepositoryPath))
		if _, err := os.Stat(root); err != nil {
			return "", "", fmt.Errorf("finding repo root: %w", err)
		}
		return root, fmt.Sprintf("Folder path: %s\nUploading: %s", repoPath, root), nil
	}
	candidate := filepath.Join(wd, repoPath)
	if _, err := os.Stat(candidate); os.IsNotExist(err) {
		return "", "", fmt.Errorf("configured folder path %q not found in current directory", repoPath)
	}
	return wd, fmt.Sprintf("Folder path: %s\nUploading: %s", repoPath, wd), nil
}

var skipDirs = map[string]bool{
	".git":       true,
	".terraform": true,
}

// cdkSkippedDirs are dependency and build output folders that the remote
// pipeline regenerates, so synth and diff uploads leave them out.
var cdkSkippedDirs = map[string]bool{"node_modules": true, "cdk.out": true}

func isStateFile(name string) bool {
	return strings.HasSuffix(name, ".tfstate") || strings.HasSuffix(name, ".tfstate.backup")
}

func zipSourceCode(root, operation string) ([]byte, error) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	err := filepath.Walk(root, func(path string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if fi.IsDir() {
			if skipDirs[fi.Name()] || (operation != operationPlan && cdkSkippedDirs[fi.Name()]) {
				return filepath.SkipDir
			}
			return nil
		}
		if isStateFile(fi.Name()) {
			return nil
		}
		hdr := &tar.Header{
			Name:    rel,
			Size:    fi.Size(),
			Mode:    int64(fi.Mode()),
			ModTime: fi.ModTime(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("creating archive: %w", err)
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// requireTTYForUI rejects --ui when there is no terminal to draw it in.
func requireTTYForUI(ctx *cmdctx.Ctx) error {
	if cmdctx.GetBool(ctx.FlagValues, "ui") && !console.IsBothTTY() {
		return errors.New("--ui requires an interactive terminal (both stdin and stdout must be a TTY)")
	}
	return nil
}

// pipelineLogHandlerID is the pipeline module's "get execution_log" workflow.
const pipelineLogHandlerID = "pipeline:get_pipeline_log"

// openLogViewer opens the interactive log viewer that
// "harness get execution_log <pipeline>/<execution-id> --ui" shows.
func openLogViewer(ctx *cmdctx.Ctx, pipelineID, executionID string) error {
	ctx.Id = pipelineID + "/" + executionID
	ctx.FlagValues = map[string]any{"ui": true}
	if err := ctx.Resolver.RunUIHandler(ctx, pipelineLogHandlerID); err != nil {
		return fmt.Errorf("opening the log viewer: %w (watch the run with: harness get execution_log %s --ui)", err, ctx.Id)
	}
	return nil
}
