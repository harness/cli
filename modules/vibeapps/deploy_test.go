// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

type deployCallLog struct {
	mu    sync.Mutex
	calls []string
}

func (l *deployCallLog) add(call string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, call)
}

func (l *deployCallLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.calls...)
}

func writeDeployTestJSON(t *testing.T, w http.ResponseWriter, status int, body any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		t.Errorf("encode response: %v", err)
	}
}

func writeDeployTestError(t *testing.T, w http.ResponseWriter, status int, code, message string) {
	t.Helper()
	writeDeployTestJSON(t, w, status, map[string]any{
		"status": status, "code": code, "message": message, "requestId": "request-test", "type": "ERROR",
	})
}

func deployTestRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if output, err := exec.Command("git", "init", "--quiet", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("hello"), 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".harness/\n"), 0o644); err != nil {
		t.Fatalf("write gitignore: %v", err)
	}
	t.Chdir(root)
	return root
}

func deployTestContext(apiURL string) *cmdctx.Ctx {
	ctx := spaceTestContext(apiURL, "org", "project")
	ctx.FlagValues = map[string]any{"space": "space", "framework": "static", "no-follow": true}
	ctx.ProvidedFlags = map[string]bool{}
	return ctx
}

func deployTestApp(id, sourceID, status string) map[string]any {
	return map[string]any{
		"id": id, "identifier": "test-identifier", "name": "test-app", "status": status,
		"source": map[string]any{"id": sourceID},
	}
}

func deployTestVersion(id string, upload vibeUpload) map[string]any {
	return map[string]any{"id": id, "status": "RECEIVING", "upload": upload}
}

func readDeployTestLink(t *testing.T, root string) *vibeappLink {
	t.Helper()
	link, err := loadVibeappLink(root)
	if err != nil {
		t.Fatalf("load link: %v", err)
	}
	if link == nil {
		t.Fatal("link file was not written")
	}
	return link
}

func requireDeployTestLink(t *testing.T, root, spaceID, appID, sourceID string) {
	t.Helper()
	link := readDeployTestLink(t, root)
	if link.SpaceID != spaceID || link.AppID != appID || link.SourceID != sourceID {
		t.Fatalf("link = %+v, want {%s %s %s}", link, spaceID, appID, sourceID)
	}
}

func checkDeployTestLink(t *testing.T, root, spaceID, appID, sourceID string) bool {
	t.Helper()
	link, err := loadVibeappLink(root)
	if err != nil {
		t.Errorf("load link: %v", err)
		return false
	}
	if link == nil {
		t.Errorf("link file was not written")
		return false
	}
	if link.SpaceID != spaceID || link.AppID != appID || link.SourceID != sourceID {
		t.Errorf("link = %+v, want {%s %s %s}", link, spaceID, appID, sourceID)
		return false
	}
	return true
}

func TestResolveDeployPlan(t *testing.T) {
	tests := []struct {
		name       string
		explicitID string
		link       *vibeappLink
		want       deployPlanKind
		wantErr    string
	}{
		{name: "create", want: deployPlanCreate},
		{name: "recreate missing linked app", link: &vibeappLink{AppID: "gone"}, want: deployPlanRecreateLink},
		{name: "reuse linked app", link: &vibeappLink{AppID: "existing"}, want: deployPlanReuse},
		{name: "adopt explicit app", explicitID: "existing", want: deployPlanAdopt},
		{name: "explicit app conflicts with link", explicitID: "other", link: &vibeappLink{AppID: "existing"}, wantErr: "differs from the id passed"},
		{name: "explicit app not found", explicitID: "gone", wantErr: "not found in space space"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("method = %s, want GET", r.Method)
				}
				switch r.URL.Path {
				case spacePath("space") + "/apps/existing":
					writeDeployTestJSON(t, w, http.StatusOK, deployTestApp("existing", "source", "ACTIVE"))
				case spacePath("space") + "/apps/gone":
					writeDeployTestError(t, w, http.StatusNotFound, "not_found", "missing")
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					writeDeployTestError(t, w, http.StatusNotFound, "not_found", "unexpected")
				}
			}))
			t.Cleanup(server.Close)
			plan, err := resolveDeployPlan(deployTestContext(server.URL), "space", tt.explicitID, tt.link)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || plan.Kind != tt.want {
				t.Fatalf("plan = %+v, err = %v; want %s", plan, err, tt.want)
			}
		})
	}
}

func TestDescribeDeployPlanAdoptHonorsForce(t *testing.T) {
	plan := &deployPlan{Kind: deployPlanAdopt, AppID: "app", AppName: "test-app"}
	if got := describeDeployPlan(plan, nil, false); !strings.Contains(got, "will prompt to adopt it") {
		t.Fatalf("plan without force = %q", got)
	}
	if got := describeDeployPlan(plan, nil, true); !strings.Contains(got, "will adopt it") || strings.Contains(got, "prompt") {
		t.Fatalf("plan with force = %q", got)
	}
}

