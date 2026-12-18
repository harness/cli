// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package upload

import (
	"context"
	"encoding/json"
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

	covclient "github.com/harness/cli/v3/modules/ci/coverage/client"
	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

// withGitRemote chdirs into a disposable temp git repository whose
// origin remote is a safe placeholder, restoring the original working
// directory on cleanup. This keeps vendor.RepoBaseURL()'s git-remote
// fallback (which always runs `git remote get-url origin` in cwd, with no
// CLI override) from ever consulting this checkout's real origin remote.
func withGitRemote(t *testing.T, originURL string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	run("remote", "add", "origin", originURL)

	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
}

// setDefaultBranch points refs/remotes/origin/HEAD at branch, the
// same ref vendor.DefaultBranch() reads via `git symbolic-ref`.
func setDefaultBranch(t *testing.T, branch string) {
	t.Helper()
	cmd := exec.Command("git", "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/"+branch)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git symbolic-ref: %v\n%s", err, out)
	}
}

func baseUploadFlags() uploadFlags {
	return uploadFlags{
		accountID:   "acct",
		provider:    "github",
		owner:       "owner",
		identifier:  "repo",
		commitID:    "deadbeef",
		branch:      "feature",
		pipelineID:  "acct/org/proj/pipe",
		executionID: "exec-1",
	}
}

func TestCoverageParseIdentifierOwner(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		account        string
		owner          string
		identifier     string
		wantIdentifier string
		wantOwner      string
	}{
		{
			name:           "owner contained in identifier strips owner and everything before it",
			account:        "acct",
			owner:          "org/project",
			identifier:     "group/org/project/repo",
			wantIdentifier: "repo",
			wantOwner:      "org/project",
		},
		{
			name:           "owner empty splits by last slash and joins under account",
			account:        "acct",
			identifier:     "org/project/repo",
			wantIdentifier: "repo",
			wantOwner:      "acct/org/project",
		},
		{
			name:           "owner empty with single segment identifier",
			account:        "acct",
			identifier:     "repo",
			wantIdentifier: "repo",
			wantOwner:      "acct",
		},
		{
			name:           "owner not found in identifier falls back to split, discarding owner",
			account:        "acct",
			owner:          "other",
			identifier:     "org/project/repo",
			wantIdentifier: "repo",
			wantOwner:      "acct/org/project",
		},
		{
			name:           "owner found at the start of identifier",
			account:        "acct",
			owner:          "acct",
			identifier:     "acct/repo",
			wantIdentifier: "repo",
			wantOwner:      "acct",
		},
		{
			name:           "leading slash is cleaned by path.Join",
			account:        "account",
			identifier:     "/org/project/repo",
			wantIdentifier: "repo",
			wantOwner:      "account/org/project",
		},
		{
			name:           "identifier equal to owner leaves an empty identifier",
			account:        "acct",
			owner:          "org/repo",
			identifier:     "org/repo",
			wantIdentifier: "",
			wantOwner:      "org/repo",
		},
		{
			name:           "empty account and owner with single segment identifier",
			identifier:     "repo",
			wantIdentifier: "repo",
			wantOwner:      "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gotIdentifier, gotOwner := parseIdentifierOwner(tt.account, tt.owner, tt.identifier)
			if gotIdentifier != tt.wantIdentifier || gotOwner != tt.wantOwner {
				t.Errorf("parseIdentifierOwner(%q,%q,%q) = (%q,%q), want (%q,%q)",
					tt.account, tt.owner, tt.identifier, gotIdentifier, gotOwner, tt.wantIdentifier, tt.wantOwner)
			}
		})
	}
}

func TestCoverageUploadTargetScope(t *testing.T) {
	t.Parallel()

	harness := &uploadParams{
		provider:      "Harness",
		resolvedScope: covclient.Scope{AccountID: "a", OrgID: "o", ProjectID: "p"},
	}
	if got := uploadTargetScope(harness); got != "" {
		t.Errorf("Harness target scope = %q, want empty", got)
	}

	other := &uploadParams{
		provider:      "github",
		resolvedScope: covclient.Scope{AccountID: "a", OrgID: "o", ProjectID: "p"},
	}
	if got := uploadTargetScope(other); got != "a/o/p" {
		t.Errorf("non-Harness target scope = %q, want a/o/p", got)
	}
}

