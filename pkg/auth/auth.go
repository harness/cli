// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/harness/cli/v3/pkg/config"
	"github.com/harness/cli/v3/pkg/hbase"
)

// AuthType is re-exported from pkg/config for callers that only import pkg/auth.
type AuthType = config.AuthType

const (
	AuthTypePAT = config.AuthTypePAT
	AuthTypeSSO = config.AuthTypeSSO
)

const (
	SourceEnv      = "env"
	SourcePipeline = "pipeline"
)

// Reserved --profile / HARNESS_PROFILE values that force a specific auth
// mode instead of naming a config-file profile.
const (
	ProfileSentinelEnv      = "env"
	ProfileSentinelPipeline = "pipeline"
)

// IsReservedProfileName reports whether name is a reserved sentinel and
// therefore not usable as a config-file profile name.
func IsReservedProfileName(name string) bool {
	return name == ProfileSentinelEnv || name == ProfileSentinelPipeline
}

// EffectiveProfileSelector returns the profile name/sentinel that should
// drive resolution: profileFlag if set, else HARNESS_PROFILE. The single
// source of truth for "an explicit --profile beats HARNESS_PROFILE".
func EffectiveProfileSelector(profileFlag string) string {
	if profileFlag != "" {
		return profileFlag
	}
	return os.Getenv(hbase.EnvProfile)
}

// ResolvedAuth is the result of auth resolution — the active credentials for a command invocation.
// Credential fields are never printed; callers that display auth context must omit them.
type ResolvedAuth struct {
	Source              string   // "profile:<name>" or SourceEnv
	AuthType            AuthType // AuthTypePAT or AuthTypeSSO
	ExplicitProfile     string   // non-empty only when --profile flag was explicitly passed
	APIUrl              string
	UIUrl               string // Harness UI base URL; only set for SSO profiles (from JWT subdomain)
	AccountID           string
	OrgID               string
	ProjectID           string
	RegistryURL         string
	RegistryURLImplicit bool      // true when profile loading supplied the default because registry_url was not saved
	Email               string    // user email from profile; empty for env-var auth or legacy profiles
	UserType            string    // config.UserTypeUser or config.UserTypeServiceAccount; empty for env-var auth, legacy profiles, or SSO
	UserID              string    // Harness user uuid from profile; empty for env-var auth, legacy profiles, or service accounts
	TokenKind           TokenKind // pat, sat, st, jwt, or "" (unknown)
	TokenEnvVar         string    // name of the env var the token came from; empty when it came from the credentials file

	// Exactly one of these is set depending on AuthType.
	PATToken     string // set when AuthType == AuthTypePAT
	SSOToken     string // set when AuthType == AuthTypeSSO
	RefreshToken string // set when AuthType == AuthTypeSSO

	// Headers are set when pipeline_auth fired (see ResolvePipelineAuth), already
	// evaluated and ready to send. Non-empty Headers takes priority over
	// AuthType/PATToken/SSOToken in SetAuthHeader — the two are never combined.
	Headers map[string]string
}

// HeaderHarnessAccount carries the account ID. Harness's v1 APIs read the
// account only from this header. identity-gateway normally injects it, but
// cells that route straight to ingress-nginx skip identity-gateway, so the
// CLI sends it itself.
const HeaderHarnessAccount = "Harness-Account"

// SetAuthHeader sets the auth header(s) on req: pipeline_auth's Headers when
// present, otherwise the normal Authorization (SSO) or x-api-key (PAT) header.
// It also sets Harness-Account from AccountID unless the request already
// carries one (e.g. from pipeline_auth Headers) or AccountID is empty.
func (a *ResolvedAuth) SetAuthHeader(req *http.Request) {
	switch {
	case len(a.Headers) > 0:
		for k, v := range a.Headers {
			req.Header.Set(k, v)
		}
	case a.AuthType == AuthTypeSSO:
		req.Header.Set("Authorization", "Bearer "+a.SSOToken)
	default:
		req.Header.Set("x-api-key", a.PATToken)
	}
	SetAccountHeader(req, a.AccountID)
}

// SetAccountHeader sets Harness-Account to accountID unless it is empty or
// the request already has one.
func SetAccountHeader(req *http.Request, accountID string) {
	if accountID != "" && req.Header.Get(HeaderHarnessAccount) == "" {
		req.Header.Set(HeaderHarnessAccount, accountID)
	}
}