func TestDeployNewAppOrderAndLink(t *testing.T) {
	root := deployTestRepo(t)
	calls := &deployCallLog{}
	uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkDeployTestLink(t, root, "space", "new-app", "source") {
			writeDeployTestError(t, w, http.StatusInternalServerError, "test_link", "link check failed")
			return
		}
		calls.add("PUT")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(uploadServer.Close)
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == spacePath("space")+"/apps":
			calls.add("create")
			app := deployTestApp("new-app", "source", "PENDING_ONBOARDING")
			app["source"] = map[string]any{"id": "source", "versions": []any{deployTestVersion("v1", vibeUpload{Method: http.MethodPut, URL: uploadServer.URL, ContentType: "application/zip"})}}
			writeDeployTestJSON(t, w, http.StatusCreated, app)
		case r.Method == http.MethodPost && r.URL.Path == spacePath("space")+"/apps/new-app/sources/source/summary":
			calls.add("summary-request")
			writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"status": "PENDING"})
		case r.Method == http.MethodGet && r.URL.Path == spacePath("space")+"/apps/new-app/sources/source/summary":
			calls.add("summary-poll")
			writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"status": "READY", "framework": []any{map[string]any{"id": "static", "name": "Other / Static", "detected": true}}})
		case r.Method == http.MethodPost && r.URL.Path == spacePath("space")+"/apps/new-app/onboardings":
			if !checkDeployTestLink(t, root, "space", "new-app", "source") {
				writeDeployTestError(t, w, http.StatusInternalServerError, "test_link", "link check failed")
				return
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode onboarding body: %v", err)
			}
			if body["framework"] != "static" {
				t.Errorf("onboarding framework = %v, want static", body["framework"])
			}
			calls.add("onboarding")
			writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "onboarding"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			writeDeployTestError(t, w, http.StatusNotFound, "not_found", "unexpected")
		}
	}))
	t.Cleanup(apiServer.Close)
	ctx := deployTestContext(apiServer.URL)
	ctx.FlagValues["framework"] = ""
	ctx.FlagValues["no-follow"] = false
	var followOwner vibeRunOwner
	var followApp, followRun string
	var errOut bytes.Buffer
	err := vibeappDeploy(ctx, vibeappDeployOptions{
		out: &bytes.Buffer{}, errOut: &errOut, summaryPollInterval: time.Millisecond,
		follow: func(owner vibeRunOwner, appID, runID string, _ followVibeRunOptions) error {
			calls.add("follow")
			followOwner, followApp, followRun = owner, appID, runID
			return nil
		},
	})
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if want := []string{"create", "PUT", "summary-request", "summary-poll", "onboarding", "follow"}; !reflect.DeepEqual(calls.snapshot(), want) {
		t.Fatalf("calls = %v, want %v", calls.snapshot(), want)
	}
	if followOwner != vibeRunOnboarding || followApp != "new-app" || followRun != "onboarding" {
		t.Fatalf("follow = %s %s/%s", followOwner, followApp, followRun)
	}
	if !strings.Contains(errOut.String(), "detected framework: Other / Static") {
		t.Fatalf("detection output missing:\n%s", errOut.String())
	}
}

func TestDeployNewAppFailureKeepsLink(t *testing.T) {
	for _, failure := range []string{"upload", "onboarding"} {
		t.Run(failure, func(t *testing.T) {
			root := deployTestRepo(t)
			uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if failure == "upload" {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(uploadServer.Close)
			apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == spacePath("space")+"/apps" {
					app := deployTestApp("new-app", "source", "PENDING_ONBOARDING")
					app["source"] = map[string]any{"id": "source", "versions": []any{deployTestVersion("v1", vibeUpload{URL: uploadServer.URL})}}
					writeDeployTestJSON(t, w, http.StatusCreated, app)
					return
				}
				writeDeployTestError(t, w, http.StatusConflict, "resource_already_exists", "an onboarding is already running")
			}))
			t.Cleanup(apiServer.Close)
			if err := vibeappDeploy(deployTestContext(apiServer.URL), vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}}); err == nil {
				t.Fatal("expected deploy failure")
			}
			requireDeployTestLink(t, root, "space", "new-app", "source")
		})
	}
}

func TestPutUploadFileAuthAndHeaders(t *testing.T) {
	localFile := filepath.Join(t.TempDir(), "source.zip")
	if err := os.WriteFile(localFile, []byte("zip"), 0o644); err != nil {
		t.Fatalf("write zip: %v", err)
	}
	for _, sameAPIHost := range []bool{false, true} {
		t.Run(fmt.Sprintf("same_host_%t", sameAPIHost), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPatch {
					t.Errorf("method = %s, want PATCH", r.Method)
				}
				if got := r.Header.Get("Content-Type"); got != "application/test-zip" {
					t.Errorf("Content-Type = %q", got)
				}
				if got := r.Header.Get("X-Upload-Token"); got != "upload-credential" {
					t.Errorf("X-Upload-Token = %q", got)
				}
				for _, header := range []string{"x-api-key", "Authorization", "Harness-Account"} {
					wantPresent := sameAPIHost && header != "Authorization"
					if present := r.Header.Get(header) != ""; present != wantPresent {
						t.Errorf("%s present = %t, want %t", header, present, wantPresent)
					}
				}
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(server.Close)
			apiURL := "http://different-api.invalid"
			if sameAPIHost {
				apiURL = server.URL
			}
			ctx := spaceTestContext(apiURL, "", "")
			err := putUploadFile(ctx, vibeUpload{
				Method: http.MethodPatch, URL: server.URL, ContentType: "application/test-zip",
				Headers: map[string]string{"X-Upload-Token": "upload-credential", "Content-Type": "ignored"},
			}, localFile)
			if err != nil {
				t.Fatalf("putUploadFile: %v", err)
			}
		})
	}
}

func TestWriteVibeappLinkFailureKeepsPreviousLink(t *testing.T) {
	root := t.TempDir()
	previous := "space_id: old-space\napp_id: old-app\nsource_id: old-source\n"
	path := writeTestLink(t, root, previous)
	err := writeVibeappLinkWithRename(root, "new-space", "new-app", "new-source", func(string, string) error {
		return fmt.Errorf("injected rename failure")
	})
	if err == nil || !strings.Contains(err.Error(), "injected rename failure") {
		t.Fatalf("error = %v, want rename failure", err)
	}
	contents, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("read previous link: %v", readErr)
	}
	if string(contents) != previous {
		t.Fatalf("previous link changed:\n%s", contents)
	}
	tempFiles, globErr := filepath.Glob(filepath.Join(root, ".harness", ".vibeapp-*.yaml"))
	if globErr != nil {
		t.Fatalf("glob temporary links: %v", globErr)
	}
	if len(tempFiles) != 0 {
		t.Fatalf("temporary link files left behind: %v", tempFiles)
	}
}