func TestCoverageResolveUploadParams(t *testing.T) {
	t.Run("resolves scope from the pipeline path and leaves base/commit-before empty", func(t *testing.T) {
		withGitRemote(t, "https://example.com/test-owner/test-repo.git")

		params, err := resolveUploadParams(baseUploadFlags())
		if err != nil {
			t.Fatalf("resolveUploadParams() error = %v", err)
		}
		wantScope := covclient.Scope{AccountID: "acct", OrgID: "org", ProjectID: "proj"}
		if params.resolvedScope != wantScope {
			t.Errorf("resolvedScope = %+v, want %+v", params.resolvedScope, wantScope)
		}
		if params.baseURL != "https://example.com" {
			t.Errorf("baseURL = %q, want https://example.com", params.baseURL)
		}
		if params.base != "" {
			t.Errorf("base = %q, want empty when no default branch is known", params.base)
		}
		if params.commitBefore != "" {
			t.Errorf("commitBefore = %q, want empty without a CI vendor", params.commitBefore)
		}
	})

	t.Run("errors when execution id is missing and not auto-detectable", func(t *testing.T) {
		withGitRemote(t, "https://example.com/test-owner/test-repo.git")

		f := baseUploadFlags()
		f.executionID = ""
		if _, err := resolveUploadParams(f); err != errCoverageExecutionIDMandatory {
			t.Fatalf("resolveUploadParams() error = %v, want errCoverageExecutionIDMandatory", err)
		}
	})

	t.Run("errors when patch is requested without a base", func(t *testing.T) {
		withGitRemote(t, "https://example.com/test-owner/test-repo.git")

		f := baseUploadFlags()
		f.patch = true
		_, err := resolveUploadParams(f)
		if err == nil || !strings.Contains(err.Error(), "--patch requires --base") {
			t.Fatalf("resolveUploadParams() error = %v, want it to mention --patch requires --base", err)
		}
	})

	t.Run("propagates a target scope outside the account", func(t *testing.T) {
		withGitRemote(t, "https://example.com/test-owner/test-repo.git")

		f := baseUploadFlags()
		f.targetScope = "other-account/org"
		if _, err := resolveUploadParams(f); err == nil {
			t.Fatal("resolveUploadParams() expected an error for a target scope outside the account")
		}
	})

	t.Run("falls back to the default branch as base when the branch diverges", func(t *testing.T) {
		withGitRemote(t, "https://example.com/test-owner/test-repo.git")
		setDefaultBranch(t, "main")

		params, err := resolveUploadParams(baseUploadFlags())
		if err != nil {
			t.Fatalf("resolveUploadParams() error = %v", err)
		}
		if params.defaultBranch != "main" {
			t.Fatalf("defaultBranch = %q, want main", params.defaultBranch)
		}
		if params.base != "main" {
			t.Errorf("base = %q, want main (fallback from default branch)", params.base)
		}
	})

	t.Run("does not override an explicit base with the default branch", func(t *testing.T) {
		withGitRemote(t, "https://example.com/test-owner/test-repo.git")
		setDefaultBranch(t, "main")

		f := baseUploadFlags()
		f.base = "release"
		params, err := resolveUploadParams(f)
		if err != nil {
			t.Fatalf("resolveUploadParams() error = %v", err)
		}
		if params.base != "release" {
			t.Errorf("base = %q, want release (explicit flag kept)", params.base)
		}
	})
}

