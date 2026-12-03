// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

func TestBuildArchiveUsesExactRootAndCanonicalPaths(t *testing.T) {
	repo := t.TempDir()
	root := filepath.Join(repo, "selected", "tree")
	writeUploadFile(t, filepath.Join(root, "agents", "chosen", "agent.yaml"), "identifier: chosen\n")
	writeUploadFile(t, filepath.Join(root, "datasets", "cases.jsonl"), `{"input":"selected"}`+"\n")
	writeUploadFile(t, filepath.Join(repo, ".harness", "evals", "agents", "stale", "agent.yaml"), "identifier: stale\n")

	first, err := BuildArchive(root, DefaultLimits())
	if err != nil {
		t.Fatalf("BuildArchive() error = %v", err)
	}
	second, err := BuildArchive(root, DefaultLimits())
	if err != nil {
		t.Fatalf("second BuildArchive() error = %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("BuildArchive() produced different bytes for the same tree")
	}

	archive, err := zip.NewReader(bytes.NewReader(first), int64(len(first)))
	if err != nil {
		t.Fatalf("reading archive: %v", err)
	}
	if len(archive.File) != 2 {
		t.Fatalf("archive contains %d files, want exactly the selected root's 2 files", len(archive.File))
	}
	want := map[string]string{
		".harness/evals/agents/chosen/agent.yaml": "identifier: chosen\n",
		".harness/evals/datasets/cases.jsonl":     `{"input":"selected"}` + "\n",
	}
	for _, member := range archive.File {
		data, err := member.Open()
		if err != nil {
			t.Fatalf("opening %q: %v", member.Name, err)
		}
		got, err := io.ReadAll(data)
		_ = data.Close()
		if err != nil {
			t.Fatalf("reading %q: %v", member.Name, err)
		}
		if string(got) != want[member.Name] {
			t.Errorf("archive member %q content = %q, want %q", member.Name, got, want[member.Name])
		}
		delete(want, member.Name)
	}
	if len(want) != 0 {
		t.Fatalf("archive is missing canonical paths: %v", want)
	}
}

func TestBuildArchiveUsesAgentEvaluationConfigurationTree(t *testing.T) {
	root := t.TempDir()
	writeGeneratedAgentConfigurationTree(t, root)
	payload, err := BuildArchive(root, DefaultLimits())
	if err != nil {
		t.Fatalf("BuildArchive() rejected the stager's AgentEvaluationConfiguration tree: %v", err)
	}
	archive, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		".harness/evals/agents/support-agent/agent.yaml": false,
		".harness/evals/datasets/answers.jsonl":          false,
		".harness/evals/metric-sets/quality.yaml":        false,
	}
	for _, member := range archive.File {
		if _, ok := want[member.Name]; ok {
			want[member.Name] = true
		}
	}
	for name, found := range want {
		if !found {
			t.Errorf("archive is missing generated member %s", name)
		}
	}
}

func TestBuildArchiveDefaultsEachLimitWithoutDroppingOverrides(t *testing.T) {
	root := t.TempDir()
	writeUploadFile(t, filepath.Join(root, "agents", "chosen", "agent.yaml"), "identifier: chosen\n")
	writeUploadFile(t, filepath.Join(root, "datasets", "cases.jsonl"), `{"input":"selected"}`+"\n")
	for _, tc := range []struct {
		name   string
		limits Limits
		want   string
	}{
		{"zero defaults", Limits{}, ""},
		{"negative defaults", Limits{Members: -1, MemberBytes: -1, Compressed: -1}, ""},
		{"member count only", Limits{Members: 2}, ""},
		{"member bytes only", Limits{MemberBytes: 1024}, ""},
		{"compressed bytes only", Limits{Compressed: 1024}, ""},
		{"negative byte defaults with member override", Limits{Members: 2, MemberBytes: -1, Compressed: -1}, ""},
		{"member count override enforced", Limits{Members: 1}, "file count limit"},
		{"member bytes override enforced", Limits{MemberBytes: 8}, "per-file limit"},
		{"compressed override enforced", Limits{Compressed: 1}, "compressed archive exceeds"},
		{"member bytes survives negative fields", Limits{Members: -1, MemberBytes: 8, Compressed: -1}, "per-file limit"},
		{"compressed survives negative fields", Limits{Members: -1, MemberBytes: -1, Compressed: 1}, "compressed archive exceeds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := BuildArchive(root, tc.limits)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("BuildArchive() error = %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatalf("BuildArchive() error = %v", err)
			}
			archive, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
			if err != nil || len(archive.File) != 2 {
				t.Fatalf("BuildArchive() did not retain both non-empty files: %v", err)
			}
		})
	}
}