func TestPutUploadFileRedirectStripsCredentials(t *testing.T) {
	localFile := filepath.Join(t.TempDir(), "source.zip")
	if err := os.WriteFile(localFile, []byte("zip"), 0o644); err != nil {
		t.Fatalf("write zip: %v", err)
	}
	for _, bearer := range []bool{false, true} {
		name := "pat"
		if bearer {
			name = "bearer"
		}
		t.Run(name, func(t *testing.T) {
			offHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for _, header := range []string{"x-api-key", "Authorization", "Harness-Account"} {
					if value := r.Header.Get(header); value != "" {
						t.Errorf("%s leaked on redirect", header)
					}
				}
				if got := r.Header.Get("X-Upload-Token"); got != "upload-credential" {
					t.Errorf("X-Upload-Token was not preserved")
				}
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(offHost.Close)
			apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, offHost.URL, http.StatusFound)
			}))
			t.Cleanup(apiServer.Close)
			ctx := spaceTestContext(apiServer.URL, "", "")
			if bearer {
				ctx.Auth.AuthType = auth.AuthTypeSSO
				ctx.Auth.SSOToken = "test-token"
				ctx.Auth.PATToken = ""
			}
			err := putUploadFile(ctx, vibeUpload{
				Method: http.MethodPut, URL: apiServer.URL,
				Headers: map[string]string{"X-Upload-Token": "upload-credential"},
			}, localFile)
			if err != nil {
				t.Fatalf("putUploadFile: %v", err)
			}
		})
	}
}

func TestPutUploadFileReplaysBodyOn307And308(t *testing.T) {
	localFile := filepath.Join(t.TempDir(), "source.zip")
	if err := os.WriteFile(localFile, []byte("zip-bytes"), 0o644); err != nil {
		t.Fatalf("write zip: %v", err)
	}
	for _, code := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var gotMethod, gotBody string
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				gotMethod, gotBody = r.Method, string(body)
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(target.Close)
			redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL, code)
			}))
			t.Cleanup(redirector.Close)
			if err := putUploadFile(spaceTestContext("https://api.example.test", "", ""), vibeUpload{Method: http.MethodPut, URL: redirector.URL}, localFile); err != nil {
				t.Fatalf("putUploadFile: %v", err)
			}
			if gotMethod != http.MethodPut || gotBody != "zip-bytes" {
				t.Fatalf("redirected request = %s %q, want PUT %q", gotMethod, gotBody, "zip-bytes")
			}
		})
	}
}

func TestPutUploadFileStopsRedirectLoop(t *testing.T) {
	localFile := filepath.Join(t.TempDir(), "source.zip")
	if err := os.WriteFile(localFile, []byte("zip"), 0o644); err != nil {
		t.Fatalf("write zip: %v", err)
	}
	var hits int
	loop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Redirect(w, r, r.URL.String(), http.StatusFound)
	}))
	t.Cleanup(loop.Close)
	err := putUploadFile(spaceTestContext("https://api.example.test", "", ""), vibeUpload{Method: http.MethodPut, URL: loop.URL}, localFile)
	if err == nil || !strings.Contains(err.Error(), "redirects") || hits > maxUploadRedirects {
		t.Fatalf("err = %v after %d requests, want redirect-limit error within %d", err, hits, maxUploadRedirects)
	}
}

func TestSameOrigin(t *testing.T) {
	api := "https://app.example.test"
	tests := map[string]bool{
		"https://app.example.test/upload":     true,
		"https://APP.example.test:443/upload": true,
		"http://app.example.test/upload":      false,
		"https://app.example.test:8443/x":     false,
		"https://storage.example.test/x":      false,
		"https://sub.app.example.test/x":      false,
		"://bad":                              false,
	}
	for raw, want := range tests {
		if got := sameOrigin(raw, api); got != want {
			t.Errorf("sameOrigin(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestStartOnboardingUploadRetry(t *testing.T) {
	for _, succeed := range []bool{true, false} {
		t.Run(fmt.Sprintf("succeed_%t", succeed), func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				if calls == 1 || !succeed {
					writeDeployTestError(t, w, http.StatusConflict, "upload_not_received", "zip is not stored")
					return
				}
				writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "onboarding"})
			}))
			t.Cleanup(server.Close)
			id, err := startVibeappOnboarding(deployTestContext(server.URL), "space", "app", "version", "static", "supabase")
			if succeed && (err != nil || id != "onboarding") {
				t.Fatalf("id = %q, err = %v", id, err)
			}
			if !succeed && (err == nil || !strings.Contains(err.Error(), "upload_not_received")) {
				t.Fatalf("error = %v, want upload_not_received", err)
			}
			if calls != 2 {
				t.Fatalf("calls = %d, want 2", calls)
			}
		})
	}
}

func TestDetectVibeFrameworkFallback(t *testing.T) {
	for _, test := range []struct {
		name       string
		postStatus string
		getStatus  string
		warning    string
	}{
		{name: "failed", postStatus: "PENDING", getStatus: "FAILED", warning: "framework detection failed"},
		{name: "timeout", postStatus: "PENDING", getStatus: "PENDING", warning: "framework detection timed out"},
		{name: "nothing detected", postStatus: "READY", warning: "found no detected framework"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				status := test.postStatus
				if r.Method == http.MethodGet {
					status = test.getStatus
				}
				body := map[string]any{"status": status}
				if status == "READY" {
					body["framework"] = []any{map[string]any{"id": "static", "name": "Other / Static", "detected": false}}
				}
				writeDeployTestJSON(t, w, http.StatusOK, body)
			}))
			t.Cleanup(server.Close)
			var errOut bytes.Buffer
			framework := detectVibeFramework(deployTestContext(server.URL), "space", "app", "source", 20*time.Millisecond, time.Millisecond, &errOut)
			if framework != "" || !strings.Contains(errOut.String(), test.warning) {
				t.Fatalf("framework = %q, warning output:\n%s", framework, errOut.String())
			}
		})
	}
}

