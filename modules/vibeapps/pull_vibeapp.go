// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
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

func gitEnvironment(cc *cmdctx.Ctx, credURL string) ([]string, error) {
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if credURL == "" {
		return env, nil
	}
	if cc.Auth.PATToken == "" {
		return nil, fmt.Errorf("cloning this Harness Code repository requires PAT-based auth (email + PAT); the current auth session has no PAT")
	}
	host, err := gitHost(credURL)
	if err != nil {
		return nil, err
	}
	return append(env, gitCredentialEnv(host, cc.Auth.Email, cc.Auth.PATToken)...), nil
}

// runGitCommand keeps credentials in the subprocess environment; an empty
// credURL leaves authentication to the remote and the user's git configuration.
func runGitCommand(cc *cmdctx.Ctx, credURL string, args ...string) error {
	env, err := gitEnvironment(cc, credURL)
	if err != nil {
		return err
	}

	hlog.Debug("git " + strings.Join(args, " "))

	cmd := exec.CommandContext(cc.Context, "git", args...)
	cmd.Stdout = os.Stdout
	if cc.FormatFlags.Format == "json" {
		cmd.Stdout = os.Stderr
	}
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
	if app.Source == nil || app.Source.ID == "" {
		return nil, fmt.Errorf("app %q has no source id in response", appID)
	}
	if app.RepositoryURL == "" && app.Source.RepositoryURL == "" {
		return nil, fmt.Errorf("app %q has no repository URL in either repositoryUrl or source.repositoryUrl", appID)
	}
	return app, nil
}

func vibeappRepositoryForPull(app *vibeappDetail) (repositoryURL string, harnessCode bool) {
	if app.RepositoryURL != "" {
		return app.RepositoryURL, true
	}
	return app.Source.RepositoryURL, app.Source.Origin == "harness_code" || app.Source.Type == "HARNESS_CODE"
}

// vibeappRepositoryGitURL returns the clone URL and whether it came from the
// authenticated Harness Code API. Only such URLs may receive Harness credentials:
// the Code git host can differ from the API host, but a URL stored on the app
// (a public or SCM repository) must never get them.
func vibeappRepositoryGitURL(ctx *cmdctx.Ctx, repositoryURL string, harnessCode bool) (string, bool, error) {
	if !harnessCode {
		return repositoryURL, false, nil
	}
	repoID, orgID, projectID, harnessCodePage, err := parseHarnessCodePage(repositoryURL)
	if err != nil || !harnessCodePage {
		return repositoryURL, false, err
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
		return "", false, fmt.Errorf("fetching Harness Code repository %s: %w", repoID, err)
	}
	gitURL, _ := asMap(raw)["git_url"].(string)
	if gitURL == "" {
		return "", false, fmt.Errorf("the Harness Code repository %s has no git_url", repoID)
	}
	return gitURL, true, nil
}

func isHTTPSURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	return err == nil && strings.EqualFold(u.Scheme, "https") && u.Host != ""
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

type pullVibeappResult struct {
	AppID             string `json:"appId"`
	Repository        string `json:"repository"`
	Destination       string `json:"destination"`
	LinkFile          string `json:"linkFile"`
	NextDeployCommand string `json:"nextDeployCommand"`
}

type pullVibeappOptions struct {
	out      io.Writer
	fetchApp func(*cmdctx.Ctx, string) (*vibeappDetail, error)
	clone    func(*cmdctx.Ctx, string, string, []string) error
}

// pullVibeappWorkflow implements "pull vibeapp <id> [<dest-dir>]" (git clone). A
// manually cloned-then-edited checkout is unambiguously that app's directory, so it
// writes the .harness/vibeapp.yaml link file on success — same as "execute
// vibeapp:deploy" does on first deploy — so a later deploy from here updates this app
// instead of creating a duplicate.
func pullVibeappWorkflow(ctx *cmdctx.Ctx) error {
	return pullVibeapp(ctx, pullVibeappOptions{})
}

