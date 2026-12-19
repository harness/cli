// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

func spaceTestContext(apiURL, org, project string) *cmdctx.Ctx {
	return &cmdctx.Ctx{
		Context: context.Background(),
		Auth: &auth.ResolvedAuth{
			AuthType:  auth.AuthTypePAT,
			APIUrl:    apiURL,
			AccountID: "test-account",
			OrgID:     org,
			ProjectID: project,
			PATToken:  "test-token",
		},
	}
}

func spaceTestServer(t *testing.T, status int, body any, check func(*http.Request)) (string, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Path != vibeModePrefix+"/vibe-spaces" {
			t.Errorf("path = %s, want space lookup", r.URL.Path)
		}
		if check != nil {
			check(r)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if body != nil {
			if err := json.NewEncoder(w).Encode(body); err != nil {
				t.Errorf("encode response: %v", err)
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, calls
}

func spacePage(spaces ...vibeSpace) map[string]any {
	return map[string]any{"content": spaces, "totalElements": len(spaces)}
}

func captureSpaceStderr(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	original := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stderr = w
	defer func() { os.Stderr = original }()
	callErr := fn()
	os.Stderr = original
	if err := w.Close(); err != nil {
		t.Fatalf("close stderr writer: %v", err)
	}
	output, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read stderr: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("close stderr reader: %v", err)
	}
	return string(output), callErr
}

func writeTestLink(t *testing.T, root, contents string) string {
	t.Helper()
	path := filepath.Join(root, vibeappLinkFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create link directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("write link: %v", err)
	}
	return path
}

func linkedTestRepo(t *testing.T, contents string) string {
	t.Helper()
	root := t.TempDir()
	cmd := exec.Command("git", "init", "--quiet", root)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	writeTestLink(t, root, contents)
	subdir := filepath.Join(root, "nested")
	if err := os.Mkdir(subdir, 0o755); err != nil {
		t.Fatalf("create subdirectory: %v", err)
	}
	t.Chdir(subdir)
	return root
}

func requireAccountLookupQuery(t *testing.T, query url.Values) {
	t.Helper()
	want := url.Values{
		"status": {"ACTIVE"},
		"sortBy": {"createdAt"},
		"order":  {"desc"},
		"size":   {"1"},
	}
	if !reflect.DeepEqual(query, want) {
		t.Errorf("query = %v, want %v", query, want)
	}
}

func TestResolveVibeSpaceExplicit(t *testing.T) {
	apiURL, calls := spaceTestServer(t, http.StatusOK, spacePage(), nil)
	ctx := spaceTestContext(apiURL, "org", "project")
	result, err := resolveVibeSpace(ctx, "explicit-space")
	if err != nil {
		t.Fatalf("resolveVibeSpace: %v", err)
	}
	if result.Value != "explicit-space" {
		t.Errorf("space = %q, want explicit-space", result.Value)
	}
	if calls.Load() != 0 {
		t.Errorf("HTTP calls = %d, want 0", calls.Load())
	}
}

func TestResolveVibeSpaceLinked(t *testing.T) {
	root := linkedTestRepo(t, "space_id: linked-space\napp_id: linked-app\nsource_id: linked-source\n")
	link, err := loadVibeappLink(root)
	if err != nil {
		t.Fatalf("loadVibeappLink: %v", err)
	}
	if link.SourceID != "linked-source" {
		t.Errorf("source id = %q, want linked-source", link.SourceID)
	}
	apiURL, calls := spaceTestServer(t, http.StatusOK, spacePage(), nil)
	ctx := spaceTestContext(apiURL, "org", "project")
	var result *cmdctx.FlagResolveResult
	_, err = captureSpaceStderr(t, func() error {
		var resolveErr error
		result, resolveErr = resolveVibeSpace(ctx, "auto")
		return resolveErr
	})
	if err != nil {
		t.Fatalf("resolveVibeSpace: %v", err)
	}
	if result.Value != "linked-space" {
		t.Errorf("space = %q, want linked-space", result.Value)
	}
	if calls.Load() != 0 {
		t.Errorf("HTTP calls = %d, want 0", calls.Load())
	}
}

func TestResolveVibeSpaceProject(t *testing.T) {
	t.Chdir(t.TempDir())
	apiURL, calls := spaceTestServer(t, http.StatusOK, spacePage(vibeSpace{ID: "project-space", Status: "ACTIVE"}), func(r *http.Request) {
		want := url.Values{"organizationId": {"org"}, "projectId": {"project"}}
		if !reflect.DeepEqual(r.URL.Query(), want) {
			t.Errorf("query = %v, want %v", r.URL.Query(), want)
		}
	})
	ctx := spaceTestContext(apiURL, "org", "project")
	var result *cmdctx.FlagResolveResult
	_, err := captureSpaceStderr(t, func() error {
		var resolveErr error
		result, resolveErr = resolveVibeSpace(ctx, "auto")
		return resolveErr
	})
	if err != nil {
		t.Fatalf("resolveVibeSpace: %v", err)
	}
	if result.Value != "project-space" {
		t.Errorf("space = %q, want project-space", result.Value)
	}
	if calls.Load() != 1 {
		t.Errorf("HTTP calls = %d, want 1", calls.Load())
	}
}

func TestResolveVibeSpaceProjectNotFound(t *testing.T) {
	t.Chdir(t.TempDir())
	apiURL, _ := spaceTestServer(t, http.StatusOK, spacePage(), nil)
	ctx := spaceTestContext(apiURL, "org", "project")
	_, err := resolveVibeSpace(ctx, "auto")
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"org", "project", "create a space", "Vibe UI"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want %q", err, want)
		}
	}
}