func TestDeployOnboardingAlreadyExistsKeepsLink(t *testing.T) {
	root := deployTestRepo(t)
	uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(uploadServer.Close)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == spacePath("space")+"/apps" {
			app := deployTestApp("app", "source", "PENDING_ONBOARDING")
			app["source"] = map[string]any{"id": "source", "versions": []any{deployTestVersion("v1", vibeUpload{URL: uploadServer.URL})}}
			writeDeployTestJSON(t, w, http.StatusCreated, app)
			return
		}
		writeDeployTestError(t, w, http.StatusConflict, "resource_already_exists", "an onboarding is already running")
	}))
	t.Cleanup(server.Close)
	err := vibeappDeploy(deployTestContext(server.URL), vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}})
	if err == nil || !strings.Contains(err.Error(), "resource_already_exists: an onboarding is already running") {
		t.Fatalf("error = %v", err)
	}
	requireDeployTestLink(t, root, "space", "app", "source")
}

func existingDeployTestApp(t *testing.T, root string, _ ...string) {
	t.Helper()
	writeTestLink(t, root, "space_id: space\napp_id: app\nsource_id: source\n")
}

func TestDeployExistingAppOrder(t *testing.T) {
	root := deployTestRepo(t)
	existingDeployTestApp(t, root, "ACTIVE")
	calls := &deployCallLog{}
	uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.add("PUT")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(uploadServer.Close)
	base := spacePath("space") + "/apps/app"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == base:
			writeDeployTestJSON(t, w, http.StatusOK, deployTestApp("app", "source", "ACTIVE"))
		case r.Method == http.MethodPost && r.URL.Path == base+"/sources/source/versions":
			calls.add("version")
			writeDeployTestJSON(t, w, http.StatusCreated, deployTestVersion("v2", vibeUpload{URL: uploadServer.URL}))
		case r.Method == http.MethodPost && r.URL.Path == base+"/sources/source/versions/v2/upload-complete":
			calls.add("complete")
			writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"id": "v2", "status": "READY"})
		case r.Method == http.MethodPost && r.URL.Path == base+"/versions":
			calls.add("deploy")
			writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"started": true, "deploymentId": "deployment"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)
	ctx := deployTestContext(server.URL)
	ctx.FlagValues["no-follow"] = false
	var owner vibeRunOwner
	err := vibeappDeploy(ctx, vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}, follow: func(gotOwner vibeRunOwner, _, _ string, _ followVibeRunOptions) error {
		calls.add("follow")
		owner = gotOwner
		return nil
	}})
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if want := []string{"version", "PUT", "complete", "deploy", "follow"}; !reflect.DeepEqual(calls.snapshot(), want) {
		t.Fatalf("calls = %v, want %v", calls.snapshot(), want)
	}
	if owner != vibeRunDeployment {
		t.Fatalf("owner = %s, want deployment", owner)
	}
}

func TestDeployRecoversVersionInProgress(t *testing.T) {
	root := deployTestRepo(t)
	existingDeployTestApp(t, root, "ACTIVE")
	calls := &deployCallLog{}
	uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.add("PUT")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(uploadServer.Close)
	base := spacePath("space") + "/apps/app"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == base:
			writeDeployTestJSON(t, w, http.StatusOK, deployTestApp("app", "source", "ACTIVE"))
		case r.Method == http.MethodPost && r.URL.Path == base+"/sources/source/versions":
			calls.add("version-conflict")
			writeDeployTestError(t, w, http.StatusConflict, "version_in_progress", "previous upload is incomplete")
		case r.Method == http.MethodGet && r.URL.Path == base+"/sources/source":
			calls.add("source")
			writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"id": "source", "versions": []any{
				map[string]any{"id": "v1", "status": "READY"}, map[string]any{"id": "v2", "status": "RECEIVING"}, map[string]any{"id": "v3", "status": "RECEIVING"},
			}})
		case r.Method == http.MethodPost && r.URL.Path == base+"/sources/source/versions/v3/upload-url":
			calls.add("resign-v3")
			writeDeployTestJSON(t, w, http.StatusOK, vibeUpload{Method: http.MethodPut, URL: uploadServer.URL, ContentType: "application/zip"})
		case r.Method == http.MethodPost && r.URL.Path == base+"/sources/source/versions/v3/upload-complete":
			calls.add("complete-v3")
			writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"id": "v3", "status": "READY"})
		case r.Method == http.MethodPost && r.URL.Path == base+"/versions":
			calls.add("deploy")
			writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"started": true, "deploymentId": "deployment"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)
	if err := vibeappDeploy(deployTestContext(server.URL), vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}}); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	want := []string{"version-conflict", "source", "resign-v3", "PUT", "complete-v3", "deploy"}
	if !reflect.DeepEqual(calls.snapshot(), want) {
		t.Fatalf("calls = %v, want %v", calls.snapshot(), want)
	}
}

func TestDeployUploadCompleteFailureStops(t *testing.T) {
	root := deployTestRepo(t)
	existingDeployTestApp(t, root, "ACTIVE")
	uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(uploadServer.Close)
	deployCalls := 0
	base := spacePath("space") + "/apps/app"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case base:
			writeDeployTestJSON(t, w, http.StatusOK, deployTestApp("app", "source", "ACTIVE"))
		case base + "/sources/source/versions":
			writeDeployTestJSON(t, w, http.StatusCreated, deployTestVersion("v2", vibeUpload{URL: uploadServer.URL}))
		case base + "/sources/source/versions/v2/upload-complete":
			writeDeployTestError(t, w, http.StatusConflict, "upload_not_received", "zip is missing")
		case base + "/versions":
			deployCalls++
		}
	}))
	t.Cleanup(server.Close)
	err := vibeappDeploy(deployTestContext(server.URL), vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}})
	if err == nil || !strings.Contains(err.Error(), "upload_not_received") || deployCalls != 0 {
		t.Fatalf("err = %v, deployment calls = %d", err, deployCalls)
	}
}