// Load populates a ResolvedAuth following the resolution order from auth.md:
// --profile, then HARNESS_PROFILE (name or sentinel), then HARNESS_API_KEY,
// then the default profile. It never errors on missing optional fields —
// callers get whatever could be populated. Use Validate to check that the
// result is complete enough to make API calls.
func Load(profileFlag string) (*ResolvedAuth, error) {
	switch selector := EffectiveProfileSelector(profileFlag); selector {
	case ProfileSentinelPipeline:
		return nil, fmt.Errorf("profile %q has no context to resolve here — it only applies to commands run inside a pipeline", selector)
	case ProfileSentinelEnv:
		return loadEnvMode()
	case "":
		if key := os.Getenv(hbase.EnvAPIKey); key != "" {
			return loadEnvMode()
		}
		return resolveProfile("default")
	default:
		r, err := resolveProfile(selector)
		if err != nil {
			return nil, err
		}
		if profileFlag != "" {
			r.ExplicitProfile = profileFlag
		}
		return r, nil
	}
}

// loadEnvMode resolves credentials from HARNESS_API_KEY and friends, no
// config file read. Errors if HARNESS_API_KEY is unset.
func loadEnvMode() (*ResolvedAuth, error) {
	key := os.Getenv(hbase.EnvAPIKey)
	if key == "" {
		return nil, fmt.Errorf("%s is required for env auth mode", hbase.EnvAPIKey)
	}
	apiURL := os.Getenv(hbase.EnvAPIURL)
	if apiURL == "" {
		apiURL = hbase.DefaultAPIURL
	}
	registryURL := os.Getenv(hbase.EnvRegistryURL)
	if registryURL == "" {
		registryURL = hbase.DefaultRegistryURL
	}
	acct := os.Getenv(hbase.EnvAccount)
	if acct == "" {
		acct = AccountIDFromToken(key)
	}
	return &ResolvedAuth{
		Source:      SourceEnv,
		AuthType:    AuthTypePAT,
		PATToken:    key,
		AccountID:   acct,
		OrgID:       os.Getenv(hbase.EnvOrg),
		ProjectID:   os.Getenv(hbase.EnvProject),
		APIUrl:      apiURL,
		RegistryURL: registryURL,
		TokenKind:   TokenType(key),
	}, nil
}

// LoginHint returns the appropriate 'harness auth login...' command for an error hint,
// including --profile <name> when the profile was explicitly set via the flag.
func (r *ResolvedAuth) LoginHint(cmd string) string {
	if r.ExplicitProfile != "" {
		return "harness --profile " + r.ExplicitProfile + " auth " + cmd
	}
	return "harness auth " + cmd
}

// Validate checks that a ResolvedAuth is complete enough to make API calls.
func Validate(r *ResolvedAuth) error {
	if r.AuthType == AuthTypeSSO {
		if r.SSOToken == "" {
			return fmt.Errorf("no token found for profile — run '%s' to re-authenticate", r.LoginHint("login --sso"))
		}
	} else {
		if r.PATToken == "" {
			return fmt.Errorf("no token found for profile — run '%s' to re-authenticate", r.LoginHint("login"))
		}
		if err := ValidatePATFormat(r.PATToken); err != nil {
			if r.Source == SourceEnv {
				return fmt.Errorf("%s is invalid: %w", hbase.EnvAPIKey, err)
			}
			return fmt.Errorf("stored token is invalid — run '%s' to re-authenticate: %w", r.LoginHint("login"), err)
		}
		if tokenAcct := AccountIDFromToken(r.PATToken); tokenAcct != "" && r.AccountID != tokenAcct {
			if r.Source == SourceEnv {
				return fmt.Errorf("%s %q does not match account in token %q", hbase.EnvAccount, r.AccountID, tokenAcct)
			}
			return fmt.Errorf("stored account %q does not match token — run '%s' to re-authenticate", r.AccountID, r.LoginHint("login"))
		}
	}
	if r.OrgID == "" {
		if r.Source == SourceEnv {
			return fmt.Errorf("org is required in env mode — set %s", hbase.EnvOrg)
		}
		return fmt.Errorf("profile has no org — run 'harness auth setscope' to configure it")
	}
	if r.ProjectID == "" {
		if r.Source == SourceEnv {
			return fmt.Errorf("project is required in env mode — set %s", hbase.EnvProject)
		}
		return fmt.Errorf("profile has no project — run 'harness auth setscope' to configure it")
	}
	return nil
}

