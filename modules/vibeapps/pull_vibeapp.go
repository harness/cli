// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"strings"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hlog"
)

const pullVibeappWorkflowID = "pull_vibeapp"

// requireGit checks that the git binary is installed and on the PATH.
func requireGit() error {
	if _, err := exec.LookPath("git"); err != nil {
		return fmt.Errorf("git is required for this command but was not found on your PATH; install git and try again")
	}
	return nil
}

// gitCredentialEnv builds the env vars that inject HTTPS basic auth (email:pat) for
// host into a git subprocess, without ever touching argv, ~/.gitconfig, or the URL.
func gitCredentialEnv(host, email, pat string) []string {
	basic := base64.StdEncoding.EncodeToString([]byte(email + ":" + pat))
	return []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.https://" + host + "/.extraheader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic " + basic,
	}
}

func gitHost(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("could not parse host from git URL %q", rawURL)
	}
	return u.Host, nil
}

// runGitCommand execs git with args, streaming stdio through, injecting PAT
// credentials scoped to credURL's host.
func runGitCommand(cc *cmdctx.Ctx, credURL string, args ...string) error {
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if cc.Auth.PATToken == "" {
		return fmt.Errorf("this operation requires PAT-based auth (email + PAT); the current auth session has no PAT")
	}
	host, err := gitHost(credURL)
	if err != nil {
		return err
	}
	env = append(env, gitCredentialEnv(host, cc.Auth.Email, cc.Auth.PATToken)...)

	hlog.Debug("git " + strings.Join(args, " "))

	cmd := exec.CommandContext(cc.Context, "git", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = env
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

func vibeappForPull(ctx *cmdctx.Ctx, appID string) (*vibeappDetail, error) {
	spaceID := cmdctx.GetString(ctx.FlagValues, "space")
	app, err := getVibeappByID(ctx, spaceID, appID)
	if err != nil {
		return nil, err
	}
	if app == nil {
		return nil, fmt.Errorf("vibe app %s not found in space %s", appID, spaceID)
	}
	return validateVibeappForPull(app, appID)
}

func validateVibeappForPull(app *vibeappDetail, appID string) (*vibeappDetail, error) {
	if app.RepositoryURL == "" {
		return nil, fmt.Errorf("this app has no Harness Code repository (app %s)", appID)
	}
	if app.Source == nil || app.Source.ID == "" {
		return nil, fmt.Errorf("app %q has no source id in response", appID)
	}
	return app, nil
}

// pullVibeappWorkflow implements "pull vibeapp <id> [<dest-dir>]" (git clone). A
// manually cloned-then-edited checkout is unambiguously that app's directory, so it
// writes the .harness/vibeapp.yaml link file on success — same as "execute
// vibeapp:deploy" does on first deploy — so a later deploy from here updates this app
// instead of creating a duplicate.
func vibeappRepositoryGitURL(ctx *cmdctx.Ctx, repositoryURL string) (string, error) {
	repoID, orgID, projectID, harnessCodePage, err := parseHarnessCodePage(repositoryURL)
	if err != nil || !harnessCodePage {
		return repositoryURL, err
	}
	query := map[string]string{}
	if orgID != "" {
		query["orgIdentifier"] = orgID
	}
	if projectID != "" {
		query["projectIdentifier"] = projectID
	}
	raw, _, err := client.New(ctx).Get("/code/api/v1/repos/"+url.PathEscape(repoID), query)
	if err != nil {
		return "", fmt.Errorf("fetching Harness Code repository %s: %w", repoID, err)
	}
	gitURL, _ := asMap(raw)["git_url"].(string)
	if gitURL == "" {
		return "", fmt.Errorf("the Harness Code repository %s has no git_url", repoID)
	}
	return gitURL, nil
}

func parseHarnessCodePage(rawURL string) (repoID, orgID, projectID string, ok bool, err error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", "", "", false, fmt.Errorf("could not parse repository URL: %w", err)
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 2 || parts[0] != "ng" || parts[1] != "account" {
		return "", "", "", false, nil
	}
	for i, part := range parts {
		switch part {
		case "orgs":
			if i+1 < len(parts) {
				orgID = parts[i+1]
			}
		case "projects":
			if i+1 < len(parts) {
				projectID = parts[i+1]
			}
		case "repos":
			if i+1 >= len(parts) || parts[i+1] == "" {
				return "", "", "", false, fmt.Errorf("the Harness Code repository URL has no repository id")
			}
			return parts[i+1], orgID, projectID, true, nil
		}
	}
	return "", "", "", false, nil
}

type pullVibeappOptions struct {
	fetchApp func(*cmdctx.Ctx, string) (*vibeappDetail, error)
	clone    func(*cmdctx.Ctx, string, []string) error
}

func pullVibeappWorkflow(ctx *cmdctx.Ctx) error {
	return pullVibeapp(ctx, pullVibeappOptions{})
}

func pullVibeapp(ctx *cmdctx.Ctx, opts pullVibeappOptions) error {
	if opts.fetchApp == nil {
		opts.fetchApp = vibeappForPull
	}
	if opts.clone == nil {
		if err := requireGit(); err != nil {
			return err
		}
		opts.clone = func(ctx *cmdctx.Ctx, repoURL string, args []string) error {
			return runGitCommand(ctx, repoURL, args...)
		}
	}

	app, err := opts.fetchApp(ctx, ctx.Id)
	if err != nil {
		return err
	}
	repoURL := app.RepositoryURL
	destDir := repoDirFromURL(repoURL)
	explicitDest := len(ctx.Args) > 0
	if explicitDest {
		destDir = ctx.Args[0]
	}
	if err := checkVibeappPullDestination(destDir); err != nil {
		return err
	}
	gitURL, err := vibeappRepositoryGitURL(ctx, repoURL)
	if err != nil {
		return err
	}
	args := []string{"clone", gitURL}
	if explicitDest {
		args = append(args, destDir)
	}
	if err := opts.clone(ctx, gitURL, args); err != nil {
		return err
	}
	return writeVibeappLink(destDir, cmdctx.GetString(ctx.FlagValues, "space"), app.ID, app.Source.ID)
}

func checkVibeappPullDestination(destDir string) error {
	info, err := os.Stat(destDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("checking destination %s: %w", destDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("destination %s already exists and is not a directory", destDir)
	}
	entries, err := os.ReadDir(destDir)
	if err != nil {
		return fmt.Errorf("reading destination %s: %w", destDir, err)
	}
	if len(entries) > 0 {
		return fmt.Errorf("destination %s already exists and is not empty", destDir)
	}
	return nil
}

// repoDirFromURL mirrors git clone's own default destination-directory rule:
// the URL's last path segment with a trailing ".git" stripped.
func repoDirFromURL(repoURL string) string {
	base := path.Base(repoURL)
	return strings.TrimSuffix(base, ".git")
}