func TestDeployRejectedSourceVersion(t *testing.T) {
	for _, failureAt := range []string{"complete", "deploy"} {
		t.Run(failureAt, func(t *testing.T) {
			root := deployTestRepo(t)
			existingDeployTestApp(t, root, "ACTIVE")
			uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
			t.Cleanup(uploadServer.Close)
			base := spacePath("space") + "/apps/app"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case base:
					writeDeployTestJSON(t, w, http.StatusOK, deployTestApp("app", "source", "ACTIVE"))
				case base + "/sources/source/versions":
					writeDeployTestJSON(t, w, http.StatusCreated, deployTestVersion("v2", vibeUpload{URL: uploadServer.URL}))
				case base + "/sources/source/versions/v2/upload-complete":
					if failureAt == "complete" {
						writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"id": "v2", "status": "FAILED", "failureMessage": "archive rejected"})
						return
					}
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"id": "v2", "status": "READY"})
				case base + "/versions":
					writeDeployTestError(t, w, http.StatusConflict, "source_version_not_ready", "server rejected the zip")
				}
			}))
			t.Cleanup(server.Close)
			err := vibeappDeploy(deployTestContext(server.URL), vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}})
			want := "archive rejected"
			if failureAt == "deploy" {
				want = "server rejected the zip"
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("error = %v, want %q", err, want)
			}
		})
	}
}

func TestDeployAlreadyBuildingFollowsExistingRun(t *testing.T) {
	for _, noFollow := range []bool{false, true} {
		t.Run(fmt.Sprintf("no_follow_%t", noFollow), func(t *testing.T) {
			root := deployTestRepo(t)
			existingDeployTestApp(t, root, "ACTIVE")
			uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
			t.Cleanup(uploadServer.Close)
			base := spacePath("space") + "/apps/app"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case base:
					writeDeployTestJSON(t, w, http.StatusOK, deployTestApp("app", "source", "ACTIVE"))
				case base + "/sources/source/versions":
					writeDeployTestJSON(t, w, http.StatusCreated, deployTestVersion("v2", vibeUpload{URL: uploadServer.URL}))
				case base + "/sources/source/versions/v2/upload-complete":
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"id": "v2", "status": "READY"})
				case base + "/versions":
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"started": false, "deploymentId": "existing-deployment"})
				}
			}))
			t.Cleanup(server.Close)
			ctx := deployTestContext(server.URL)
			ctx.FlagValues["no-follow"] = noFollow
			var out bytes.Buffer
			var followed string
			err := vibeappDeploy(ctx, vibeappDeployOptions{out: &out, errOut: &bytes.Buffer{}, follow: func(_ vibeRunOwner, _, runID string, _ followVibeRunOptions) error {
				followed = runID
				return nil
			}})
			if err != nil || !strings.Contains(out.String(), "this version is already built or building") || strings.Contains(out.String(), "vibeapp_deployment started:") {
				t.Fatalf("err = %v, output:\n%s", err, out.String())
			}
			if noFollow {
				if followed != "" || !strings.Contains(out.String(), "existing deployment: existing-deployment") || !strings.Contains(out.String(), "To follow:") {
					t.Fatalf("followed = %q, no-follow output:\n%s", followed, out.String())
				}
			} else if followed != "existing-deployment" || !strings.Contains(out.String(), "following existing deployment existing-deployment") {
				t.Fatalf("followed = %q, follow output:\n%s", followed, out.String())
			}
		})
	}
}

func TestDeployPendingOnboardingUsesOnboarding(t *testing.T) {
	root := deployTestRepo(t)
	existingDeployTestApp(t, root, "PENDING_ONBOARDING")
	uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(uploadServer.Close)
	base := spacePath("space") + "/apps/app"
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case base:
			writeDeployTestJSON(t, w, http.StatusOK, deployTestApp("app", "source", "PENDING_ONBOARDING"))
		case base + "/sources/source/versions":
			calls = append(calls, "version")
			writeDeployTestJSON(t, w, http.StatusCreated, deployTestVersion("v2", vibeUpload{URL: uploadServer.URL}))
		case base + "/onboardings":
			calls = append(calls, "onboarding")
			writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "onboarding"})
		case base + "/versions", base + "/sources/source/versions/v2/upload-complete":
			calls = append(calls, "unexpected-deployment-step")
		}
	}))
	t.Cleanup(server.Close)
	if err := vibeappDeploy(deployTestContext(server.URL), vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}}); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if !reflect.DeepEqual(calls, []string{"version", "onboarding"}) {
		t.Fatalf("calls = %v", calls)
	}
}

func TestFailedFirstVibeOnboarding(t *testing.T) {
	for _, tt := range []struct {
		status string
		want   bool
	}{
		{status: "FAILED", want: true},
		{status: "COMPLETED", want: false},
	} {
		t.Run(tt.status, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"content": []any{map[string]any{"status": tt.status}}})
			}))
			t.Cleanup(server.Close)
			got, err := failedFirstVibeOnboarding(deployTestContext(server.URL), "space", "app")
			if err != nil || got != tt.want {
				t.Fatalf("got = %t, err = %v; want %t", got, err, tt.want)
			}
		})
	}
}

func TestDeploySourceTypeMismatch(t *testing.T) {
	root := deployTestRepo(t)
	existingDeployTestApp(t, root, "ACTIVE")
	uploadCalls := 0
	uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { uploadCalls++; w.WriteHeader(http.StatusOK) }))
	t.Cleanup(uploadServer.Close)
	base := spacePath("space") + "/apps/app"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == base {
			writeDeployTestJSON(t, w, http.StatusOK, deployTestApp("app", "source", "ACTIVE"))
			return
		}
		writeDeployTestError(t, w, http.StatusConflict, "source_type_mismatch", "this app uses Git")
	}))
	t.Cleanup(server.Close)
	err := vibeappDeploy(deployTestContext(server.URL), vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}})
	if err == nil || !strings.Contains(err.Error(), "redeploy Git-sourced apps from their Git source") || uploadCalls != 0 {
		t.Fatalf("err = %v, upload calls = %d", err, uploadCalls)
	}
}