// Resolve loads and validates credentials. Used by all normal commands.
func Resolve(profileFlag string) (*ResolvedAuth, error) {
	r, err := Load(profileFlag)
	if err != nil {
		return nil, err
	}
	if err := Validate(r); err != nil {
		return nil, err
	}
	return r, nil
}

// LoadWithOverrides is Load plus orgOverride/projectOverride applied on top of
// whatever the profile or environment resolved. An empty override leaves the
// resolved value untouched. It does not validate; use ResolveWithOverrides for that.
func LoadWithOverrides(profileFlag, orgOverride, projectOverride string) (*ResolvedAuth, error) {
	r, err := Load(profileFlag)
	if err != nil {
		return nil, err
	}
	if orgOverride != "" {
		r.OrgID = orgOverride
	}
	if projectOverride != "" {
		r.ProjectID = projectOverride
	}
	return r, nil
}

// ResolveWithOverrides applies scope overrides before validation so flags can
// supply org/project values missing from the profile or environment.
func ResolveWithOverrides(profileFlag, orgOverride, projectOverride string) (*ResolvedAuth, error) {
	r, err := LoadWithOverrides(profileFlag, orgOverride, projectOverride)
	if err != nil {
		return nil, err
	}
	if err := Validate(r); err != nil {
		return nil, err
	}
	return r, nil
}

// PipelineAuthConfig is the fully-merged (module default + command-level)
// pipeline_auth for one command. See spec.PipelineAuthSpec — this is pkg/spec's
// shape translated into a plain struct so pkg/auth doesn't import pkg/spec.
type PipelineAuthConfig struct {
	TokenEnvVar       string
	APIURLEnvVar      string
	RegistryURLEnvVar string
	Headers           map[string]string
}

// ResolvePipelineAuth resolves pipeline mode, triggered by hbase.EnvPipelineID.
// When forced is false (implicit auto-detection), it returns (nil, false, nil)
// when not in a pipeline, or when cfg is nil (command has no pipeline_auth
// block, so it falls through to normal auth). When forced is true (the
// explicit "pipeline" --profile/HARNESS_PROFILE sentinel), those same two
// cases are hard errors instead — the caller explicitly asked for pipeline
// mode, so there is no fallthrough. Either way, once applicable, every
// missing piece is a hard error — no fallthrough.
//
// evalHeaders evaluates cfg.Headers's expr-lang expressions against the
// resolved token; pkg/auth cannot import pkg/exprenv (see pkg/registry/
// buildctx.go for the import-cycle reason), so the caller supplies it.
func ResolvePipelineAuth(cfg *PipelineAuthConfig, forced bool, evalHeaders func(headers map[string]string, token string) map[string]string) (*ResolvedAuth, bool, error) {
	if os.Getenv(hbase.EnvPipelineID) == "" {
		if forced {
			return nil, true, fmt.Errorf("%s is unset — not running in a pipeline", hbase.EnvPipelineID)
		}
		return nil, false, nil
	}
	if cfg == nil {
		if forced {
			return nil, true, fmt.Errorf("command does not support pipeline auth")
		}
		return nil, false, nil
	}
	account := os.Getenv(hbase.EnvAccountID)
	if account == "" {
		return nil, true, fmt.Errorf("%s is required in pipeline mode", hbase.EnvAccountID)
	}
	org := os.Getenv(hbase.EnvOrgID)
	if org == "" {
		return nil, true, fmt.Errorf("%s is required in pipeline mode", hbase.EnvOrgID)
	}
	project := os.Getenv(hbase.EnvProjectID)
	if project == "" {
		return nil, true, fmt.Errorf("%s is required in pipeline mode", hbase.EnvProjectID)
	}
	token := os.Getenv(cfg.TokenEnvVar)
	if token == "" {
		return nil, true, fmt.Errorf("%s is required in pipeline mode", cfg.TokenEnvVar)
	}
	return &ResolvedAuth{
		Source:      SourcePipeline,
		AccountID:   account,
		OrgID:       org,
		ProjectID:   project,
		APIUrl:      os.Getenv(cfg.APIURLEnvVar),
		RegistryURL: os.Getenv(cfg.RegistryURLEnvVar),
		Headers:     evalHeaders(cfg.Headers, token),
	}, true, nil
}

// ProfileAPIKeyEnvVar returns the env var that can supply the API key for the
// named profile: HARNESS_PROFILE_<NAME>_API_KEY, where <NAME> is the profile
// name uppercased with every non-alphanumeric character replaced by "_".
func ProfileAPIKeyEnvVar(name string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(name) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return "HARNESS_PROFILE_" + b.String() + "_API_KEY"
}