func TestUploadValidatorUsesCollectedSnapshotAndPinnedArgs(t *testing.T) {
	root := t.TempDir()
	agentPath := filepath.Join(root, "agents", "captured", "agent.yaml")
	const captured = "identifier: captured\n"
	writeUploadFile(t, agentPath, captured)

	layout := RunnerLayout{Python: filepath.Join(t.TempDir(), "bin", "python")}
	runnerHome := filepath.Join(t.TempDir(), "pinned-runner")
	verifyCalled, validatorCalled := false, false
	verify := func(home string, run CommandFunc) (RunnerLayout, error) {
		verifyCalled = true
		if home != runnerHome || run == nil {
			t.Fatalf("VerifyRunner arguments = (%q, nil=%t), want pinned home and command", home, run == nil)
		}
		writeUploadFile(t, agentPath, "schema_version: invalid-after-collection\n")
		return layout, nil
	}
	run := func(name string, args []string, env []string, dir string) (CommandResult, error) {
		validatorCalled = true
		validatorArgs := ValidatorArgs(layout.Python, filepath.Join(dir, "repo", ".harness", "evals"))
		if name != validatorArgs[0] || !reflect.DeepEqual(args, validatorArgs[1:]) || len(env) != 0 {
			t.Fatalf("validator invocation = (%q, %v, %v), want pinned ValidatorArgs", name, args, env)
		}
		staged, err := os.ReadFile(filepath.Join(dir, "repo", ".harness", "evals", "agents", "captured", "agent.yaml"))
		if err != nil || string(staged) != captured {
			t.Fatalf("validator snapshot = %q, error %v; want the collected bytes", staged, err)
		}
		return CommandResult{}, nil
	}
	payload, err := buildValidatedUploadArchive(context.Background(), root, DefaultLimits(), runnerHome, verify, run)
	if err != nil {
		t.Fatalf("buildValidatedUploadArchive() error = %v", err)
	}
	if !verifyCalled || !validatorCalled {
		t.Fatalf("verification and validation calls = (%t, %t), want both", verifyCalled, validatorCalled)
	}
	archive, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatalf("reading archive: %v", err)
	}
	member, err := archive.File[0].Open()
	if err != nil {
		t.Fatalf("opening captured archive member: %v", err)
	}
	archived, err := io.ReadAll(member)
	_ = member.Close()
	if err != nil || string(archived) != captured {
		t.Fatalf("archived snapshot = %q, error %v; want the validated bytes", archived, err)
	}
}

func TestBuildArchiveRejectsSymlinkedAgentInputs(t *testing.T) {
	for _, rel := range []string{"agents", "agents/linked", "agents/linked/agent.yaml"} {
		t.Run(strings.ReplaceAll(rel, "/", "-"), func(t *testing.T) {
			root := t.TempDir()
			external := t.TempDir()
			if rel == "agents" {
				writeUploadFile(t, filepath.Join(external, "regular", "agent.yaml"), "identifier: regular\n")
			} else {
				writeUploadFile(t, filepath.Join(root, "agents", "regular", "agent.yaml"), "identifier: regular\n")
			}
			var target string
			switch rel {
			case "agents":
				target = external
			case "agents/linked":
				target = filepath.Join(external, "agent-dir")
				writeUploadFile(t, filepath.Join(target, "agent.yaml"), "identifier: linked\n")
			case "agents/linked/agent.yaml":
				target = filepath.Join(external, "agent.yaml")
				writeUploadFile(t, target, "identifier: linked\n")
			}
			link := filepath.Join(root, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("symlinks are not available: %v", err)
			}

			payload, err := BuildArchive(root, DefaultLimits())
			if err == nil || payload != nil {
				t.Fatalf("BuildArchive() = (%d bytes, %v), want rejection instead of a partial archive", len(payload), err)
			}
		})
	}
}

func TestBuildArchiveSkipsSymlinks(t *testing.T) {
	root := t.TempDir()
	writeUploadFile(t, filepath.Join(root, "agents", "safe", "agent.yaml"), "identifier: safe\n")
	external := filepath.Join(t.TempDir(), "outside.yaml")
	writeUploadFile(t, external, "identifier: outside\n")
	if err := os.Symlink(external, filepath.Join(root, "agents", "safe", "linked.yaml")); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}

	payload, err := BuildArchive(root, DefaultLimits())
	if err != nil {
		t.Fatalf("BuildArchive() error = %v", err)
	}
	archive, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatalf("reading archive: %v", err)
	}
	if len(archive.File) != 1 || archive.File[0].Name != ".harness/evals/agents/safe/agent.yaml" {
		t.Fatalf("archive members = %v, want only the regular agent file", archiveMemberNames(archive.File))
	}
	rootLink := filepath.Join(t.TempDir(), "tree-link")
	if err := os.Symlink(root, rootLink); err != nil {
		t.Fatalf("creating root symlink: %v", err)
	}
	if _, err := BuildArchive(rootLink, DefaultLimits()); err == nil {
		t.Fatal("BuildArchive() accepted a symlink as the supplied root")
	}
}