func TestStartDeploymentErrorHints(t *testing.T) {
	tests := map[string]string{
		"app_paused":               "resume the app before deploying",
		"app_workflow_in_progress": "wait for the current app workflow",
		"deploy_in_progress":       "wait for the current deployment",
		"space_not_active":         "wait for the Vibe space to become ACTIVE",
	}
	for code, hint := range tests {
		t.Run(code, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeDeployTestError(t, w, http.StatusConflict, code, "request rejected")
			}))
			t.Cleanup(server.Close)
			_, _, err := startVibeappDeployment(deployTestContext(server.URL), &bytes.Buffer{}, "space", "app", "version")
			if err == nil || !strings.Contains(err.Error(), hint) || strings.Count(err.Error(), "hint:") != 1 {
				t.Fatalf("error = %v, want one hint %q", err, hint)
			}
		})
	}
}

func TestStartDeploymentRetriesTransientConflictOnly(t *testing.T) {
	saved := vibeConflictRetry
	t.Cleanup(func() { vibeConflictRetry = saved })
	vibeConflictRetry.attempts = 3
	vibeConflictRetry.sleep = func(context.Context, time.Duration) bool { return true }

	tests := []struct {
		name      string
		codes     []string
		wantCalls int
		wantErr   string
	}{
		{name: "settles", codes: []string{"conflict", "conflict", ""}, wantCalls: 3},
		{name: "gives up", codes: []string{"conflict", "conflict", "conflict", ""}, wantCalls: 3, wantErr: "conflict"},
		{name: "specific conflict not retried", codes: []string{"app_workflow_in_progress", ""}, wantCalls: 1, wantErr: "app_workflow_in_progress"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				code := tt.codes[calls]
				calls++
				if code != "" {
					writeDeployTestError(t, w, http.StatusConflict, code, "request rejected")
					return
				}
				writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"started": true, "deploymentId": "dep"})
			}))
			t.Cleanup(server.Close)
			id, _, err := startVibeappDeployment(deployTestContext(server.URL), &bytes.Buffer{}, "space", "app", "version")
			if calls != tt.wantCalls {
				t.Fatalf("calls = %d, want %d", calls, tt.wantCalls)
			}
			if tt.wantErr == "" && (err != nil || id != "dep") {
				t.Fatalf("id, err = %q, %v; want dep, nil", id, err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestDeployUpgradesOldLink(t *testing.T) {
	root := deployTestRepo(t)
	writeTestLink(t, root, "app_id: app\n")
	uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(uploadServer.Close)
	base := spacePath("space") + "/apps/app"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case base:
			writeDeployTestJSON(t, w, http.StatusOK, deployTestApp("app", "source", "ACTIVE"))
		case base + "/sources/source/versions":
			writeDeployTestJSON(t, w, http.StatusCreated, deployTestVersion("v2", vibeUpload{URL: uploadServer.URL}))
		case base + "/sources/source/versions/v2/upload-complete":
			writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"id": "v2", "status": "READY"})
		case base + "/versions":
			writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"started": true, "deploymentId": "deployment"})
		}
	}))
	t.Cleanup(server.Close)
	if err := vibeappDeploy(deployTestContext(server.URL), vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}}); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	requireDeployTestLink(t, root, "space", "app", "source")
}

func TestDeployRecreatesOldLinkWhenAppGone(t *testing.T) {
	root := deployTestRepo(t)
	writeTestLink(t, root, "app_id: gone\n")
	uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(uploadServer.Close)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case spacePath("space") + "/apps/gone":
			writeDeployTestError(t, w, http.StatusNotFound, "not_found", "gone")
		case spacePath("space") + "/apps":
			app := deployTestApp("new-app", "new-source", "PENDING_ONBOARDING")
			app["source"] = map[string]any{"id": "new-source", "versions": []any{deployTestVersion("v1", vibeUpload{URL: uploadServer.URL})}}
			writeDeployTestJSON(t, w, http.StatusCreated, app)
		case spacePath("space") + "/apps/new-app/onboardings":
			writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "onboarding"})
		}
	}))
	t.Cleanup(server.Close)
	if err := vibeappDeploy(deployTestContext(server.URL), vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}}); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	requireDeployTestLink(t, root, "space", "new-app", "new-source")
}

func TestDeployCheckOnlyReadsAndDoesNotMigrate(t *testing.T) {
	root := deployTestRepo(t)
	path := writeTestLink(t, root, "app_id: app\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		writeDeployTestJSON(t, w, http.StatusOK, deployTestApp("app", "source", "ACTIVE"))
	}))
	t.Cleanup(server.Close)
	ctx := deployTestContext(server.URL)
	ctx.FlagValues["check"] = true
	var out, errOut bytes.Buffer
	if err := vibeappDeploy(ctx, vibeappDeployOptions{out: &out, errOut: &errOut}); err != nil {
		t.Fatalf("check: %v", err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read link: %v", err)
	}
	if string(contents) != "app_id: app\n" {
		t.Fatalf("check rewrote link: %s", contents)
	}
	for _, want := range []string{"Space: space", "Plan: will push a new source version", "Files to deploy:"} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("output missing %q:\n%s", want, errOut.String())
		}
	}
}

func captureDeployStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	original := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	defer func() { os.Stdout = original }()
	callErr := fn()
	os.Stdout = original
	if err := w.Close(); err != nil {
		t.Fatalf("close stdout writer: %v", err)
	}
	output, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("close stdout reader: %v", err)
	}
	return string(output), callErr
}

func TestDeployExplicitFrameworkSkipsSummary(t *testing.T) {
	deployTestRepo(t)
	uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(uploadServer.Close)
	summaryCalls := 0
	var onboardingFramework any
	base := spacePath("space") + "/apps/app"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case spacePath("space") + "/apps":
			app := deployTestApp("app", "source", "PENDING_ONBOARDING")
			app["source"] = map[string]any{"id": "source", "versions": []any{deployTestVersion("v1", vibeUpload{URL: uploadServer.URL})}}
			writeDeployTestJSON(t, w, http.StatusCreated, app)
		case base + "/sources/source/summary":
			summaryCalls++
			writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"status": "READY"})
		case base + "/onboardings":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode onboarding body: %v", err)
			}
			onboardingFramework = body["framework"]
			writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "onboarding"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			writeDeployTestError(t, w, http.StatusNotFound, "not_found", "unexpected")
		}
	}))
	t.Cleanup(server.Close)
	ctx := deployTestContext(server.URL)
	ctx.FlagValues["framework"] = "nextjs"
	if err := vibeappDeploy(ctx, vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}}); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if summaryCalls != 0 || onboardingFramework != "nextjs" {
		t.Fatalf("summary calls = %d, framework = %v", summaryCalls, onboardingFramework)
	}
}

