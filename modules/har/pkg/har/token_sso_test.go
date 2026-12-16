// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

func TestWithSSOPullToken(t *testing.T) {
	t.Setenv("HARNESS_SSO_AUTH_SERVER_URL", "")
	t.Setenv("HARNESS_SSO_CLIENT_ID", "")
	const token = "st.acct.test.private"
	const api = "/cli/ng/api/token"
	for _, tc := range []struct {
		mode   string
		events string
	}{
		{"success", "registry create verify use revoke"},
		{"package", "metadata registry create verify package storage revoke"},
		{"package-denied", "metadata registry create verify package revoke"},
		{"pull-error", "registry create verify use revoke"},
		{"cancel", "registry create verify use revoke"},
		{"revoke-error", "registry create verify use revoke"},
		{"extra-permission", "registry create verify revoke"},
		{"wrong-registry", "registry create verify revoke"},
		{"expired", "registry create verify revoke"},
		{"wrong-type", "registry"},
		{"redirect", "registry"},
		{"lookup-error", "registry create verify cleanup revoke"},
		{"wrong-token-account", "registry create cleanup revoke"},
		{"wrong-record", "registry create verify cleanup"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			claims := fmt.Sprintf(`{"account_id":"acct","email":"user@example.org","email_verified":true,
				"azp":"harness-cli-client","iss":"https://id.harness.io/idp/realms/HarnessIDP",
				"typ":"Bearer","exp":%d}`, time.Now().Add(20*time.Minute).Unix())
			jwt := "e30." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".c2ln"
			a := &auth.ResolvedAuth{APIUrl: "https://mcp.harness.io/cli", AuthType: auth.AuthTypeSSO,
				Source: "profile:test", SSOToken: jwt, AccountID: "acct", OrgID: "default", ProjectID: "pilot"}
			var events []string
			var created map[string]any
			var id string
			const contents = "sample package"
			transport := ssoTestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "pkg.harness.io" {
					events = append(events, "package")
					if r.Method != http.MethodGet || r.URL.Scheme != "https" ||
						r.URL.Path != "/pkg/acct/reg/files/tool/1.0/tool.zip" || r.Header.Get("x-api-key") != token ||
						r.Header.Get("Authorization") != "" || r.Header.Get("Harness-Account") != "acct" {
						t.Fatal("wrong package target or credential")
					}
					status := http.StatusTemporaryRedirect
					if tc.mode == "package-denied" {
						status = http.StatusUnauthorized
					}
					header := make(http.Header)
					header.Set("Location", "https://storage.googleapis.com/b/key?X-Goog-Signature=private")
					return &http.Response{StatusCode: status, Header: header, Request: r, Body: http.NoBody}, nil
				}
				if r.URL.Host == "storage.googleapis.com" {
					events = append(events, "storage")
					if r.Header.Get("x-api-key") != "" || r.Header.Get("Authorization") != "" ||
						r.Header.Get("Harness-Account") != "" || r.Header.Get("Referer") != "" {
						t.Fatal("a credential or gateway header reached storage")
					}
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
						Request: r, Body: io.NopCloser(strings.NewReader(contents))}, nil
				}
				if r.URL.Scheme != "https" || r.URL.Host != "mcp.harness.io" ||
					r.Header.Get("Authorization") != "Bearer "+jwt || r.Header.Get("x-api-key") != "" ||
					strings.Contains(r.URL.String(), token) || strings.Contains(r.URL.String(), jwt) {
					t.Fatal("unexpected origin or authentication")
				}
				q := r.URL.Query()
				if r.Method == http.MethodGet && r.URL.Path == "/cli/har/api/v1/registry/acct/default/pilot/reg/+/artifact/tool/+/version/1.0/files" {
					events = append(events, "metadata")
					body := fmt.Sprintf(`{"data":{"files":[{"name":"tool.zip","path":"/tool/1.0/tool.zip","checksums":["SHA-256: %x"]}]}}`, sha256.Sum256([]byte(contents)))
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
						Request: r, Body: io.NopCloser(strings.NewReader(body))}, nil
				}
				if q.Get("accountIdentifier") != "acct" || q.Get("routingId") != "acct" {
					t.Fatal("wrong account routing")
				}
				status := http.StatusOK
				headers := make(http.Header)
				var data any
				switch r.Method + " " + r.URL.Path {
				case "GET /cli/har/api/v1/registry/acct/default/pilot/reg/+":
					events = append(events, "registry")
					data = map[string]any{"identifier": "reg", "packageType": "GENERIC"}
					if tc.mode == "wrong-type" {
						data = map[string]any{"identifier": "reg", "packageType": "NPM"}
					}
					if tc.mode == "redirect" {
						status = http.StatusTemporaryRedirect
						headers.Set("Location", "https://other.example/"+token)
					}
				case "POST " + api:
					events = append(events, "create")
					defer r.Body.Close()
					if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
						t.Fatal(err)
					}
					id, _ = created["identifier"].(string)
					start, _ := created["validFrom"].(float64)
					end, _ := created["validTo"].(float64)
					if id == "" || created["accountIdentifier"] != "acct" || created["apiKeyType"] != "SCOPED_TOKEN" ||
						created["tokenMode"] != "PERSISTENT" || start <= 0 || end <= start || end-start > 600000 {
						t.Fatal("invalid token request or lifetime")
					}
					want := []any{map[string]any{
						"resourceType": "ARTIFACT_REGISTRY", "orgIdentifier": "default", "projectIdentifier": "pilot",
						"resourceIdentifiers": []any{"reg"},
						"permissions":         []any{"artifact_artregistry_view", "artifact_artregistry_downloadartifact"},
					}}
					if !reflect.DeepEqual(created["scopedResourcePermissions"], want) {
						t.Fatal("expected exactly one read-only registry scope")
					}
					data = token
					if tc.mode == "wrong-token-account" {
						data = "st.other.test.private"
					}
				case "GET " + api + "/aggregate":
					if id == "" || q.Get("identifiers") != id || q.Get("apiKeyType") != "SCOPED_TOKEN" {
						t.Fatal("unexpected token lookup")
					}
					if q.Get("includeOnlyActiveTokens") == "true" {
						events = append(events, "verify")
						if tc.mode == "lookup-error" {
							return nil, errors.New("private transport details: " + jwt)
						}
					} else {
						events = append(events, "cleanup")
					}
					created["valid"], created["apiKeyIdentifier"], created["parentIdentifier"] = true, "key1", "user1"
					scope := created["scopedResourcePermissions"].([]any)[0].(map[string]any)
					switch tc.mode {
					case "wrong-record":
						created["identifier"] = "other"
					case "extra-permission":
						scope["permissions"] = append(scope["permissions"].([]any), "artifact_artregistry_delete")
					case "wrong-registry":
						scope["resourceIdentifiers"] = []any{"other"}
					case "expired":
						created["validTo"] = time.Now().Add(-time.Minute).UnixMilli()
					}
					item := map[string]any{"token": created, "expiryAt": created["validTo"]}
					data = map[string]any{"totalItems": 1, "content": []any{item}}
				case "DELETE " + api + "/" + id:
					events = append(events, "revoke")
					if r.Context().Err() != nil || q.Get("apiKeyIdentifier") != "key1" ||
						q.Get("parentIdentifier") != "user1" || q.Get("apiKeyType") != "SCOPED_TOKEN" {
						t.Fatal("revocation used canceled context or wrong token identity")
					}
					data = true
					if tc.mode == "revoke-error" {
						status, data = http.StatusForbidden, token
					}
				default:
					t.Fatal("unexpected request or followed redirect")
				}
				body, err := json.Marshal(map[string]any{"status": "SUCCESS", "data": data})
				if err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: status, Header: headers, Request: r,
					Body: io.NopCloser(strings.NewReader(string(body)))}, nil
			})
			use := func(got string) error {
				events = append(events, "use")
				if got != token {
					t.Fatal("unexpected credential delivered to pull")
				}
				switch tc.mode {
				case "cancel":
					cancel()
					return ctx.Err()
				case "pull-error":
					return errors.New("private client details: " + token)
				}
				return nil
			}
			var err error
			if tc.mode == "package" || tc.mode == "package-denied" {
				dest := t.TempDir()
				c := &cmdctx.Ctx{
					Context: ctx, Auth: a, Id: "reg/tool", Args: []string{dest},
					FlagValues: map[string]any{"sso-scoped-token": true, "version": "1.0", "filename": "tool.zip"},
				}
				err = pullFileSSO(c, transport)
				data, readErr := os.ReadFile(filepath.Join(dest, "tool.zip"))
				if tc.mode == "package" && (readErr != nil || string(data) != contents) {
					t.Fatalf("expected verified output, read error %v", readErr)
				}
				if tc.mode == "package-denied" && !errors.Is(readErr, os.ErrNotExist) {
					t.Fatal("published a file on a denied download")
				}
			} else {
				err = withSSOPullToken(ctx, a, "reg", transport, use)
			}
			if got := strings.Join(events, " "); got != tc.events {
				t.Errorf("got %q, want %q", got, tc.events)
			}
			if err != nil && (strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), jwt)) {
				t.Fatal("error disclosed sensitive data")
			}
			if (err == nil) != (tc.mode == "success" || tc.mode == "package") {
				t.Fatalf("unexpected outcome: %v", err)
			}
			if tc.mode == "revoke-error" && !strings.Contains(err.Error(), id) {
				t.Error("revocation failure omitted token identifier for cleanup")
			}
		})
	}
}
