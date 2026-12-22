// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/config"
	"github.com/harness/cli/v3/pkg/hbase"
)

func TestResolveWithOverridesScope(t *testing.T) {
	cases := []struct {
		name                                  string
		org, project                          string
		orgOverride, projectOverride          string
		wantOrg, wantProject, wantErrContains string
	}{
		{name: "both supplied by flags", orgOverride: "flag-org", projectOverride: "flag-project", wantOrg: "flag-org", wantProject: "flag-project"},
		{name: "missing org supplied by flag", project: "base-project", orgOverride: "flag-org", wantOrg: "flag-org", wantProject: "base-project"},
		{name: "missing project supplied by flag", org: "base-org", projectOverride: "flag-project", wantOrg: "base-org", wantProject: "flag-project"},
		{name: "flags override existing scope", org: "base-org", project: "base-project", orgOverride: "flag-org", projectOverride: "flag-project", wantOrg: "flag-org", wantProject: "flag-project"},
		{name: "empty overrides preserve scope", org: "base-org", project: "base-project", wantOrg: "base-org", wantProject: "base-project"},
		{name: "org still required", projectOverride: "flag-project", wantErrContains: "org"},
		{name: "project still required", orgOverride: "flag-org", wantErrContains: "project"},
	}
	for _, mode := range []string{"implicit env", "env flag", "env selector", "named profile"} {
		t.Run(mode, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					t.Setenv(hbase.EnvCLIHome, t.TempDir())
					t.Setenv(hbase.EnvProfile, "")
					t.Setenv(hbase.EnvAPIKey, "pat.test-account.test-token.not-a-secret")
					t.Setenv(hbase.EnvAccount, "test-account")
					t.Setenv(hbase.EnvOrg, tc.org)
					t.Setenv(hbase.EnvProject, tc.project)
					profileFlag, wantSource := "", SourceEnv
					switch mode {
					case "env flag":
						profileFlag = ProfileSentinelEnv
					case "env selector":
						t.Setenv(hbase.EnvProfile, ProfileSentinelEnv)
					case "named profile":
						profileFlag, wantSource = "test-profile", "profile:test-profile"
						cfg := &config.Config{Profiles: map[string]*config.Profile{
							profileFlag: {AccountID: "test-account", OrgID: tc.org, ProjectID: tc.project},
						}}
						if err := config.SaveConfig(cfg); err != nil {
							t.Fatal(err)
						}
						if err := SetCredential(profileFlag, "pat.test-account.test-token.not-a-secret"); err != nil {
							t.Fatal(err)
						}
						// Env scope must not fill gaps in a named profile.
						t.Setenv(hbase.EnvOrg, "ignored-env-org")
						t.Setenv(hbase.EnvProject, "ignored-env-project")
					}

					r, err := ResolveWithOverrides(profileFlag, tc.orgOverride, tc.projectOverride)
					if tc.wantErrContains != "" {
						if err == nil || !strings.Contains(err.Error(), tc.wantErrContains) {
							t.Fatalf("error = %v, want error containing %q", err, tc.wantErrContains)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					if r.Source != wantSource || r.OrgID != tc.wantOrg || r.ProjectID != tc.wantProject {
						t.Errorf("source/scope = %q %q/%q, want %q %q/%q", r.Source, r.OrgID, r.ProjectID, wantSource, tc.wantOrg, tc.wantProject)
					}
				})
			}
		})
	}
}

func TestResolveWithOverridesValidatesCredentials(t *testing.T) {
	for _, tc := range []struct {
		name, key, account, wantErrContains string
	}{
		{"missing key", "", "test-account", "HARNESS_API_KEY is required"},
		{"invalid key", "not-a-token", "test-account", "HARNESS_API_KEY is invalid"},
		{"account mismatch", "pat.test-account.test-token.not-a-secret", "other-account", "does not match account in token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(hbase.EnvCLIHome, t.TempDir())
			t.Setenv(hbase.EnvAPIKey, tc.key)
			t.Setenv(hbase.EnvAccount, tc.account)
			t.Setenv(hbase.EnvOrg, "")
			t.Setenv(hbase.EnvProject, "")
			_, err := ResolveWithOverrides(ProfileSentinelEnv, "flag-org", "flag-project")
			if err == nil || !strings.Contains(err.Error(), tc.wantErrContains) {
				t.Fatalf("error = %v, want error containing %q", err, tc.wantErrContains)
			}
		})
	}
}