func TestUploadArchiveUsesMultipartScopeContextAndSafeLinks(t *testing.T) {
	const (
		accountID = "acct"
		orgID     = "org"
		projectID = "project"
		apiToken  = "pat.acct.test.secret"
		agentID   = "11111111-1111-4111-8111-111111111111"
		evalID    = "22222222-2222-4222-8222-222222222222"
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/gateway/ai-evals/api/v1/orgs/org/projects/project/evals/import-archive" {
			t.Errorf("request target = %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Harness-Account") != accountID || r.Header.Get("x-api-key") != apiToken {
			t.Errorf("scoped authentication headers are missing")
		}
		reader, err := r.MultipartReader()
		if err != nil {
			t.Errorf("request is not multipart: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		part, err := reader.NextPart()
		if err != nil {
			t.Errorf("reading multipart part: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if part.FormName() != "archive" || part.FileName() != "evals.zip" || part.Header.Get("Content-Type") != "application/zip" {
			t.Errorf("multipart file part = name %q, filename %q, content type %q", part.FormName(), part.FileName(), part.Header.Get("Content-Type"))
		}
		if body, err := io.ReadAll(part); err != nil || string(body) != "zip-bytes" {
			t.Errorf("multipart archive body = %q, error %v", body, err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"agents": []any{map[string]string{
				"identifier": "agent-one",
				"id":         agentID,
				"ui_path":    "/account/acct/all/ai-evals/orgs/org/projects/project/targets/" + agentID,
			}},
			"evals": []any{map[string]string{
				"identifier": "eval-one",
				"id":         evalID,
				"ui_path":    "/account/acct/all/ai-evals/orgs/org/projects/project/evals/" + evalID,
			}},
		})
	}))
	defer server.Close()

	type contextKey struct{}
	ctx := context.WithValue(context.Background(), contextKey{}, "upload-context")
	resolved := &auth.ResolvedAuth{
		APIUrl:    server.URL,
		AccountID: accountID,
		OrgID:     orgID,
		ProjectID: projectID,
		PATToken:  apiToken,
	}
	var sawContext bool
	text, err := UploadArchiveContext(ctx, resolved, []byte("zip-bytes"), "", func(req *http.Request) (*http.Response, error) {
		sawContext = req.Context().Value(contextKey{}) == "upload-context"
		return http.DefaultClient.Do(req)
	})
	if err != nil {
		t.Fatalf("UploadArchiveContext() error = %v", err)
	}
	if !sawContext {
		t.Fatal("upload request did not carry the caller's context")
	}
	for _, expected := range []string{
		"Agent agent-one " + server.URL + "/ng/account/acct/all/ai-evals/orgs/org/projects/project/ai-evals/agents/" + agentID + "/overview",
		"Eval eval-one " + server.URL + "/ng/account/acct/all/ai-evals/orgs/org/projects/project/ai-evals/evals/" + evalID + "/overview",
	} {
		if !strings.Contains(text, expected) {
			t.Errorf("upload output %q does not contain scoped link %q", text, expected)
		}
	}
}

func TestArchiveHTTPClientAllowsSlowUploadAndBoundsResponseHeaders(t *testing.T) {
	const headerTimeout = 50 * time.Millisecond
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Errorf("reading slow request body: %v", err)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	client := newArchiveHTTPClient(headerTimeout)
	defer client.CloseIdleConnections()
	transport, ok := client.Transport.(*http.Transport)
	if !ok || client.Timeout != 0 || transport.ResponseHeaderTimeout != headerTimeout ||
		transport.DialContext == nil || transport.TLSHandshakeTimeout <= 0 {
		t.Fatalf("archive HTTP client lost bounded transport phases: timeout=%v transport=%#v", client.Timeout, client.Transport)
	}

	const bodyBytes = 8
	request, err := http.NewRequest(http.MethodPost, server.URL, &slowRequestBody{remaining: bodyBytes, delay: 15 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	request.ContentLength = bodyBytes
	started := time.Now()
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("slow upload exceeded the response-header budget: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("slow upload response status = %d, want %d", response.StatusCode, http.StatusCreated)
	}
	if elapsed := time.Since(started); elapsed <= headerTimeout {
		t.Fatalf("slow upload took %s, want longer than the %s header timeout", elapsed, headerTimeout)
	}
}

func TestArchiveHTTPClientBoundsHeaderWaitAndHonorsRequestCancellation(t *testing.T) {
	const headerTimeout = 50 * time.Millisecond
	t.Run("response header timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(200 * time.Millisecond)
			w.WriteHeader(http.StatusCreated)
		}))
		defer server.Close()
		client := newArchiveHTTPClient(headerTimeout)
		defer client.CloseIdleConnections()
		request, err := http.NewRequest(http.MethodPost, server.URL, strings.NewReader("zip"))
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		response, err := client.Do(request)
		if response != nil {
			_ = response.Body.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "timeout awaiting response headers") {
			t.Fatalf("client.Do() error = %v, want bounded response-header timeout", err)
		}
		if elapsed := time.Since(started); elapsed >= time.Second {
			t.Fatalf("response-header timeout took %s, want under one second", elapsed)
		}
	})

	t.Run("caller cancellation", func(t *testing.T) {
		started := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
			}
		}))
		defer server.Close()
		client := newArchiveHTTPClient(time.Second)
		defer client.CloseIdleConnections()
		ctx, cancel := context.WithCancel(context.Background())
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, strings.NewReader("zip"))
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			response, err := client.Do(request)
			if response != nil {
				_ = response.Body.Close()
			}
			done <- err
		}()
		<-started
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("client.Do() error = %v, want request-context cancellation", err)
			}
		case <-time.After(time.Second):
			t.Fatal("request did not stop after context cancellation")
		}
	})
}