func TestDeployNoFollowPrintsCommand(t *testing.T) {
	deployTestRepo(t)
	uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(uploadServer.Close)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == spacePath("space")+"/apps" {
			app := deployTestApp("app", "source", "PENDING_ONBOARDING")
			app["source"] = map[string]any{"id": "source", "versions": []any{deployTestVersion("v1", vibeUpload{URL: uploadServer.URL})}}
			writeDeployTestJSON(t, w, http.StatusCreated, app)
			return
		}
		writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "onboarding"})
	}))
	t.Cleanup(server.Close)
	ctx := deployTestContext(server.URL)
	_, err := captureSpaceStderr(t, func() error {
		output, err := captureDeployStdout(t, func() error { return vibeappDeployWorkflow(ctx) })
		if !strings.Contains(output, "harness get vibeapp_onboarding:log app/onboarding --follow") {
			t.Errorf("follow command missing:\n%s", output)
		}
		return err
	})
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
}

func TestDeployNameDefaultAndOverride(t *testing.T) {
	for _, explicit := range []string{"", "chosen-name"} {
		t.Run("name_"+explicit, func(t *testing.T) {
			root := deployTestRepo(t)
			uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
			t.Cleanup(uploadServer.Close)
			var gotName string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == spacePath("space")+"/apps" {
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Errorf("decode create body: %v", err)
					}
					gotName, _ = body["name"].(string)
					app := deployTestApp("app", "source", "PENDING_ONBOARDING")
					app["source"] = map[string]any{"id": "source", "versions": []any{deployTestVersion("v1", vibeUpload{URL: uploadServer.URL})}}
					writeDeployTestJSON(t, w, http.StatusCreated, app)
					return
				}
				writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "onboarding"})
			}))
			t.Cleanup(server.Close)
			ctx := deployTestContext(server.URL)
			ctx.FlagValues["name"] = explicit
			if err := vibeappDeploy(ctx, vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}}); err != nil {
				t.Fatalf("deploy: %v", err)
			}
			want := explicit
			if want == "" {
				want = filepath.Base(root)
			}
			if gotName != want {
				t.Fatalf("name = %q, want %q", gotName, want)
			}
		})
	}
}

func TestDeployExplicitSpaceConflict(t *testing.T) {
	root := deployTestRepo(t)
	writeTestLink(t, root, "space_id: linked-space\napp_id: app\nsource_id: source\n")
	ctx := deployTestContext("http://unused.invalid")
	ctx.ProvidedFlags["space"] = true
	err := vibeappDeploy(ctx, vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}})
	if err == nil || !strings.Contains(err.Error(), "--space space") || !strings.Contains(err.Error(), "space linked-space") {
		t.Fatalf("error = %v, want both space ids", err)
	}
}

func TestPrintVibeappDeployDetailsOmitsUnavailableURLs(t *testing.T) {
	ctx := deployTestContext("https://api.example.invalid")
	app := &vibeappDetail{ID: "app", Identifier: "app-identifier", PreviewURL: "https://example.invalid/preview"}
	var out bytes.Buffer
	printVibeappDeployDetails(ctx, &out, app)
	for _, expected := range []string{"Identifier: app-identifier", "Preview URL: https://example.invalid/preview", "View in Vibe UI:"} {
		if !strings.Contains(out.String(), expected) {
			t.Errorf("output missing %q:\n%s", expected, out.String())
		}
	}
	if strings.Contains(out.String(), "Production URL:") {
		t.Errorf("empty production URL was printed:\n%s", out.String())
	}
	assertCleanVibeText(t, out.String())
}

func decodeDeployTestJSON(t *testing.T, output string) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(output))
	var result map[string]any
	if err := decoder.Decode(&result); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, output)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("output contains more than one JSON document: %v\n%s", err, output)
	}
	return result
}

func requireDeployTestJSONString(t *testing.T, result map[string]any, key, want string) {
	t.Helper()
	if got := result[key]; got != want {
		t.Errorf("%s = %#v, want %q", key, got, want)
	}
}

func TestDeployCheckJSON(t *testing.T) {
	root := deployTestRepo(t)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("resolve project root: %v", err)
	}
	ctx := deployTestContext("http://unused.invalid")
	ctx.FormatFlags.Format = "json"
	ctx.FlagValues["check"] = true
	ctx.FlagValues["name"] = "chosen-name"
	ctx.FlagValues["database"] = "supabase"
	ctx.FlagValues["env-var"] = []string{"LOG_LEVEL=info", "FEATURE_X=on"}
	ctx.FlagValues["secret"] = []string{"TOKEN=account.placeholder"}
	var out, errOut bytes.Buffer
	if err := vibeappDeploy(ctx, vibeappDeployOptions{out: &out, errOut: &errOut}); err != nil {
		t.Fatalf("check: %v", err)
	}
	result := decodeDeployTestJSON(t, out.String())
	requireDeployTestJSONString(t, result, "spaceId", "space")
	requireDeployTestJSONString(t, result, "projectRoot", resolvedRoot)
	requireDeployTestJSONString(t, result, "planKind", "create")
	requireDeployTestJSONString(t, result, "name", "chosen-name")
	requireDeployTestJSONString(t, result, "framework", "static")
	requireDeployTestJSONString(t, result, "database", "supabase")
	if result["fileCount"] != float64(2) || result["totalBytes"].(float64) <= 0 {
		t.Errorf("file summary = count %#v, bytes %#v", result["fileCount"], result["totalBytes"])
	}
	config, ok := result["config"].(map[string]any)
	if !ok || config["environmentVariables"] != float64(2) || config["secrets"] != float64(1) {
		t.Errorf("config summary = %#v", result["config"])
	}
	if strings.Contains(out.String(), "LOG_LEVEL=info") || strings.Contains(out.String(), "account.placeholder") {
		t.Errorf("config values leaked into output:\n%s", out.String())
	}
	if errOut.Len() != 0 {
		t.Errorf("human output was written in JSON mode:\n%s", errOut.String())
	}
	if _, err := os.Stat(filepath.Join(root, vibeappLinkFile)); !os.IsNotExist(err) {
		t.Errorf("check wrote a link file: %v", err)
	}
}

