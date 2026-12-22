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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coreauth "github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hbase"
)

func dockerHelperJWT(expiresAt time.Time) string {
	encode := func(v any) string {
		data, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(data)
	}
	return encode(map[string]string{"alg": "none"}) + "." + encode(map[string]int64{"exp": expiresAt.Unix()}) + ".test"
}

func setupDockerHelperProfile(t *testing.T, accessToken, refreshToken, registryURL string) {
	t.Helper()
	dir := isolatedDir(t)
	t.Setenv(hbase.EnvAPIKey, "")
	t.Setenv(hbase.EnvProfile, "")
	registryConfig := ""
	if registryURL != "" {
		registryConfig = "    registry_url: " + registryURL + "\n"
	}
	writeTestConfig(t, dir, fmt.Sprintf(`profiles:
  default:
    api_url: https://api.example.test
    account_id: test-account
    auth_type: sso
%s`, registryConfig))
	if err := coreauth.SetSSOCredentials("default", accessToken, refreshToken); err != nil {
		t.Fatalf("saving test SSO credentials: %v", err)
	}
}

func runDockerHelperForTest(ctxID, input string) (string, error) {
	var out bytes.Buffer
	ctx := testCtx(map[string]any{})
	ctx.Id = ctxID
	err := runDockerHelper(ctx, strings.NewReader(input), &out)
	return out.String(), err
}

func TestDockerHelperGetTokenAndHostNormalization(t *testing.T) {
	accessToken := dockerHelperJWT(time.Now().Add(time.Hour))
	setupDockerHelperProfile(t, accessToken, dockerHelperJWT(time.Now().Add(2*time.Hour)), "https://Registry.Example.test/")
	for _, serverURL := range []string{
		"registry.example.test",
		"https://registry.example.test",
		"http://REGISTRY.example.TEST/",
		"https://registry.example.test/v2/",
	} {
		t.Run(serverURL, func(t *testing.T) {
			output, err := runDockerHelperForTest("get", serverURL+"\n")
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			var got dockerCredential
			if err := json.Unmarshal([]byte(output), &got); err != nil {
				t.Fatalf("decoding output %q: %v", output, err)
			}
			if got.ServerURL != serverURL || got.Username != dockerCredentialUsername || got.Secret != accessToken {
				t.Errorf("unexpected credentials: ServerURL=%q Username=%q Secret matches=%v", got.ServerURL, got.Username, got.Secret == accessToken)
			}
		})
	}
}

func TestDockerHelperGetUnknownHostDoesNotRefresh(t *testing.T) {
	setupDockerHelperProfile(t,
		dockerHelperJWT(time.Now().Add(-time.Minute)),
		dockerHelperJWT(time.Now().Add(time.Hour)),
		"https://registry.example.test",
	)
	t.Setenv(hbase.EnvSSOAuthServerURL, "http://127.0.0.1:1")
	for _, input := range []string{
		"other.example.test",
		"https://registry.example.test:443",
		"https://user@registry.example.test",
		"ftp://registry.example.test",
	} {
		output, err := runDockerHelperForTest("get", input)
		if err == nil || err.Error() != dockerCredentialsNotFound {
			t.Errorf("get %q error = %v, want %q", input, err, dockerCredentialsNotFound)
		}
		if output != "" {
			t.Errorf("get %q wrote stdout %q", input, output)
		}
	}
}