type slowRequestBody struct {
	remaining int
	delay     time.Duration
}

func (body *slowRequestBody) Read(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	if body.remaining == 0 {
		return 0, io.EOF
	}
	time.Sleep(body.delay)
	data[0] = 'x'
	body.remaining--
	return 1, nil
}

func (*slowRequestBody) Close() error { return nil }

func TestFormatArchiveImportCanonicalLinksAcrossServerVersions(t *testing.T) {
	const (
		agentID = "11111111-1111-4111-8111-111111111111"
		evalID  = "22222222-2222-4222-8222-222222222222"
		scope   = "/account/acct/all/ai-evals/orgs/org/projects/project"
	)
	want := "Agent agent-one https://ui.example.test/ng" + scope + "/ai-evals/agents/" + agentID + "/overview\n" +
		"Eval eval-one https://ui.example.test/ng" + scope + "/ai-evals/evals/" + evalID + "/overview\n"
	for _, version := range []string{"legacy", "canonical"} {
		for _, origin := range []string{"ui", "api-fallback"} {
			t.Run(version+"/"+origin, func(t *testing.T) {
				a := &auth.ResolvedAuth{APIUrl: "https://ui.example.test/gateway", AccountID: "acct", OrgID: "org", ProjectID: "project"}
				if origin == "ui" {
					a.UIUrl = "https://ui.example.test/ng"
					a.APIUrl = "https://api.example.test/gateway"
				}
				agentPath, evalPath := scope+"/targets/"+agentID, scope+"/evals/"+evalID
				if version == "canonical" {
					agentPath = "/ng" + scope + "/ai-evals/agents/" + agentID + "/overview"
					evalPath = "/ng" + scope + "/ai-evals/evals/" + evalID + "/overview"
				}
				body, err := json.Marshal(archiveImportResponse{
					Agents: []archiveImportedResource{{Identifier: "agent-one", ID: agentID, UIPath: agentPath}},
					Evals:  []archiveImportedResource{{Identifier: "eval-one", ID: evalID, UIPath: evalPath}},
				})
				if err != nil {
					t.Fatal(err)
				}
				got, err := formatArchiveImport(a, body)
				if err != nil || got != want {
					t.Fatalf("formatArchiveImport() = %q, %v; want %q", got, err, want)
				}
			})
		}
	}
}