func TestScopedTokenInEnvMode(t *testing.T) {
	const token = "st.test-account.test-token.not-a-secret"
	t.Setenv(hbase.EnvCLIHome, t.TempDir())
	t.Setenv(hbase.EnvAPIKey, token)
	t.Setenv(hbase.EnvAccount, "")
	t.Setenv(hbase.EnvOrg, "org")
	t.Setenv(hbase.EnvProject, "project")

	r, err := ResolveWithOverrides(ProfileSentinelEnv, "", "")
	if err != nil {
		t.Fatalf("ResolveWithOverrides rejected an st. token: %v", err)
	}
	if r.PATToken != token || r.TokenKind != TokenKindST || r.AccountID != "test-account" {
		t.Errorf("resolved = {token %q, kind %q, account %q}, want the st. token, kind %q, account test-account",
			r.PATToken, r.TokenKind, r.AccountID, TokenKindST)
	}
	if got := MaskedToken(token); strings.Contains(got, "not-a-secret") || !strings.HasPrefix(got, "st.test-account.") {
		t.Errorf("MaskedToken = %q, want st.test-account. prefix with the rest masked", got)
	}
	if err := ValidatePATFormat("st.only-three.parts"); err == nil {
		t.Error("ValidatePATFormat accepted an st. token with three segments")
	}
}

