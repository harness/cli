// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	coreauth "github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/config"
	"github.com/harness/cli/v3/pkg/hbase"
)

func TestDockerHelperHandlerGetHostMatching(t *testing.T) {
	accessToken := dockerHelperTestJWT(time.Now().Add(time.Hour))
	tests := []struct {
		name        string
		registryURL string
		input       string
		wantErr     string
	}{
		{name: "bare host", registryURL: "https://registry.example.com", input: "registry.example.com\n"},
		{name: "bare host explicit default port", registryURL: "https://registry.example.com", input: "registry.example.com:443"},
		{name: "scheme and slash", registryURL: "https://registry.example.com", input: "https://registry.example.com/\n"},
		{name: "case and trailing dot", registryURL: "https://registry.example.com", input: "HTTPS://REGISTRY.EXAMPLE.COM.:443"},
		{name: "non-default port without scheme", registryURL: "https://registry.example.com:8443", input: "registry.example.com:8443"},
		{name: "non-default port with scheme", registryURL: "https://registry.example.com:8443", input: "https://registry.example.com:8443"},
		{name: "HTTP profile", registryURL: "http://registry.example.com", input: "http://registry.example.com"},
		{name: "HTTP profile explicit default port", registryURL: "http://registry.example.com", input: "http://registry.example.com:80"},
		{name: "HTTP profile non-default port without scheme", registryURL: "http://registry.example.com:8080", input: "registry.example.com:8080"},
		{name: "unknown host", registryURL: "https://registry.example.com", input: "other.example.com", wantErr: dockerHelperNotFound},
		{name: "lookalike host", registryURL: "https://registry.example.com", input: "registry.example.com.attacker.invalid", wantErr: dockerHelperNotFound},
		{name: "wrong port", registryURL: "https://registry.example.com", input: "registry.example.com:8443", wantErr: dockerHelperNotFound},
		{name: "scheme downgrade changes default port", registryURL: "https://registry.example.com", input: "http://registry.example.com", wantErr: dockerHelperNotFound},
		{name: "scheme downgrade explicit HTTPS default port", registryURL: "https://registry.example.com", input: "http://registry.example.com:443", wantErr: dockerHelperNotFound},
		{name: "scheme downgrade explicit non-default port", registryURL: "https://registry.example.com:8443", input: "http://registry.example.com:8443", wantErr: dockerHelperNotFound},
		{name: "scheme upgrade", registryURL: "http://registry.example.com", input: "https://registry.example.com:80", wantErr: dockerHelperNotFound},
		{name: "scheme upgrade non-default port", registryURL: "http://registry.example.com:8080", input: "https://registry.example.com:8080", wantErr: dockerHelperNotFound},
		{name: "path does not change host identity", registryURL: "https://registry.example.com", input: "https://registry.example.com/v2/"},
		{name: "userinfo rejected", registryURL: "https://registry.example.com", input: "https://user@registry.example.com", wantErr: dockerHelperNotFound},
		{name: "empty input", registryURL: "https://registry.example.com", input: "\n", wantErr: "registry host is required on stdin"},
		{name: "multiple hosts", registryURL: "https://registry.example.com", input: "registry.example.com\nother.example.com\n", wantErr: dockerHelperNotFound},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setupDockerHelperProfile(t, "default", config.AuthTypeSSO, tc.registryURL, accessToken, dockerHelperTestJWT(time.Now().Add(time.Hour)))
			t.Setenv(hbase.EnvSSOAuthServerURL, "://refresh-must-not-be-called")
			stdout, err := invokeDockerHelperHandler(t, "get", "", tc.input)
			if tc.wantErr != "" {
				assertDockerHelperFailure(t, stdout, err, tc.wantErr)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var credential dockerCredential
			if err := json.Unmarshal([]byte(stdout), &credential); err != nil {
				t.Fatalf("stdout is not one Docker credential object: %q: %v", stdout, err)
			}
			if credential.ServerURL != strings.TrimSpace(tc.input) || credential.Username != dockerHelperUsername || credential.Secret != accessToken {
				t.Fatalf("credential = %+v, want SSO username and active access token", credential)
			}
		})
	}
}

