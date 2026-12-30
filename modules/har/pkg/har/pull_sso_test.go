// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

type ssoTestTransport func(*http.Request) (*http.Response, error)

func (f ssoTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestSSOGenericDownload(t *testing.T) {
	const signed = "https://storage.googleapis.com/b/object?X-Goog-Signature=private"
	const content = "pilot file"
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	const wantPath = "/demo/1.0.0/hello + world.txt"
	for _, mode := range []string{"signed", "direct", "second-page", "mismatch", "missing-hash", "wrong-version",
		"duplicate", "denied", "storage-error", "bad-redirect", "existing", "symlink",
		"full-unpaged", "missing-index"} {
		t.Run(mode, func(t *testing.T) {
			a := &auth.ResolvedAuth{APIUrl: "https://api.example/cli", AuthType: auth.AuthTypeSSO,
				SSOToken: "test", AccountID: "acct", OrgID: "default", ProjectID: "pilot"}
			ctx := &cmdctx.Ctx{Context: context.Background(), Auth: a}
			dir := t.TempDir()
			out := filepath.Join(dir, "hello + world.txt")
			linkTarget := filepath.Join(t.TempDir(), "missing")
			switch mode {
			case "existing":
				if err := os.WriteFile(out, []byte("original"), 0600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(linkTarget, out); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			var calls int
			transport := ssoTestTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				status := http.StatusOK
				headers := make(http.Header)
				body := content
				q := r.URL.Query()
				if r.Method != http.MethodGet || r.Header.Get("x-api-key") != "" {
					t.Fatal("unexpected method or API key")
				}
				if r.URL.String() == signed {
					if r.Header.Get("Authorization") != "" || r.Header.Get("Harness-Account") != "" ||
						r.Header.Get("Referer") != "" {
						t.Fatal("gateway headers reached signed storage")
					}
					if mode == "storage-error" {
						return nil, fmt.Errorf("private storage URL: %s", signed)
					}
				} else {
					if r.URL.Host != "api.example" || r.Header.Get("Authorization") != "Bearer test" ||
						r.Header.Get("Harness-Account") != "acct" {
						t.Fatal("incorrect API origin or authentication")
					}
					switch r.URL.Path {
					case "/cli/har/api/v1/registry/acct/default/pilot/reg/+/artifact/demo/+/version/1.0.0/files":
						if q.Get("accountIdentifier") != "acct" || q.Get("size") != "20" {
							t.Fatal("wrong metadata scope")
						}
						entry := fmt.Sprintf(`{"name":"hello + world.txt","path":%q,"checksums":["SHA-256: %s"]}`, wantPath, sum)
						switch mode {
						case "missing-hash":
							entry = strings.Replace(entry, sum, "", 1)
						case "wrong-version":
							entry = strings.Replace(entry, "1.0.0", "2.0.0", 1)
						case "duplicate":
							entry += "," + entry
						case "full-unpaged":
							entry += strings.Repeat(`,{"name":"other"}`, 19)
						}
						body = `{"data":{"files":[` + entry + `]}}`
						if mode == "missing-index" {
							body = `{"data":{"itemCount":1000000,"files":[{"name":"other"}]}}`
							if calls > 2 {
								t.Fatal("continued after an unnumbered page")
							}
						}
						if mode == "second-page" {
							if q.Get("page") == "0" {
								body = `{"data":{"itemCount":2,"files":[{"name":"other"}]}}`
							} else {
								body = `{"data":{"itemCount":2,"pageIndex":1,"files":[` + entry + `]}}`
							}
						}
					case "/cli/har/api/v2/files/hello + world.txt":
						if q.Get("routingId") != "acct" || q.Get("account_identifier") != "acct" ||
							q.Get("registry_identifier") != "reg" || q.Get("path") != wantPath {
							t.Fatal("incorrect UI download request")
						}
						switch mode {
						case "denied":
							status, body = http.StatusForbidden, "private"
						case "mismatch":
							body = "corrupt"
						case "direct", "existing", "symlink":
						case "bad-redirect":
							status = http.StatusFound
							headers.Set("Location", "https://other.example/object")
						default:
							status = http.StatusFound
							headers.Set("Location", signed)
						}
					default:
						t.Fatalf("unexpected path %q", r.URL.Path)
					}
				}
				return &http.Response{Request: r, Header: headers, StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			ctx.Id = "reg/demo"
			ctx.Args = []string{dir}
			ctx.FlagValues = map[string]any{"version": "1.0.0", "filename": filepath.Base(out)}
			err := pullFileSSO(ctx, transport)
			wantFiles := 0
			switch mode {
			case "signed", "direct", "second-page":
				if err != nil {
					t.Fatal(err)
				}
				wantFiles = 1
				if data, err := os.ReadFile(out); err != nil || string(data) != content {
					t.Fatalf("unexpected destination: %q, %v", data, err)
				}
			case "existing", "symlink":
				wantFiles = 1
				if !errors.Is(err, os.ErrExist) {
					t.Fatalf("expected destination conflict, got %v", err)
				}
				if mode == "existing" {
					if data, err := os.ReadFile(out); err != nil || string(data) != "original" {
						t.Fatal("overwrote the existing file")
					}
				} else {
					if target, err := os.Readlink(out); err != nil || target != linkTarget {
						t.Fatal("replaced the existing symlink")
					}
					if _, err := os.Lstat(linkTarget); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("wrote through the existing symlink")
					}
				}
			default:
				if err == nil || strings.Contains(err.Error(), "private") {
					t.Fatalf("expected a safe failure, got %v", err)
				}
			}
			expectedCalls := map[string]int{"signed": 3, "direct": 2, "second-page": 4, "mismatch": 2, "missing-hash": 1,
				"wrong-version": 1, "duplicate": 1, "denied": 2, "storage-error": 3, "bad-redirect": 2,
				"existing": 2, "symlink": 2, "full-unpaged": 1, "missing-index": 2}
			if calls != expectedCalls[mode] {
				t.Fatalf("unexpected request count: %d", calls)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != wantFiles {
				t.Fatal("left temporary file behind")
			}
		})
	}
}

func TestSSOStorageRedirect(t *testing.T) {
	const signed = "https://storage.googleapis.com/b/f?X-Goog-Signature=test"
	for _, dest := range []string{signed, "http://storage.googleapis.com/b/f?X-Goog-Signature=test",
		"https://storage.googleapis.com.invalid/f?X-Goog-Signature=test", "https://storage.googleapis.com/unsigned"} {
		req, err := http.NewRequest(http.MethodGet, dest, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Response = &http.Response{StatusCode: http.StatusFound}
		req.Header.Set("Authorization", "Bearer test")
		req.Header.Set("Harness-Account", "acct")
		req.Header.Set("Referer", "private")
		err = ssoStorageRedirect(req, []*http.Request{{}})
		if dest != signed {
			if err != http.ErrUseLastResponse {
				t.Error("unsafe redirect allowed")
			}
			continue
		}
		if err != nil || len(req.Header) != 1 || req.Header.Get("Accept-Encoding") != "identity" {
			t.Fatal("unexpected headers on storage request")
		}
		if ssoStorageRedirect(req, []*http.Request{{}, {}}) != http.ErrUseLastResponse {
			t.Fatal("second redirect allowed")
		}
	}
}

func TestSSOFilePackages(t *testing.T) {
	const content = "package bytes"
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	for _, tc := range []struct {
		kind, name, version, filename, node, subtype string
	}{
		{"generic", "demo", "1", "dir/a+b.bin", "/demo/1/dir/a+b.bin", ""},
		{"npm", "@team/client", "1.2.3", "client.tgz", "/@team/client/1.2.3/client.tgz", ""},
		{"maven", "org.example:cli.tool", "2", "cli.tool-2.jar", "/org/example/cli.tool/2/cli.tool-2.jar", ""},
		{"python", "my-pkg", "1", "my_pkg.whl", "my-pkg/1/my_pkg.whl", ""},
		{"nuget", "My.Package", "1", "My.Package.nupkg", "/My.Package/1/My.Package.nupkg", ""},
		{"rpm", "tool", "1:2.0-3.x86_64", "tool.rpm", "/tool/2.0-3/x86_64/1/tool.rpm", ""},
		{"go", "example.org/tools/cli", "v1.0.0", "v1.0.0.zip", "/example.org/tools/cli/@v/v1.0.0/v1.0.0.zip", ""},
		{"cargo", "cli", "2", "cli.crate", "/crates/cli/2/cli.crate", ""},
		{"huggingface:model", "team/model", "main", "files/config.json", "/model/team/model/main/files/config.json", "model"},
		{"huggingface:dataset", "team/data", "main", "a.csv", "/dataset/team/data/main/a.csv", "dataset"},
		{"conda", "lib", "1", "lib.conda", "/linux-64/lib.conda", ""},
		{"", "example.org/mod", "v2", "v2.zip", "/example.org/mod/@v/v2/v2.zip", ""},
	} {
		t.Run(tc.kind+"_"+tc.name, func(t *testing.T) {
			dest := t.TempDir()
			a := &auth.ResolvedAuth{APIUrl: "https://api.example/cli", AuthType: auth.AuthTypeSSO,
				SSOToken: "test", AccountID: "acct", OrgID: "org", ProjectID: "project"}
			ctx := &cmdctx.Ctx{
				Context: context.Background(), Auth: a, Id: "registry/" + tc.name, Args: []string{dest},
				FlagValues: map[string]any{"package-type": tc.kind, "version": tc.version, "filename": tc.filename},
			}
			calls := 0
			transport := ssoTestTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.Host != "api.example" || req.Header.Get("Authorization") != "Bearer test" {
					t.Fatal("expected authenticated gateway")
				}
				q := req.URL.Query()
				var body string
				switch calls {
				case 1:
					want := "/cli/har/api/v1/registry/acct/org/project/registry/+/artifact/" + tc.name + "/+/version/" + tc.version + "/files"
					if req.URL.Path != want || q.Get("artifact_type") != tc.subtype {
						t.Fatalf("wrong package lookup: %s", req.URL.Path)
					}
					body = fmt.Sprintf(`{"data":{"files":[{"name":%q,"path":%q,"checksums":["SHA-256: %s"]}]}}`, tc.filename, tc.node, sum)
				case 2:
					want := "/cli/har/api/v2/files/" + strings.ReplaceAll(tc.filename, "/", "_")
					if req.URL.Path != want || q.Get("path") != tc.node || q.Get("registry_identifier") != "registry" {
						t.Fatalf("wrong download path: %s", req.URL.Path)
					}
					body = content
				default:
					t.Fatal("unexpected request")
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			if err := pullFileSSO(ctx, transport); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(filepath.Join(dest, filepath.Base(tc.filename))); err != nil || string(data) != content || calls != 2 {
				t.Fatalf("unexpected output: %q, %v, requests %d", data, err, calls)
			}
		})
	}
}

func TestSSORejectUnsafeFileSelection(t *testing.T) {
	for _, tc := range []struct{ id, version, filename, kind string }{
		{"reg", "1", "x", "generic"},
		{"reg/pkg", "1", "../x", "generic"},
		{"reg/pkg", "1", "lib/../../x", "generic"},
		{"reg/pkg", "1", "/tmp/x", "generic"},
		{"reg/pkg", "1", "dir\\x", "generic"},
		{"reg/../pkg", "1", "x", "npm"},
		{"reg/mod/+/version/x", "1", "x", "go"},
		{"reg/pkg", "../v", "x", "generic"},
		{"reg/pkg", "1", "x", "docker"},
		{"reg/pkg", "1", "x", "oci"},
		{"reg/pkg", "1", "x", "helm"},
	} {
		ctx := &cmdctx.Ctx{Id: tc.id, FlagValues: map[string]any{"version": tc.version, "filename": tc.filename, "package-type": tc.kind}}
		if _, err := ssoSelector(ctx); err == nil {
			t.Fatalf("accepted invalid selector %+v", tc)
		}
	}
}
