// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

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

func writeCoverageJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Fatalf("encode response: %v", err)
	}
}

func TestCoverageEnsureRepoAndExcludeText(t *testing.T) {
	serverExcludeText := "# generated\nserver/**\nregex:.*_gen\\.go$"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("orgId") != "org" ||
			r.URL.Query().Get("projectId") != "project" ||
			r.URL.Query().Get("routingId") != "account" ||
			r.URL.Query().Get("accountId") != "account" {
			t.Errorf("query = %q", r.URL.RawQuery)
		}

		switch {
		case r.Method == http.MethodPost && r.URL.Path == EnsureRepoPath("account"):
			var req EnsureRepoRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode ensure request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if req.Provider != "github" || req.RepoRef != "owner/repo" {
				t.Errorf("ensure request = %+v", req)
			}
			w.WriteHeader(http.StatusCreated)
			writeCoverageJSON(t, w, EnsureRepoResponse{Repository: &Repository{ID: 42}})
		case r.Method == http.MethodGet && r.URL.Path == RepoSettingsPath("account", 42):
			writeCoverageJSON(t, w, RepoSettings{ExcludeText: &serverExcludeText})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	// The auth account differs on purpose: the account passed in wins.
	ctx := testCtx(t, server.URL, "auth-account")
	scope := Scope{AccountID: "account", OrgID: "org", ProjectID: "project"}
	repoID, err := EnsureRepo(ctx, "account", scope, "github", "owner", "repo")
	if err != nil {
		t.Fatalf("EnsureRepo() error = %v", err)
	}
	if repoID != 42 {
		t.Fatalf("EnsureRepo() = %d, want 42", repoID)
	}
	excludeText, err := ExcludeText(ctx, "account", scope, repoID)
	if err != nil {
		t.Fatalf("ExcludeText() error = %v", err)
	}
	if excludeText == nil || *excludeText != serverExcludeText {
		t.Fatalf("ExcludeText() = %v, want %q", excludeText, serverExcludeText)
	}
}

func TestCoverageEnsureRepoFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "denied", http.StatusForbidden)
	}))
	defer server.Close()

	ctx := testCtx(t, server.URL, "account")
	if _, err := EnsureRepo(ctx, "account", Scope{}, "github", "owner", "repo"); err == nil {
		t.Fatal("EnsureRepo() expected an error")
	}
}

func TestCoverageExcludeTextHTTPErrorAfterEnsure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == EnsureRepoPath("account"):
			writeCoverageJSON(t, w, EnsureRepoResponse{Repository: &Repository{ID: 1}})
		case r.URL.Path == RepoSettingsPath("account", 1):
			http.Error(w, "denied", http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ctx := testCtx(t, server.URL, "account")
	repoID, err := EnsureRepo(ctx, "account", Scope{}, "github", "owner", "repo")
	if err != nil {
		t.Fatalf("EnsureRepo() error = %v", err)
	}
	if _, err := ExcludeText(ctx, "account", Scope{}, repoID); err == nil {
		t.Fatal("ExcludeText() expected an error")
	} else if !strings.Contains(err.Error(), "403") {
		t.Fatalf("ExcludeText() error = %v, want it to mention HTTP 403", err)
	}
}