// withGitHistory chdirs into a temp repository with no remote: main holds
// foo.go, and feature adds func B on lines 4-5. It returns both commit SHAs.
func withGitHistory(t *testing.T) (baseSHA, headSHA string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	writeFoo := func(content string) {
		if err := os.WriteFile(filepath.Join(dir, "foo.go"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	git("init", "-q", "-b", "main")
	writeFoo("package foo\n\nfunc A() {}\n")
	git("add", "foo.go")
	git("commit", "-q", "-m", "base")
	baseSHA = git("rev-parse", "HEAD")
	git("checkout", "-q", "-b", "feature")
	writeFoo("package foo\n\nfunc A() {}\n\nfunc B() {}\n")
	git("commit", "-q", "-am", "add B")
	headSHA = git("rev-parse", "HEAD")

	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	return baseSHA, headSHA
}

func TestCoverageResolveUploadGitState(t *testing.T) {
	featureLines := map[string]map[uint32]bool{"foo.go": {4: true, 5: true}}
	tests := []struct {
		name          string
		params        func(baseSHA string) uploadParams
		wantMergeBase func(baseSHA string) string
		wantLines     map[string]map[uint32]bool
		wantHasDiff   bool
		wantErrSubstr string
	}{
		{
			name:          "no base leaves the state empty",
			params:        func(string) uploadParams { return uploadParams{branch: "feature"} },
			wantMergeBase: func(string) string { return "" },
		},
		{
			name:          "base on another branch finds the merge base",
			params:        func(string) uploadParams { return uploadParams{base: "main", branch: "feature"} },
			wantMergeBase: func(baseSHA string) string { return baseSHA },
			wantLines:     featureLines,
			wantHasDiff:   true,
		},
		{
			name:          "base equal to branch skips the merge base",
			params:        func(string) uploadParams { return uploadParams{base: "main", branch: "main"} },
			wantMergeBase: func(string) string { return "" },
			wantLines:     featureLines,
			wantHasDiff:   true,
		},
		{
			name: "commit before is the merge base and the diff base",
			params: func(baseSHA string) uploadParams {
				return uploadParams{base: "missing", branch: "feature", commitBefore: baseSHA}
			},
			wantMergeBase: func(baseSHA string) string { return baseSHA },
			wantLines:     featureLines,
			wantHasDiff:   true,
		},
		{
			name:          "bad base without patch continues without a diff",
			params:        func(string) uploadParams { return uploadParams{base: "missing"} },
			wantMergeBase: func(string) string { return "" },
		},
		{
			name:          "bad base with patch fails",
			params:        func(string) uploadParams { return uploadParams{base: "missing", patch: true} },
			wantErrSubstr: "failed to compute patch diff",
		},
		{
			name:          "bad base with a branch fails on the merge base",
			params:        func(string) uploadParams { return uploadParams{base: "missing", branch: "feature"} },
			wantErrSubstr: "failed to get merge base",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			baseSHA, headSHA := withGitHistory(t)
			params := tt.params(baseSHA)
			params.commitID = headSHA

			got, err := resolveUploadGitState(&params)
			if tt.wantErrSubstr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErrSubstr) {
					t.Fatalf("resolveUploadGitState() error = %v, want it to contain %q", err, tt.wantErrSubstr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveUploadGitState() error = %v", err)
			}
			if want := tt.wantMergeBase(baseSHA); got.mergeBaseSHA != want {
				t.Errorf("mergeBaseSHA = %q, want %q", got.mergeBaseSHA, want)
			}
			if got.hasDiff != tt.wantHasDiff {
				t.Errorf("hasDiff = %v, want %v", got.hasDiff, tt.wantHasDiff)
			}
			if !reflect.DeepEqual(got.changedLines, tt.wantLines) {
				t.Errorf("changedLines = %v, want %v", got.changedLines, tt.wantLines)
			}
		})
	}
}

// origin is the repo itself, so a fetch of origin/main would succeed and leave its ref behind.
func TestCoverageResolveUploadGitState_CommitBeforeSkipsFetch(t *testing.T) {
	baseSHA, headSHA := withGitHistory(t)
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "remote", "add", "origin", dir).CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v\n%s", err, out)
	}

	params := uploadParams{base: "origin/main", branch: "feature", commitBefore: baseSHA, commitID: headSHA}
	if _, err := resolveUploadGitState(&params); err != nil {
		t.Fatalf("resolveUploadGitState() error = %v", err)
	}
	if exec.Command("git", "rev-parse", "--verify", "-q", "refs/remotes/origin/main").Run() == nil {
		t.Fatal("origin/main was fetched although commit before is set")
	}
}

func uploadTestCoverageFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "coverage.out")
	content := "mode: set\nexample.com/pkg/file.go:1.1,2.1 1 1\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCoverageUpload_FullSequence(t *testing.T) {
	withGitRemote(t, "https://example.com/test-owner/test-repo.git")
	coverFile := uploadTestCoverageFile(t)

	var mu sync.Mutex
	var calls []string
	record := func(name string) {
		mu.Lock()
		calls = append(calls, name)
		mu.Unlock()
	}

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()
	storageURL := server.URL + "/storage/upload"

	mux.HandleFunc(covclient.EnsureRepoPath("acct"), func(w http.ResponseWriter, r *http.Request) {
		record("ensure")
		var req covclient.EnsureRepoRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode ensure request: %v", err)
		}
		if req.Provider != "github" || req.RepoRef != "owner/repo" {
			t.Errorf("ensure request = %+v", req)
		}
		w.WriteHeader(http.StatusCreated)
		writeCoverageJSON(t, w, covclient.EnsureRepoResponse{Repository: &covclient.Repository{ID: 7}})
	})
	mux.HandleFunc(covclient.RepoSettingsPath("acct", 7), func(w http.ResponseWriter, _ *http.Request) {
		record("settings")
		writeCoverageJSON(t, w, covclient.RepoSettings{})
	})
	mux.HandleFunc(uploadPath("acct"), func(w http.ResponseWriter, r *http.Request) {
		record("presign")
		var req signURLRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode presign request: %v", err)
		}
		if req.Provider != "github" || req.Owner != "owner" || req.Identifier != "repo" ||
			req.CommitID != "deadbeef" || req.Branch != "feature" || req.BaseURL != "https://example.com" ||
			req.PipelineID != "acct/org/proj/pipe" || req.ExecutionID != "exec-1" ||
			req.Version != 1 || req.Format != "parquet" ||
			req.PullRequestID != 42 || !reflect.DeepEqual(req.Tags, []string{"nightly", "release"}) ||
			req.TargetScope != "acct/org/proj" {
			t.Errorf("presign request = %+v", req)
		}
		writeCoverageJSON(t, w, signURLResponse{ExternalID: "ext-1", Location: storageURL})
	})
	mux.HandleFunc("/storage/upload", func(w http.ResponseWriter, r *http.Request) {
		record("put")
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("storage PUT carried an Authorization header: %q, want none", got)
		}
		if _, err := io.ReadAll(r.Body); err != nil {
			t.Errorf("read storage PUT body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc(completePath("acct", "ext-1"), func(w http.ResponseWriter, _ *http.Request) {
		record("complete")
		w.WriteHeader(http.StatusOK)
	})

	ctx := testCtx(t, server.URL, "acct")
	f := baseUploadFlags()
	f.files = []string{coverFile}
	f.pullReqID = 42
	f.tags = []string{"nightly", "release"}

	if err := upload(ctx, f); err != nil {
		t.Fatalf("upload() error = %v", err)
	}

	want := []string{"ensure", "settings", "presign", "put", "complete"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("call sequence = %v, want %v", calls, want)
	}
}