func TestDockerHelperHandlerRefreshesExpiringToken(t *testing.T) {
	for _, tc := range []struct {
		name      string
		expiresIn time.Duration
	}{
		{name: "expired", expiresIn: -time.Minute},
		{name: "near expiry", expiresIn: 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldAccess := dockerHelperTestJWT(time.Now().Add(tc.expiresIn))
			oldRefresh := dockerHelperTestJWT(time.Now().Add(time.Hour))
			newAccess := dockerHelperTestJWT(time.Now().Add(2 * time.Hour))
			newRefresh := dockerHelperTestJWT(time.Now().Add(3 * time.Hour))
			var tokenRequests int
			var server *httptest.Server
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/.well-known/oauth-authorization-server":
					_ = json.NewEncoder(w).Encode(map[string]string{
						"issuer":                 server.URL,
						"authorization_endpoint": server.URL + "/authorize",
						"token_endpoint":         server.URL + "/token",
					})
				case "/token":
					tokenRequests++
					if err := r.ParseForm(); err != nil {
						t.Error(err)
					}
					if got := r.Form.Get("refresh_token"); got != oldRefresh {
						t.Errorf("refresh_token = %q, want saved token", got)
					}
					_ = json.NewEncoder(w).Encode(map[string]string{"access_token": newAccess, "refresh_token": newRefresh})
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			setupDockerHelperProfile(t, "default", config.AuthTypeSSO, "https://registry.example.com", oldAccess, oldRefresh)
			t.Setenv(hbase.EnvSSOAuthServerURL, server.URL)

			stdout, err := invokeDockerHelperHandler(t, "get", "", "registry.example.com")
			if err != nil {
				t.Fatal(err)
			}
			if tokenRequests != 1 {
				t.Fatalf("token requests = %d, want 1", tokenRequests)
			}
			var credential dockerCredential
			if err := json.Unmarshal([]byte(stdout), &credential); err != nil {
				t.Fatal(err)
			}
			if credential.Secret != newAccess {
				t.Fatalf("secret = %q, want refreshed token", credential.Secret)
			}
			credentials, err := coreauth.LoadCredentials()
			if err != nil {
				t.Fatal(err)
			}
			if got := credentials["default"]; got.SSOToken != newAccess || got.RefreshToken != newRefresh {
				t.Fatalf("saved credentials = %+v, want refreshed access and refresh tokens", got)
			}
		})
	}
}

func TestDockerHelperHandlerRefreshFailure(t *testing.T) {
	for _, tc := range []struct {
		name         string
		refreshToken string
		server       bool
	}{
		{name: "refresh request fails", refreshToken: dockerHelperTestJWT(time.Now().Add(time.Hour)), server: true},
		{name: "refresh token expired", refreshToken: dockerHelperTestJWT(time.Now().Add(-time.Minute))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupDockerHelperProfile(t, "work", config.AuthTypeSSO, "https://registry.example.com", dockerHelperTestJWT(time.Now().Add(-time.Minute)), tc.refreshToken)
			if tc.server {
				var server *httptest.Server
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.URL.Path == "/.well-known/oauth-authorization-server" {
						_ = json.NewEncoder(w).Encode(map[string]string{"issuer": server.URL, "authorization_endpoint": server.URL + "/authorize", "token_endpoint": server.URL + "/token"})
						return
					}
					http.Error(w, "refresh denied", http.StatusUnauthorized)
				}))
				defer server.Close()
				t.Setenv(hbase.EnvSSOAuthServerURL, server.URL)
			}
			stdout, err := invokeDockerHelperHandler(t, "get", "work", "registry.example.com")
			if err == nil || !strings.Contains(err.Error(), "could not refresh the SSO token") || !strings.Contains(err.Error(), "harness --profile work auth login --sso --overwrite") {
				t.Fatalf("error = %v, want sanitized refresh error and profile-aware overwrite hint", err)
			}
			if strings.Contains(err.Error(), "refresh denied") || strings.Contains(err.Error(), "SSO session expired") {
				t.Fatalf("error exposed refresh failure details: %v", err)
			}
			if stdout != "" {
				t.Fatalf("stdout = %q, want empty on refresh failure", stdout)
			}
		})
	}
}