func TestFormatArchiveImportRejectsInvalidPathsAcrossServerVersions(t *testing.T) {
	const (
		resourceID = "11111111-1111-4111-8111-111111111111"
		scope      = "/account/acct/all/ai-evals/orgs/org/projects/project"
	)
	a := &auth.ResolvedAuth{UIUrl: "https://ui.example.test/ng", AccountID: "acct", OrgID: "org", ProjectID: "project"}
	for _, version := range []string{"legacy", "canonical"} {
		for _, kind := range []string{"agents", "evals"} {
			path := scope + "/evals/" + resourceID
			if kind == "agents" {
				path = scope + "/targets/" + resourceID
			}
			if version == "canonical" {
				path = "/ng" + scope + "/ai-evals/" + kind + "/" + resourceID + "/overview"
			}
			invalid := map[string]string{
				"account":  strings.Replace(path, "/account/acct/", "/account/foreign/", 1),
				"org":      strings.Replace(path, "/orgs/org/", "/orgs/foreign/", 1),
				"project":  strings.Replace(path, "/projects/project/", "/projects/foreign/", 1),
				"resource": strings.Replace(path, resourceID, "22222222-2222-4222-8222-222222222222", 1),
				"absolute": "https://other.example.test" + path,
				"network":  "//other.example.test" + path,
				"query":    path + "?redirect=elsewhere",
				"fragment": path + "#fragment",
				"slash":    strings.Replace(path, "/account/acct/", "/account/acct%2Fforeign/", 1),
				"traverse": strings.Replace(path, "/projects/project/", "/projects/project/../project/", 1),
			}
			for name, badPath := range invalid {
				t.Run(version+"/"+kind+"/"+name, func(t *testing.T) {
					_, err := scopedImportLink(&url.URL{Scheme: "https", Host: "ui.example.test"}, a, kind,
						archiveImportedResource{Identifier: "resource", ID: resourceID, UIPath: badPath})
					if err == nil {
						t.Fatal("scopedImportLink() accepted an invalid response path")
					}
				})
			}
		}
	}
}

func TestUploadArchiveRejectsOutOfScopeResponsePath(t *testing.T) {
	const (
		accountID = "acct"
		orgID     = "org"
		projectID = "project"
		resource  = "11111111-1111-4111-8111-111111111111"
	)
	response := `{"agents":[{"identifier":"agent-one","id":"` + resource + `","ui_path":"/account/other/all/ai-evals/orgs/org/projects/project/targets/` + resource + `"}],"evals":[{"identifier":"eval-one","id":"22222222-2222-4222-8222-222222222222","ui_path":"/account/acct/all/ai-evals/orgs/org/projects/project/evals/22222222-2222-4222-8222-222222222222"}]}`
	resolved := &auth.ResolvedAuth{APIUrl: "https://example.test", AccountID: accountID, OrgID: orgID, ProjectID: projectID}
	_, err := UploadArchiveWithBasePath(resolved, []byte("zip"), "", func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusCreated,
			Body:       io.NopCloser(strings.NewReader(response)),
			Header:     make(http.Header),
		}, nil
	})
	if err == nil || !strings.Contains(err.Error(), "outside the active scope") {
		t.Fatalf("UploadArchiveWithBasePath() error = %v, want out-of-scope rejection", err)
	}
}

func TestUploadArchiveDoesNotFollowRedirectsOrEchoResponseSecrets(t *testing.T) {
	const token = "pat.acct.test.secret"
	var redirectedRequests int
	destination := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirectedRequests++
	}))
	defer destination.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusFound)
	}))
	defer redirector.Close()
	resolved := &auth.ResolvedAuth{
		APIUrl:    redirector.URL,
		AccountID: "acct",
		OrgID:     "org",
		ProjectID: "project",
		PATToken:  token,
	}
	_, err := UploadArchiveContext(context.Background(), resolved, []byte("zip"), "", nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("UploadArchiveContext() error = %v, want HTTP 302", err)
	}
	if redirectedRequests != 0 {
		t.Fatalf("redirect target received %d requests", redirectedRequests)
	}

	resolved.APIUrl = "https://example.test"
	secretBody := `{"message":"` + token + `"}`
	_, err = UploadArchiveWithBasePath(resolved, []byte("zip"), "", func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Body:       io.NopCloser(strings.NewReader(secretBody)),
			Header:     make(http.Header),
		}, nil
	})
	if err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("non-2xx response error leaked response content or token: %v", err)
	}
}

func TestCollectUploadFilesStaysPinnedAfterRootPathReplacement(t *testing.T) {
	root := filepath.Join(t.TempDir(), "selected")
	const captured = "identifier: original\n"
	writeUploadFile(t, filepath.Join(root, "agents", "pinned", "agent.yaml"), captured)

	pinnedRoot, err := os.OpenRoot(root)
	if err != nil {
		t.Fatalf("opening fixture root: %v", err)
	}
	defer pinnedRoot.Close()
	movedRoot := root + "-original"
	if err := os.Rename(root, movedRoot); err != nil {
		t.Skipf("cannot rename an open directory on this platform: %v", err)
	}
	writeUploadFile(t, filepath.Join(root, "agents", "pinned", "agent.yaml"), "identifier: replacement\n")

	files, err := collectUploadFilesFromRoot(pinnedRoot, DefaultLimits())
	if err != nil {
		t.Fatalf("collectUploadFilesFromRoot() error = %v", err)
	}
	if len(files) != 1 || files[0].archivePath != ".harness/evals/agents/pinned/agent.yaml" || string(files[0].data) != captured {
		t.Fatalf("collected files = %#v, want the original pinned-root snapshot", files)
	}
}

