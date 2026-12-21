// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package upload

import (
	"os/exec"
	"strings"
	"testing"

	covclient "github.com/harness/cli/v3/modules/ci/coverage/client"
)

// setDefaultBranch points refs/remotes/origin/HEAD at branch, the
// same ref vendor.DefaultBranch() reads via `git symbolic-ref`.
func setDefaultBranch(t *testing.T, branch string) {
	t.Helper()
	cmd := exec.Command("git", "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/"+branch)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git symbolic-ref: %v\n%s", err, out)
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

// Not parallel: withGitRemote changes the process working directory.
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