func TestDockerHelperGetRefreshesAndPersistsNearExpiryAndExpiredTokens(t *testing.T) {
	for _, tt := range []struct {
		name         string
		accessExpiry time.Duration
	}{
		{name: "near expiry", accessExpiry: time.Second},
		{name: "expired", accessExpiry: -time.Minute},
	} {
		t.Run(tt.name, func(t *testing.T) {
			newAccess := dockerHelperJWT(time.Now().Add(time.Hour))
			newRefresh := dockerHelperJWT(time.Now().Add(2 * time.Hour))
			var tokenRequests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/.well-known/oauth-authorization-server":
					_ = json.NewEncoder(w).Encode(coreauth.AuthServerMeta{
						Issuer:                "http://" + r.Host,
						AuthorizationEndpoint: "http://" + r.Host + "/authorize",
						TokenEndpoint:         "http://" + r.Host + "/token",
					})
				case "/token":
					tokenRequests.Add(1)
					if err := r.ParseForm(); err != nil || r.Form.Get("grant_type") != "refresh_token" {
						t.Errorf("unexpected refresh request: %v, form=%v", err, r.Form)
					}
					_ = json.NewEncoder(w).Encode(map[string]string{"access_token": newAccess, "refresh_token": newRefresh})
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			t.Setenv(hbase.EnvSSOAuthServerURL, srv.URL)
			setupDockerHelperProfile(t,
				dockerHelperJWT(time.Now().Add(tt.accessExpiry)),
				dockerHelperJWT(time.Now().Add(time.Hour)),
				"https://registry.example.test",
			)

			output, err := runDockerHelperForTest("get", "registry.example.test")
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			var got dockerCredential
			if err := json.Unmarshal([]byte(output), &got); err != nil {
				t.Fatal(err)
			}
			if got.Secret != newAccess || tokenRequests.Load() != 1 {
				t.Errorf("refreshed secret matches=%v, token requests=%d", got.Secret == newAccess, tokenRequests.Load())
			}
			creds, err := coreauth.LoadCredentials()
			if err != nil {
				t.Fatal(err)
			}
			if creds["default"].SSOToken != newAccess || creds["default"].RefreshToken != newRefresh {
				t.Error("rotated access and refresh tokens were not persisted")
			}
		})
	}
}

func TestDockerHelperRefreshFailureIsSecretFreeAndHasLoginHint(t *testing.T) {
	oldAccess := dockerHelperJWT(time.Now().Add(-time.Minute))
	oldRefresh := dockerHelperJWT(time.Now().Add(time.Hour))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/oauth-authorization-server" {
			_ = json.NewEncoder(w).Encode(coreauth.AuthServerMeta{
				Issuer:                "http://" + r.Host,
				AuthorizationEndpoint: "http://" + r.Host + "/authorize",
				TokenEndpoint:         "http://" + r.Host + "/token",
			})
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"access_token":"must-not-leak","error":"invalid_grant"}`))
	}))
	defer srv.Close()
	t.Setenv(hbase.EnvSSOAuthServerURL, srv.URL)
	setupDockerHelperProfile(t, oldAccess, oldRefresh, "https://registry.example.test")

	output, err := runDockerHelperForTest("get", "registry.example.test")
	wantHint := "harness --profile default auth login --sso --overwrite"
	if err == nil || !strings.Contains(err.Error(), wantHint) {
		t.Fatalf("refresh error = %v, want re-login hint %q", err, wantHint)
	}
	for _, secret := range []string{oldAccess, oldRefresh, "must-not-leak"} {
		if strings.Contains(err.Error(), secret) || strings.Contains(output, secret) {
			t.Errorf("refresh failure exposed a secret")
		}
	}
	if output != "" {
		t.Errorf("refresh failure wrote stdout %q", output)
	}
}

func TestDockerHelperGetProfileErrorsAndRefreshRecoveryHints(t *testing.T) {
	selections := []struct {
		name        string
		environment string
		profileFlag string
		host        string
		wantProfile string
	}{
		{name: "default", host: "default.example.test", wantProfile: "default"},
		{name: "environment", environment: "selected", host: "selected.example.test", wantProfile: "selected"},
		{name: "flag overrides environment", environment: "default", profileFlag: "selected", host: "selected.example.test", wantProfile: "selected"},
	}
	for _, failure := range []string{"missing registry URL", "refresh failure"} {
		for _, selection := range selections {
			t.Run(failure+"/"+selection.name, func(t *testing.T) {
				dir := isolatedDir(t)
				t.Setenv(hbase.EnvAPIKey, "")
				t.Setenv(hbase.EnvProfile, selection.environment)
				registryConfig := func(host string) string {
					if failure == "missing registry URL" {
						return ""
					}
					return "    registry_url: https://" + host + "\n"
				}
				writeTestConfig(t, dir, fmt.Sprintf(`profiles:
  default:
    api_url: https://api.example.test
    account_id: test-account
    auth_type: sso
