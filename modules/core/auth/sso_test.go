// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coreauth "github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/config"
	"github.com/harness/cli/v3/pkg/hbase"
)

func TestRunSSOLoginPersistsDiscoveredRegistryURLForDockerHelper(t *testing.T) {
	isolatedDir(t)
	t.Setenv(hbase.EnvAPIKey, "")
	t.Setenv(hbase.EnvProfile, "")

	encodeClaims := func(claims map[string]any) string {
		encode := func(v any) string {
			data, _ := json.Marshal(v)
			return base64.RawURLEncoding.EncodeToString(data)
		}
		return encode(map[string]string{"alg": "none"}) + "." + encode(claims) + ".test"
	}
	accessToken := encodeClaims(map[string]any{
		"account_id": "test-account",
		"exp":        time.Now().Add(time.Hour).Unix(),
	})
	refreshToken := dockerHelperJWT(time.Now().Add(2 * time.Hour))

	var oauthServer *httptest.Server
	oauthServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(coreauth.AuthServerMeta{
				Issuer:                oauthServer.URL,
				AuthorizationEndpoint: oauthServer.URL + "/authorize",
				TokenEndpoint:         oauthServer.URL + "/token",
			})
		case "/token":
			if err := r.ParseForm(); err != nil {
				t.Errorf("parsing token request: %v", err)
			}
			if got := r.Form.Get("grant_type"); got != "authorization_code" {
				t.Errorf("grant_type = %q, want authorization_code", got)
			}
			if got := r.Form.Get("code"); got != "test-authorization-code" {
				t.Errorf("code = %q, want test-authorization-code", got)
			}
			if r.Form.Get("code_verifier") == "" {
				t.Error("token exchange omitted the PKCE verifier")
			}
			if got := r.Form.Get("redirect_uri"); got != fmt.Sprintf("http://localhost:%d%s", ssoPort, ssoCallbackPath) {
				t.Errorf("redirect_uri = %q", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{
				"access_token":  accessToken,
				"refresh_token": refreshToken,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer oauthServer.Close()
	t.Setenv(hbase.EnvSSOAuthServerURL, oauthServer.URL)
	t.Setenv(hbase.EnvSSOClientID, "test-client")

	const registryURL = "https://registry.example.test"
	var systemInfoCalls atomic.Int32
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gateway/har/api/v3/system/info" {
			systemInfoCalls.Add(1)
			if got := r.Header.Get("Authorization"); got != "Bearer "+accessToken {
				t.Errorf("system/info Authorization = %q, want the SSO bearer token", got)
			}
			if got := r.Header.Get("x-api-key"); got != "" {
				t.Errorf("system/info x-api-key = %q, want empty", got)
			}
			if got := r.Header.Get(coreauth.HeaderHarnessAccount); got != "test-account" {
				t.Errorf("system/info account header = %q, want test-account", got)
			}
			if got := r.URL.Query().Get("account_identifier"); got != "test-account" {
				t.Errorf("system/info account_identifier = %q, want test-account", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]string{"registryUrl": registryURL},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer apiServer.Close()
	t.Setenv(hbase.EnvSSOBaseURL, apiServer.URL)

	browserResult := make(chan error, 1)
	originalOpenBrowser := openBrowser
	openBrowser = func(rawURL string) error {
		go func() {
			authorizationURL, err := url.Parse(rawURL)
			if err != nil {
				browserResult <- err
				return
			}
			query := authorizationURL.Query()
			if got := authorizationURL.Scheme + "://" + authorizationURL.Host + authorizationURL.Path; got != oauthServer.URL+"/authorize" {
				browserResult <- fmt.Errorf("authorization endpoint = %q", got)
				return
			}
			if query.Get("code_challenge") == "" || query.Get("code_challenge_method") != "S256" {
				browserResult <- fmt.Errorf("authorization URL omitted the S256 PKCE challenge")
				return
			}
			callbackURL, err := url.Parse(query.Get("redirect_uri"))
			if err != nil {
				browserResult <- err
				return
			}
			callbackQuery := callbackURL.Query()
			callbackQuery.Set("code", "test-authorization-code")
			callbackQuery.Set("state", query.Get("state"))
			callbackURL.RawQuery = callbackQuery.Encode()
			resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(callbackURL.String())
			if err != nil {
				browserResult <- err
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				browserResult <- fmt.Errorf("callback status = %d", resp.StatusCode)
				return
			}
			browserResult <- nil
		}()
		return nil
	}
	t.Cleanup(func() { openBrowser = originalOpenBrowser })

	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	const profileName = "selected"
	loginResult := make(chan error, 1)
	go func() {
		loginResult <- runSSOLogin(testCtx(map[string]any{}), cfg, profileName)
	}()
	select {
	case err := <-loginResult:
		if err != nil {
			t.Fatalf("runSSOLogin: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("runSSOLogin did not complete")
	}
	if err := <-browserResult; err != nil {
		t.Fatalf("browser callback: %v", err)
	}
	if got := systemInfoCalls.Load(); got != 1 {
		t.Fatalf("system/info calls = %d, want 1", got)
	}

	savedConfig, err := config.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	savedProfile := savedConfig.Profiles[profileName]
	if savedProfile == nil || savedProfile.RegistryURL != registryURL {
		t.Fatalf("saved profile registry_url = %+v, want %q", savedProfile, registryURL)
	}
	credentials, err := coreauth.LoadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	if credentials[profileName] == nil || credentials[profileName].SSOToken != accessToken {
		t.Fatal("SSO credentials were not persisted for the selected profile")
	}

	var output bytes.Buffer
	helperCtx := testCtx(map[string]any{"profile": profileName})
	helperCtx.Id = "get"
	if err := runDockerHelper(helperCtx, strings.NewReader("registry.example.test\n"), &output); err != nil {
		t.Fatalf("docker helper could not use the saved login profile: %v", err)
	}
	var credential dockerCredential
	if err := json.Unmarshal(output.Bytes(), &credential); err != nil {
		t.Fatal(err)
	}
	if credential.Secret != accessToken || credential.Username != dockerCredentialUsername {
		t.Error("docker helper did not return the SSO credential saved by login")
	}
}