func TestCoverageResolveScope(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		accountID   string
		provider    string
		owner       string
		targetScope string
		pipelineID  string
		want        Scope
		wantErr     bool
	}{
		{
			name:       "harness code reads the owner path, not the pipeline",
			accountID:  "account",
			provider:   "Harness",
			owner:      "account/myOrg/myProject",
			pipelineID: "account/pipelineOrg/pipelineProject/pipe",
			want:       Scope{AccountID: "account", OrgID: "myOrg", ProjectID: "myProject"},
		},
		{
			name:      "harness code owner path is matched case-insensitively",
			accountID: "Account",
			provider:  "harness",
			owner:     "account/myOrg/myProject",
			want:      Scope{AccountID: "account", OrgID: "myOrg", ProjectID: "myProject"},
		},
		{
			name:        "harness code rejects target scope",
			accountID:   "account",
			provider:    "Harness",
			owner:       "account/myOrg/myProject",
			targetScope: "account/otherOrg/otherProject",
			pipelineID:  "account/pipelineOrg/pipelineProject/pipe",
			wantErr:     true,
		},
		{
			name:        "target scope overrides the pipeline",
			accountID:   "account",
			provider:    "github",
			owner:       "owner",
			targetScope: "/account/myOrg/myProject/",
			pipelineID:  "account/pipelineOrg/pipelineProject/pipe",
			want:        Scope{AccountID: "account", OrgID: "myOrg", ProjectID: "myProject"},
		},
		{
			name:        "org-only target scope leaves the project empty",
			accountID:   "account",
			provider:    "github",
			targetScope: "account/myOrg",
			pipelineID:  "account/pipelineOrg/pipelineProject/pipe",
			want:        Scope{AccountID: "account", OrgID: "myOrg"},
		},
		{
			name:        "account-only target scope leaves org and project empty",
			accountID:   "account",
			provider:    "github",
			targetScope: "account",
			pipelineID:  "account/pipelineOrg/pipelineProject/pipe",
			want:        Scope{AccountID: "account"},
		},
		{
			name:        "rejects target scope in another account",
			accountID:   "account",
			provider:    "github",
			targetScope: "other/org",
			pipelineID:  "account/pipelineOrg/pipelineProject/pipe",
			wantErr:     true,
		},
		{
			name:        "rejects target scope with an empty segment",
			accountID:   "account",
			provider:    "github",
			targetScope: "account//project",
			pipelineID:  "account/pipelineOrg/pipelineProject/pipe",
			wantErr:     true,
		},
		{
			name:        "rejects target scope that is too deep",
			accountID:   "account",
			provider:    "github",
			targetScope: "account/org/project/extra",
			pipelineID:  "account/pipelineOrg/pipelineProject/pipe",
			wantErr:     true,
		},
		{
			name:       "falls back to the pipeline path",
			accountID:  "account",
			provider:   "github",
			owner:      "owner",
			pipelineID: "account/pipelineOrg/pipelineProject/pipe",
			want:       Scope{AccountID: "account", OrgID: "pipelineOrg", ProjectID: "pipelineProject"},
		},
		{
			name:       "pipeline identifier only uses the account",
			accountID:  "account",
			provider:   "github",
			pipelineID: "pipe",
			want:       Scope{AccountID: "account"},
		},
		{
			name:      "rejects Harness Code owner with too many segments",
			accountID: "account",
			provider:  "Harness",
			owner:     "account/org/project/extra",
			wantErr:   true,
		},
		{
			name:      "rejects Harness Code owner with an invalid segment",
			accountID: "account",
			provider:  "Harness",
			owner:     "account/../project",
			wantErr:   true,
		},
		{
			name:      "rejects Harness Code owner in another account",
			accountID: "account",
			provider:  "Harness",
			owner:     "other-account/myOrg/myProject",
			wantErr:   true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := ResolveScope(
				test.accountID, test.provider, test.owner, test.targetScope, test.pipelineID,
			)
			if (err != nil) != test.wantErr {
				t.Fatalf("ResolveScope() error = %v, wantErr %t", err, test.wantErr)
			}
			if got != test.want {
				t.Errorf("ResolveScope() = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestCoverageScopeQueryOmitsEmpty(t *testing.T) {
	t.Parallel()

	if got := (Scope{AccountID: "acc"}).query(); len(got) != 0 {
		t.Errorf("account-only query = %v, want empty", got)
	}
	got := Scope{AccountID: "acc", OrgID: "org", ProjectID: "proj"}.query()
	want := map[string]string{"orgId": "org", "projectId": "proj"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("query() = %v, want %v", got, want)
	}
}

func TestCoverageScopeSpacePath(t *testing.T) {
	t.Parallel()

	if got := (Scope{AccountID: "acc", OrgID: "org", ProjectID: "proj"}).SpacePath(); got != "acc/org/proj" {
		t.Errorf("SpacePath() = %q", got)
	}
	if got := (Scope{AccountID: "acc"}).SpacePath(); got != "acc" {
		t.Errorf("account SpacePath() = %q", got)
	}
}

func TestCoverageSignUploadURLAndCompleteReport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("routingId") != "account" || r.URL.Query().Get("accountId") != "account" {
			t.Errorf("query = %q", r.URL.RawQuery)
		}

		switch {
		case r.Method == http.MethodPost && r.URL.Path == ReportUploadPath("account"):
			var req SignURLRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode sign request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if req.CommitID != "sha" || req.Format != "lcov" {
				t.Errorf("sign request = %+v", req)
			}
			writeCoverageJSON(t, w, SignURLResponse{ExternalID: "ext-1", Location: "https://storage/obj"})
		case r.Method == http.MethodPut && r.URL.Path == ReportCompletePath("account", "ext-1"):
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ctx := testCtx(t, server.URL, "auth-account")
	resp, err := SignUploadURL(ctx, "account", SignURLRequest{CommitID: "sha", Format: "lcov"})
	if err != nil {
		t.Fatalf("SignUploadURL() error = %v", err)
	}
	if resp.ExternalID != "ext-1" || resp.Location != "https://storage/obj" {
		t.Fatalf("SignUploadURL() = %+v", resp)
	}
	if err := CompleteReport(ctx, "account", resp.ExternalID); err != nil {
		t.Fatalf("CompleteReport() error = %v", err)
	}
}

func TestCoverageSignUploadURLAndCompleteReportFail(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "denied", http.StatusForbidden)
	}))
	defer server.Close()

	ctx := testCtx(t, server.URL, "account")
	if _, err := SignUploadURL(ctx, "account", SignURLRequest{}); err == nil {
		t.Error("SignUploadURL() expected an error")
	}
	if err := CompleteReport(ctx, "account", "ext-1"); err == nil {
		t.Error("CompleteReport() expected an error")
	}
}

