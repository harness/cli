// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package upload

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	covclient "github.com/harness/cli/v3/modules/ci/coverage/client"
	"github.com/harness/cli/v3/modules/ci/coverage/env"
	covfile "github.com/harness/cli/v3/modules/ci/coverage/file"
	"github.com/harness/cli/v3/modules/ci/coverage/payload"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hlog"
)

const maxConcurrentUploads = 4

// uploadGitState is the git context shared by every file of one upload.
// hasDiff is false when there is no diff base or the diff failed without --patch.
type uploadGitState struct {
	mergeBaseSHA string
	changedLines map[string]map[uint32]bool
	hasDiff      bool
}

// upload is the `push coverage` orchestration: resolve parameters, discover
// coverage files, ensure the coverage repository once, then parse/encode/upload
// every file concurrently. The coverage server applies exclusions.
func upload(ctx *cmdctx.Ctx, f uploadFlags) error {
	params, err := resolveUploadParams(f)
	if err != nil {
		return err
	}
	repoRef := path.Join(params.owner, params.identifier)
	// commit_before is the CI commit-before SHA when that value is used. It is
	// empty when presign derives the comparison from base.
	hlog.Info("coverage upload context",
		"repo_ref", repoRef,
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

	lookupFiles, err := covfile.Lookup(f.files...)
	if err != nil {
		return fmt.Errorf("failed to lookup coverage file: %w", err)
	}

	// Ensure the repository before any git or encode work, so a bad scope or
	// token fails fast and the repository exists before the parallel steps.
	if _, err := covclient.EnsureRepo(ctx, params.accountID, params.resolvedScope,
		params.provider, params.owner, params.identifier); err != nil {
		return err
	}

	gitState, err := resolveUploadGitState(params)
	if err != nil {
		return err
	}

	pathResolver := env.NewLazyTreeFromGit()

	var uploaded atomic.Int64
	var errGroup errgroup.Group
	errGroup.SetLimit(maxConcurrentUploads)
	for _, file := range lookupFiles {
		errGroup.Go(func() error {
			err := processUploadFile(ctx, params, gitState, repoRef, file, pathResolver)
			if err != nil {
				hlog.Error("failed to upload coverage file", "path", file.Path, "err", err)
				return fmt.Errorf("failed to upload coverage file %s: %w", file.Path, err)
			}
			uploaded.Add(1)
			return nil
		})
	}
	err = errGroup.Wait()
	writeTelemetryMarker(params, int(uploaded.Load()))
	return err
}

// resolveUploadGitState finds the merge base and computes the changed lines once,
// before files are processed in parallel. The base is fetched only when commit
// before is not set. A diff failure is fatal only with --patch; otherwise the
// upload goes on without diff tracking.
func resolveUploadGitState(params *uploadParams) (uploadGitState, error) {
	var state uploadGitState
	var diffBase string
	switch {
	case params.commitBefore != "":
		state.mergeBaseSHA = params.commitBefore
		diffBase = params.commitBefore
	case params.base != "":
		baseRef := env.EnsureRefFetched(params.base)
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

func processUploadFile(
	ctx *cmdctx.Ctx,
	params *uploadParams,
	gitState uploadGitState,
	repoRef string,
	file covfile.File,
	pathResolver *env.Tree,
) error {
	reportData, enc, err := buildReport(repoRef, file, gitState, pathResolver, params)
	if err != nil {
		return err
	}

	return uploadCoverageReport(ctx, params, gitState.mergeBaseSHA, reportData, enc, file.Path)
}

func buildReport(
	repoRef string,
	file covfile.File,
	gitState uploadGitState,
	pathResolver *env.Tree,
	params *uploadParams,
) ([]byte, payload.Result, error) {
	f, err := os.Open(file.Path)
	if err != nil {
		return nil, payload.Result{}, fmt.Errorf("failed to open coverage file: %w", err)
	}
	defer func() { _ = f.Close() }()

	buf := new(bytes.Buffer)

	var writeOpts []payload.Option
	if gitState.hasDiff {
		writeOpts = append(writeOpts, payload.WithChangedLines(gitState.changedLines))
	}

	writeOpts = append(writeOpts, payload.WithHintDirs(filepath.Dir(file.Path)))
	writeOpts = append(writeOpts, payload.WithPathResolver(pathResolver))

	if params.patch {
		writeOpts = append(writeOpts, payload.WithPatch(true))
	}

	enc, err := payload.Write(repoRef, file.Format, f, buf, writeOpts...)
	if err != nil {
		enc.Paths.Log(file.Path, "", false)
		return nil, payload.Result{}, fmt.Errorf("failed to parse coverage file: %w", err)
	}

	return buf.Bytes(), enc, nil
}

// uploadCoverageReport presigns a storage location for the encoded
// report, PUTs the bytes there, then marks the report complete. The storage
// PUT carries no Harness auth header: the presigned URL embeds its own.
func uploadCoverageReport(
	ctx *cmdctx.Ctx, params *uploadParams, mergeBaseSHA string, reportData []byte, enc payload.Result,
	sourcePath string,
) (err error) {
	var externalID string
	defer func() {
		enc.Paths.Log(sourcePath, externalID, err == nil)
	}()

	urlResp, err := covclient.SignUploadURL(ctx, params.accountID, newSignURLRequest(params, mergeBaseSHA, enc))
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
	if err := covclient.CompleteReport(ctx, params.accountID, urlResp.ExternalID); err != nil {
		return fmt.Errorf("coverage report uploaded but not registered external_id=%s; re-upload the report: %w",
			urlResp.ExternalID, err)
	}
	hlog.Info("coverage report marked as complete", "external_id", urlResp.ExternalID)

	return nil
}

func newSignURLRequest(params *uploadParams, mergeBaseSHA string, enc payload.Result) covclient.SignURLRequest {
	return covclient.SignURLRequest{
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
}