func TestDockerHelperHandlerRejectsUnsupportedProfiles(t *testing.T) {
	validToken := dockerHelperTestJWT(time.Now().Add(time.Hour))
	tests := []struct {
		name        string
		profileFlag string
		setup       func(*testing.T)
		wantErr     string
		wantHint    string
	}{
		{
			name: "missing default profile",
			setup: func(t *testing.T) {
				clearDockerHelperAuthEnv(t)
				t.Setenv(hbase.EnvCLIHome, t.TempDir())
			},
			wantErr: dockerHelperNotFound,
		},
		{
			name:        "missing named profile",
			profileFlag: "missing",
			setup: func(t *testing.T) {
				clearDockerHelperAuthEnv(t)
				t.Setenv(hbase.EnvCLIHome, t.TempDir())
			},
			wantErr: dockerHelperNotFound,
		},
		{
			name: "PAT profile",
			setup: func(t *testing.T) {
				setupDockerHelperProfile(t, "default", config.AuthTypePAT, "https://registry.example.com", "pat.test-account.test-token.test-secret", "")
			},
			wantErr: dockerHelperNotFound,
		},
		{
			name: "missing SSO token",
			setup: func(t *testing.T) {
				setupDockerHelperProfile(t, "default", config.AuthTypeSSO, "https://registry.example.com", "", validToken)
			},
			wantErr: dockerHelperNotFound,
		},
		{
			name: "invalid saved registry URL",
			setup: func(t *testing.T) {
				setupDockerHelperProfile(t, "default", config.AuthTypeSSO, "://invalid", validToken, validToken)
			},
			wantErr: dockerHelperNotFound,
		},
		{
			name:        "SSO profile without saved registry URL",
			profileFlag: "selected",
			setup: func(t *testing.T) {
				setupDockerHelperProfile(t, "selected", config.AuthTypeSSO, "", validToken, validToken)
			},
			wantErr:  "has no saved registry_url",
			wantHint: "harness --profile selected auth login --sso --overwrite",
		},
		{
			name: "environment auth",
			setup: func(t *testing.T) {
				clearDockerHelperAuthEnv(t)
				t.Setenv(hbase.EnvCLIHome, t.TempDir())
				t.Setenv(hbase.EnvAPIKey, "pat.test-account.test-token.test-secret")
			},
			wantErr: dockerHelperNotFound,
		},
		{
			name: "malformed config",
			setup: func(t *testing.T) {
				clearDockerHelperAuthEnv(t)
				dir := t.TempDir()
				t.Setenv(hbase.EnvCLIHome, dir)
				writeTestConfig(t, dir, "profiles: [invalid")
			},
			wantErr: dockerHelperNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.setup(t)
			stdout, err := invokeDockerHelperHandler(t, "get", tc.profileFlag, "registry.example.com")
			assertDockerHelperFailure(t, stdout, err, tc.wantErr)
			if err != nil && !strings.Contains(err.Error(), tc.wantHint) {
				t.Fatalf("error = %v, want hint %q", err, tc.wantHint)
			}
		})
	}
}

func TestDockerHelperHandlerOperationsAndActiveProfile(t *testing.T) {
	t.Run("store and erase are noops without auth", func(t *testing.T) {
		for _, operation := range []string{"store", "erase"} {
			clearDockerHelperAuthEnv(t)
			t.Setenv(hbase.EnvCLIHome, t.TempDir())
			stdout, err := invokeDockerHelperHandler(t, operation, "", "ignored input")
			if err != nil || stdout != "" {
				t.Fatalf("%s: stdout = %q, error = %v; want empty output and success", operation, stdout, err)
			}
		}
	})

	t.Run("list uses selected profile and has no secret", func(t *testing.T) {
		setupDockerHelperProfile(t, "default", config.AuthTypeSSO, "https://default.example.com", dockerHelperTestJWT(time.Now().Add(time.Hour)), dockerHelperTestJWT(time.Now().Add(time.Hour)))
		selectedToken := dockerHelperTestJWT(time.Now().Add(time.Hour))
		if err := config.SaveConfig(&config.Config{Profiles: map[string]*config.Profile{
			"default":  {AuthType: config.AuthTypeSSO, RegistryURL: "https://default.example.com"},
			"selected": {AuthType: config.AuthTypeSSO, RegistryURL: "https://selected.example.com:8443"},
		}}); err != nil {
			t.Fatal(err)
		}
		if err := coreauth.SetSSOCredentials("selected", selectedToken, dockerHelperTestJWT(time.Now().Add(time.Hour))); err != nil {
			t.Fatal(err)
		}
		t.Setenv(hbase.EnvProfile, "selected")
		stdout, err := invokeDockerHelperHandler(t, "list", "", "")
		if err != nil {
			t.Fatal(err)
		}
		var listed map[string]string
		if err := json.Unmarshal([]byte(stdout), &listed); err != nil {
			t.Fatal(err)
		}
		if len(listed) != 1 || listed["selected.example.com:8443"] != dockerHelperUsername {
			t.Fatalf("list = %#v, want selected registry and helper username only", listed)
		}
		if strings.Contains(stdout, selectedToken) || strings.Contains(stdout, "Secret") {
			t.Fatalf("list leaked credential material: %q", stdout)
		}
	})

	for _, tc := range []struct{ operation, wantErr string }{
		{operation: "", wantErr: "operation is required"},
		{operation: "unknown", wantErr: "unsupported docker credential helper operation"},
	} {
		t.Run("invalid operation "+tc.operation, func(t *testing.T) {
			stdout, err := invokeDockerHelperHandler(t, tc.operation, "", "")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || stdout != "" {
				t.Fatalf("stdout = %q, error = %v; want empty output and %q", stdout, err, tc.wantErr)
			}
		})
	}
}

