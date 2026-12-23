// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreauth "github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/config"
	"github.com/harness/cli/v3/pkg/hbase"
)

type ssoRegistryLoginFixture struct {
	server            *httptest.Server
	accessToken       string
	refreshToken      string
	registryRequests  int
	authorization     string
	apiKey            string
	accountHeader     string
	accountIdentifier string
}

func newSSORegistryLoginFixture(t *testing.T, status int, responseBody string) (*ssoRegistryLoginFixture, *cmdctx.Ctx) {
	t.Helper()
	f := &ssoRegistryLoginFixture{
		accessToken:  ssoRegistryTestJWT(time.Now().Add(time.Hour)),
		refreshToken: ssoRegistryTestJWT(time.Now().Add(24 * time.Hour)),
	}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			json.NewEncoder(w).Encode(map[string]string{
				"issuer":                 f.server.URL,
				"authorization_endpoint": f.server.URL + "/authorize",
				"token_endpoint":         f.server.URL + "/token",
			})
		case "/gateway/har/api/v3/system/info":
			f.registryRequests++
			f.authorization = r.Header.Get("Authorization")
			f.apiKey = r.Header.Get("x-api-key")
			f.accountHeader = r.Header.Get(coreauth.HeaderHarnessAccount)
			f.accountIdentifier = r.URL.Query().Get("account_identifier")
			w.WriteHeader(status)
			io.WriteString(w, responseBody) //nolint:errcheck
		default:
			io.WriteString(w, `{"data":{"name":"test","uuid":"user-id"}}`) //nolint:errcheck
		}
	}))
	t.Cleanup(f.server.Close)

	t.Setenv(hbase.EnvSSOAuthServerURL, f.server.URL)
	t.Setenv(hbase.EnvSSOBaseURL, f.server.URL)
	previousPKCEFlow := ssoPKCEFlow
	ssoPKCEFlow = func(meta *coreauth.AuthServerMeta) (string, string, string, string, string, error) {
		return f.accessToken, f.refreshToken, "acctid", "qa.example.com", "user@example.com", nil
	}
	t.Cleanup(func() { ssoPKCEFlow = previousPKCEFlow })

	return f, isolatedCtx(t, map[string]any{
		"sso":         true,
		"profile":     "default",
		"org":         "orgid",
		"project":     "projectid",
		"no-validate": false,
	})
}