func TestResolveVibeSpaceProjectNotActive(t *testing.T) {
	for _, status := range []string{"PROVISIONING", "FAILED"} {
		t.Run(status, func(t *testing.T) {
			t.Chdir(t.TempDir())
			apiURL, _ := spaceTestServer(t, http.StatusOK, spacePage(vibeSpace{ID: "project-space", Status: status}), nil)
			ctx := spaceTestContext(apiURL, "org", "project")
			var result *cmdctx.FlagResolveResult
			stderr, err := captureSpaceStderr(t, func() error {
				var resolveErr error
				result, resolveErr = resolveVibeSpace(ctx, "auto")
				return resolveErr
			})
			if err != nil {
				t.Fatalf("resolveVibeSpace: %v", err)
			}
			if result.Value != "project-space" {
				t.Errorf("space = %q, want project-space", result.Value)
			}
			if !strings.Contains(stderr, "warning:") || !strings.Contains(stderr, status) {
				t.Errorf("stderr = %q, want warning with %s", stderr, status)
			}
		})
	}
}

func TestResolveVibeSpaceAccountFallback(t *testing.T) {
	t.Chdir(t.TempDir())
	apiURL, calls := spaceTestServer(t, http.StatusOK, spacePage(vibeSpace{ID: "active-space", Status: "ACTIVE"}), func(r *http.Request) {
		requireAccountLookupQuery(t, r.URL.Query())
	})
	ctx := spaceTestContext(apiURL, "", "")
	var result *cmdctx.FlagResolveResult
	_, err := captureSpaceStderr(t, func() error {
		var resolveErr error
		result, resolveErr = resolveVibeSpace(ctx, "auto")
		return resolveErr
	})
	if err != nil {
		t.Fatalf("resolveVibeSpace: %v", err)
	}
	if result.Value != "active-space" {
		t.Errorf("space = %q, want active-space", result.Value)
	}
	if calls.Load() != 1 {
		t.Errorf("HTTP calls = %d, want 1", calls.Load())
	}
}

func TestResolveVibeSpaceAccountEmpty(t *testing.T) {
	t.Chdir(t.TempDir())
	apiURL, _ := spaceTestServer(t, http.StatusOK, spacePage(), nil)
	ctx := spaceTestContext(apiURL, "", "")
	_, err := resolveVibeSpace(ctx, "auto")
	if err == nil || !strings.Contains(err.Error(), "no Vibe space in this account") {
		t.Fatalf("error = %v, want empty-account message", err)
	}
}

