// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package upload

import (
	"errors"
	"fmt"
	"path"
	"strings"

	covclient "github.com/harness/cli/v3/modules/ci/coverage/client"
	"github.com/harness/cli/v3/modules/ci/coverage/env"
	"github.com/harness/cli/v3/pkg/hlog"
)

var errCoverageExecutionIDMandatory = errors.New("execution ID is mandatory")

// uploadFlags holds the raw --flag values for `push coverage`.
type uploadFlags struct {
	accountID       string
	provider        string
	owner           string
	identifier      string
	commitID        string
	branch          string
	buildID         int
	pipelineID      string
	executionID     string
	pullReqID       int64
	targetScope     string
	tags            []string
	files           []string
	base            string
	patch           bool
	excludePatterns []string // deprecated: ignored, see warnIfExcludeSet
}

// warnIfExcludeSet warns that --exclude no longer filters the upload: the
// coverage server applies the coverage repository exclude settings.
func (f uploadFlags) warnIfExcludeSet() {
	if len(f.excludePatterns) == 0 {
		return
	}
	hlog.Warn("--exclude is deprecated and ignored by coverage upload; "+
		"the coverage server applies the coverage repository exclude settings. "+
		"Move these patterns into the coverage repository settings.",
		"patterns", f.excludePatterns)
}

// uploadParams is the fully resolved set of parameters that drive
// report upload, after CI-vendor defaulting (resolveUploadParams).
type uploadParams struct {
	accountID     string
	provider      string
	baseURL       string
	owner         string
	identifier    string
	commitID      string
	defaultBranch string
	branch        string
	buildID       int
	pipelineID    string
	executionID   string
	pullReqID     int64
	resolvedScope covclient.Scope
	tags          []string
	base          string
	commitBefore  string
	patch         bool
}

// resolveUploadParams fills in any unset flag with CI-vendor-detected
// values, mirroring HCli's upload checkFlags. A failed vendor lookup is not
// fatal: the zero-value env.Vendor still resolves owner/identifier/commit
// from the local git remote and HEAD.
func resolveUploadParams(f uploadFlags) (*uploadParams, error) {
	vendor, err := env.Info()
	if err != nil {
		hlog.Debug("no CI vendor detected, will use git remote for SCM detection", "err", err)
	}

	accountID := f.accountID
	if accountID == "" {
		accountID, err = vendor.AccountID()
		if err != nil {
			return nil, fmt.Errorf("failed to get account ID: %w", err)
		}
	}

	provider := f.provider
	if provider == "" {
		provider, err = vendor.SCM()
		if err != nil {
			return nil, fmt.Errorf("failed to get SCM provider: %w", err)
		}
	}

	baseURL, err := vendor.RepoBaseURL()
	if err != nil {
		return nil, fmt.Errorf("failed to get repo base URL: %w", err)
	}
	if baseURL == "" {
		return nil, fmt.Errorf("failed to get base URL")
	}

	owner := f.owner
	if owner == "" {
		owner, err = vendor.Owner()
		if err != nil {
			return nil, fmt.Errorf("failed to get SCM owner: %w", err)
		}
	}

	identifier := f.identifier
	if identifier == "" {
		identifier, err = vendor.Identifier()
		if err != nil {
			return nil, fmt.Errorf("failed to get SCM identifier: %w", err)
		}
		if strings.EqualFold(provider, env.HarnessProvider) {
			identifier, owner = parseIdentifierOwner(accountID, owner, identifier)
		}
	}

	commitID := f.commitID
	if commitID == "" {
		commitID, err = vendor.Commit()
		if err != nil {
			return nil, fmt.Errorf("failed to get SCM commit ID: %w", err)
		}
	}

	// DefaultBranch is optional; ignore the error if unavailable.
	defaultBranch, _ := vendor.DefaultBranch()

	var commitBefore string
	if vendor.IsValidCommitBefore() {
		commitBefore = vendor.CommitBefore()
		if commitBefore == commitID {
			hlog.Debug("commit_before equals commit_id, no diff available", "commit", commitBefore)
			commitBefore = ""
		}
	}

	branch := f.branch
	if branch == "" {
		branch, err = vendor.Branch()
		if err != nil {
			return nil, fmt.Errorf("failed to get SCM branch: %w", err)
		}
	}

	base := f.base
	if base == "" {
		base, err = vendor.Base()
		if err != nil {
			return nil, fmt.Errorf("failed to get SCM base branch: %w", err)
		}
	}

	// For non-PR builds (e.g. push to a feature branch), fall back to the
	// default branch so diff coverage still works without an explicit --base.
	if base == "" && defaultBranch != "" && branch != "" && branch != defaultBranch {
		base = defaultBranch
	}

	buildID := f.buildID
	if buildID == 0 {
		buildID = vendor.Build()
	}

	pipelineID := f.pipelineID
	if pipelineID == "" {
		pipelineID = path.Join(accountID, vendor.OrgID(), vendor.ProjectID(), vendor.Pipeline())
	}

	resolvedScope, err := covclient.ResolveScope(accountID, provider, owner, f.targetScope, pipelineID)
	if err != nil {
		return nil, err
	}

	executionID := f.executionID
	if executionID == "" {
		executionID = vendor.Execution()
		if executionID == "" {
			return nil, errCoverageExecutionIDMandatory
		}
	}

	pullReqID := f.pullReqID
	if pullReqID == 0 {
		pullReqID = vendor.PullRequestID()
	}

	if f.patch && base == "" {
		return nil, fmt.Errorf("--patch requires --base to be specified")
	}

	return &uploadParams{
		accountID:     accountID,
		provider:      provider,
		baseURL:       baseURL,
		owner:         owner,
		identifier:    identifier,
		commitID:      commitID,
		defaultBranch: defaultBranch,
		branch:        branch,
		buildID:       buildID,
		pipelineID:    pipelineID,
		executionID:   executionID,
		pullReqID:     pullReqID,
		resolvedScope: resolvedScope,
		tags:          f.tags,
		base:          base,
		commitBefore:  commitBefore,
		patch:         f.patch,
	}, nil
}

// parseIdentifierOwner reparses owner/identifier for the Harness
// provider: Identifier() returns a Harness Code path such as
// "<account>/<org>/<project>/<repo>", not a bare repo identifier. If
// identifier contains owner, the owner (and everything before it) is
// stripped. Otherwise the last path segment becomes the identifier and the
// rest is joined under account as the owner.
func parseIdentifierOwner(account, owner, identifier string) (string, string) {
	if owner != "" && strings.Contains(identifier, owner) {
		idx := strings.Index(identifier, owner)
		identifier = identifier[idx+len(owner):]
		identifier = strings.TrimPrefix(identifier, "/")
	} else {
		var ownerDir string
		ownerDir, identifier = path.Split(identifier)
		ownerDir = strings.TrimSuffix(ownerDir, "/")
		owner = path.Join(account, ownerDir)
	}
	return identifier, owner
}

// uploadTargetScope is the space path report upload and ensure-repo
// share. Harness Code ignores target_scope on the server and uses the owner
// path, which covclient.ResolveScope already applied; leave it empty so the two
// paths stay aligned.
func uploadTargetScope(params *uploadParams) string {
	if strings.EqualFold(params.provider, env.HarnessProvider) {
		return ""
	}
	return params.resolvedScope.SpacePath()
}
