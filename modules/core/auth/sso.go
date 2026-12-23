// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/harness/cli/v3/modules/core/auth/assets"
	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/config"
	"github.com/harness/cli/v3/pkg/console"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/hlog"
)

const (
	mcpBaseURL         = "https://mcp.harness.io/cli"
	ssoCallbackPath    = "/oauth/callback"
	ssoPort            = 57380
	ssoCallbackTimeout = 5 * time.Minute
)

var (
	ssoPKCEFlow        = runPKCEFlow
	saveSSOConfig      = config.SaveConfig
	saveSSOCredentials = auth.SetSSOCredentials
)

type ssoFileSnapshot struct {
	path   string
	data   []byte
	mode   os.FileMode
	exists bool
}

func snapshotSSOFile(path string) (ssoFileSnapshot, error) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return ssoFileSnapshot{path: path}, nil
	}
	if err != nil {
		return ssoFileSnapshot{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ssoFileSnapshot{}, err
	}
	return ssoFileSnapshot{path: path, data: data, mode: info.Mode(), exists: true}, nil
}

func (s ssoFileSnapshot) restore() error {
	if !s.exists {
		if err := os.Remove(s.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	if err := os.WriteFile(s.path, s.data, s.mode.Perm()); err != nil {
		return err
	}
	return os.Chmod(s.path, s.mode)
}

func wrapSSORollbackError(store string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", store, err)
}

// runSSOLogin implements the SSO half of `harness auth login --sso`, reached either
// from the flag or from the "Login with SSO" row of the login wizard's URL picker.
// The caller has already validated profileName and resolved the overwrite decision.
// It performs the full OAuth2 PKCE flow via browser:
//  1. Fetch authorization server metadata from id.harness.io
//  2. Launch browser with PKCE authorization URL + local callback server on port 57380
//  3. Exchange code for token, extract account ID from JWT claims
//  4. Drop into existing org/project picker wizard, then save profile
func runSSOLogin(ctx *cmdctx.Ctx, cfg *config.Config, profileName string) error {
	forceSave := cmdctx.GetBool(ctx.FlagValues, "force-save")
	orgID := cmdctx.GetString(ctx.FlagValues, "org")
	projectID := cmdctx.GetString(ctx.FlagValues, "project")

	// Existing profile's saved org/project, offered as pre-selected picker
	// defaults (mirroring the PAT wizard's "use existing" behavior). Unlike
	// --org/--project flags, these never skip the picker outright.
	var existingOrgID, existingProjectID string
	if existingProfile, exists := cfg.Profiles[profileName]; exists {
		existingOrgID = existingProfile.OrgID
		existingProjectID = existingProfile.ProjectID
	}

	ssoAuthServerURL := auth.SSOAuthServerURL()
	console.Infof("Discovering SSO configuration at %s…", ssoAuthServerURL)
	meta, err := auth.FetchAuthServerMeta(&http.Client{Timeout: 10 * time.Second}, ssoAuthServerURL)
	if err != nil {
		return fmt.Errorf("SSO discovery failed: %w", err)
	}

	token, refreshToken, accountID, subdomain, email, err := ssoPKCEFlow(meta)
	if err != nil {
		return fmt.Errorf("SSO login failed: %w", err)
	}

	apiURL, err := resolveAPIURL(token, accountID, subdomain)
	if err != nil {
		return err
	}
	uiURL := resolveUIURL(subdomain)

	registryURL, err := fetchRegistryURL(&auth.ResolvedAuth{
		AuthType:  auth.AuthTypeSSO,
		APIUrl:    apiURL,
		AccountID: accountID,
		SSOToken:  token,
	})
	if err == nil && registryURL == "" {
		err = errors.New("system/info response missing data.registryUrl")
	} else if err == nil {
		if _, parseErr := auth.ParseRegistryAuthority(registryURL); parseErr != nil {
			err = fmt.Errorf("system/info returned an invalid registry URL: %w", parseErr)
		}
	}
	if err != nil {
		hlog.Debug("discovering registry URL for SSO login failed", "error", err)
		// HAR commands look the host up at runtime only when none is saved, so never save a guess.
		registryURL = ""
		if prev := cfg.Profiles[profileName]; prev != nil && prev.AuthType == auth.AuthTypeSSO && prev.AccountID == accountID && prev.UIUrl == uiURL {
			registryURL = prev.RegistryURL
		}
		if registryURL != "" {
			fmt.Fprintln(os.Stderr, "Warning: could not discover registry URL; keeping the saved registry_url")
		} else {
			fmt.Fprintf(os.Stderr, "Warning: could not discover registry URL; registry_url not saved, and the Docker credential helper needs it. Retry with 'harness auth login --sso --overwrite%s'\n", profileArgSuffix(profileName))
		}
	}

	// Reuse the existing set-wizard to pick org/project. Without a TTY, or when both
	// were passed as flags, the profile is saved with whatever scope we have.
	if console.IsBothTTY() && (orgID == "" || projectID == "") {
		preselectOrgID, preselectProjectID := orgID, projectID
		if preselectOrgID == "" {
			preselectOrgID = existingOrgID
		}
		if preselectProjectID == "" {
			preselectProjectID = existingProjectID
		}
		result, werr := RunSetWizard(ctx, &SetWizardInput{
			APIURL:    apiURL,
			Token:     token,
			AccountID: accountID,
			AuthType:  auth.AuthTypeSSO,
			OrgID:     preselectOrgID,
			ProjectID: preselectProjectID,
		})
		if werr != nil {
			if !forceSave {
				return werr
			}
			fmt.Fprintf(os.Stderr, "WARNING: org/project picker failed (%v) — saving profile anyway (--force-save)\n\n", werr)
		} else if result == nil {
			return fmt.Errorf("canceled by user — config not written")
		} else {
			if orgID == "" {
				orgID = result.OrgID
			}
			if projectID == "" {
				projectID = result.Project
			}
		}
	}

	// Look up the Harness user uuid via currentUser. The JWT's sub claim is a Keycloak
	// uuid, not the Harness one, so this is the only way to get it. Best-effort — SSO
	// already has everything else it needs (email, account) from the JWT, so a failure
	// here must not fail login.
	var userType, userID string
	if currentUser, cerr := fetchCurrentUser(&auth.ResolvedAuth{
		AuthType:  auth.AuthTypeSSO,
		APIUrl:    apiURL,
		AccountID: accountID,
		SSOToken:  token,
	}); cerr != nil {
		hlog.Debug("fetching current user for SSO login failed", "error", cerr)
	} else if _, uuid := currentUserFields(currentUser); uuid != "" {
		userType = config.UserTypeUser
		userID = uuid
	}

	configSnapshot, err := snapshotSSOFile(hbase.GetConfigFilePath())
	if err != nil {
		return fmt.Errorf("saving profile: %w", err)
	}
	credentialsSnapshot, err := snapshotSSOFile(hbase.GetCredentialsFilePath())
	if err != nil {
		return fmt.Errorf("saving credentials: %w", err)
	}
	if err := saveSSOCredentials(profileName, token, refreshToken); err != nil {
		if rollbackErr := credentialsSnapshot.restore(); rollbackErr != nil {
			return fmt.Errorf("saving credentials: %w; restoring previous credentials failed: %v", err, rollbackErr)
		}
		return fmt.Errorf("saving credentials: %w", err)
	}

	previousProfile, profileExisted := cfg.Profiles[profileName]
	cfg.Profiles[profileName] = &config.Profile{
		APIUrl:      apiURL,
		UIUrl:       uiURL,
		AccountID:   accountID,
		OrgID:       orgID,
		ProjectID:   projectID,
		RegistryURL: registryURL,
		AuthType:    auth.AuthTypeSSO,
		Email:       email,
		UserType:    userType,
		UserID:      userID,
	}
	if err := saveSSOConfig(cfg); err != nil {
		if profileExisted {
			cfg.Profiles[profileName] = previousProfile
		} else {
			delete(cfg.Profiles, profileName)
		}
		rollbackErr := errors.Join(
			wrapSSORollbackError("credentials", credentialsSnapshot.restore()),
			wrapSSORollbackError("profile", configSnapshot.restore()),
		)
		if rollbackErr != nil {
			return fmt.Errorf("saving profile: %w; restoring previous SSO state failed: %v", err, rollbackErr)
		}
		return fmt.Errorf("saving profile: %w", err)
	}

	if orgID == "" || projectID == "" {
		fmt.Fprintf(os.Stderr, "\nNote: Org and project not set — run 'harness auth setscope%s' to configure\n", profileArgSuffix(profileName))
	}

	fmt.Printf("Logged in via SSO. Profile %q written.\n\n", profileName)
	printStatus(runStatusChecks(profileName, "", ""))
	return nil
}

// resolveAPIURL returns the MCP gateway URL for SSO-authenticated requests.
// All SSO traffic is routed through mcp.harness.io regardless of the per-cluster
// subdomain in the JWT; the gateway handles cluster routing internally.
func resolveAPIURL(token, accountID, subdomain string) (string, error) {
	if v := os.Getenv(hbase.EnvSSOBaseURL); v != "" {
		return v, nil
	}
	return mcpBaseURL, nil
}

// resolveUIURL returns the Harness UI base URL for a user's account.
// Uses the subdomain from JWT claims (e.g. "prod2.harness.io" → "https://prod2.harness.io").
// Falls back to "https://app.harness.io" when the subdomain is empty.
func resolveUIURL(subdomain string) string {
	if subdomain != "" {
		return "https://" + subdomain
	}
	return "https://app.harness.io"
}

// --- PKCE flow ---

func runPKCEFlow(meta *auth.AuthServerMeta) (token, refreshToken, accountID, subdomain, email string, err error) {
	verifier, err := auth.GenerateCodeVerifier()
	if err != nil {
		return "", "", "", "", "", fmt.Errorf("generating PKCE verifier: %w", err)
	}
	challenge := auth.CodeChallenge(verifier)

	state, err := auth.RandomState()
	if err != nil {
		return "", "", "", "", "", err
	}

	redirectURI := fmt.Sprintf("http://localhost:%d%s", ssoPort, ssoCallbackPath)
	ln, err := net.Listen("tcp", fmt.Sprintf("localhost:%d", ssoPort))
	if err != nil {
		return "", "", "", "", "", fmt.Errorf("starting local callback server on port %d: %w", ssoPort, err)
	}

	authURL := buildAuthURL(meta.AuthorizationEndpoint, auth.SSOClientIDValue(), redirectURI, challenge, state)
	fmt.Fprintf(os.Stderr, "\nOpening browser for SSO login…\n%s\n\n", authURL)
	_ = console.OpenBrowser(authURL)

	code, err := waitForCallback(ln, state)
	if err != nil {
		return "", "", "", "", "", fmt.Errorf("callback failed: %w", err)
	}

	rawToken, rawRefreshToken, err := auth.ExchangeCode(meta.TokenEndpoint, auth.SSOClientIDValue(), code, verifier, redirectURI)
	if err != nil {
		return "", "", "", "", "", fmt.Errorf("token exchange failed: %w", err)
	}

	claims, err := parseJWT(rawToken)
	if err != nil {
		return "", "", "", "", "", fmt.Errorf("extracting claims from token: %w", err)
	}

	return rawToken, rawRefreshToken, claims.AccountID, claims.Subdomain, claims.Email, nil
}

func buildAuthURL(endpoint, clientID, redirectURI, challenge, state string) string {
	params := url.Values{}
	params.Set("response_type", "code")
	params.Set("client_id", clientID)
	params.Set("redirect_uri", redirectURI)
	params.Set("code_challenge", challenge)
	params.Set("code_challenge_method", "S256")
	params.Set("state", state)
	params.Set("scope", "openid profile email")
	return endpoint + "?" + params.Encode()
}

// waitForCallback runs a one-shot HTTP server on ln, waits for the OAuth callback,
// and returns the authorization code.
func waitForCallback(ln net.Listener, expectedState string) (string, error) {
	codeCh := make(chan string, 1)
	errCh := make(chan error, 1)

	callbackTmpl := template.Must(template.New("callback").Parse(assets.CallbackHTML))
	renderPage := func(w http.ResponseWriter, data callbackPageData) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		var buf bytes.Buffer
		if err := callbackTmpl.Execute(&buf, data); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Write(buf.Bytes()) //nolint:errcheck
	}

	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ssoCallbackPath {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		if errParam := q.Get("error"); errParam != "" {
			desc := q.Get("error_description")
			renderPage(w, callbackPageData{
				Title:        "Login failed",
				LogoSVG:      template.HTML(assets.LogoSVG),
				Success:      false,
				ErrorMessage: "Authorization was denied or an error occurred.",
				ErrorDetail:  errParam + ": " + desc,
			})
			errCh <- fmt.Errorf("authorization error: %s — %s", errParam, desc)
			return
		}
		if q.Get("state") != expectedState {
			http.Error(w, "invalid state", http.StatusBadRequest)
			errCh <- fmt.Errorf("state mismatch — possible CSRF")
			return
		}
		code := q.Get("code")
		if code == "" {
			http.Error(w, "missing code", http.StatusBadRequest)
			errCh <- fmt.Errorf("no authorization code in callback")
			return
		}
		renderPage(w, callbackPageData{
			Title:   "Login successful",
			LogoSVG: template.HTML(assets.LogoSVG),
			Success: true,
		})
		codeCh <- code
	})

	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && serveErr != http.ErrServerClosed {
			errCh <- serveErr
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), ssoCallbackTimeout)
	defer cancel()

	shutdown := func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutCancel()
		srv.Shutdown(shutCtx) //nolint:errcheck
	}

	select {
	case code := <-codeCh:
		shutdown()
		return code, nil
	case err := <-errCh:
		shutdown()
		return "", err
	case <-ctx.Done():
		shutdown()
		return "", fmt.Errorf("timed out waiting for browser login (%.0f min)", ssoCallbackTimeout.Minutes())
	}
}