func TestBuildArchiveCompressionStaysWithinAPIRatio(t *testing.T) {
	root := t.TempDir()
	writeUploadFile(t, filepath.Join(root, "agents", "tiny", "agent.yaml"), "identifier: tiny\n")
	writeUploadFile(t, filepath.Join(root, "agents", "ratio", "agent.yaml"), "identifier: ratio\n#"+strings.Repeat("x", 128*1024)+"\n")
	var dataset strings.Builder
	for index := 0; index < 2000; index++ {
		fmt.Fprintf(&dataset, "{\"value\":%d}\n", index)
	}
	writeUploadFile(t, filepath.Join(root, "datasets", "values.jsonl"), dataset.String())

	payload, err := BuildArchive(root, DefaultLimits())
	if err != nil {
		t.Fatalf("BuildArchive() error = %v", err)
	}
	archive, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatalf("reading archive: %v", err)
	}
	methods := make(map[string]uint16, len(archive.File))
	var expanded uint64
	for _, member := range archive.File {
		methods[member.Name] = member.Method
		expanded += member.UncompressedSize64
	}
	if methods[".harness/evals/agents/tiny/agent.yaml"] != zip.Store {
		t.Errorf("small member compression method = %d, want Store when compression is not beneficial", methods[".harness/evals/agents/tiny/agent.yaml"])
	}
	if methods[".harness/evals/agents/ratio/agent.yaml"] != zip.Deflate {
		t.Errorf("high-ratio member method = %d, want Deflate because the aggregate archive is within the API ratio cap", methods[".harness/evals/agents/ratio/agent.yaml"])
	}
	if methods[".harness/evals/datasets/values.jsonl"] != zip.Deflate {
		t.Errorf("compressible member method = %d, want Deflate", methods[".harness/evals/datasets/values.jsonl"])
	}
	if expanded > uint64(len(payload))*MaxCompressionRatio {
		t.Fatalf("archive expands to %d bytes from %d compressed bytes, exceeding ratio %d", expanded, len(payload), MaxCompressionRatio)
	}
}

func TestBuildArchiveFallsBackOnlySmallestMembersWhenAggregateRatioExceedsLimit(t *testing.T) {
	root := t.TempDir()
	writeUploadFile(t, filepath.Join(root, "agents", "large", "agent.yaml"), "identifier: large\n#"+strings.Repeat("x", 128*1024)+"\n")
	writeUploadFile(t, filepath.Join(root, "agents", "small", "agent.yaml"), "identifier: small\n#"+strings.Repeat("y", 8*1024)+"\n")

	payload, err := BuildArchive(root, DefaultLimits())
	if err != nil {
		t.Fatalf("BuildArchive() error = %v", err)
	}
	archive, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatalf("reading archive: %v", err)
	}
	methods := make(map[string]uint16, len(archive.File))
	var expanded uint64
	for _, member := range archive.File {
		methods[member.Name] = member.Method
		expanded += member.UncompressedSize64
	}
	if methods[".harness/evals/agents/small/agent.yaml"] != zip.Store {
		t.Errorf("small member method = %d, want Store to bring the aggregate ratio under the API cap", methods[".harness/evals/agents/small/agent.yaml"])
	}
	if methods[".harness/evals/agents/large/agent.yaml"] != zip.Deflate {
		t.Errorf("large member method = %d, want Deflate to preserve useful compression", methods[".harness/evals/agents/large/agent.yaml"])
	}
	if expanded > uint64(len(payload))*MaxCompressionRatio {
		t.Fatalf("archive expands to %d bytes from %d compressed bytes, exceeding ratio %d", expanded, len(payload), MaxCompressionRatio)
	}
}