func resolveProfile(name string) (*ResolvedAuth, error) {
	cfg, err := config.LoadConfig()
	if err != nil {
		return nil, err
	}
	p, ok := cfg.Profiles[name]
	if !ok {
		if name == "default" {
			return nil, errors.New("not logged in — run 'harness auth login' to get started")
		}
		return nil, fmt.Errorf("profile %q not found", name)
	}
	authType := p.AuthType
	if authType == "" {
		authType = AuthTypePAT
	}
	activeToken := ""
	tokenEnvVar := ""
	var profileCreds *ProfileCredentials
	// PAT/SAT profiles may take their token from the environment instead of
	// the credentials file. The env var wins so a shared machine's users can
	// bring their own key, and the file is not read at all in that case since
	// those users may lack access to it. SSO profiles need a refresh token,
	// so are excluded.
	if authType != AuthTypeSSO {
		envVar := ProfileAPIKeyEnvVar(name)
		if v := os.Getenv(envVar); v != "" {
			activeToken = v
			tokenEnvVar = envVar
		}
	}
	if tokenEnvVar == "" {
		creds, err := LoadCredentials()
		if err != nil {
			return nil, fmt.Errorf("loading credentials: %w", err)
		}
		profileCreds = creds[name]
		if profileCreds != nil {
			if authType == AuthTypeSSO {
				activeToken = profileCreds.SSOToken
			} else {
				activeToken = profileCreds.Token
			}
		}
	}
	if activeToken == "" {
		if authType != AuthTypeSSO {
			return nil, fmt.Errorf("no token found for profile %q — run 'harness auth login' to re-authenticate, or set %s", name, ProfileAPIKeyEnvVar(name))
		}
		return nil, fmt.Errorf("no token found for profile %q — run 'harness auth login' to re-authenticate", name)
	}
	apiURL := p.APIUrl
	if apiURL == "" {
		apiURL = hbase.DefaultAPIURL
	}
	registryURL := p.RegistryURL
	registryURLImplicit := false
	if registryURL == "" {
		registryURL = hbase.DefaultRegistryURL
		registryURLImplicit = true
	}
	r := &ResolvedAuth{
		Source:              "profile:" + name,
		AuthType:            authType,
		APIUrl:              apiURL,
		UIUrl:               p.UIUrl,
		AccountID:           p.AccountID,
		OrgID:               p.OrgID,
		ProjectID:           p.ProjectID,
		RegistryURL:         registryURL,
		RegistryURLImplicit: registryURLImplicit,
		Email:               p.Email,
		UserType:            p.UserType,
		UserID:              p.UserID,
		TokenKind:           TokenType(activeToken),
		TokenEnvVar:         tokenEnvVar,
	}
	if tokenEnvVar != "" {
		// The stored identity belongs to whoever logged in, not the env key's owner.
		r.Email, r.UserType, r.UserID = "", "", ""
	}
	if authType == AuthTypeSSO {
		r.SSOToken = activeToken
		r.RefreshToken = profileCreds.RefreshToken
	} else {
		r.PATToken = activeToken
	}
	return r, nil
}

var hostLabelRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?$`)

// NormalizeAPIURL expands a bare label shorthand (e.g. "harness0" → "https://harness0.harness.io")
// and, for anything else that has no scheme, prepends "https://" (e.g. "harness.onefiserv.net" →
// "https://harness.onefiserv.net"). Input that already has a scheme is returned unchanged.
func NormalizeAPIURL(s string) string {
	s = strings.TrimSpace(s)
	if hostLabelRE.MatchString(s) {
		return "https://" + s + ".harness.io"
	}
	if !strings.Contains(s, "://") {
		return "https://" + s
	}
	return s
}

// ValidateAPIURL returns an error if apiURL is not a well-formed https:// URL with a host.
// It no longer restricts the host to *.harness.io, so vanity and on-prem domains are accepted.
func ValidateAPIURL(apiURL string) error {
	u, err := url.Parse(apiURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("%q is not a valid URL — expected an https:// URL with a host", apiURL)
	}
	return nil
}

// JoinAPIURL appends path to apiURL, dropping path's first segment when it repeats the last
// path segment of apiURL (e.g. https://host/gateway + /gateway/x -> https://host/gateway/x).
func JoinAPIURL(apiURL, path string) string {
	rest := apiURL
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	rest = strings.TrimRight(rest, "/")
	i := strings.LastIndex(rest, "/")
	if i < 0 || !strings.HasPrefix(path, "/") {
		return apiURL + path
	}
	last := rest[i+1:]
	first := path[1:]
	if j := strings.IndexAny(first, "/?"); j >= 0 {
		first = first[:j]
	}
	if last == "" || first != last {
		return apiURL + path
	}
	return strings.TrimRight(apiURL, "/") + path[1+len(first):]
}

// TokenKind identifies the type of a Harness token.
type TokenKind string

const (
	TokenKindPAT     TokenKind = "pat"
	TokenKindSAT     TokenKind = "sat"
	TokenKindST      TokenKind = "st"
	TokenKindJWT     TokenKind = "jwt"
	TokenKindUnknown TokenKind = ""
)

// jwtSegment matches a single base64url-encoded JWT segment (header, payload, or signature).
// IsAPIKey reports whether the kind is a Harness API key (PAT, SAT or scoped token).
func (k TokenKind) IsAPIKey() bool {
	return k == TokenKindPAT || k == TokenKindSAT || k == TokenKindST
}

// UsesTokenValidate reports whether tokens of this kind are checked with token/validate
// instead of an account lookup: their principal rarely holds account-view permission.
func (k TokenKind) UsesTokenValidate() bool {
	return k == TokenKindSAT || k == TokenKindST
}

var jwtSegment = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// TokenType returns the kind of token (PAT, SAT, ST, JWT, or unknown) by inspecting its structure.
// JWT detection is structural only: exactly 3 non-empty base64url segments separated by dots.
func TokenType(token string) TokenKind {
	switch {
	case strings.HasPrefix(token, "pat."):
		return TokenKindPAT
	case strings.HasPrefix(token, "sat."):
		return TokenKindSAT
	case strings.HasPrefix(token, "st."):
		return TokenKindST
	default:
		parts := strings.Split(token, ".")
		if len(parts) == 3 {
			isJWT := true
			for _, p := range parts {
				if len(p) == 0 || !jwtSegment.MatchString(p) {
					isJWT = false
					break
				}
			}
			if isJWT {
				return TokenKindJWT
			}
		}
		return TokenKindUnknown
	}
}

var patSegment = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ValidatePATFormat returns an error if token does not match pat.<accountId>.<tokenId>.<secret>,
// sat.<accountId>.<tokenId>.<secret> or st.<accountId>.<tokenId>.<secret>.
func ValidatePATFormat(token string) error {
	parts := strings.SplitN(token, ".", 4)
	if len(parts) != 4 || (parts[0] != "pat" && parts[0] != "sat" && parts[0] != "st") {
		return fmt.Errorf("invalid PAT/SAT/ST format — expected pat.<accountId>.<tokenId>.<secret>, sat.<accountId>.<tokenId>.<secret> or st.<accountId>.<tokenId>.<secret>")
	}
	for _, p := range parts[1:] {
		if !patSegment.MatchString(p) {
			return fmt.Errorf("invalid PAT/SAT/ST format — segments must match [A-Za-z0-9_-]+")
		}
	}
	return nil
}

// AccountIDFromToken extracts the account ID from a valid PAT/SAT/ST of the form pat.{AccountID}.x.y,
// sat.{AccountID}.x.y or st.{AccountID}.x.y. Callers must validate the token with ValidatePATFormat before calling this.
func AccountIDFromToken(token string) string {
	if TokenType(token) == TokenKindUnknown {
		return ""
	}
	parts := strings.SplitN(token, ".", 4)
	if len(parts) == 4 {
		return parts[1]
	}
	return ""
}

// MaskedToken returns a display-safe representation of a token.
// For PAT/SAT/ST tokens it reveals <prefix>.<accountID> and masks the remaining segments.
// For anything else it falls back to Masked.
func MaskedToken(s string) string {
	kind := TokenType(s)
	if kind != TokenKindPAT && kind != TokenKindSAT && kind != TokenKindST {
		return Masked(s)
	}
	parts := strings.SplitN(s, ".", 4)
	if len(parts) == 4 {
		return parts[0] + "." + parts[1] + "." + strings.Repeat("•", len(parts[2])) + "." + strings.Repeat("•", len(parts[3]))
	}
	return Masked(s)
}

// Masked returns a display-safe representation of an arbitrary secret string
// by replacing every character with a bullet.
func Masked(s string) string {
	return strings.Repeat("•", len(s))
}