%s  selected:
    api_url: https://api.example.test
    account_id: test-account
    auth_type: sso
%s`, registryConfig("default.example.test"), registryConfig("selected.example.test")))
				oldAccess := dockerHelperJWT(time.Now().Add(-time.Minute))
				oldRefresh := dockerHelperJWT(time.Now().Add(time.Hour))
				for _, profileName := range []string{"default", "selected"} {
					if err := coreauth.SetSSOCredentials(profileName, oldAccess, oldRefresh); err != nil {
						t.Fatal(err)
					}
				}

				if failure == "refresh failure" {
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Path == "/.well-known/oauth-authorization-server" {
							_ = json.NewEncoder(w).Encode(coreauth.AuthServerMeta{
								Issuer:                "http://" + r.Host,
								AuthorizationEndpoint: "http://" + r.Host + "/authorize",
								TokenEndpoint:         "http://" + r.Host + "/token",
							})
							return
						}
						w.WriteHeader(http.StatusUnauthorized)
						_, _ = w.Write([]byte(`{"access_token":"must-not-leak","error":"invalid_grant"}`))
					}))
					defer srv.Close()
					t.Setenv(hbase.EnvSSOAuthServerURL, srv.URL)
				} else {
					t.Setenv(hbase.EnvSSOAuthServerURL, "http://127.0.0.1:1")
				}

				var output bytes.Buffer
				ctx := testCtx(map[string]any{"profile": selection.profileFlag})
				ctx.Id = "get"
				err := runDockerHelper(ctx, strings.NewReader(selection.host), &output)
				if failure == "missing registry URL" {
					if err == nil || err.Error() != dockerCredentialsNotFound {
						t.Fatalf("error = %v, want %q", err, dockerCredentialsNotFound)
					}
				} else {
					wantHint := "harness --profile " + selection.wantProfile + " auth login --sso --overwrite"
					if err == nil || !strings.Contains(err.Error(), wantHint) {
						t.Fatalf("error = %v, want hint %q", err, wantHint)
					}
				}
				for _, secret := range []string{oldAccess, oldRefresh, "must-not-leak"} {
					if strings.Contains(err.Error(), secret) || strings.Contains(output.String(), secret) {
						t.Errorf("recovery failure exposed a secret")
					}
				}
				if output.Len() != 0 {
					t.Errorf("recovery failure wrote stdout %q", output.String())
				}
			})
		}
	}
}

func TestDockerHelperProfileSelectionPrecedence(t *testing.T) {
	dir := isolatedDir(t)
	t.Setenv(hbase.EnvAPIKey, "")
	t.Setenv(hbase.EnvProfile, "selected")
	writeTestConfig(t, dir, `profiles:
  default:
    account_id: test-account
    auth_type: sso
    registry_url: https://default.example.test
  selected:
    account_id: test-account
    auth_type: sso
    registry_url: https://selected.example.test