func TestBuildArchiveFitsBothLimitsForMaxSizeCompressibleMember(t *testing.T) {
	const name = ".harness/evals/datasets/repeated.jsonl"
	row := []byte("{\"text\":\"" + strings.Repeat("x", 1012) + "\"}\n")
	if MaxMemberBytes%len(row) != 0 {
		t.Fatal("fixture must divide the maximum member size evenly")
	}
	data := bytes.Repeat(row, MaxMemberBytes/len(row))
	payload, err := buildArchiveFromSnapshot([]uploadFile{{archivePath: name, data: data}}, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if len(payload) > MaxCompressedBytes || len(data) > len(payload)*MaxCompressionRatio {
		t.Fatalf("ZIP with %d expanded and %d compressed bytes does not meet both limits", len(data), len(payload))
	}
	archive, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	original, err := fs.ReadFile(archive, name)
	if err != nil || !bytes.Equal(original, data) {
		t.Fatalf("unpacking the ZIP did not recover the original member: %v", err)
	}
}

func TestFormatArchiveImportAllowsPasswordResetIdentifier(t *testing.T) {
	const (
		agentID = "11111111-1111-4111-8111-111111111111"
		evalID  = "22222222-2222-4222-8222-222222222222"
	)
	a := &auth.ResolvedAuth{APIUrl: "https://example.test", AccountID: "acct", OrgID: "org", ProjectID: "project"}
	body, err := json.Marshal(archiveImportResponse{
		Agents: []archiveImportedResource{{
			Identifier: "password-reset",
			ID:         agentID,
			UIPath:     "/account/acct/all/ai-evals/orgs/org/projects/project/targets/" + agentID,
		}},
		Evals: []archiveImportedResource{{
			Identifier: "eval-one",
			ID:         evalID,
			UIPath:     "/account/acct/all/ai-evals/orgs/org/projects/project/evals/" + evalID,
		}},
	})
	if err != nil {
		t.Fatalf("marshaling response: %v", err)
	}
	text, err := formatArchiveImport(a, body)
	if err != nil {
		t.Fatalf("formatArchiveImport() error = %v", err)
	}
	if !strings.Contains(text, "Agent password-reset ") {
		t.Fatalf("formatted response = %q, missing password-reset identifier", text)
	}
}

func TestFormatArchiveImportRejectsSecretShapedIdentifier(t *testing.T) {
	const (
		agentID = "11111111-1111-4111-8111-111111111111"
		evalID  = "22222222-2222-4222-8222-222222222222"
	)
	secretShapedIdentifier := "sk-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	a := &auth.ResolvedAuth{APIUrl: "https://example.test", AccountID: "acct", OrgID: "org", ProjectID: "project"}
	body, err := json.Marshal(archiveImportResponse{
		Agents: []archiveImportedResource{{
			Identifier: secretShapedIdentifier,
			ID:         agentID,
			UIPath:     "/account/acct/all/ai-evals/orgs/org/projects/project/targets/" + agentID,
		}},
		Evals: []archiveImportedResource{{
			Identifier: "eval-one",
			ID:         evalID,
			UIPath:     "/account/acct/all/ai-evals/orgs/org/projects/project/evals/" + evalID,
		}},
	})
	if err != nil {
		t.Fatalf("marshaling response: %v", err)
	}
	_, err = formatArchiveImport(a, body)
	if err == nil || !strings.Contains(err.Error(), "invalid resource identity") {
		t.Fatalf("formatArchiveImport() error = %v, want secret-shaped identifier rejection", err)
	}
}

func TestBuildValidatedUploadArchivePropagatesRunnerVerifyCause(t *testing.T) {
	root := t.TempDir()
	writeUploadFile(t, filepath.Join(root, "agents", "verify", "agent.yaml"), "identifier: verify\n")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	cause := errors.New("verification canceled by caller")

	_, err := buildValidatedUploadArchive(ctx, root, DefaultLimits(), "runner-home", func(string, CommandFunc) (RunnerLayout, error) {
		cancel(cause)
		return RunnerLayout{}, errors.New("pinned runner is unavailable")
	}, nil)
	if !errors.Is(err, cause) {
		t.Fatalf("buildValidatedUploadArchive() error = %v, want context cause", err)
	}
}

func TestBuildValidatedUploadArchivePreservesRunnerVerifyError(t *testing.T) {
	root := t.TempDir()
	writeUploadFile(t, filepath.Join(root, "agents", "verify", "agent.yaml"), "identifier: verify\n")
	want := errors.New("pinned runner is unavailable")

	_, err := buildValidatedUploadArchive(context.Background(), root, DefaultLimits(), "runner-home", func(string, CommandFunc) (RunnerLayout, error) {
		return RunnerLayout{}, want
	}, nil)
	if !errors.Is(err, want) {
		t.Fatalf("buildValidatedUploadArchive() error = %v, want the sanitized runner error", err)
	}
}

func TestValidateUploadSnapshotPreservesExecutionErrorsAndKeepsDiagnosticsPrivate(t *testing.T) {
	const privateValue = "do-not-echo-customer-configuration"
	files := []uploadFile{{archivePath: ".harness/evals/agents/example/agent.yaml", data: []byte("identifier: example\n")}}
	layout := RunnerLayout{Python: filepath.Join(t.TempDir(), "python")}
	policyErr := errors.New("pinned runner policy rejected command")
	for _, tc := range []struct {
		name   string
		result CommandResult
		runErr error
		want   string
	}{
		{name: "spawn or policy failure", result: CommandResult{Stderr: privateValue}, runErr: policyErr, want: "could not run"},
		{name: "schema failure", result: CommandResult{Code: 2, Stderr: "ValidationError: input_value='" + privateValue + "'"}, want: "exit code 2"},
		{name: "failure without stderr", result: CommandResult{Code: 1}, want: "exit code 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateUploadSnapshot(context.Background(), files, layout, func(string, []string, []string, string) (CommandResult, error) {
				return tc.result, tc.runErr
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validation error = %v, want %q", err, tc.want)
			}
			if tc.runErr != nil && !errors.Is(err, tc.runErr) {
				t.Fatalf("validator execution cause was discarded: %v", err)
			}
			if strings.Contains(err.Error(), privateValue) {
				t.Error("validation error exposed customer configuration")
			}
		})
	}
}