func TestResolveVibeSpaceOrgOnlyUsesAccountFallback(t *testing.T) {
	t.Chdir(t.TempDir())
	apiURL, _ := spaceTestServer(t, http.StatusOK, spacePage(vibeSpace{ID: "active-space", Status: "ACTIVE"}), func(r *http.Request) {
		requireAccountLookupQuery(t, r.URL.Query())
	})
	ctx := spaceTestContext(apiURL, "org", "")
	var result *cmdctx.FlagResolveResult
	_, err := captureSpaceStderr(t, func() error {
		var resolveErr error
		result, resolveErr = resolveVibeSpace(ctx, "auto")
		return resolveErr
	})
	if err != nil {
		t.Fatalf("resolveVibeSpace: %v", err)
	}
	if result.Value != "active-space" {
		t.Errorf("space = %q, want active-space", result.Value)
	}
}

func TestResolveVibeSpaceStderr(t *testing.T) {
	linkedTestRepo(t, "space_id: linked-space\napp_id: linked-app\n")
	ctx := spaceTestContext("http://unused.invalid", "org", "project")
	var result *cmdctx.FlagResolveResult
	stderr, err := captureSpaceStderr(t, func() error {
		var resolveErr error
		result, resolveErr = resolveVibeSpace(ctx, "auto")
		return resolveErr
	})
	if err != nil {
		t.Fatalf("auto resolve: %v", err)
	}
	if result.Value != "linked-space" || strings.Count(stderr, "using space `linked-space`") != 1 {
		t.Errorf("space = %q, stderr = %q; want one resolution line", result.Value, stderr)
	}
	stderr, err = captureSpaceStderr(t, func() error {
		_, resolveErr := resolveVibeSpace(ctx, "explicit-space")
		return resolveErr
	})
	if err != nil {
		t.Fatalf("explicit resolve: %v", err)
	}
	if stderr != "" {
		t.Errorf("explicit stderr = %q, want empty", stderr)
	}
}

func TestResolveVibeSpaceLookupErrors(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
		t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
			t.Chdir(t.TempDir())
			body := map[string]any{
				"status": status, "code": "lookup_failed", "message": "credential rejected", "requestId": "request-test", "type": "ERROR",
			}
			apiURL, _ := spaceTestServer(t, status, body, nil)
			ctx := spaceTestContext(apiURL, "org", "project")
			_, err := resolveVibeSpace(ctx, "auto")
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), "lookup_failed: credential rejected (request-test)") {
				t.Errorf("error = %q, want decoded API error", err)
			}
			if strings.Contains(strings.ToLower(err.Error()), "not found") {
				t.Errorf("error = %q, must not be mapped to not found", err)
			}
		})
	}
}

func TestLoadVibeappLinkCompatibility(t *testing.T) {
	linkedTestRepo(t, "app_id: old-app\n")
	apiURL, calls := spaceTestServer(t, http.StatusOK, spacePage(vibeSpace{ID: "looked-up-space", Status: "ACTIVE"}), nil)
	ctx := spaceTestContext(apiURL, "org", "project")
	root, err := gitProjectRoot()
	if err != nil {
		t.Fatalf("gitProjectRoot: %v", err)
	}
	link, err := loadVibeappLink(root)
	if err != nil {
		t.Fatalf("loadVibeappLink: %v", err)
	}
	if link.AppID != "old-app" || link.SpaceID != "" || link.SourceID != "" {
		t.Errorf("link = %+v, want app-only old format", link)
	}
	var result *cmdctx.FlagResolveResult
	_, err = captureSpaceStderr(t, func() error {
		var resolveErr error
		result, resolveErr = resolveVibeSpace(ctx, "auto")
		return resolveErr
	})
	if err != nil {
		t.Fatalf("resolveVibeSpace: %v", err)
	}
	if result.Value != "looked-up-space" {
		t.Errorf("space = %q, want looked-up-space", result.Value)
	}
	if calls.Load() != 1 {
		t.Errorf("HTTP calls = %d, want 1", calls.Load())
	}
}

func TestLoadVibeappLinkMalformed(t *testing.T) {
	root := t.TempDir()
	path := writeTestLink(t, root, "space_id: [\n")
	_, err := loadVibeappLink(root)
	if err == nil {
		t.Fatal("expected malformed YAML error")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error = %q, want file path %q", err, path)
	}
}