func TestLoadWithOverrides(t *testing.T) {
	setup := func(t *testing.T, org, project string) {
		t.Helper()
		t.Setenv(hbase.EnvCLIHome, t.TempDir())
		t.Setenv(hbase.EnvAPIKey, "pat.test-account.test-token.not-a-secret")
		t.Setenv(hbase.EnvAccount, "test-account")
		t.Setenv(hbase.EnvOrg, org)
		t.Setenv(hbase.EnvProject, project)
	}
	t.Run("flags override env scope", func(t *testing.T) {
		setup(t, "env-org", "env-project")
		r, err := LoadWithOverrides(ProfileSentinelEnv, "flag-org", "flag-project")
		if err != nil {
			t.Fatal(err)
		}
		if r.OrgID != "flag-org" || r.ProjectID != "flag-project" {
			t.Errorf("scope = %q/%q, want flag-org/flag-project", r.OrgID, r.ProjectID)
		}
	})
	t.Run("empty overrides preserve scope", func(t *testing.T) {
		setup(t, "env-org", "env-project")
		r, err := LoadWithOverrides(ProfileSentinelEnv, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if r.OrgID != "env-org" || r.ProjectID != "env-project" {
			t.Errorf("scope = %q/%q, want env-org/env-project", r.OrgID, r.ProjectID)
		}
	})
	t.Run("does not validate", func(t *testing.T) {
		setup(t, "", "")
		if _, err := LoadWithOverrides(ProfileSentinelEnv, "", ""); err != nil {
			t.Fatalf("LoadWithOverrides must not require scope: %v", err)
		}
	})
}

func TestNormalizeAPIURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		// Original *.harness.io shorthands — must keep working unchanged.
		{"harness0", "https://harness0.harness.io"},
		{"qa", "https://qa.harness.io"},
		{"app.harness.io", "https://app.harness.io"},
		{"qa.harness.io", "https://qa.harness.io"},
		{"https://app.harness.io", "https://app.harness.io"},
		// New: bare vanity/on-prem host gets a scheme prepended.
		{"harness.onefiserv.net", "https://harness.onefiserv.net"},
		// Already has a scheme — left alone either way.
		{"https://harness.onefiserv.net", "https://harness.onefiserv.net"},
		{"http://harness.onefiserv.net", "http://harness.onefiserv.net"},
	}
	for _, c := range cases {
		if got := NormalizeAPIURL(c.in); got != c.want {
			t.Errorf("NormalizeAPIURL(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestValidateAPIURL(t *testing.T) {
	valid := []string{
		// Original standard forms.
		"https://app.harness.io",
		"https://qa.harness.io",
		"https://harness0.harness.io",
		// Vanity/on-prem domains, now also accepted.
		"https://harness.onefiserv.net",
		// SSO/MCP gateway URLs carry a "/cli" path segment — must still validate.
		"https://mcp.harness.io/cli",
	}
	for _, u := range valid {
		if err := ValidateAPIURL(u); err != nil {
			t.Errorf("ValidateAPIURL(%q) = %v, want nil", u, err)
		}
	}

	invalid := []string{
		"ftp://bad.url",
		"http://not-https.example.com",
		"not a url",
		"",
	}
	for _, u := range invalid {
		if err := ValidateAPIURL(u); err == nil {
			t.Errorf("ValidateAPIURL(%q) = nil, want error", u)
		}
	}
}

// TestNormalizeThenValidateAPIURL exercises the exact pipeline login.go and the
// wizard use: raw user input → NormalizeAPIURL → ValidateAPIURL. It confirms
// every shorthand a user could type for the standard Harness SaaS host still
// resolves to a URL that passes validation, alongside the new vanity/on-prem case.
func TestNormalizeThenValidateAPIURL(t *testing.T) {
	inputs := []string{
		"harness0",
		"app.harness.io",
		"https://app.harness.io",
		"harness.onefiserv.net",
		"https://harness.onefiserv.net",
	}
	for _, in := range inputs {
		normalized := NormalizeAPIURL(in)
		if err := ValidateAPIURL(normalized); err != nil {
			t.Errorf("NormalizeAPIURL(%q) = %q, which ValidateAPIURL rejected: %v", in, normalized, err)
		}
	}
}

// clearAuthEnv wipes every env var ResolvePipelineAuth might read, so each
// test case starts from a clean slate regardless of what the real environment
// (or a previous subtest via t.Setenv) has set.
func clearAuthEnv(t *testing.T) {
	for _, v := range []string{
		"PIPELINE_TOKEN", "PIPELINE_API_URL", "PIPELINE_REGISTRY_URL",
		hbase.EnvPipelineID, hbase.EnvAccountID, hbase.EnvOrgID, hbase.EnvProjectID, hbase.EnvInfra,
	} {
		t.Setenv(v, "")
	}
}

func noopEvalHeaders(headers map[string]string, token string) map[string]string {
	if headers == nil {
		return nil
	}
	out := make(map[string]string, len(headers))
	for k := range headers {
		out[k] = "Bearer " + token
	}
	return out
}

func TestResolvePipelineAuth(t *testing.T) {
	t.Run("HARNESS_PIPELINE_ID unset never triggers, even with a cfg", func(t *testing.T) {
		clearAuthEnv(t)
		cfg := &PipelineAuthConfig{TokenEnvVar: "PIPELINE_TOKEN"}
		r, triggered, err := ResolvePipelineAuth(cfg, false, noopEvalHeaders)
		if r != nil || triggered || err != nil {
			t.Fatalf("ResolvePipelineAuth = (%v, %v, %v), want (nil, false, nil)", r, triggered, err)
		}
	})

	t.Run("nil cfg never triggers, even inside a pipeline — command just isn't pipeline-auth-aware", func(t *testing.T) {
		clearAuthEnv(t)
		t.Setenv(hbase.EnvPipelineID, "pipe1")
		r, triggered, err := ResolvePipelineAuth(nil, false, noopEvalHeaders)
		if r != nil || triggered || err != nil {
			t.Fatalf("ResolvePipelineAuth(nil) = (%v, %v, %v), want (nil, false, nil)", r, triggered, err)
		}
	})

	t.Run("forced with HARNESS_PIPELINE_ID unset errors instead of silently not triggering", func(t *testing.T) {
		clearAuthEnv(t)
		cfg := &PipelineAuthConfig{TokenEnvVar: "PIPELINE_TOKEN"}
		r, triggered, err := ResolvePipelineAuth(cfg, true, noopEvalHeaders)
		if r != nil || !triggered || err == nil || !strings.Contains(err.Error(), hbase.EnvPipelineID) {
			t.Fatalf("ResolvePipelineAuth(forced) = (%v, %v, %v), want error naming %s", r, triggered, err, hbase.EnvPipelineID)
		}
	})

	t.Run("forced with nil cfg errors instead of silently not triggering", func(t *testing.T) {
		clearAuthEnv(t)
		t.Setenv(hbase.EnvPipelineID, "pipe1")
		r, triggered, err := ResolvePipelineAuth(nil, true, noopEvalHeaders)
		if r != nil || !triggered || err == nil {
			t.Fatalf("ResolvePipelineAuth(nil, forced) = (%v, %v, %v), want (nil, true, err)", r, triggered, err)
		}
	})

	t.Run("missing a scope var errors naming it", func(t *testing.T) {
		clearAuthEnv(t)
		t.Setenv(hbase.EnvPipelineID, "pipe1")
		t.Setenv(hbase.EnvAccountID, "acct1")
		// HARNESS_ORG_ID deliberately left unset.
		cfg := &PipelineAuthConfig{TokenEnvVar: "PIPELINE_TOKEN"}
		r, triggered, err := ResolvePipelineAuth(cfg, false, noopEvalHeaders)
		if r != nil || !triggered || err == nil || !strings.Contains(err.Error(), hbase.EnvOrgID) {
			t.Fatalf("ResolvePipelineAuth = (%v, %v, %v), want error naming %s", r, triggered, err, hbase.EnvOrgID)
		}
	})

	t.Run("non-VM infra with token unset errors on the missing token, not the infra", func(t *testing.T) {
		clearAuthEnv(t)
		t.Setenv(hbase.EnvPipelineID, "pipe1")
		t.Setenv(hbase.EnvAccountID, "acct1")
		t.Setenv(hbase.EnvOrgID, "org1")
		t.Setenv(hbase.EnvProjectID, "proj1")
		t.Setenv(hbase.EnvInfra, "KUBERNETES")
		cfg := &PipelineAuthConfig{TokenEnvVar: "PIPELINE_TOKEN"}
		r, triggered, err := ResolvePipelineAuth(cfg, false, noopEvalHeaders)
		if r != nil || !triggered || err == nil || !strings.Contains(err.Error(), "PIPELINE_TOKEN") {
			t.Fatalf("ResolvePipelineAuth = (%v, %v, %v), want error naming PIPELINE_TOKEN", r, triggered, err)
		}
	})

	t.Run("non-VM infra with token set succeeds — pipeline auth is infra-agnostic", func(t *testing.T) {
		clearAuthEnv(t)
		t.Setenv(hbase.EnvPipelineID, "pipe1")
		t.Setenv(hbase.EnvAccountID, "acct1")
		t.Setenv(hbase.EnvOrgID, "org1")
		t.Setenv(hbase.EnvProjectID, "proj1")
		t.Setenv(hbase.EnvInfra, "KUBERNETES")
		t.Setenv("PIPELINE_TOKEN", "tok123")
		cfg := &PipelineAuthConfig{TokenEnvVar: "PIPELINE_TOKEN"}
		r, triggered, err := ResolvePipelineAuth(cfg, false, noopEvalHeaders)
		if err != nil || !triggered || r == nil {
			t.Fatalf("ResolvePipelineAuth = (%v, %v, %v), want a resolved pipeline auth on non-VM infra too", r, triggered, err)
		}
	})

	t.Run("VM infra with token unset errors", func(t *testing.T) {
		clearAuthEnv(t)
		t.Setenv(hbase.EnvPipelineID, "pipe1")
		t.Setenv(hbase.EnvAccountID, "acct1")
		t.Setenv(hbase.EnvOrgID, "org1")
		t.Setenv(hbase.EnvProjectID, "proj1")
		t.Setenv(hbase.EnvInfra, hbase.InfraVM)
		cfg := &PipelineAuthConfig{TokenEnvVar: "PIPELINE_TOKEN"}
		r, triggered, err := ResolvePipelineAuth(cfg, false, noopEvalHeaders)
		if r != nil || !triggered || err == nil {
			t.Fatalf("ResolvePipelineAuth = (%v, %v, %v), want (nil, true, err)", r, triggered, err)
		}
	})

	t.Run("happy path: VM infra, scope and token set, headers evaluated", func(t *testing.T) {
		clearAuthEnv(t)
		t.Setenv(hbase.EnvPipelineID, "pipe1")
		t.Setenv(hbase.EnvAccountID, "acct1")
		t.Setenv(hbase.EnvOrgID, "org1")
		t.Setenv(hbase.EnvProjectID, "proj1")
		t.Setenv(hbase.EnvInfra, hbase.InfraVM)
		t.Setenv("PIPELINE_TOKEN", "tok123")
		t.Setenv("PIPELINE_API_URL", "https://ti.example.com")
		cfg := &PipelineAuthConfig{
			TokenEnvVar:  "PIPELINE_TOKEN",
			APIURLEnvVar: "PIPELINE_API_URL",
			Headers:      map[string]string{"Authorization": "ignored by noopEvalHeaders"},
		}
		r, triggered, err := ResolvePipelineAuth(cfg, false, noopEvalHeaders)
		if err != nil || !triggered || r == nil {
			t.Fatalf("ResolvePipelineAuth = (%v, %v, %v), want a resolved pipeline auth", r, triggered, err)
		}
		want := &ResolvedAuth{
			Source:    SourcePipeline,
			AccountID: "acct1",
			OrgID:     "org1",
			ProjectID: "proj1",
			APIUrl:    "https://ti.example.com",
			Headers:   map[string]string{"Authorization": "Bearer tok123"},
		}
		if r.Source != want.Source || r.AccountID != want.AccountID || r.OrgID != want.OrgID ||
			r.ProjectID != want.ProjectID || r.APIUrl != want.APIUrl || r.Headers["Authorization"] != want.Headers["Authorization"] {
			t.Errorf("ResolvedAuth = %+v, want %+v", *r, *want)
		}
	})
}

func TestSetAuthHeader_PipelineHeadersTakePriority(t *testing.T) {
	r := &ResolvedAuth{
		AuthType: AuthTypePAT,
		PATToken: "pat.acct.id.secret",
		Headers:  map[string]string{"x-api-key": "CIManager tok123"},
	}
	req, err := http.NewRequest(http.MethodGet, "https://example.com", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	r.SetAuthHeader(req)
	if got := req.Header.Get("x-api-key"); got != "CIManager tok123" {
		t.Errorf("x-api-key header = %q, want %q", got, "CIManager tok123")
	}
	if got := req.Header.Get("Authorization"); got != "" {
		t.Errorf("Authorization header = %q, want empty — pipeline headers must fully replace, not stack", got)
	}
}

func TestSetAuthHeader_HarnessAccount(t *testing.T) {
	tests := []struct {
		name string
		auth ResolvedAuth
		pre  string
		want string
	}{
		{"PAT sets account", ResolvedAuth{AuthType: AuthTypePAT, PATToken: "pat", AccountID: "acct"}, "", "acct"},
		{"SSO sets account", ResolvedAuth{AuthType: AuthTypeSSO, SSOToken: "tok", AccountID: "acct"}, "", "acct"},
		{"pipeline headers still get account", ResolvedAuth{Headers: map[string]string{"x-api-key": "k"}, AccountID: "acct"}, "", "acct"},
		{"pipeline header wins", ResolvedAuth{Headers: map[string]string{"Harness-Account": "other"}, AccountID: "acct"}, "", "other"},
		{"existing header kept", ResolvedAuth{AuthType: AuthTypePAT, PATToken: "pat", AccountID: "acct"}, "preset", "preset"},
		{"empty account omitted", ResolvedAuth{AuthType: AuthTypePAT, PATToken: "pat"}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, _ := http.NewRequest("GET", "https://example.com", nil)
			if tt.pre != "" {
				req.Header.Set("Harness-Account", tt.pre)
			}
			tt.auth.SetAuthHeader(req)
			if got := req.Header.Get("Harness-Account"); got != tt.want {
				t.Errorf("Harness-Account = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestProfileAPIKeyEnvVar(t *testing.T) {
	for name, want := range map[string]string{
		"default":  "HARNESS_PROFILE_DEFAULT_API_KEY",
		"my-prod":  "HARNESS_PROFILE_MY_PROD_API_KEY",
		"acme.dev": "HARNESS_PROFILE_ACME_DEV_API_KEY",
		"Team 2":   "HARNESS_PROFILE_TEAM_2_API_KEY",
	} {
		if got := ProfileAPIKeyEnvVar(name); got != want {
			t.Errorf("ProfileAPIKeyEnvVar(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestResolveProfileTokenFromEnv(t *testing.T) {
	const fileTok = "pat.test-account.file-token.not-a-secret"
	const envTok = "pat.test-account.env-token.not-a-secret"
	setup := func(t *testing.T, withFileCred bool, authType AuthType) {
		t.Helper()
		clearAuthEnv(t)
		t.Setenv(hbase.EnvCLIHome, t.TempDir())
		cfg := &config.Config{Profiles: map[string]*config.Profile{
			"my-prod": {AccountID: "test-account", AuthType: authType},
		}}
		if err := config.SaveConfig(cfg); err != nil {
			t.Fatal(err)
		}
		if withFileCred {
			if err := SetCredential("my-prod", fileTok); err != nil {
				t.Fatal(err)
			}
		}
	}

	t.Run("env var wins over credentials file", func(t *testing.T) {
		setup(t, true, "")
		t.Setenv("HARNESS_PROFILE_MY_PROD_API_KEY", envTok)
		r, err := resolveProfile("my-prod")
		if err != nil {
			t.Fatal(err)
		}
		if r.PATToken != envTok || r.TokenEnvVar != "HARNESS_PROFILE_MY_PROD_API_KEY" {
			t.Errorf("got token %q, env var %q", r.PATToken, r.TokenEnvVar)
		}
	})
	t.Run("env var works with no credentials file entry", func(t *testing.T) {
		setup(t, false, "")
		t.Setenv("HARNESS_PROFILE_MY_PROD_API_KEY", envTok)
		r, err := resolveProfile("my-prod")
		if err != nil {
			t.Fatal(err)
		}
		if r.PATToken != envTok {
			t.Errorf("got token %q", r.PATToken)
		}
	})
	t.Run("falls back to credentials file", func(t *testing.T) {
		setup(t, true, "")
		r, err := resolveProfile("my-prod")
		if err != nil {
			t.Fatal(err)
		}
		if r.PATToken != fileTok || r.TokenEnvVar != "" {
			t.Errorf("got token %q, env var %q", r.PATToken, r.TokenEnvVar)
		}
	})
	t.Run("missing token error names the env var", func(t *testing.T) {
		setup(t, false, "")
		_, err := resolveProfile("my-prod")
		if err == nil || !strings.Contains(err.Error(), "HARNESS_PROFILE_MY_PROD_API_KEY") {
			t.Errorf("unexpected error: %v", err)
		}
	})
	t.Run("unreadable credentials file does not block the env var", func(t *testing.T) {
		setup(t, false, "")
		// A directory at the credentials path makes reading it fail.
		if err := os.MkdirAll(hbase.GetCredentialsFilePath(), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadCredentials(); err == nil {
			t.Fatal("expected credentials read to fail")
		}
		t.Setenv("HARNESS_PROFILE_MY_PROD_API_KEY", envTok)
		if _, err := resolveProfile("my-prod"); err != nil {
			t.Errorf("env var should not need the credentials file: %v", err)
		}
	})
	t.Run("stored identity is not attributed to the env key", func(t *testing.T) {
		setup(t, true, "")
		cfg, _ := config.LoadConfig()
		cfg.Profiles["my-prod"].Email = "owner@example.com"
		cfg.Profiles["my-prod"].UserID = "owner-uuid"
		cfg.Profiles["my-prod"].UserType = config.UserTypeUser
		if err := config.SaveConfig(cfg); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HARNESS_PROFILE_MY_PROD_API_KEY", envTok)
		r, err := resolveProfile("my-prod")
		if err != nil {
			t.Fatal(err)
		}
		if r.Email != "" || r.UserID != "" || r.UserType != "" {
			t.Errorf("identity leaked: %q %q %q", r.Email, r.UserID, r.UserType)
		}
	})
	t.Run("SSO profiles ignore the env var", func(t *testing.T) {
		setup(t, false, AuthTypeSSO)
		t.Setenv("HARNESS_PROFILE_MY_PROD_API_KEY", envTok)
		if _, err := resolveProfile("my-prod"); err == nil {
			t.Error("expected error: SSO profile must not use the env var")
		}
	})
}

func TestResolveProfileTracksImplicitRegistryURL(t *testing.T) {
	for _, tt := range []struct {
		name         string
		saved        string
		want         string
		wantImplicit bool
	}{
		{name: "missing", want: hbase.DefaultRegistryURL, wantImplicit: true},
		{name: "explicit production", saved: hbase.DefaultRegistryURL, want: hbase.DefaultRegistryURL},
		{name: "explicit non-production", saved: "https://registry.example.test", want: "https://registry.example.test"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clearAuthEnv(t)
			t.Setenv(hbase.EnvCLIHome, t.TempDir())
			if err := config.SaveConfig(&config.Config{Profiles: map[string]*config.Profile{
				"my-prod": {AccountID: "test-account", RegistryURL: tt.saved},
			}}); err != nil {
				t.Fatal(err)
			}
			if err := SetCredential("my-prod", "pat.test-account.[redacted]"); err != nil {
				t.Fatal(err)
			}
			r, err := resolveProfile("my-prod")
			if err != nil {
				t.Fatal(err)
			}
			if r.RegistryURL != tt.want || r.RegistryURLImplicit != tt.wantImplicit {
				t.Errorf("RegistryURL = %q, implicit = %v; want %q, %v", r.RegistryURL, r.RegistryURLImplicit, tt.want, tt.wantImplicit)
			}
		})
	}
}