func pullVibeapp(ctx *cmdctx.Ctx, opts pullVibeappOptions) error {
	if opts.out == nil {
		opts.out = os.Stdout
	}
	if opts.fetchApp == nil {
		opts.fetchApp = vibeappForPull
	}
	if opts.clone == nil {
		if err := requireGit(); err != nil {
			return err
		}
		opts.clone = func(ctx *cmdctx.Ctx, repoURL, credURL string, args []string) error {
			return runGitCommand(ctx, credURL, args...)
		}
	}

	app, err := opts.fetchApp(ctx, ctx.Id)
	if err != nil {
		return err
	}
	repoURL, harnessCode := vibeappRepositoryForPull(app)
	gitURL, fromCodeAPI, err := vibeappRepositoryGitURL(ctx, repoURL, harnessCode)
	if err != nil {
		return err
	}
	if strings.HasPrefix(gitURL, "-") {
		return fmt.Errorf("invalid git URL %q: URLs starting with '-' are not allowed", gitURL)
	}
	destDir := repoDirFromURL(gitURL)
	if len(ctx.Args) > 0 {
		destDir = ctx.Args[0]
	}
	destinationExisted, err := checkVibeappPullDestination(destDir)
	if err != nil {
		return err
	}
	args := []string{"clone", "--", gitURL, destDir}
	credURL := ""
	if fromCodeAPI && (isHTTPSURL(gitURL) || sameOrigin(gitURL, ctx.Auth.APIUrl)) {
		credURL = gitURL
	}
	if err := opts.clone(ctx, gitURL, credURL, args); err != nil {
		return cleanupVibeappPullFailure(destDir, destinationExisted, err)
	}
	if err := writeVibeappLink(destDir, cmdctx.GetString(ctx.FlagValues, "space"), app.ID, app.Source.ID); err != nil {
		return cleanupVibeappPullFailure(destDir, destinationExisted, err)
	}
	if ctx.FormatFlags.Format == "json" {
		return writeVibeJSON(opts.out, &pullVibeappResult{
			AppID: app.ID, Repository: repoURL, Destination: destDir, LinkFile: filepath.Join(destDir, vibeappLinkFile),
			NextDeployCommand: "harness execute vibeapp:deploy",
		})
	}
	fmt.Fprintf(opts.out, "Cloned %s into %s\n", repoURL, destDir)
	fmt.Fprintf(opts.out, "Wrote %s. Run 'harness execute vibeapp:deploy' from this directory to update the app.\n", vibeappLinkFile)
	return nil
}

func checkVibeappPullDestination(destDir string) (bool, error) {
	info, err := os.Stat(destDir)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("checking destination %s: %w", destDir, err)
	}
	if !info.IsDir() {
		return false, fmt.Errorf("destination %s already exists and is not a directory", destDir)
	}
	entries, err := os.ReadDir(destDir)
	if err != nil {
		return false, fmt.Errorf("reading destination %s: %w", destDir, err)
	}
	if len(entries) > 0 {
		return false, fmt.Errorf("destination %s already exists and is not empty; choose a new or empty directory, or remove its contents first", destDir)
	}
	return true, nil
}

func cleanupVibeappPullFailure(destDir string, preserveDir bool, cause error) error {
	if !preserveDir {
		if err := os.RemoveAll(destDir); err != nil {
			return fmt.Errorf("%w; removing the new destination after the failure: %v", cause, err)
		}
		return cause
	}
	entries, err := os.ReadDir(destDir)
	if err != nil {
		return fmt.Errorf("%w; reading the existing destination for cleanup: %v", cause, err)
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(destDir, entry.Name())); err != nil {
			return fmt.Errorf("%w; removing cloned content from the existing destination: %v", cause, err)
		}
	}
	return cause
}

// repoDirFromURL mirrors git clone's own default destination-directory rule:
// the URL's last path segment with a trailing ".git" stripped.
func repoDirFromURL(repoURL string) string {
	base := path.Base(repoURL)
	return strings.TrimSuffix(base, ".git")
}