type callbackPageData struct {
	Title        string
	LogoSVG      template.HTML
	Success      bool
	ErrorMessage string
	ErrorDetail  string
}

type jwtClaims struct {
	AccountID string // from account_id claim
	Subdomain string // from account_metadata.<accountId>.subdomain (may be empty)
	Email     string // from email claim (may be empty)
}

// parseJWT extracts claims from the JWT payload (no signature verification —
// the server will reject an invalid token; this is just for local display/storage).
//
// Confirmed claims from id.harness.io/idp/realms/HarnessIDP:
//
//	account_id          — Harness account ID
//	email               — user email
//	name / given_name   — display name
//	preferred_username  — login username
//	sub                 — Keycloak user UUID (not the Harness account ID)
//	scope               — includes "organization:<accountId>" as well
//	account_metadata.<accountId>.subdomain   — vanity subdomain (e.g. "prod2.harness.io"), may be empty during platform transition
//	account_metadata.<accountId>.clusterId   — e.g. "prod2"
//	account_metadata.<accountId>.accountName — human-readable account name
func parseJWT(rawToken string) (*jwtClaims, error) {
	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("not a JWT (expected 3 segments)")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("decoding JWT payload: %w", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil, fmt.Errorf("parsing JWT claims: %w", err)
	}
	hlog.Debug("JWT claims", "payload", string(payload))

	var accountID string
	for _, key := range []string{"accountID", "account_id", "accountId"} {
		if v, ok := raw[key]; ok {
			if s, ok := v.(string); ok && s != "" {
				accountID = s
				break
			}
		}
	}
	if accountID == "" {
		return nil, fmt.Errorf("JWT does not contain an accountID claim — contact your Harness administrator")
	}

	var subdomain string
	if meta, ok := raw["account_metadata"].(map[string]any); ok {
		if acctMeta, ok := meta[accountID].(map[string]any); ok {
			if vals, ok := acctMeta["subdomain"].([]any); ok && len(vals) > 0 {
				subdomain, _ = vals[0].(string)
			}
		}
	}

	email, _ := raw["email"].(string)

	return &jwtClaims{AccountID: accountID, Subdomain: subdomain, Email: email}, nil
}