func TestDockerHelperProfileSelectionPrecedence(t *testing.T) {
	clearDockerHelperAuthEnv(t)
	t.Setenv(hbase.EnvCLIHome, t.TempDir())
	defaultToken := dockerHelperTestJWT(time.Now().Add(time.Hour))
	selectedToken := dockerHelperTestJWT(time.Now().Add(2 * time.Hour))
	if err := config.SaveConfig(&config.Config{Profiles: map[string]*config.Profile{
		"default":  {AuthType: config.AuthTypeSSO, RegistryURL: "https://default.example.com"},
		"selected": {AuthType: config.AuthTypeSSO, RegistryURL: "https://selected.example.com"},
	}}); err != nil {
		t.Fatal(err)
	}
	for name, token := range map[string]string{"default": defaultToken, "selected": selectedToken} {
		if err := coreauth.SetSSOCredentials(name, token, dockerHelperTestJWT(time.Now().Add(time.Hour))); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name        string
		environment string
		profileFlag string
		host        string
		wantSecret  string
	}{
		{name: "default", host: "default.example.com", wantSecret: defaultToken},
		{name: "environment selected", environment: "selected", host: "selected.example.com", wantSecret: selectedToken},
		{name: "flag overrides environment to selected", environment: "default", profileFlag: "selected", host: "selected.example.com", wantSecret: selectedToken},
		{name: "flag overrides environment to default", environment: "selected", profileFlag: "default", host: "default.example.com", wantSecret: defaultToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(hbase.EnvProfile, tc.environment)
			stdout, err := invokeDockerHelperHandler(t, "get", tc.profileFlag, tc.host)
			if err != nil {
				t.Fatal(err)
			}
			var credential dockerCredential
			if err := json.Unmarshal([]byte(stdout), &credential); err != nil || credential.Secret != tc.wantSecret {
				t.Fatalf("selected wrong profile: output %q, error %v", stdout, err)
			}
		})
	}
}

// Not-found goes to stdout with a silent error; every other failure leaves stdout empty.
func assertDockerHelperFailure(t *testing.T, stdout string, err error, want string) {
	t.Helper()
	if want == dockerHelperNotFound {
		if err == nil || err.Error() != "" || stdout != want+"\n" {
			t.Fatalf("stdout = %q, error = %v; want %q on stdout and a silent error", stdout, err, want)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), want) || stdout != "" {
		t.Fatalf("stdout = %q, error = %v; want error %q and empty stdout", stdout, err, want)
	}
}

func setupDockerHelperProfile(t *testing.T, name string, authType config.AuthType, registryURL, token, refreshToken string) {
	t.Helper()
	clearDockerHelperAuthEnv(t)
	t.Setenv(hbase.EnvCLIHome, t.TempDir())
	if err := config.SaveConfig(&config.Config{Profiles: map[string]*config.Profile{
		name: {AuthType: authType, RegistryURL: registryURL},
	}}); err != nil {
		t.Fatal(err)
	}
	if authType == config.AuthTypeSSO {
		if err := coreauth.SetSSOCredentials(name, token, refreshToken); err != nil {
			t.Fatal(err)
		}
	} else if err := coreauth.SetCredential(name, token); err != nil {
		t.Fatal(err)
	}
}

func clearDockerHelperAuthEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{hbase.EnvProfile, hbase.EnvAPIKey, hbase.EnvSSOAuthServerURL, hbase.EnvSSOClientID} {
		t.Setenv(name, "")
	}
}

func invokeDockerHelperHandler(t *testing.T, operation, profile, input string) (string, error) {
	t.Helper()
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(stdinW, input); err != nil {
		t.Fatal(err)
	}
	if err := stdinW.Close(); err != nil {
		t.Fatal(err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdin, oldStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = stdinR, stdoutW
	ctx := testCtx(map[string]any{"profile": profile})
	ctx.Id = operation
	handlerErr := DockerHelperHandler(ctx)
	_ = stdoutW.Close()
	os.Stdin, os.Stdout = oldStdin, oldStdout
	_ = stdinR.Close()
	output, readErr := io.ReadAll(stdoutR)
	_ = stdoutR.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(output), handlerErr
}

func dockerHelperTestJWT(expiresAt time.Time) string {
	encode := func(value any) string {
		data, _ := json.Marshal(value)
		return base64.RawURLEncoding.EncodeToString(data)
	}
	return fmt.Sprintf("%s.%s.signature", encode(map[string]string{"alg": "none"}), encode(map[string]int64{"exp": expiresAt.Unix()}))
}