func TestLoginHandlerSSODiscoversAndSavesRegistryURL(t *testing.T) {
	tests := []struct {
		name        string
		registryURL string
		requestURL  string
		existing    bool
	}{
		{name: "production", registryURL: "https://pkg.harness.io"},
		{name: "QA", registryURL: "https://pkg.qa.harness.io"},
		{name: "EU", registryURL: "https://pkg.eu.harness.io"},
		{name: "HTTP with path and nondefault port", registryURL: "http://registry.example.com:8080/v2/"},
		{name: "HTTPS with explicit default port", registryURL: "https://registry.example.com:443"},
		{name: "HTTPS with nondefault port", registryURL: "https://registry.example.com:5443/v2/"},
		{name: "IPv6 with default port and path", registryURL: "https://[2001:db8::1]/v2/"},
		{name: "IPv6 with nondefault port", registryURL: "https://[2001:db8::1]:5443/v2/"},
		{name: "HTTPS with minimum port", registryURL: "https://registry.example.com:1/v2/"},
		{name: "HTTP with maximum port", registryURL: "http://127.0.0.1:65535/v2/"},
		{name: "IPv6 with minimum port", registryURL: "http://[2001:db8::1]:1/v2/"},
		{name: "IPv6 with maximum port", registryURL: "https://[2001:db8::1]:65535/v2/"},
		{name: "HTTPS leading zero port", registryURL: "https://registry.example.com:0443/v2/", requestURL: "https://registry.example.com:443"},
		{name: "HTTPS reverse leading zero port", registryURL: "https://registry.example.com:443/v2/", requestURL: "https://registry.example.com:0443"},
		{name: "HTTP leading zero port", registryURL: "http://127.0.0.1:00080/v2/", requestURL: "http://127.0.0.1:80"},
		{name: "HTTP reverse leading zero port", registryURL: "http://127.0.0.1:80/v2/", requestURL: "http://127.0.0.1:00080"},
		{name: "IPv6 leading zero port", registryURL: "https://[2001:db8::1]:065535/v2/", requestURL: "https://[2001:db8::1]:65535"},
		{name: "IPv6 reverse leading zero port", registryURL: "https://[2001:db8::1]:65535/v2/", requestURL: "https://[2001:db8::1]:065535"},
		{name: "overwrite replaces saved registry URL", registryURL: "https://pkg.eu.harness.io", existing: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"data":{"registryUrl":%q}}`, tc.registryURL)
			f, ctx := newSSORegistryLoginFixture(t, http.StatusOK, body)
			if tc.existing {
				ctx.FlagValues["overwrite"] = true
				cfg := &config.Config{Profiles: map[string]*config.Profile{
					"default": {
						APIUrl:      "https://old.example.com",
						AccountID:   "old-account",
						RegistryURL: "https://old-registry.example.com",
						AuthType:    config.AuthTypeSSO,
					},
				}}
				if err := config.SaveConfig(cfg); err != nil {
					t.Fatalf("saving existing profile: %v", err)
				}
			}

			if err := LoginHandler(ctx); err != nil {
				t.Fatalf("LoginHandler() error = %v", err)
			}
			cfg, err := config.LoadConfig()
			if err != nil {
				t.Fatalf("loading saved config: %v", err)
			}
			profile := cfg.Profiles["default"]
			if profile == nil {
				t.Fatal("SSO profile was not saved")
			}
			if profile.RegistryURL != tc.registryURL {
				t.Fatalf("registry_url = %q, want %q", profile.RegistryURL, tc.registryURL)
			}
			if f.registryRequests != 1 {
				t.Fatalf("system/info requests = %d, want 1", f.registryRequests)
			}
			if f.authorization != "Bearer "+f.accessToken || f.apiKey != "" {
				t.Fatalf("system/info authentication = Authorization %q, x-api-key %q", f.authorization, f.apiKey)
			}
			if f.accountHeader != "acctid" || f.accountIdentifier != "acctid" {
				t.Fatalf("system/info account = header %q, query %q", f.accountHeader, f.accountIdentifier)
			}
			credentials, err := coreauth.LoadCredentials()
			if err != nil {
				t.Fatalf("loading credentials: %v", err)
			}
			if got := credentials["default"]; got == nil || got.SSOToken != f.accessToken || got.RefreshToken != f.refreshToken {
				t.Fatal("SSO credentials were not saved with the discovered profile")
			}

			f.server.Close()
			requestURL := tc.requestURL
			if requestURL == "" {
				requestURL = tc.registryURL
			}
			output, helperErr := invokeSSOTestDockerHelper(t, requestURL)
			if helperErr != nil {
				t.Fatalf("DockerHelperHandler() rejected discovered registry URL: %v", helperErr)
			}
			var credential dockerCredential
			if err := json.Unmarshal(output, &credential); err != nil || credential.Secret != f.accessToken || credential.ServerURL != requestURL {
				t.Fatalf("discovered registry helper output = %q, error = %v; want original ServerURL %q", output, err, requestURL)
			}
			if f.registryRequests != 1 {
				t.Fatalf("system/info requests = %d after helper request, want only the login request", f.registryRequests)
			}
		})
	}
}

func invokeSSOLoginCaptureStderr(t *testing.T, ctx *cmdctx.Ctx) (string, error) {
	t.Helper()
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStderr := os.Stderr
	os.Stderr = stderrW
	loginErr := LoginHandler(ctx)
	os.Stderr = oldStderr
	if err := stderrW.Close(); err != nil {
		t.Fatal(err)
	}
	output, readErr := io.ReadAll(stderrR)
	_ = stderrR.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(output), loginErr
}

func TestLoginHandlerSSORegistryDiscoveryFailureSavesApplicationURLFallback(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{name: "transient API failure", status: http.StatusServiceUnavailable, body: `{"message":"discovery-response-secret"}`},
		{name: "invalid response", status: http.StatusOK, body: `not-json-discovery-response-secret`},
		{name: "malformed registry URL type", status: http.StatusOK, body: `{"data":{"registryUrl":123}}`},
		{name: "missing registry URL", status: http.StatusOK, body: `{"data":{}}`},
		{name: "unparseable registry URL", status: http.StatusOK, body: `{"data":{"registryUrl":"://not-a-url"}}`},
		{name: "whitespace-only registry URL", status: http.StatusOK, body: `{"data":{"registryUrl":"   "}}`},
		{name: "unsupported registry URL scheme", status: http.StatusOK, body: `{"data":{"registryUrl":"ftp://registry.example.com"}}`},
		{name: "registry URL with userinfo", status: http.StatusOK, body: `{"data":{"registryUrl":"https://user:discovery-response-secret@registry.example.com"}}`},
		{name: "registry URL with missing host", status: http.StatusOK, body: `{"data":{"registryUrl":"https:///v2/"}}`},
		{name: "registry URL with query", status: http.StatusOK, body: `{"data":{"registryUrl":"https://registry.example.com/?secret=discovery-response-secret"}}`},
		{name: "registry URL with zero port", status: http.StatusOK, body: `{"data":{"registryUrl":"http://127.0.0.1:0/v2/"}}`},
		{name: "registry URL with port above maximum", status: http.StatusOK, body: `{"data":{"registryUrl":"https://registry.example.test:65536"}}`},
		{name: "registry URL with large out-of-range port", status: http.StatusOK, body: `{"data":{"registryUrl":"http://127.0.0.1:99999/v2/"}}`},
		{name: "registry URL with overflowing port", status: http.StatusOK, body: `{"data":{"registryUrl":"https://registry.example.test:999999999999999999999999999999999999/v2/"}}`},
	}

	for _, tc := range tests {
		for _, existing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/existing=%t", tc.name, existing), func(t *testing.T) {
				f, ctx := newSSORegistryLoginFixture(t, tc.status, tc.body)
				if existing {
					ctx.FlagValues["overwrite"] = true
					if err := config.SaveConfig(&config.Config{Profiles: map[string]*config.Profile{
						"default": {
							APIUrl:      "https://old.example.com",
							AccountID:   "old-account",
							RegistryURL: "https://old-registry.example.com",
							AuthType:    config.AuthTypeSSO,
						},
					}}); err != nil {
						t.Fatalf("saving existing profile: %v", err)
					}
					if err := coreauth.SetSSOCredentials("default", "old-access", "old-refresh"); err != nil {
						t.Fatalf("saving existing credentials: %v", err)
					}
				}

				stderr, err := invokeSSOLoginCaptureStderr(t, ctx)
				if err != nil {
					t.Fatalf("LoginHandler() error = %v", err)
				}
				if !strings.Contains(stderr, "Warning: could not discover registry URL; using the application URL as registry_url") {
					t.Fatalf("stderr = %q, want application-URL fallback warning", stderr)
				}
				if strings.Contains(stderr, "discovery-response-secret") || strings.Contains(stderr, f.accessToken) || strings.Contains(stderr, f.refreshToken) {
					t.Fatalf("stderr exposed discovery or credential material: %q", stderr)
				}

				cfg, err := config.LoadConfig()
				if err != nil {
					t.Fatalf("loading config: %v", err)
				}
				profile := cfg.Profiles["default"]
				const applicationURL = "https://qa.example.com"
				if profile == nil || profile.RegistryURL != applicationURL || profile.UIUrl != applicationURL || profile.APIUrl != f.server.URL || profile.AccountID != "acctid" || profile.AuthType != config.AuthTypeSSO {
					t.Fatalf("saved profile = %#v, want new SSO identity and application-URL fallback distinct from API gateway", profile)
				}
				credentials, err := coreauth.LoadCredentials()
				if err != nil {
					t.Fatalf("loading credentials: %v", err)
				}
				if got := credentials["default"]; got == nil || got.SSOToken != f.accessToken || got.RefreshToken != f.refreshToken {
					t.Fatal("SSO credentials were not saved after registry discovery failure")
				}
				resolved, err := coreauth.Load("default")
				if err != nil {
					t.Fatalf("loading resolved auth: %v", err)
				}
				if resolved.RegistryURL != applicationURL || !resolved.HasSavedRegistryURL {
					t.Fatalf("resolved registry = %q, explicitly saved = %t; want saved application URL", resolved.RegistryURL, resolved.HasSavedRegistryURL)
				}

				f.server.Close()
				output, helperErr := invokeSSOTestDockerHelper(t, applicationURL)
				if helperErr != nil {
					t.Fatalf("DockerHelperHandler() rejected saved application-URL fallback: %v", helperErr)
				}
				var credential dockerCredential
				if err := json.Unmarshal(output, &credential); err != nil || credential.Secret != f.accessToken {
					t.Fatalf("fallback helper output = %q, error = %v", output, err)
				}
				for _, rejected := range []string{hbase.DefaultRegistryURL, "https://old-registry.example.com"} {
					output, helperErr = invokeSSOTestDockerHelper(t, rejected)
					if helperErr == nil || helperErr.Error() != "" || string(output) != dockerHelperNotFound+"\n" {
						t.Fatalf("helper accepted default/old host %q: output %q, error %v", rejected, output, helperErr)
					}
				}
				if f.registryRequests != 1 || f.authorization != "Bearer "+f.accessToken {
					t.Fatalf("system/info request count = %d, Authorization = %q", f.registryRequests, f.authorization)
				}
			})
		}
	}
}

func TestDockerHelperUsesRegistryURLSavedBySSOLogin(t *testing.T) {
	const registryURL = "https://pkg.qa.harness.io"
	f, ctx := newSSORegistryLoginFixture(t, http.StatusOK, fmt.Sprintf(`{"data":{"registryUrl":%q}}`, registryURL))
	if err := LoginHandler(ctx); err != nil {
		t.Fatalf("LoginHandler() error = %v", err)
	}
	f.server.Close()

	oldStdin, oldStdout := os.Stdin, os.Stdout
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdin, os.Stdout = stdinR, stdoutW
	defer func() {
		os.Stdin, os.Stdout = oldStdin, oldStdout
		stdinR.Close()
		stdoutR.Close()
	}()
	if _, err := io.WriteString(stdinW, registryURL+"\n"); err != nil {
		t.Fatal(err)
	}
	stdinW.Close()
	helperCtx := testCtx(map[string]any{"profile": "default"})
	helperCtx.Id = "get"
	if err := DockerHelperHandler(helperCtx); err != nil {
		t.Fatalf("DockerHelperHandler() error = %v", err)
	}
	stdoutW.Close()
	output, err := io.ReadAll(stdoutR)
	if err != nil {
		t.Fatal(err)
	}
	var credential dockerCredential
	if err := json.Unmarshal(output, &credential); err != nil {
		t.Fatalf("decoding helper output %q: %v", output, err)
	}
	if credential.Username != dockerHelperUsername || credential.Secret != f.accessToken {
		t.Fatal("helper did not return the SSO credentials saved by login")
	}
	if f.registryRequests != 1 {
		t.Fatalf("system/info requests = %d after helper request, want only the login request", f.registryRequests)
	}
}

type ssoTestFileState struct {
	data   []byte
	mode   os.FileMode
	exists bool
}

func captureSSOTestFileState(t *testing.T, path string) ssoTestFileState {
	t.Helper()
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return ssoTestFileState{}
	}
	if err != nil {
		t.Fatalf("statting %s: %v", path, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return ssoTestFileState{data: data, mode: info.Mode(), exists: true}
}

func requireSSOTestFileState(t *testing.T, path string, want ssoTestFileState) {
	t.Helper()
	got := captureSSOTestFileState(t, path)
	if got.exists != want.exists {
		t.Fatalf("%s existence = %t, want %t", path, got.exists, want.exists)
	}
	if !want.exists {
		return
	}
	if !bytes.Equal(got.data, want.data) {
		t.Fatalf("%s contents changed after failed SSO login", path)
	}
	if got.mode.Perm() != want.mode.Perm() {
		t.Fatalf("%s permissions = %04o, want %04o", path, got.mode.Perm(), want.mode.Perm())
	}
}

func prepareSSOAtomicityOverwrite(t *testing.T, ctx *cmdctx.Ctx) (string, ssoTestFileState, ssoTestFileState) {
	t.Helper()
	ctx.FlagValues["overwrite"] = true
	cfg := &config.Config{Profiles: map[string]*config.Profile{
		"default": {
			APIUrl:      "https://old.example.com",
			AccountID:   "old-account",
			OrgID:       "old-org",
			ProjectID:   "old-project",
			RegistryURL: "https://old-registry.example.com",
			AuthType:    config.AuthTypeSSO,
			Email:       "old@example.com",
		},
		"unrelated": {
			APIUrl:      "https://unrelated.example.com",
			AccountID:   "unrelated-account",
			RegistryURL: "https://unrelated-registry.example.com",
			AuthType:    config.AuthTypeSSO,
		},
	}}
	if err := config.SaveConfig(cfg); err != nil {
		t.Fatalf("saving existing config: %v", err)
	}
	oldAccessToken := ssoRegistryTestJWT(time.Now().Add(2 * time.Hour))
	if err := coreauth.SetSSOCredentials("default", oldAccessToken, ssoRegistryTestJWT(time.Now().Add(48*time.Hour))); err != nil {
		t.Fatalf("saving existing credentials: %v", err)
	}
	if err := coreauth.SetSSOCredentials("unrelated", "unrelated-access", "unrelated-refresh"); err != nil {
		t.Fatalf("saving unrelated credentials: %v", err)
	}

	for _, path := range []string{hbase.GetConfigFilePath(), hbase.GetCredentialsFilePath()} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}
		data = append([]byte("# non-canonical bytes must survive rollback\n"), data...)
		if err := os.WriteFile(path, data, 0o640); err != nil {
			t.Fatalf("writing non-canonical %s: %v", path, err)
		}
		if err := os.Chmod(path, 0o640); err != nil {
			t.Fatalf("setting %s permissions: %v", path, err)
		}
	}
	return oldAccessToken,
		captureSSOTestFileState(t, hbase.GetConfigFilePath()),
		captureSSOTestFileState(t, hbase.GetCredentialsFilePath())
}

func invokeSSOTestDockerHelper(t *testing.T, registryURL string) ([]byte, error) {
	t.Helper()
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		stdinR.Close()
		stdinW.Close()
		t.Fatal(err)
	}
	if _, err := io.WriteString(stdinW, registryURL+"\n"); err != nil {
		t.Fatal(err)
	}
	stdinW.Close()

	oldStdin, oldStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = stdinR, stdoutW
	defer func() {
		os.Stdin, os.Stdout = oldStdin, oldStdout
		stdinR.Close()
		stdoutR.Close()
		stdoutW.Close()
	}()
	helperCtx := testCtx(map[string]any{"profile": "default"})
	helperCtx.Id = "get"
	helperErr := DockerHelperHandler(helperCtx)
	os.Stdin, os.Stdout = oldStdin, oldStdout
	if err := stdoutW.Close(); err != nil {
		t.Fatal(err)
	}
	output, err := io.ReadAll(stdoutR)
	if err != nil {
		t.Fatal(err)
	}
	return output, helperErr
}

func requireSSOOverwritePairPreserved(t *testing.T, oldAccessToken string) {
	t.Helper()
	output, err := invokeSSOTestDockerHelper(t, "https://new-registry.example.com")
	if err == nil || err.Error() != "" || string(output) != dockerHelperNotFound+"\n" {
		t.Fatalf("helper accepted the new registry after failed overwrite: output %q, error %v", output, err)
	}
	output, err = invokeSSOTestDockerHelper(t, "https://old-registry.example.com")
	if err != nil {
		t.Fatalf("helper rejected the preserved old registry: %v", err)
	}
	var credential dockerCredential
	if err := json.Unmarshal(output, &credential); err != nil {
		t.Fatalf("decoding old-registry helper output: %v", err)
	}
	if credential.Username != dockerHelperUsername || credential.Secret != oldAccessToken {
		t.Fatal("helper did not preserve the old profile/credential pair")
	}
}

func TestLoginHandlerSSOCredentialSaveFailureIsAtomic(t *testing.T) {
	for _, discovery := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "failed discovery", status: http.StatusServiceUnavailable, body: `{"message":"discovery unavailable"}`},
		{name: "malformed discovery", status: http.StatusOK, body: `{"data":{"registryUrl":"://not-a-url"}}`},
	} {
		t.Run(discovery.name, func(t *testing.T) {
			for _, existing := range []bool{false, true} {
				t.Run(fmt.Sprintf("existing=%t", existing), func(t *testing.T) {
					_, ctx := newSSORegistryLoginFixture(t, discovery.status, discovery.body)
					oldAccessToken := ""
					configState := captureSSOTestFileState(t, hbase.GetConfigFilePath())
					credentialsState := captureSSOTestFileState(t, hbase.GetCredentialsFilePath())
					if existing {
						oldAccessToken, configState, credentialsState = prepareSSOAtomicityOverwrite(t, ctx)
					}

					previousSaveCredentials := saveSSOCredentials
					t.Cleanup(func() { saveSSOCredentials = previousSaveCredentials })
					injectedErr := errors.New("injected credential write failure")
					saveSSOCredentials = func(string, string, string) error { return injectedErr }

					err := LoginHandler(ctx)
					if !errors.Is(err, injectedErr) || !strings.Contains(err.Error(), "saving credentials") {
						t.Fatalf("LoginHandler() error = %v, want injected credential failure", err)
					}
					requireSSOTestFileState(t, hbase.GetConfigFilePath(), configState)
					requireSSOTestFileState(t, hbase.GetCredentialsFilePath(), credentialsState)
					if existing {
						requireSSOOverwritePairPreserved(t, oldAccessToken)
					}
				})
			}
		})
	}
}

func TestLoginHandlerSSOConfigSaveFailureRollsBackCredentials(t *testing.T) {
	for _, discovery := range []struct {
		name         string
		status       int
		body         string
		wantRegistry string
	}{
		{name: "successful discovery", status: http.StatusOK, body: `{"data":{"registryUrl":"https://new-registry.example.com"}}`, wantRegistry: "https://new-registry.example.com"},
		{name: "failed discovery", status: http.StatusServiceUnavailable, body: `{"message":"unavailable"}`, wantRegistry: "https://qa.example.com"},
		{name: "malformed discovery", status: http.StatusOK, body: `{"data":{"registryUrl":"://not-a-url"}}`, wantRegistry: "https://qa.example.com"},
	} {
		t.Run(discovery.name, func(t *testing.T) {
			for _, existing := range []bool{false, true} {
				t.Run(fmt.Sprintf("existing=%t", existing), func(t *testing.T) {
					f, ctx := newSSORegistryLoginFixture(t, discovery.status, discovery.body)
					oldAccessToken := ""
					configState := captureSSOTestFileState(t, hbase.GetConfigFilePath())
					credentialsState := captureSSOTestFileState(t, hbase.GetCredentialsFilePath())
					if existing {
						oldAccessToken, configState, credentialsState = prepareSSOAtomicityOverwrite(t, ctx)
					}

					previousSaveConfig := saveSSOConfig
					t.Cleanup(func() { saveSSOConfig = previousSaveConfig })
					injectedErr := errors.New("injected config failure after write")
					credentialWriteObserved := false
					saveSSOConfig = func(cfg *config.Config) error {
						credentials, err := coreauth.LoadCredentials()
						if err != nil {
							return err
						}
						credential := credentials["default"]
						if credential == nil || credential.SSOToken != f.accessToken || credential.RefreshToken != f.refreshToken {
							return errors.New("new SSO credentials were not written before config")
						}
						credentialWriteObserved = true
						wantRegistry := discovery.wantRegistry
						if got := cfg.Profiles["default"].RegistryURL; got != wantRegistry {
							return fmt.Errorf("registry_url = %q, want %q", got, wantRegistry)
						}
						if err := previousSaveConfig(cfg); err != nil {
							return err
						}
						return injectedErr
					}

					_, err := invokeSSOLoginCaptureStderr(t, ctx)
					if !errors.Is(err, injectedErr) || !strings.Contains(err.Error(), "saving profile") {
						t.Fatalf("LoginHandler() error = %v, want injected config failure", err)
					}
					if !credentialWriteObserved {
						t.Fatal("config save was not attempted after the credential write")
					}
					requireSSOTestFileState(t, hbase.GetConfigFilePath(), configState)
					requireSSOTestFileState(t, hbase.GetCredentialsFilePath(), credentialsState)
					if existing {
						requireSSOOverwritePairPreserved(t, oldAccessToken)
					}
				})
			}
		})
	}
}

func TestLoginHandlerSSOConfigSaveFailureReportsCredentialRollbackFailure(t *testing.T) {
	_, ctx := newSSORegistryLoginFixture(t, http.StatusOK, `{"data":{"registryUrl":"https://new-registry.example.com"}}`)
	_, configState, _ := prepareSSOAtomicityOverwrite(t, ctx)
	previousSaveConfig := saveSSOConfig
	t.Cleanup(func() { saveSSOConfig = previousSaveConfig })
	injectedErr := errors.New("injected config failure requiring rollback")
	saveSSOConfig = func(cfg *config.Config) error {
		if err := previousSaveConfig(cfg); err != nil {
			return err
		}
		path := hbase.GetCredentialsFilePath()
		if err := os.Remove(path); err != nil {
			return err
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(path, "blocks-rollback"), []byte("x"), 0o600); err != nil {
			return err
		}
		return injectedErr
	}

	err := LoginHandler(ctx)
	if !errors.Is(err, injectedErr) || !strings.Contains(err.Error(), "saving profile") ||
		!strings.Contains(err.Error(), "restoring previous SSO state failed") || !strings.Contains(err.Error(), "credentials") {
		t.Fatalf("LoginHandler() error = %v, want config and credential rollback failures", err)
	}
	requireSSOTestFileState(t, hbase.GetConfigFilePath(), configState)
}

func ssoRegistryTestJWT(expiry time.Time) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	payload, _ := json.Marshal(map[string]any{
		"account_id": "acctid",
		"email":      "user@example.com",
		"exp":        expiry.Unix(),
	})
	return header + "." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}
