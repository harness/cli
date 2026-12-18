// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package client

import "strings"

// StateComplete is the StatusResponse.State the coverage server reports once
// every report for an execution is processed.
const StateComplete = "complete"

// Scope is the Harness account/org/project used on coverage-server requests.
type Scope struct {
	AccountID string
	OrgID     string
	ProjectID string
}

// SpacePath joins the non-empty segments into a Harness space path.
func (s Scope) SpacePath() string {
	segments := make([]string, 0, 3)
	if s.AccountID != "" {
		segments = append(segments, s.AccountID)
	}
	if s.OrgID != "" {
		segments = append(segments, s.OrgID)
	}
	if s.ProjectID != "" {
		segments = append(segments, s.ProjectID)
	}
	return strings.Join(segments, "/")
}

func (s Scope) query() map[string]string {
	params := make(map[string]string)
	if s.OrgID != "" {
		params["orgId"] = s.OrgID
	}
	if s.ProjectID != "" {
		params["projectId"] = s.ProjectID
	}
	return params
}

type EnsureRepoRequest struct {
	Provider string `json:"provider"`
	RepoRef  string `json:"repo_ref"`
}

type EnsureRepoResponse struct {
	Repository *Repository `json:"repository"`
}

type Repository struct {
	ID int64 `json:"id"`
}

type RepoSettings struct {
	ExcludeText *string `json:"exclude_text"`
}

// SignURLRequest is the presign request body. Field shapes are sent
// verbatim to the coverage server and must match its UploadURLRequest.
type SignURLRequest struct {
	TargetScope   string              `json:"target_scope,omitempty"`
	BaseURL       string              `json:"base_url"`
	Provider      string              `json:"provider"`
	Owner         string              `json:"owner"`
	Identifier    string              `json:"identifier"`
	CommitID      string              `json:"commit_id"`
	Branch        string              `json:"branch"`
	BaseBranch    string              `json:"base_branch"`
	DefaultBranch string              `json:"default_branch"`
	BuildID       int                 `json:"build_id,omitempty"`
	PipelineID    string              `json:"pipeline_id,omitempty"`
	ExecutionID   string              `json:"execution_id"`
	PullRequestID int64               `json:"pull_request_id,omitempty"`
	MergeBaseSHA  string              `json:"merge_base_sha,omitempty"`
	Tags          []string            `json:"tags,omitempty"`
	Version       int32               `json:"version"`
	Format        string              `json:"format"`
	SkippedKeys   []string            `json:"skipped_keys,omitempty"`
	DiffByFile    map[string][]uint32 `json:"diff_by_file,omitempty"`
}

// SignURLResponse is the presigned storage location for one report.
// ExternalID identifies the report in CompleteReport.
type SignURLResponse struct {
	ExternalID string `json:"external_id"`
	CreatedAt  int64  `json:"created_at"`
	Location   string `json:"location"`
	URL        string `json:"url"`
}

type PatchSummary struct {
	Lines    int64   `json:"lines"`
	Hits     int64   `json:"hits"`
	Coverage float64 `json:"coverage"`
}

type ReportSummary struct {
	Lines        int64         `json:"lines"`
	Hits         int64         `json:"hits"`
	Coverage     float64       `json:"coverage"`
	ReportCount  int           `json:"report_count"`
	Patch        *PatchSummary `json:"patch"`
	PatchCounted bool          `json:"patch_counted,omitempty"`
}

type StatusResponse struct {
	State   string         `json:"state"`
	Summary *ReportSummary `json:"summary"`
}

func (s StatusResponse) IsComplete() bool {
	return s.State == StateComplete
}

type TreeResponse struct {
	Summary *ReportSummary `json:"summary"`
}