func TestCoverageSignUploadURLEmptyResponse(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"empty body", ""},
		{"empty object", "{}"},
		{"no location", `{"external_id":"ext-1"}`},
		{"no external id", `{"location":"https://storage/obj"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			_, err := SignUploadURL(testCtx(t, server.URL, "account"), "account", SignURLRequest{})
			if err == nil || !strings.Contains(err.Error(), "empty presign response") {
				t.Fatalf("SignUploadURL() error = %v, want empty presign response", err)
			}
		})
	}
}

func TestCoverageExecutionStatusAndTree(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Query().Get("routingId") != "account" || r.URL.Query().Get("accountId") != "account" {
			t.Errorf("query = %q", r.URL.RawQuery)
		}

		switch r.URL.Path {
		case ExecutionStatusPath("account", "exec-1"):
			writeCoverageJSON(t, w, StatusResponse{State: StateComplete, Summary: &ReportSummary{Coverage: 90}})
		case ExecutionTreePath("account", "exec-1"):
			writeCoverageJSON(t, w, TreeResponse{Summary: &ReportSummary{
				Coverage: 80, Patch: &PatchSummary{Lines: 4, Hits: 3, Coverage: 75},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ctx := testCtx(t, server.URL, "auth-account")
	status, err := ExecutionStatus(ctx, "account", "exec-1")
	if err != nil {
		t.Fatalf("ExecutionStatus() error = %v", err)
	}
	if !status.IsComplete() || status.Summary == nil || status.Summary.Coverage != 90 {
		t.Fatalf("ExecutionStatus() = %+v", status)
	}

	summary, err := ExecutionTree(ctx, "account", "exec-1")
	if err != nil {
		t.Fatalf("ExecutionTree() error = %v", err)
	}
	if summary == nil || summary.Coverage != 80 || summary.Patch == nil || summary.Patch.Coverage != 75 {
		t.Fatalf("ExecutionTree() = %+v", summary)
	}
}

func TestCoverageExecutionStatusAndTreeErrors(t *testing.T) {
	tests := []struct {
		name         string
		handler      http.HandlerFunc
		wantStatus   int
		wantContains string
	}{
		{
			name:       "not found is an APIError",
			handler:    func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) },
			wantStatus: http.StatusNotFound,
		},
		{
			name: "server error is an APIError",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "boom", http.StatusInternalServerError)
			},
			wantStatus: http.StatusInternalServerError,
		},
		{
			name: "invalid JSON is malformed",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("{"))
			},
			wantContains: "malformed API response",
		},
		{
			name: "wrong JSON shape fails to decode",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("[]"))
			},
			wantContains: "decoding coverage",
		},
		{
			name:         "empty body is an error",
			handler:      func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) },
			wantContains: "empty coverage response",
		},
	}
	calls := []struct {
		name string
		call func(ctx *cmdctx.Ctx) error
	}{
		{"ExecutionStatus", func(ctx *cmdctx.Ctx) error {
			_, err := ExecutionStatus(ctx, "account", "exec-1")
			return err
		}},
		{"ExecutionTree", func(ctx *cmdctx.Ctx) error {
			_, err := ExecutionTree(ctx, "account", "exec-1")
			return err
		}},
	}
	for _, tt := range tests {
		for _, c := range calls {
			t.Run(c.name+"/"+tt.name, func(t *testing.T) {
				server := httptest.NewServer(tt.handler)
				defer server.Close()

				err := c.call(testCtx(t, server.URL, "account"))
				if err == nil {
					t.Fatalf("%s() expected an error", c.name)
				}
				apiErr, isAPIErr := errors.AsType[*client.APIError](err)
				if tt.wantStatus != 0 && (!isAPIErr || apiErr.Status != tt.wantStatus) {
					t.Fatalf("%s() error = %v, want *client.APIError %d", c.name, err, tt.wantStatus)
				}
				if tt.wantContains != "" && (isAPIErr || !strings.Contains(err.Error(), tt.wantContains)) {
					t.Fatalf("%s() error = %v, want %q", c.name, err, tt.wantContains)
				}
			})
		}
	}
}

func TestCoverageErrorStatusChecks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		err             error
		wantNotFound    bool
		wantClientError bool
	}{
		{"nil", nil, false, false},
		{"not an APIError", errors.New("network down"), false, false},
		{"399", &client.APIError{Status: 399}, false, false},
		{"400", &client.APIError{Status: 400}, false, true},
		{"404", &client.APIError{Status: 404}, true, true},
		{"wrapped 404", fmt.Errorf("status endpoint failed: %w", &client.APIError{Status: 404}), true, true},
		{"429", &client.APIError{Status: 429}, false, false},
		{"499", &client.APIError{Status: 499}, false, true},
		{"500", &client.APIError{Status: 500}, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := IsNotFound(tt.err); got != tt.wantNotFound {
				t.Errorf("IsNotFound() = %v, want %v", got, tt.wantNotFound)
			}
			if got := IsClientError(tt.err); got != tt.wantClientError {
				t.Errorf("IsClientError() = %v, want %v", got, tt.wantClientError)
			}
		})
	}
}

func TestCoverageClientPaths(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		got  string
		want string
	}{
		{"EnsureRepoPath", EnsureRepoPath("acc"), "/coverage/api/v1/accounts/acc/repos"},
		{"RepoSettingsPath", RepoSettingsPath("acc", 42), "/coverage/api/v1/accounts/acc/repos/42/settings"},
		{"ReportUploadPath", ReportUploadPath("acc"), "/coverage/api/v1/accounts/acc/reports/upload"},
		{"ReportCompletePath", ReportCompletePath("acc", "ext"), "/coverage/api/v1/accounts/acc/reports/ext/complete"},
		{"ExecutionStatusPath", ExecutionStatusPath("acc", "exec"), "/coverage/api/v1/accounts/acc/executions/exec/status"},
		{"ExecutionTreePath", ExecutionTreePath("acc", "exec"), "/coverage/api/v1/accounts/acc/executions/exec/tree/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if tt.got != tt.want {
				t.Errorf("got %q, want %q", tt.got, tt.want)
			}
		})
	}
}