func TestCoverageUpload_ExcludeSettingsFailureStopsBeforePresign(t *testing.T) {
	tests := []struct {
		name          string
		ensureStatus  int
		settingsOK    bool
		settingsFails bool
		wantErrSubstr string
	}{
		{
			name:          "ensure repo fails",
			ensureStatus:  http.StatusForbidden,
			wantErrSubstr: "resolve exclude settings repository",
		},
		{
			name:          "settings fetch fails",
			ensureStatus:  http.StatusCreated,
			settingsFails: true,
			wantErrSubstr: "load coverage repository exclude settings",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withGitRemote(t, "https://example.com/test-owner/test-repo.git")
			coverFile := uploadTestCoverageFile(t)

			var presignCalled bool
			mux := http.NewServeMux()
			server := httptest.NewServer(mux)
			defer server.Close()

			mux.HandleFunc(covclient.EnsureRepoPath("acct"), func(w http.ResponseWriter, _ *http.Request) {
				if tt.ensureStatus != http.StatusCreated {
					http.Error(w, "denied", tt.ensureStatus)
					return
				}
				w.WriteHeader(http.StatusCreated)
				writeCoverageJSON(t, w, covclient.EnsureRepoResponse{Repository: &covclient.Repository{ID: 7}})
			})
			mux.HandleFunc(covclient.RepoSettingsPath("acct", 7), func(w http.ResponseWriter, _ *http.Request) {
				if tt.settingsFails {
					http.Error(w, "denied", http.StatusInternalServerError)
					return
				}
				writeCoverageJSON(t, w, covclient.RepoSettings{})
			})
			mux.HandleFunc(uploadPath("acct"), func(w http.ResponseWriter, _ *http.Request) {
				presignCalled = true
				writeCoverageJSON(t, w, signURLResponse{})
			})

			ctx := testCtx(t, server.URL, "acct")
			f := baseUploadFlags()
			f.files = []string{coverFile}

			err := upload(ctx, f)
			if err == nil || !strings.Contains(err.Error(), tt.wantErrSubstr) {
				t.Fatalf("upload() error = %v, want it to contain %q", err, tt.wantErrSubstr)
			}
			if presignCalled {
				t.Error("presign was called despite the exclude-settings lookup failing")
			}
		})
	}
}

func TestCoverageUpload_PresignFailureStopsBeforeComplete(t *testing.T) {
	withGitRemote(t, "https://example.com/test-owner/test-repo.git")
	coverFile := uploadTestCoverageFile(t)

	var completeCalled bool
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	mux.HandleFunc(covclient.EnsureRepoPath("acct"), func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		writeCoverageJSON(t, w, covclient.EnsureRepoResponse{Repository: &covclient.Repository{ID: 7}})
	})
	mux.HandleFunc(covclient.RepoSettingsPath("acct", 7), func(w http.ResponseWriter, _ *http.Request) {
		writeCoverageJSON(t, w, covclient.RepoSettings{})
	})
	mux.HandleFunc(uploadPath("acct"), func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/complete") {
			completeCalled = true
		}
		http.NotFound(w, r)
	})

	ctx := testCtx(t, server.URL, "acct")
	f := baseUploadFlags()
	f.files = []string{coverFile}

	err := upload(ctx, f)
	if err == nil || !strings.Contains(err.Error(), "presign failed") {
		t.Fatalf("upload() error = %v, want it to contain \"presign failed\"", err)
	}
	if completeCalled {
		t.Error("complete was called despite the presign request failing")
	}
}

func TestCoverageUpload_StorageUploadFailureStopsBeforeComplete(t *testing.T) {
	withGitRemote(t, "https://example.com/test-owner/test-repo.git")
	coverFile := uploadTestCoverageFile(t)

	var completeCalled bool
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()
	storageURL := server.URL + "/storage/upload"

	mux.HandleFunc(covclient.EnsureRepoPath("acct"), func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		writeCoverageJSON(t, w, covclient.EnsureRepoResponse{Repository: &covclient.Repository{ID: 7}})
	})
	mux.HandleFunc(covclient.RepoSettingsPath("acct", 7), func(w http.ResponseWriter, _ *http.Request) {
		writeCoverageJSON(t, w, covclient.RepoSettings{})
	})
	mux.HandleFunc(uploadPath("acct"), func(w http.ResponseWriter, _ *http.Request) {
		writeCoverageJSON(t, w, signURLResponse{ExternalID: "ext-1", Location: storageURL})
	})
	mux.HandleFunc("/storage/upload", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "storage down", http.StatusServiceUnavailable)
	})
	mux.HandleFunc(completePath("acct", "ext-1"), func(w http.ResponseWriter, _ *http.Request) {
		completeCalled = true
		w.WriteHeader(http.StatusOK)
	})

	ctx := testCtx(t, server.URL, "acct")
	f := baseUploadFlags()
	f.files = []string{coverFile}

	err := upload(ctx, f)
	if err == nil || !strings.Contains(err.Error(), "upload failed") {
		t.Fatalf("upload() error = %v, want it to contain \"upload failed\"", err)
	}
	if completeCalled {
		t.Error("complete was called despite the storage PUT failing")
	}
}