func TestDeployNewAppNoFollowJSON(t *testing.T) {
	deployTestRepo(t)
	uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(uploadServer.Close)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case spacePath("space") + "/apps":
			app := deployTestApp("app", "source", "PENDING_ONBOARDING")
			app["source"] = map[string]any{"id": "source", "versions": []any{deployTestVersion("v1", vibeUpload{URL: uploadServer.URL})}}
			writeDeployTestJSON(t, w, http.StatusCreated, app)
		case spacePath("space") + "/apps/app/onboardings":
			writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "onboarding"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			writeDeployTestError(t, w, http.StatusNotFound, "not_found", "unexpected")
		}
	}))
	t.Cleanup(server.Close)
	ctx := deployTestContext(server.URL)
	ctx.FormatFlags.Format = "json"
	var out, errOut bytes.Buffer
	if err := vibeappDeploy(ctx, vibeappDeployOptions{out: &out, errOut: &errOut}); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	result := decodeDeployTestJSON(t, out.String())
	for key, want := range map[string]string{
		"spaceId": "space", "sourceId": "source", "owner": "onboarding", "appId": "app", "runId": "onboarding",
		"followCommand": "harness get vibeapp_onboarding:log app/onboarding --follow",
	} {
		requireDeployTestJSONString(t, result, key, want)
	}
	if result["started"] != true || result["existingRun"] != false {
		t.Errorf("start indicators = started %#v, existingRun %#v", result["started"], result["existingRun"])
	}
	if errOut.Len() != 0 {
		t.Errorf("human output was written in JSON mode:\n%s", errOut.String())
	}
}

func TestDeployExistingAppJSONResults(t *testing.T) {
	for _, tc := range []struct {
		name          string
		started       bool
		status        string
		waitingGate   string
		failure       string
		productionURL string
		wantErr       bool
	}{
		{name: "existing run waiting at gate", status: "WAITING", waitingGate: "publish"},
		{name: "new run failed", started: true, status: "FAILED", failure: "build failed", wantErr: true},
		{name: "new run succeeded", started: true, status: "SUCCESS", productionURL: "https://example.invalid/production"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := deployTestRepo(t)
			existingDeployTestApp(t, root)
			uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
			t.Cleanup(uploadServer.Close)
			base := spacePath("space") + "/apps/app"
			runID := "existing-deployment"
			if tc.started {
				runID = "deployment"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case base:
					writeDeployTestJSON(t, w, http.StatusOK, deployTestApp("app", "source", "ACTIVE"))
				case base + "/sources/source/versions":
					writeDeployTestJSON(t, w, http.StatusCreated, deployTestVersion("v2", vibeUpload{URL: uploadServer.URL}))
				case base + "/sources/source/versions/v2/upload-complete":
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"id": "v2", "status": "READY"})
				case base + "/versions":
					writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"started": tc.started, "deploymentId": runID})
				case base + "/deployments/" + runID + "/status":
					stage := map[string]any{"key": "BUILD", "status": tc.status}
					if tc.waitingGate != "" {
						stage = map[string]any{"key": "PUBLISH_GATE", "status": "WAITING"}
					}
					response := map[string]any{
						"status": tc.status, "previewReady": true, "previewUrl": "https://example.invalid/preview",
						"productionUrl": tc.productionURL, "stages": []any{stage},
					}
					if tc.failure != "" {
						response["failure"] = map[string]any{"shortSummary": tc.failure, "suggestedFix": "fix the build"}
					}
					writeDeployTestJSON(t, w, http.StatusOK, response)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					writeDeployTestError(t, w, http.StatusNotFound, "not_found", "unexpected")
				}
			}))
			t.Cleanup(server.Close)
			ctx := deployTestContext(server.URL)
			ctx.FormatFlags.Format = "json"
			ctx.FlagValues["no-follow"] = false
			var out, errOut bytes.Buffer
			err := vibeappDeploy(ctx, vibeappDeployOptions{out: &out, errOut: &errOut})
			if (err != nil) != tc.wantErr {
				t.Fatalf("deploy error = %v, wantErr %t", err, tc.wantErr)
			}
			result := decodeDeployTestJSON(t, out.String())
			for key, want := range map[string]string{
				"spaceId": "space", "sourceId": "source", "owner": "deployment", "appId": "app", "runId": runID,
				"status": tc.status, "previewUrl": "https://example.invalid/preview",
			} {
				requireDeployTestJSONString(t, result, key, want)
			}
			if result["started"] != tc.started || result["existingRun"] != !tc.started {
				t.Errorf("start indicators = started %#v, existingRun %#v", result["started"], result["existingRun"])
			}
			if stages, ok := result["stages"].([]any); !ok || len(stages) != 1 {
				t.Errorf("stages = %#v", result["stages"])
			}
			if tc.waitingGate != "" {
				requireDeployTestJSONString(t, result, "waitingGate", tc.waitingGate)
				if commands, ok := result["nextCommands"].([]any); !ok || len(commands) != 2 {
					t.Errorf("nextCommands = %#v", result["nextCommands"])
				}
			}
			if tc.failure != "" {
				failure, ok := result["failure"].(map[string]any)
				if !ok || failure["shortSummary"] != tc.failure || failure["suggestedFix"] != "fix the build" {
					t.Errorf("failure = %#v", result["failure"])
				}
			}
			if tc.productionURL != "" {
				requireDeployTestJSONString(t, result, "productionUrl", tc.productionURL)
			}
			if errOut.Len() != 0 {
				t.Errorf("human output was written in JSON mode:\n%s", errOut.String())
			}
		})
	}
}