func TestBuildValidatedUploadArchivePropagatesValidatorCause(t *testing.T) {
	root := t.TempDir()
	writeUploadFile(t, filepath.Join(root, "agents", "validator", "agent.yaml"), "identifier: validator\n")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	cause := errors.New("validation canceled by caller")
	layout := RunnerLayout{Python: filepath.Join(t.TempDir(), "python")}

	_, err := buildValidatedUploadArchive(ctx, root, DefaultLimits(), "runner-home", func(string, CommandFunc) (RunnerLayout, error) {
		return layout, nil
	}, func(string, []string, []string, string) (CommandResult, error) {
		cancel(cause)
		return CommandResult{}, errors.New("validator process stopped")
	})
	if !errors.Is(err, cause) {
		t.Fatalf("buildValidatedUploadArchive() error = %v, want context cause", err)
	}
}

func TestUploadArchivePropagatesRequestContextCause(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	cause := errors.New("upload canceled by caller")
	a := &auth.ResolvedAuth{APIUrl: "https://example.test", AccountID: "acct", OrgID: "org", ProjectID: "project"}
	_, err := UploadArchiveContext(ctx, a, []byte("zip"), "", func(*http.Request) (*http.Response, error) {
		cancel(cause)
		return nil, errors.New("request interrupted")
	})
	if !errors.Is(err, cause) {
		t.Fatalf("UploadArchiveContext() error = %v, want context cause", err)
	}
}

func TestUploadArchiveClosesResponseBodyBeforeReturningContextCause(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	cause := errors.New("upload canceled by caller")
	a := &auth.ResolvedAuth{APIUrl: "https://example.test", AccountID: "acct", OrgID: "org", ProjectID: "project"}
	body := &closeTrackingBody{}
	_, err := UploadArchiveContext(ctx, a, []byte("zip"), "", func(*http.Request) (*http.Response, error) {
		cancel(cause)
		return &http.Response{StatusCode: http.StatusOK, Body: body, Header: make(http.Header)}, nil
	})
	if !errors.Is(err, cause) {
		t.Fatalf("UploadArchiveContext() error = %v, want context cause", err)
	}
	if !body.closed {
		t.Fatal("UploadArchiveContext() returned the cancellation cause without closing the response body")
	}
}

type closeTrackingBody struct {
	closed bool
}

func (*closeTrackingBody) Read([]byte) (int, error) { return 0, io.EOF }

func (body *closeTrackingBody) Close() error {
	body.closed = true
	return nil
}

func TestUploadArchivePropagatesResponseReadContextCause(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	cause := errors.New("response read canceled by caller")
	a := &auth.ResolvedAuth{APIUrl: "https://example.test", AccountID: "acct", OrgID: "org", ProjectID: "project"}
	_, err := UploadArchiveContext(ctx, a, []byte("zip"), "", func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       cancelOnReadCloser{cancel: cancel, cause: cause},
			Header:     make(http.Header),
		}, nil
	})
	if !errors.Is(err, cause) {
		t.Fatalf("UploadArchiveContext() error = %v, want body-read context cause", err)
	}
}

type cancelOnReadCloser struct {
	cancel context.CancelCauseFunc
	cause  error
}

func (body cancelOnReadCloser) Read([]byte) (int, error) {
	body.cancel(body.cause)
	return 0, errors.New("response read interrupted")
}

func (cancelOnReadCloser) Close() error { return nil }

func TestUploadWorkflowRejectsPositionalID(t *testing.T) {
	err := uploadWorkflow(&cmdctx.Ctx{Id: "unexpected-id"})
	if err == nil || !strings.Contains(err.Error(), "--root") {
		t.Fatalf("uploadWorkflow() error = %v, want guidance to use --root", err)
	}
}

func writeUploadFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func archiveMemberNames(files []*zip.File) []string {
	names := make([]string, len(files))
	for index, file := range files {
		names[index] = file.Name
	}
	return names
}
