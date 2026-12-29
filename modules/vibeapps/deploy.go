// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/console"
	"github.com/harness/cli/v3/pkg/hlog"
)

const vibeappDeployWorkflowID = "vibeapp_deploy"

const vibeappLinkFile = ".harness/vibeapp.yaml"

// vibeappLink mirrors the .harness/vibeapp.yaml link file written by
// "execute vibeapp:deploy" and "pull vibeapp" to remember which Vibe App a
// local directory is linked to.
type vibeappLink struct {
	SpaceID  string `yaml:"space_id,omitempty"`
	AppID    string `yaml:"app_id"`
	SourceID string `yaml:"source_id,omitempty"`
}

// loadVibeappLink reads root's link file. A nil, nil return means no link file exists.
func loadVibeappLink(root string) (*vibeappLink, error) {
	path := filepath.Join(root, vibeappLinkFile)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	var link vibeappLink
	if err := yaml.Unmarshal(data, &link); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	return &link, nil
}

// writeVibeappLink writes root's link file and best-effort ensures .harness/ is
// gitignored. Gitignore bookkeeping failures are only warned about, not fatal —
// the link file itself is what matters for future deploys.
func writeVibeappLink(root, spaceID, appID, sourceID string) error {
	return writeVibeappLinkWithRename(root, spaceID, appID, sourceID, os.Rename)
}