// TestCoverageUpload_AllCallsUseTheAccountFlag checks that every call in the
// upload sequence is keyed off the resolved account (--account), not
// ctx.Auth.AccountID: the handlers are registered only under the flag
// account's path, so a stray ctx.Auth.AccountID reference 404s.
func TestCoverageUpload_AllCallsUseTheAccountFlag(t *testing.T) {
	withGitRemote(t, "https://example.com/test-owner/test-repo.git")
	coverFile := uploadTestCoverageFile(t)

	var calls []string
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()
	storageURL := server.URL + "/storage/upload"

	mux.HandleFunc(covclient.EnsureRepoPath("flag-acct"), func(w http.ResponseWriter, _ *http.Request) {
		calls = append(calls, "ensure")
		w.WriteHeader(http.StatusCreated)
		writeCoverageJSON(t, w, covclient.EnsureRepoResponse{Repository: &covclient.Repository{ID: 7}})
	})
	mux.HandleFunc(covclient.RepoSettingsPath("flag-acct", 7), func(w http.ResponseWriter, _ *http.Request) {
		calls = append(calls, "settings")
		writeCoverageJSON(t, w, covclient.RepoSettings{})
	})
	mux.HandleFunc(uploadPath("flag-acct"), func(w http.ResponseWriter, _ *http.Request) {
		calls = append(calls, "presign")
		writeCoverageJSON(t, w, signURLResponse{ExternalID: "ext-1", Location: storageURL})
	})
	mux.HandleFunc("/storage/upload", func(w http.ResponseWriter, _ *http.Request) {
		calls = append(calls, "put")
	})
	mux.HandleFunc(completePath("flag-acct", "ext-1"), func(w http.ResponseWriter, _ *http.Request) {
		calls = append(calls, "complete")
		w.WriteHeader(http.StatusOK)
	})

	ctx := testCtx(t, server.URL, "auth-acct")
	f := baseUploadFlags()
	f.accountID = "flag-acct"
	f.files = []string{coverFile}

	if err := upload(ctx, f); err != nil {
		t.Fatalf("upload() error = %v (a stray ctx.Auth.AccountID reference 404s against this server)", err)
	}

	want := []string{"ensure", "settings", "presign", "put", "complete"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("call sequence = %v, want %v", calls, want)
	}
}

// TestCoverageUpload_MissingCoverageFileNeverCallsNetwork confirms the
// coverage-file lookup failure is caught before any coverage-service call,
// mirroring HCli's TestUpload_MissingCoverageFile.
func TestCoverageUpload_MissingCoverageFileNeverCallsNetwork(t *testing.T) {
	withGitRemote(t, "https://example.com/test-owner/test-repo.git")

	var networkCalled bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		networkCalled = true
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	ctx := testCtx(t, server.URL, "acct")
	f := baseUploadFlags()
	f.files = []string{filepath.Join(t.TempDir(), "does-not-exist.out")}

	if err := upload(ctx, f); err == nil {
		t.Fatal("upload() expected an error for a missing coverage file")
	}
	if networkCalled {
		t.Error("a network call was made despite the coverage file lookup failing")
	}
}

func writeCoverageJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Fatalf("encode response: %v", err)
	}
}

func testCtx(t *testing.T, srvURL, accountID string) *cmdctx.Ctx {
	t.Helper()
	return &cmdctx.Ctx{
		Context: context.Background(),
		Auth: &auth.ResolvedAuth{
			APIUrl:    srvURL,
			AccountID: accountID,
			PATToken:  "token",
			AuthType:  auth.AuthTypePAT,
		},
	}
}

func TestPutReportBytes_TransportErrorOmitsPresignedURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	location := srv.URL + "/blob?X-Signature=secret-signature"
	srv.Close() // connection refused: net/http reports a *url.Error that embeds the URL

	err := putReportBytes(context.Background(), location, []byte("data"))
	if err == nil {
		t.Fatal("putReportBytes() expected a transport error")
	}
	for _, leaked := range []string{"secret-signature", "X-Signature", srv.URL} {
		if strings.Contains(err.Error(), leaked) {
			t.Errorf("error leaks the presigned URL (%q): %v", leaked, err)
		}
	}
}