`)
	defaultToken := dockerHelperJWT(time.Now().Add(time.Hour))
	selectedToken := dockerHelperJWT(time.Now().Add(2 * time.Hour))
	if err := coreauth.SetSSOCredentials("default", defaultToken, dockerHelperJWT(time.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := coreauth.SetSSOCredentials("selected", selectedToken, dockerHelperJWT(time.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name        string
		profileFlag string
		host        string
		wantSecret  string
	}{
		{name: "environment selects profile", host: "selected.example.test", wantSecret: selectedToken},
		{name: "flag overrides environment", profileFlag: "default", host: "default.example.test", wantSecret: defaultToken},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			ctx := testCtx(map[string]any{"profile": tt.profileFlag})
			ctx.Id = "get"
			if err := runDockerHelper(ctx, strings.NewReader(tt.host), &out); err != nil {
				t.Fatal(err)
			}
			var got dockerCredential
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Secret != tt.wantSecret {
				t.Errorf("selected the wrong profile's token")
			}
		})
	}
}

func TestDockerHelperGetBadProfilesReturnNotFound(t *testing.T) {
	t.Run("missing profile", func(t *testing.T) {
		isolatedDir(t)
		var out bytes.Buffer
		err := runDockerHelper(&cmdctx.Ctx{Id: "get", FlagValues: map[string]any{"profile": "missing"}}, strings.NewReader("registry.example.test"), &out)
		if err == nil || err.Error() != dockerCredentialsNotFound {
			t.Fatalf("error = %v, want %q", err, dockerCredentialsNotFound)
		}
		if out.Len() != 0 {
			t.Errorf("get wrote stdout %q", out.String())
		}
	})

	t.Run("PAT profile", func(t *testing.T) {
		dir := isolatedDir(t)
		t.Setenv(hbase.EnvAPIKey, "")
		t.Setenv(hbase.EnvProfile, "")
		writeTestConfig(t, dir, "profiles:\n  default:\n    account_id: test-account\n")
		if err := coreauth.SetCredential("default", "pat.test-account.test-id.test-secret"); err != nil {
			t.Fatal(err)
		}
		_, err := runDockerHelperForTest("get", "registry.example.test")
		if err == nil || err.Error() != dockerCredentialsNotFound {
			t.Fatalf("error = %v, want %q", err, dockerCredentialsNotFound)
		}
	})

	t.Run("invalid registry URL", func(t *testing.T) {
		setupDockerHelperProfile(t, dockerHelperJWT(time.Now().Add(time.Hour)), dockerHelperJWT(time.Now().Add(time.Hour)), "https:///missing-host")
		_, err := runDockerHelperForTest("get", "registry.example.test")
		if err == nil || err.Error() != dockerCredentialsNotFound {
			t.Fatalf("error = %v, want %q", err, dockerCredentialsNotFound)
		}
	})

	t.Run("missing saved registry URL", func(t *testing.T) {
		accessToken := dockerHelperJWT(time.Now().Add(time.Hour))
		setupDockerHelperProfile(t, accessToken, dockerHelperJWT(time.Now().Add(time.Hour)), "")
		for _, host := range []string{"pkg.harness.io", "qa.example.test"} {
			output, err := runDockerHelperForTest("get", host)
			if err == nil || err.Error() != dockerCredentialsNotFound {
				t.Fatalf("get %q error = %v, want %q", host, err, dockerCredentialsNotFound)
			}
			if output != "" || strings.Contains(err.Error(), accessToken) {
				t.Errorf("get %q exposed credentials: output=%q error=%v", host, output, err)
			}
		}
	})
}

func TestDockerHelperProtocolNoOpsListAndInputErrors(t *testing.T) {
	for _, operation := range []string{"store", "erase"} {
		t.Run(operation, func(t *testing.T) {
			isolatedDir(t)
			output, err := runDockerHelperForTest(operation, `{"ServerURL":"registry.example.test","Secret":"unused"}`)
			if err != nil || output != "" {
				t.Fatalf("%s output=%q error=%v", operation, output, err)
			}
		})
	}

	t.Run("list", func(t *testing.T) {
		accessToken := dockerHelperJWT(time.Now().Add(time.Hour))
		setupDockerHelperProfile(t, accessToken, dockerHelperJWT(time.Now().Add(time.Hour)), "https://Registry.Example.test/")
		output, err := runDockerHelperForTest("list", "")
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]string
		if err := json.Unmarshal([]byte(output), &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got["registry.example.test"] != dockerCredentialUsername || strings.Contains(output, accessToken) {
			t.Errorf("unsafe or incorrect list output %q", output)
		}
	})

	t.Run("empty get input", func(t *testing.T) {
		output, err := runDockerHelperForTest("get", " \n")
		if err == nil || !strings.Contains(err.Error(), "required on stdin") || output != "" {
			t.Errorf("output=%q error=%v", output, err)
		}
	})

	t.Run("unknown operation", func(t *testing.T) {
		output, err := runDockerHelperForTest("unknown", "")
		if err == nil || !strings.Contains(err.Error(), "unsupported") || output != "" {
			t.Errorf("output=%q error=%v", output, err)
		}
	})
}