func writeVibeappLinkWithRename(root, spaceID, appID, sourceID string, rename func(string, string) error) error {
	dir := filepath.Join(root, ".harness")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating .harness directory: %w", err)
	}
	data, err := yaml.Marshal(&vibeappLink{SpaceID: spaceID, AppID: appID, SourceID: sourceID})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".vibeapp-*.yaml")
	if err != nil {
		return fmt.Errorf("creating temporary link file: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()
	if err := tmp.Chmod(0o644); err != nil {
		return fmt.Errorf("setting temporary link file permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("writing temporary link file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing temporary link file: %w", err)
	}
	if err := rename(tmpPath, filepath.Join(dir, "vibeapp.yaml")); err != nil {
		return fmt.Errorf("replacing %s: %w", vibeappLinkFile, err)
	}
	hlog.Debug("wrote vibeapp link file", "path", filepath.Join(root, vibeappLinkFile), "space_id", spaceID, "app_id", appID, "source_id", sourceID)
	if err := ensureHarnessGitignored(root); err != nil {
		fmt.Fprintf(os.Stderr, "warning: %v\n", err)
	}
	return nil
}

// ensureHarnessGitignored appends ".harness/" to root's .gitignore (creating it if
// missing) unless an existing rule already covers it, per `git check-ignore`.
func ensureHarnessGitignored(root string) error {
	if gitCheckIgnore(root, ".harness") {
		return nil
	}
	gitignorePath := filepath.Join(root, ".gitignore")
	existing, err := os.ReadFile(gitignorePath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("reading .gitignore: %w", err)
	}
	content := string(existing)
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	content += ".harness/\n"
	if err := os.WriteFile(gitignorePath, []byte(content), 0o644); err != nil {
		return fmt.Errorf("writing .gitignore: %w", err)
	}
	return nil
}

func gitCheckIgnore(root, target string) bool {
	cmd := exec.Command("git", "-C", root, "check-ignore", "-q", target)
	return cmd.Run() == nil
}

// gitProjectRoot resolves the git working tree root for the current directory, so
// "execute vibeapp:deploy" packages the whole project even when run from a subdirectory.
func gitProjectRoot() (string, error) {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("not inside a git working tree (required for 'execute vibeapp:deploy'): %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// alwaysExcludedPaths are dropped from the deploy zip regardless of .gitignore
// contents (or absence): .git and .harness are CLI/VCS bookkeeping, not app source,
// and node_modules is a hard blacklist against oversized/misconfigured-gitignore zips.
var alwaysExcludedPaths = []string{".git/", ".harness/", "node_modules/"}

func isAlwaysExcluded(relPath string) bool {
	slashed := filepath.ToSlash(relPath)
	for _, prefix := range alwaysExcludedPaths {
		dir := strings.TrimSuffix(prefix, "/")
		if slashed == dir || strings.HasPrefix(slashed, prefix) {
			return true
		}
	}
	return false
}

// gitDeployFiles lists the files "execute vibeapp:deploy" should zip: tracked plus
// untracked-but-not-ignored files (so .gitignore, including nested/global excludes,
// is honored with no reimplementation of ignore logic), minus alwaysExcludedPaths.
func gitDeployFiles(root string) ([]string, error) {
	out, err := exec.Command("git", "-C", root, "ls-files", "-c", "-o", "--exclude-standard").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	var files []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || isAlwaysExcluded(line) {
			continue
		}
		files = append(files, line)
	}
	return files, nil
}

// deployFileStats is the local, read-only "what would get zipped" summary printed
// before every deploy (including --check) so a human/agent can sanity-check the file
// count and size before anything is uploaded.
type deployFileStats struct {
	Files      []string
	TotalBytes int64
}

// computeDeployFileStats runs gitDeployFiles and stats each entry (rather than
// actually zipping) to report count/size cheaply and identically for --check and a
// real deploy.
func computeDeployFileStats(root string) (*deployFileStats, error) {
	files, err := gitDeployFiles(root)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no files to deploy: 'git ls-files' returned nothing under %s (everything gitignored?)", root)
	}
	var total int64
	for _, rel := range files {
		fi, err := os.Lstat(filepath.Join(root, rel))
		if err != nil {
			return nil, fmt.Errorf("stat %q: %w", rel, err)
		}
		if fi.Mode().IsRegular() {
			total += fi.Size()
		}
	}
	return &deployFileStats{Files: files, TotalBytes: total}, nil
}

// zipProjectDirFiles zips root's already-resolved deployable files (per
// computeDeployFileStats/gitDeployFiles) in memory.
func zipProjectDirFiles(root string, files []string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, rel := range files {
		if err := addFileToZip(zw, root, rel); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("finalizing zip: %w", err)
	}
	return buf.Bytes(), nil
}

func addFileToZip(zw *zip.Writer, root, rel string) error {
	fullPath := filepath.Join(root, rel)
	fi, err := os.Lstat(fullPath)
	if err != nil {
		return fmt.Errorf("stat %q: %w", rel, err)
	}
	if !fi.Mode().IsRegular() {
		return nil
	}
	w, err := zw.Create(filepath.ToSlash(rel))
	if err != nil {
		return fmt.Errorf("creating zip entry %q: %w", rel, err)
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return fmt.Errorf("opening %q: %w", rel, err)
	}
	defer f.Close()
	if _, err := io.Copy(w, f); err != nil {
		return fmt.Errorf("writing zip entry %q: %w", rel, err)
	}
	return nil
}

type vibeappDetail struct {
	ID            string      `json:"id"`
	Identifier    string      `json:"identifier"`
	Name          string      `json:"name"`
	Status        string      `json:"status"`
	PreviewURL    string      `json:"previewUrl"`
	ProductionURL string      `json:"productionUrl"`
	RepositoryURL string      `json:"repositoryUrl"`
	Source        *vibeSource `json:"source"`
}

// getVibeappByID fetches an app by id in spaceID. A nil, nil return means the app doesn't exist.
func getVibeappByID(ctx *cmdctx.Ctx, spaceID, id string) (*vibeappDetail, error) {
	raw, err := getVibeJSON(ctx, spacePath(spaceID)+"/apps/"+id)
	if err != nil {
		var apiErr *ApiError
		var clientErr *client.APIError
		if (errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound) ||
			(errors.As(err, &clientErr) && clientErr.Status == http.StatusNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("fetching app %s: %w", id, err)
	}
	var app vibeappDetail
	if err := decodeInto(raw, &app); err != nil {
		return nil, fmt.Errorf("parsing app response: %w", err)
	}
	if app.ID == "" {
		return nil, fmt.Errorf("app response had no app id")
	}
	return &app, nil
}

func createVibeappForDeploy(ctx *cmdctx.Ctx, spaceID, name, description string) (*vibeappDetail, *vibeSourceVersion, error) {
	body := map[string]any{"name": name, "includeUpload": true, "source": "zip"}
	if description != "" {
		body["description"] = description
	}
	raw, err := postVibeJSON(ctx, spacePath(spaceID)+"/apps", body)
	if err != nil {
		return nil, nil, fmt.Errorf("creating app: %w", err)
	}
	var app vibeappDetail
	if err := decodeInto(raw, &app); err != nil {
		return nil, nil, fmt.Errorf("parsing create-app response: %w", err)
	}
	if app.ID == "" || app.Source == nil || app.Source.ID == "" || len(app.Source.Versions) == 0 {
		return nil, nil, fmt.Errorf("create-app response did not include an app, source, and initial source version")
	}
	version := &app.Source.Versions[0]
	if version.ID == "" || version.Upload.URL == "" {
		return nil, nil, fmt.Errorf("create-app response did not include the initial version upload")
	}
	return &app, version, nil
}

// deployPlanKind is the action "execute vibeapp:deploy" will take against the
// Vibe Mode app, per the id-vs-link-file overwrite-semantics table.
type deployPlanKind string

const (
	deployPlanCreate       deployPlanKind = "create"        // no id, no (live) link: create a brand-new app
	deployPlanRecreateLink deployPlanKind = "recreate-link" // no id, link present but app is gone: create a new app, replacing the stale link
	deployPlanReuse        deployPlanKind = "reuse"         // linked app (matches explicit id if one was given): push a new version to it, no prompt
	deployPlanAdopt        deployPlanKind = "adopt"         // explicit id, no link file, app exists: prompt (unless --force), then link it
)

// deployPlan is the fully-resolved, side-effect-free description of what a deploy
// will do to the app side of things — computed identically for a real deploy and for
// --check, so --check can't drift from what actually happens.
type deployPlan struct {
	Kind    deployPlanKind
	AppID   string // set for Reuse/Adopt; empty for Create/RecreateLink
	AppName string // best-effort, from the GET; empty if not fetched (Create) or unknown
	App     *vibeappDetail
}

// resolveDeployPlan implements the id-vs-link-file overwrite-semantics table for
// "execute vibeapp:deploy" as a pure read (only GETs, no writes/prompts), so it can
// back both --check and the real deploy path. It errors exactly when a real deploy
// would hard-error: an explicitly-passed id that doesn't exist, or one that conflicts
// with an existing link file.
func resolveDeployPlan(ctx *cmdctx.Ctx, spaceID, explicitID string, link *vibeappLink) (*deployPlan, error) {
	if explicitID != "" && link != nil && explicitID != link.AppID {
		return nil, fmt.Errorf("this directory is linked to Vibe App %s (%s), which differs from the id passed (%s); remove %s if you meant to switch apps", link.AppID, vibeappLinkFile, explicitID, vibeappLinkFile)
	}

	appID := explicitID
	if appID == "" && link != nil {
		appID = link.AppID
	}
	if appID == "" {
		return &deployPlan{Kind: deployPlanCreate}, nil
	}

	app, err := getVibeappByID(ctx, spaceID, appID)
	if err != nil {
		return nil, err
	}
	if app == nil {
		if explicitID != "" {
			return nil, fmt.Errorf("vibe app %s not found in space %s", explicitID, spaceID)
		}
		return &deployPlan{Kind: deployPlanRecreateLink}, nil
	}
	kind := deployPlanReuse
	if link == nil {
		kind = deployPlanAdopt
	}
	return &deployPlan{Kind: kind, AppID: app.ID, AppName: app.Name, App: app}, nil
}

// describeDeployPlan renders plan as the human-readable line printed for both --check
// and a real deploy, before anything happens.
func describeDeployPlan(plan *deployPlan, link *vibeappLink, force bool) string {
	switch plan.Kind {
	case deployPlanCreate:
		return "Plan: no linked app found — will create a new Vibe App"
	case deployPlanRecreateLink:
		return fmt.Sprintf("Plan: %s points at Vibe App %s, which no longer exists — will create a new Vibe App and replace the link", vibeappLinkFile, link.AppID)
	case deployPlanReuse:
		return fmt.Sprintf("Plan: will push a new source version to linked Vibe App %s (%s) and trigger a run", plan.AppID, plan.AppName)
	case deployPlanAdopt:
		adoption := "prompt to adopt it"
		if force {
			adoption = "adopt it"
		}
		return fmt.Sprintf("Plan: Vibe App %s (%s) already exists — will %s, link this directory to it, push a new source version, and trigger a run", plan.AppID, plan.AppName, adoption)
	default:
		return "Plan: unknown"
	}
}

type vibeappDeployAppResult struct {
	ID         string `json:"id"`
	Identifier string `json:"identifier,omitempty"`
	Name       string `json:"name,omitempty"`
	Status     string `json:"status,omitempty"`
	SourceID   string `json:"sourceId,omitempty"`
}

type vibeappDeployConfigSummary struct {
	File                 string `json:"file,omitempty"`
	EnvironmentVariables int    `json:"environmentVariables,omitempty"`
	Secrets              int    `json:"secrets,omitempty"`
}

type vibeappDeployCheckResult struct {
	SpaceID     string                      `json:"spaceId"`
	ProjectRoot string                      `json:"projectRoot"`
	PlanKind    deployPlanKind              `json:"planKind"`
	App         *vibeappDeployAppResult     `json:"app,omitempty"`
	FileCount   int                         `json:"fileCount"`
	TotalBytes  int64                       `json:"totalBytes"`
	Name        string                      `json:"name"`
	Framework   string                      `json:"framework,omitempty"`
	Database    string                      `json:"database,omitempty"`
	Config      *vibeappDeployConfigSummary `json:"config,omitempty"`
}

type vibeappDeployResult struct {
	vibeRunFollowResult
	SpaceID       string `json:"spaceId"`
	SourceID      string `json:"sourceId"`
	Started       bool   `json:"started"`
	ExistingRun   bool   `json:"existingRun"`
	FollowCommand string `json:"followCommand,omitempty"`
}

func newVibeappDeployConfigSummary(ctx *cmdctx.Ctx) *vibeappDeployConfigSummary {
	summary := &vibeappDeployConfigSummary{
		File:                 cmdctx.GetString(ctx.FlagValues, "config-file"),
		EnvironmentVariables: len(cmdctx.GetStringSlice(ctx.FlagValues, "env-var")),
		Secrets:              len(cmdctx.GetStringSlice(ctx.FlagValues, "secret")),
	}
	if summary.File == "" && summary.EnvironmentVariables == 0 && summary.Secrets == 0 {
		return nil
	}
	return summary
}

func newVibeappDeployCheckResult(spaceID, root, name, framework, database string, stats *deployFileStats, plan *deployPlan, link *vibeappLink, ctx *cmdctx.Ctx) *vibeappDeployCheckResult {
	result := &vibeappDeployCheckResult{
		SpaceID: spaceID, ProjectRoot: root, PlanKind: plan.Kind,
		FileCount: len(stats.Files), TotalBytes: stats.TotalBytes,
		Name: name, Framework: framework, Database: database,
		Config: newVibeappDeployConfigSummary(ctx),
	}
	if plan.App != nil {
		result.App = &vibeappDeployAppResult{
			ID: plan.App.ID, Identifier: plan.App.Identifier, Name: plan.App.Name, Status: plan.App.Status,
		}
		if plan.App.Source != nil {
			result.App.SourceID = plan.App.Source.ID
		}
	} else if plan.AppID != "" {
		result.App = &vibeappDeployAppResult{ID: plan.AppID, Name: plan.AppName}
	} else if plan.Kind == deployPlanRecreateLink && link != nil {
		result.App = &vibeappDeployAppResult{ID: link.AppID, SourceID: link.SourceID}
	}
	return result
}

type vibeappDeployOptions struct {
	out                 io.Writer
	errOut              io.Writer
	follow              func(vibeRunOwner, string, string, followVibeRunOptions) error
	summaryTimeout      time.Duration
	summaryPollInterval time.Duration
}

func vibeappDeployWorkflow(ctx *cmdctx.Ctx) error {
	err := vibeappDeploy(ctx, vibeappDeployOptions{})
	if errors.Is(err, client.ErrRequestPreviewed) {
		return nil
	}
	return err
}

func vibeappDeploy(ctx *cmdctx.Ctx, opts vibeappDeployOptions) error {
	if opts.out == nil {
		opts.out = os.Stdout
	}
	if opts.errOut == nil {
		opts.errOut = os.Stderr
	}
	if opts.follow == nil {
		opts.follow = func(owner vibeRunOwner, appID, runID string, followOpts followVibeRunOptions) error {
			followOpts.Out = opts.out
			followOpts.ErrOut = opts.errOut
			return followVibeRun(ctx, owner, appID, runID, followOpts)
		}
	}
	if opts.summaryTimeout == 0 {
		opts.summaryTimeout = 2 * time.Minute
	}
	if opts.summaryPollInterval == 0 {
		opts.summaryPollInterval = 3 * time.Second
	}
	jsonOutput := ctx.FormatFlags.Format == "json"
	output := opts.out
	if jsonOutput {
		opts.out = io.Discard
		opts.errOut = io.Discard
	}

	if err := requireGit(); err != nil {
		return err
	}
	root, err := gitProjectRoot()
	if err != nil {
		return err
	}
	fmt.Fprintf(opts.errOut, "Project root: %s\n", root)
	if _, err := os.Stat(filepath.Join(root, ".gitignore")); os.IsNotExist(err) {
		fmt.Fprintf(opts.errOut, "warning: no .gitignore found at %s — everything under the project root not already tracked by git will be zipped and uploaded\n", root)
	}

	spaceID := cmdctx.GetString(ctx.FlagValues, "space")
	if spaceID == "" || spaceID == "auto" {
		return fmt.Errorf("vibe space was not resolved")
	}
	configs, configRequested, err := readVibeDeployConfigs(ctx)
	if err != nil {
		return err
	}
	link, err := loadVibeappLink(root)
	if err != nil {
		return err
	}
	if ctx.ProvidedFlags["space"] && link != nil && link.SpaceID != "" && link.SpaceID != spaceID {
		return fmt.Errorf("--space %s conflicts with %s, which links this directory to space %s", spaceID, vibeappLinkFile, link.SpaceID)
	}

	stats, err := computeDeployFileStats(root)
	if err != nil {
		return err
	}
	fmt.Fprintf(opts.errOut, "Files to deploy: %d (%s)\n", len(stats.Files), formatBytes(stats.TotalBytes))

	plan, err := resolveDeployPlan(ctx, spaceID, ctx.Id, link)
	if err != nil {
		return err
	}
	fmt.Fprintf(opts.errOut, "Space: %s\n", spaceID)
	fmt.Fprintln(opts.errOut, describeDeployPlan(plan, link, cmdctx.GetBool(ctx.FlagValues, "force")))
	onboardingRequired := plan.Kind == deployPlanCreate || plan.Kind == deployPlanRecreateLink || plan.App.Status == "PENDING_ONBOARDING"
	if !onboardingRequired && plan.App.Status == "FAILED" {
		onboardingRequired, err = failedFirstVibeOnboarding(ctx, spaceID, plan.App.ID)
		if err != nil {
			return err
		}
	}
	if configRequested && !onboardingRequired {
		return fmt.Errorf("config flags are only supported for a first onboarding; use 'harness update vibeapp_config <app-id> --env <env>' for an existing app")
	}
	name := cmdctx.GetString(ctx.FlagValues, "name")
	if name == "" {
		name = filepath.Base(root)
	}
	framework := cmdctx.GetString(ctx.FlagValues, "framework")
	database := cmdctx.GetString(ctx.FlagValues, "database")
	if cmdctx.GetBool(ctx.FlagValues, "check") {
		if jsonOutput {
			return writeVibeJSON(output, newVibeappDeployCheckResult(spaceID, root, name, framework, database, stats, plan, link, ctx))
		}
		return nil
	}

	if plan.Kind == deployPlanAdopt && !cmdctx.GetBool(ctx.FlagValues, "force") {
		question := fmt.Sprintf("Vibe App %s (%s) already exists — deploying will push a new version and trigger a run. Continue?", plan.AppID, plan.AppName)
		if !console.PromptYesNo(question) {
			return fmt.Errorf("canceled")
		}
	}

	zipData, err := zipProjectDirFiles(root, stats.Files)
	if err != nil {
		return err
	}
	tmpPath, err := writeTempZip(zipData)
	if err != nil {
		return err
	}
	defer os.Remove(tmpPath)

	noFollow := cmdctx.GetBool(ctx.FlagValues, "no-follow")

	var app *vibeappDetail
	var version *vibeSourceVersion
	if plan.Kind == deployPlanCreate || plan.Kind == deployPlanRecreateLink {
		fmt.Fprintln(opts.errOut, "Creating a new Vibe App...")
		app, version, err = createVibeappForDeploy(ctx, spaceID, name, cmdctx.GetString(ctx.FlagValues, "description"))
		if err != nil {
			return err
		}
		if err := writeVibeappLink(root, spaceID, app.ID, app.Source.ID); err != nil {
			return err
		}
		fmt.Fprintf(opts.errOut, "Created Vibe App %s (%s)\n", app.Name, app.ID)
		printVibeappDeployDetails(ctx, opts.out, app)
		if err := putUploadFile(ctx, version.Upload, tmpPath); err != nil {
			return fmt.Errorf("uploading initial source version: %w", err)
		}
	} else {
		app = plan.App
		if app.Source == nil || app.Source.ID == "" {
			return fmt.Errorf("app %s has no source id; cannot upload a source version", app.ID)
		}
		if link == nil || link.SpaceID != spaceID || link.AppID != app.ID || link.SourceID != app.Source.ID {
			if err := writeVibeappLink(root, spaceID, app.ID, app.Source.ID); err != nil {
				return err
			}
		}
		fmt.Fprintf(opts.errOut, "Deploying to Vibe App %s\n", app.ID)
		printVibeappDeployDetails(ctx, opts.out, app)
		version, err = newVibeSourceVersion(ctx, spaceID, app.ID, app.Source.ID)
		if err != nil {
			return err
		}
		if err := putUploadFile(ctx, version.Upload, tmpPath); err != nil {
			return fmt.Errorf("uploading source version %s: %w", version.ID, err)
		}
	}

	owner := vibeRunOnboarding
	var runID string
	started := true
	if onboardingRequired {
		if framework == "" {
			framework = detectVibeFramework(ctx, spaceID, app.ID, app.Source.ID, opts.summaryTimeout, opts.summaryPollInterval, opts.errOut)
		}
		runID, err = startVibeappOnboarding(ctx, spaceID, app.ID, version.ID, framework, database, configs)
	} else {
		owner = vibeRunDeployment
		version, err = completeVibeSourceVersion(ctx, spaceID, app.ID, app.Source.ID, version.ID)
		if err == nil {
			runID, started, err = startVibeappDeployment(ctx, opts.out, spaceID, app.ID, version.ID)
		}
	}
	if err != nil {
		return err
	}
	if jsonOutput {
		newResult := func(runResult vibeRunFollowResult) *vibeappDeployResult {
			return &vibeappDeployResult{
				vibeRunFollowResult: runResult, SpaceID: spaceID, SourceID: app.Source.ID,
				Started: started, ExistingRun: !started && runID != "",
			}
		}
		if runID == "" {
			return writeVibeJSON(output, newResult(*newVibeRunFollowResult(owner, app.ID, runID, nil, nil, "", nil)))
		}
		if noFollow {
			result := newResult(*newVibeRunFollowResult(owner, app.ID, runID, nil, nil, "", nil))
			result.FollowCommand = vibeResumeCommand(owner, app.ID, runID)
			return writeVibeJSON(output, result)
		}
		return opts.follow(owner, app.ID, runID, followVibeRunOptions{
			Wait: cmdctx.GetBool(ctx.FlagValues, "wait"),
			resultFn: func(result *vibeRunFollowResult) error {
				return writeVibeJSON(output, newResult(*result))
			},
		})
	}
	if runID == "" {
		return nil
	}
	if started {
		fmt.Fprintf(opts.out, "%s started: %s\n", owner.noun(), runID)
	} else if noFollow {
		fmt.Fprintf(opts.out, "existing deployment: %s\n", runID)
	} else {
		fmt.Fprintf(opts.out, "following existing deployment %s\n", runID)
	}
	if noFollow {
		fmt.Fprintf(opts.out, "To follow:\nharness get %s:log %s/%s --follow\n", owner.noun(), app.ID, runID)
		return nil
	}
	return opts.follow(owner, app.ID, runID, followVibeRunOptions{Wait: cmdctx.GetBool(ctx.FlagValues, "wait")})
}

func printVibeappDeployDetails(ctx *cmdctx.Ctx, out io.Writer, app *vibeappDetail) {
	if app.Identifier != "" {
		fmt.Fprintf(out, "Identifier: %s\n", app.Identifier)
	}
	if app.PreviewURL != "" {
		fmt.Fprintf(out, "Preview URL: %s\n", app.PreviewURL)
	}
	if app.ProductionURL != "" {
		fmt.Fprintf(out, "Production URL: %s\n", app.ProductionURL)
	}
	if uiURL := vibeappUIURL(ctx, app.ID); uiURL != "" {
		fmt.Fprintf(out, "View in Vibe UI: %s\n", uiURL)
	}
}

func failedFirstVibeOnboarding(ctx *cmdctx.Ctx, spaceID, appID string) (bool, error) {
	raw, err := getVibeJSON(ctx, spacePath(spaceID)+"/apps/"+appID+"/onboardings")
	if err != nil {
		return false, fmt.Errorf("checking the app's previous onboarding: %w", err)
	}
	var page struct {
		Content []struct {
			Status string `json:"status"`
		} `json:"content"`
	}
	if err := decodeInto(raw, &page); err != nil {
		return false, fmt.Errorf("parsing onboarding list: %w", err)
	}
	return len(page.Content) > 0 && page.Content[0].Status == "FAILED", nil
}

type vibeFrameworkOption struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Detected bool   `json:"detected"`
}

type vibeSourceSummary struct {
	Status    string                `json:"status"`
	Framework []vibeFrameworkOption `json:"framework"`
}

func detectVibeFramework(ctx *cmdctx.Ctx, spaceID, appID, sourceID string, timeout, interval time.Duration, errOut io.Writer) string {
	summaryCtx, cancel := context.WithTimeout(ctx.Context, timeout)
	defer cancel()
	requestCtx := *ctx
	requestCtx.Context = summaryCtx

	fallback := func(reason string) string {
		fmt.Fprintf(errOut, "warning: framework detection %s; continuing without a framework\n", reason)
		return ""
	}
	requestFallback := func() string {
		switch {
		case errors.Is(summaryCtx.Err(), context.DeadlineExceeded):
			return fallback("timed out")
		case errors.Is(summaryCtx.Err(), context.Canceled):
			return fallback("was canceled")
		default:
			return fallback("could not read the source summary")
		}
	}

	path := spacePath(spaceID) + "/apps/" + appID + "/sources/" + sourceID + "/summary"
	raw, err := postVibeJSON(&requestCtx, path, map[string]any{})
	for {
		if err != nil {
			return requestFallback()
		}
		var summary vibeSourceSummary
		if err := decodeInto(raw, &summary); err != nil {
			return fallback("returned an invalid response")
		}
		switch summary.Status {
		case "READY":
			var detected *vibeFrameworkOption
			for i := range summary.Framework {
				option := &summary.Framework[i]
				if !option.Detected {
					continue
				}
				if detected != nil {
					return fallback("did not return a single detected framework")
				}
				detected = option
			}
			if detected == nil || detected.ID == "" {
				return fallback("found no detected framework")
			}
			name := detected.Name
			if name == "" {
				name = detected.ID
			}
			fmt.Fprintf(errOut, "detected framework: %s\n", name)
			return detected.ID
		case "FAILED":
			return fallback("failed")
		case "PENDING":
		default:
			return fallback("returned an unknown summary status")
		}

		timer := time.NewTimer(interval)
		select {
		case <-summaryCtx.Done():
			_ = timer.Stop()
			return requestFallback()
		case <-timer.C:
		}
		raw, err = getVibeJSON(&requestCtx, path)
	}
}

func startVibeappOnboarding(ctx *cmdctx.Ctx, spaceID, appID, sourceVersionID, framework, database string, configs map[string]vibeConfigBlocks) (string, error) {
	body := map[string]any{"sourceVersionId": sourceVersionID}
	if framework != "" {
		body["framework"] = framework
	}
	if database != "" {
		body["database"] = database
	}
	if configs != nil {
		body["configs"] = configs
	}
	path := spacePath(spaceID) + "/apps/" + appID + "/onboardings"
	for attempt := 0; attempt < 2; attempt++ {
		raw, err := postVibeJSON(ctx, path, body)
		if isVibeErrorCode(err, "upload_not_received") && attempt == 0 {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("starting onboarding: %w", err)
		}
		var onboarding struct {
			ID string `json:"id"`
		}
		if err := decodeInto(raw, &onboarding); err != nil {
			return "", fmt.Errorf("parsing onboarding response: %w", err)
		}
		if onboarding.ID == "" {
			return "", fmt.Errorf("onboarding response had no onboarding id")
		}
		return onboarding.ID, nil
	}
	return "", fmt.Errorf("starting onboarding failed after retry")
}

func startVibeappDeployment(ctx *cmdctx.Ctx, out io.Writer, spaceID, appID, sourceVersionID string) (string, bool, error) {
	raw, err := postVibeJSON(ctx, spacePath(spaceID)+"/apps/"+appID+"/versions", map[string]any{"sourceVersionId": sourceVersionID})
	if err != nil {
		return "", false, fmt.Errorf("starting deployment: %w", err)
	}
	var response struct {
		Started      bool   `json:"started"`
		DeploymentID string `json:"deploymentId"`
	}
	if err := decodeInto(raw, &response); err != nil {
		return "", false, fmt.Errorf("parsing deployment response: %w", err)
	}
	if !response.Started {
		fmt.Fprintln(out, "this version is already built or building")
		if response.DeploymentID == "" {
			fmt.Fprintln(out, "No deployment is available to follow.")
			return "", false, nil
		}
	}
	if response.DeploymentID == "" {
		return "", false, fmt.Errorf("deployment response had no deployment id")
	}
	return response.DeploymentID, response.Started, nil
}

func writeTempZip(zipData []byte) (string, error) {
	tmp, err := os.CreateTemp("", "vibeapp-deploy-*.zip")
	if err != nil {
		return "", fmt.Errorf("creating temp zip: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(zipData); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("writing temp zip: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("closing temp zip: %w", err)
	}
	return tmpPath, nil
}
