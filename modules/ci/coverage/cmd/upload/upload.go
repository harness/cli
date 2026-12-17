// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package upload

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	covclient "github.com/harness/cli/v3/modules/ci/coverage/client"
	"github.com/harness/cli/v3/modules/ci/coverage/env"
	covfile "github.com/harness/cli/v3/modules/ci/coverage/file"
	"github.com/harness/cli/v3/modules/ci/coverage/format"
	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hlog"
)

// maxConcurrentUploads caps how many coverage files are encoded and uploaded at once.
const maxConcurrentUploads = 4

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
	excludePatterns []string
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

// uploadGitState is the git context shared by every file of one upload.
// hasDiff is false when there is no diff base or the diff failed without --patch.
type uploadGitState struct {
	mergeBaseSHA string
	changedLines map[string]map[uint32]bool
	hasDiff      bool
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

// signURLRequest is the presign request body. Field shapes are sent
// verbatim to the coverage server and must match its SignURLRequest.
type signURLRequest struct {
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

type signURLResponse struct {
	ExternalID string `json:"external_id"`
	CreatedAt  int64  `json:"created_at"`
	Location   string `json:"location"`
	URL        string `json:"url"`
}

func uploadPath(accountID string) string {
	return fmt.Sprintf(covclient.APIPrefix+"/accounts/%s/reports/upload", accountID)
}

func completePath(accountID, externalID string) string {
	return fmt.Sprintf(covclient.APIPrefix+"/accounts/%s/reports/%s/complete", accountID, externalID)
}

// loadUploadExcludePatterns resolves the effective exclude patterns
// for report upload: coverage repository settings (even an empty value)
// replace cliPatterns entirely; see format.PatternsFromSettings.
func loadUploadExcludePatterns(
	ctx *cmdctx.Ctx, params *uploadParams, cliPatterns []string,
) ([]format.ExcludePattern, error) {
	repoID, err := covclient.EnsureRepo(ctx, params.accountID, params.resolvedScope, params.provider, params.owner, params.identifier)
	if err != nil {
		return nil, fmt.Errorf("resolve exclude settings repository: %w", err)
	}
	excludeText, err := covclient.ExcludeText(ctx, params.accountID, params.resolvedScope, repoID)
	if err != nil {
		return nil, fmt.Errorf("load coverage repository exclude settings: %w", err)
	}
	return format.PatternsFromSettings(excludeText, cliPatterns)
}

// upload is the `push coverage` orchestration: resolve
// parameters, discover coverage files, load server-side excludes once, then
// parse/encode/upload every file concurrently.
func upload(ctx *cmdctx.Ctx, f uploadFlags) error {
	params, err := resolveUploadParams(f)
	if err != nil {
		return err
	}
	logUploadContext(params)

	lookupFiles, err := covfile.Lookup(f.files...)
	if err != nil {
		return fmt.Errorf("failed to lookup coverage file: %w", err)
	}

	excludePatterns, err := loadUploadExcludePatterns(ctx, params, f.excludePatterns)
	if err != nil {
		return err
	}

	gitState, err := resolveUploadGitState(params)
	if err != nil {
		return err
	}

	pathResolver := env.NewLazyTreeFromGit()
	repoRef := path.Join(params.owner, params.identifier)

	var errGroup errgroup.Group
	errGroup.SetLimit(maxConcurrentUploads)
	for _, file := range lookupFiles {
		errGroup.Go(func() error {
			err := processUploadFile(ctx, params, gitState, repoRef, file, excludePatterns, pathResolver)
			if err != nil {
				hlog.Error("failed to upload coverage file", "path", file.Path, "err", err)
				return fmt.Errorf("failed to upload coverage file %s: %w", file.Path, err)
			}
			return nil
		})
	}
	return errGroup.Wait()
}

// resolveUploadGitState fetches the base, finds the merge base, and computes
// the changed lines once, before files are processed in parallel. A diff
// failure is fatal only with --patch; otherwise the upload goes on without diff tracking.
func resolveUploadGitState(params *uploadParams) (uploadGitState, error) {
	baseRef := ""
	if params.base != "" {
		baseRef = env.EnsureRefFetched(params.base)
	}

	var state uploadGitState
	var diffBase string
	switch {
	case params.commitBefore != "":
		state.mergeBaseSHA = params.commitBefore
		diffBase = params.commitBefore
	case baseRef != "":
		diffBase = baseRef
		if params.branch != "" && params.base != params.branch {
			mergeBase, err := env.GetMergeBase(baseRef, params.branch)
			if err != nil {
				return uploadGitState{}, fmt.Errorf("failed to get merge base [%s, %s]: %w", baseRef, params.branch, err)
			}
			state.mergeBaseSHA = mergeBase
		}
	}
	if diffBase == "" {
		return state, nil
	}

	lines, err := env.ChangedLines(diffBase, params.commitID)
	if err != nil {
		if params.patch {
			return uploadGitState{}, fmt.Errorf("failed to compute patch diff: %w", err)
		}
		hlog.Warn("failed to get diff lines, continuing without diff tracking", "base", diffBase, "err", err)
		return state, nil
	}
	state.changedLines = lines
	state.hasDiff = true
	return state, nil
}

// logUploadContext prints the identity of this upload. commit_before is the CI
// commit-before SHA when that value is used. It is empty when presign derives
// the comparison from base.
func logUploadContext(params *uploadParams) {
	hlog.Info("coverage upload context",
		"repo_ref", path.Join(params.owner, params.identifier),
		"provider", params.provider,
		"commit", params.commitID,
		"branch", params.branch,
		"base", params.base,
		"commit_before", params.commitBefore,
		"execution_id", params.executionID,
		"pipeline_id", params.pipelineID,
		"scope", params.resolvedScope.SpacePath(),
		"pr", params.pullReqID,
		"patch", params.patch,
	)
}

func processUploadFile(
	ctx *cmdctx.Ctx,
	params *uploadParams,
	gitState uploadGitState,
	repoRef string,
	file covfile.File,
	excludePatterns []format.ExcludePattern,
	pathResolver *env.Tree,
) error {
	reportData, enc, err := buildReport(repoRef, file, gitState, excludePatterns, pathResolver, params)
	if err != nil {
		return err
	}

	return uploadCoverageReport(ctx, params, gitState.mergeBaseSHA, reportData, enc, file.Path)
}

func buildReport(
	repoRef string,
	file covfile.File,
	gitState uploadGitState,
	excludePatterns []format.ExcludePattern,
	pathResolver *env.Tree,
	params *uploadParams,
) ([]byte, format.EncodeResult, error) {
	f, err := os.Open(file.Path)
	if err != nil {
		return nil, format.EncodeResult{}, fmt.Errorf("failed to open coverage file: %w", err)
	}
	defer func() { _ = f.Close() }()

	buf := new(bytes.Buffer)

	var writeOpts []format.WriteOption
	if gitState.hasDiff {
		writeOpts = append(writeOpts, format.WithChangedLines(gitState.changedLines))
	}

	writeOpts = append(writeOpts, format.WithHintDirs(filepath.Dir(file.Path)))
	writeOpts = append(writeOpts, format.WithPathResolver(pathResolver))

	if params.patch {
		writeOpts = append(writeOpts, format.WithPatch(true))
	}
	if len(excludePatterns) > 0 {
		writeOpts = append(writeOpts, format.WithExcludePatterns(excludePatterns))
	}

	enc, err := format.Write(repoRef, file.Format, f, buf, writeOpts...)
	if err != nil {
		enc.Paths.Log(file.Path, "", false)
		return nil, format.EncodeResult{}, fmt.Errorf("failed to parse coverage file: %w", err)
	}

	return buf.Bytes(), enc, nil
}

// uploadCoverageReport presigns a storage location for the encoded
// report, PUTs the bytes there, then marks the report complete. The storage
// PUT carries no Harness auth header: the presigned URL embeds its own.
func uploadCoverageReport(
	ctx *cmdctx.Ctx, params *uploadParams, mergeBaseSHA string, reportData []byte, enc format.EncodeResult,
	sourcePath string,
) (err error) {
	var externalID string
	defer func() {
		enc.Paths.Log(sourcePath, externalID, err == nil)
	}()

	urlResp, err := getPresignedURL(ctx, params, mergeBaseSHA, enc)
	if err != nil {
		return fmt.Errorf("presign failed: %w", err)
	}
	externalID = urlResp.ExternalID

	// Location is a bearer-equivalent credential: it must not be logged here,
	// and putReportBytes strips it from transport errors.
	hlog.Info("uploading coverage report",
		"external_id", urlResp.ExternalID, "file", sourcePath, "format", enc.Format, "bytes", len(reportData))
	started := time.Now()
	if err := putReportBytes(ctx.Context, urlResp.Location, reportData); err != nil {
		return fmt.Errorf("upload failed: %w", err)
	}
	hlog.Info("coverage report uploaded",
		"external_id", urlResp.ExternalID, "file", sourcePath, "format", enc.Format,
		"bytes", len(reportData), "duration_ms", time.Since(started).Milliseconds())

	hlog.Info("marking coverage report as complete", "external_id", urlResp.ExternalID)
	if err := completeReport(ctx, params.accountID, urlResp.ExternalID); err != nil {
		return fmt.Errorf("coverage report uploaded but not registered external_id=%s; re-upload the report: %w",
			urlResp.ExternalID, err)
	}
	hlog.Info("coverage report marked as complete", "external_id", urlResp.ExternalID)

	return nil
}

func getPresignedURL(
	ctx *cmdctx.Ctx, params *uploadParams, mergeBaseSHA string, enc format.EncodeResult,
) (signURLResponse, error) {
	req := signURLRequest{
		TargetScope:   uploadTargetScope(params),
		Provider:      params.provider,
		BaseURL:       params.baseURL,
		Owner:         params.owner,
		Identifier:    params.identifier,
		CommitID:      params.commitID,
		DefaultBranch: params.defaultBranch,
		Branch:        params.branch,
		BaseBranch:    params.base,
		BuildID:       params.buildID,
		PipelineID:    params.pipelineID,
		ExecutionID:   params.executionID,
		PullRequestID: params.pullReqID,
		MergeBaseSHA:  mergeBaseSHA,
		Tags:          params.tags,
		Version:       1,
		Format:        enc.Format,
		SkippedKeys:   enc.SkippedKeys,
		DiffByFile:    enc.DiffByFile,
	}

	accountID := params.accountID
	raw, _, err := client.New(ctx).DoRequest(client.Request{
		Method: "POST",
		Path:   uploadPath(accountID),
		QueryParams: map[string]string{
			"routingId": accountID,
			"accountId": accountID,
		},
		Body:        req,
		NoAccountID: true,
	})
	if err != nil {
		return signURLResponse{}, err
	}
	var resp signURLResponse
	if err := covclient.DecodeInto(raw, &resp); err != nil {
		return signURLResponse{}, err
	}
	return resp, nil
}

// putReportBytes uploads the encoded report directly to the
// presigned storage location. This is deliberately a bare HTTP call, not
// client.Client: the presigned URL is not a Harness host and must carry no
// Harness auth header — authorization is already embedded in the URL.
func putReportBytes(ctx context.Context, location string, data []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, location, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("building storage upload request: %w", stripRequestURL(err))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("uploading coverage report: %w", stripRequestURL(err))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("storage upload returned status %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

func completeReport(ctx *cmdctx.Ctx, accountID, externalID string) error {
	_, _, err := client.New(ctx).DoRequest(client.Request{
		Method: "PUT",
		Path:   completePath(accountID, externalID),
		QueryParams: map[string]string{
			"routingId": accountID,
			"accountId": accountID,
		},
		NoAccountID: true,
	})
	return err
}

// stripRequestURL removes a *url.Error's URL from err. The presigned storage
// URL is a bearer credential and net/http embeds it in transport errors.
func stripRequestURL(err error) error {
	var urlErr *url.Error
	if err == nil || !errors.As(err, &urlErr) || urlErr.URL == "" {
		return err
	}
	inner := urlErr.Err
	if inner == nil {
		inner = errors.New(urlErr.Op)
	}
	redacted := strings.ReplaceAll(err.Error(), urlErr.Error(), inner.Error())
	redacted = strings.ReplaceAll(redacted, urlErr.URL, "")
	return errors.New(redacted)
}
