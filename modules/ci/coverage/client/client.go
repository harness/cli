// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

// EnsureRepo is lookup-or-create for the coverage repository upload
// writes to. Connectors are not sent from here; they are configured in the
// coverage UI.
func EnsureRepo(ctx *cmdctx.Ctx, accountID string, scope Scope, provider, owner, identifier string) (int64, error) {
	raw, _, err := client.New(ctx).DoRequest(WithRequestID(client.Request{
		Method:      "POST",
		Path:        EnsureRepoPath(accountID),
		QueryParams: scopedQuery(scope, accountID),
		Body: EnsureRepoRequest{
			Provider: provider,
			RepoRef:  path.Join(owner, identifier),
		},
		NoAccountID: true,
	}))
	if err != nil {
		return 0, fmt.Errorf("ensure coverage repository: %w", err)
	}
	var response EnsureRepoResponse
	if err := decodeInto(raw, &response); err != nil {
		return 0, fmt.Errorf("ensure coverage repository: %w", err)
	}
	if response.Repository == nil || response.Repository.ID == 0 {
		return 0, fmt.Errorf("ensure coverage repository: empty response")
	}
	return response.Repository.ID, nil
}

// ExcludeText loads exclude_text for an already ensured coverage repository.
func ExcludeText(ctx *cmdctx.Ctx, accountID string, scope Scope, repoID int64) (*string, error) {
	raw, _, err := client.New(ctx).DoRequest(WithRequestID(client.Request{
		Method:      "GET",
		Path:        RepoSettingsPath(accountID, repoID),
		QueryParams: scopedQuery(scope, accountID),
		NoAccountID: true,
	}))
	if err != nil {
		return nil, fmt.Errorf("get coverage repository settings: %w", err)
	}
	var response RepoSettings
	if err := decodeInto(raw, &response); err != nil {
		return nil, fmt.Errorf("get coverage repository settings: %w", err)
	}
	return response.ExcludeText, nil
}

// SignUploadURL asks the coverage server for a presigned storage location
// for one encoded report.
func SignUploadURL(ctx *cmdctx.Ctx, accountID string, req SignURLRequest) (SignURLResponse, error) {
	raw, _, err := client.New(ctx).DoRequest(WithRequestID(client.Request{
		Method:      "POST",
		Path:        ReportUploadPath(accountID),
		QueryParams: accountQuery(accountID),
		Body:        req,
		NoAccountID: true,
	}))
	if err != nil {
		return SignURLResponse{}, err
	}
	var resp SignURLResponse
	if err := decodeInto(raw, &resp); err != nil {
		return SignURLResponse{}, fmt.Errorf("decoding coverage presign response: %w", err)
	}
	if resp.ExternalID == "" || resp.Location == "" {
		return SignURLResponse{}, errors.New("empty presign response")
	}
	return resp, nil
}

func CompleteReport(ctx *cmdctx.Ctx, accountID, externalID string) error {
	_, _, err := client.New(ctx).DoRequest(WithRequestID(client.Request{
		Method:      "PUT",
		Path:        ReportCompletePath(accountID, externalID),
		QueryParams: accountQuery(accountID),
		NoAccountID: true,
	}))
	return err
}

// ExecutionStatus loads the processing state and summary of an execution's
// reports. Check a failed response with IsNotFound and IsClientError.
func ExecutionStatus(ctx *cmdctx.Ctx, accountID, executionID string) (*StatusResponse, error) {
	raw, err := getJSON(ctx, accountID, ExecutionStatusPath(accountID, executionID))
	if err != nil {
		return nil, err
	}
	var status StatusResponse
	if err := decodeInto(raw, &status); err != nil {
		return nil, fmt.Errorf("decoding coverage status response: %w", err)
	}
	return &status, nil
}

// ExecutionTree loads an execution's summary from the tree endpoint, which
// also computes patch coverage. Check a failed response with IsNotFound and
// IsClientError.
func ExecutionTree(ctx *cmdctx.Ctx, accountID, executionID string) (*ReportSummary, error) {
	raw, err := getJSON(ctx, accountID, ExecutionTreePath(accountID, executionID))
	if err != nil {
		return nil, err
	}
	var tree TreeResponse
	if err := decodeInto(raw, &tree); err != nil {
		return nil, fmt.Errorf("decoding coverage tree response: %w", err)
	}
	return tree.Summary, nil
}

func IsNotFound(err error) bool {
	apiErr, ok := errors.AsType[*client.APIError](err)
	return ok && apiErr.Status == http.StatusNotFound
}

// IsClientError reports a 4xx response that a retry will not fix. 429 is
// excluded so a rate limit is retried instead of failing the step.
func IsClientError(err error) bool {
	apiErr, ok := errors.AsType[*client.APIError](err)
	return ok && apiErr.Status >= 400 && apiErr.Status < 500 && apiErr.Status != http.StatusTooManyRequests
}

func scopedQuery(scope Scope, accountID string) map[string]string {
	params := scope.query()
	params["routingId"] = accountID
	params["accountId"] = accountID
	return params
}

func accountQuery(accountID string) map[string]string {
	return map[string]string{
		"routingId": accountID,
		"accountId": accountID,
	}
}

// getJSON is the GET shared by the status and tree calls. An empty body is an
// error, not an empty result, so the caller keeps polling.
func getJSON(ctx *cmdctx.Ctx, accountID, endpoint string) (any, error) {
	raw, _, err := client.New(ctx).DoRequest(WithRequestID(client.Request{
		Method:      "GET",
		Path:        endpoint,
		QueryParams: accountQuery(accountID),
		NoAccountID: true,
	}))
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, errors.New("empty coverage response")
	}
	return raw, nil
}

// decodeInto re-marshals a generically-decoded API response
// (map[string]any, as returned by pkg/client) into a concrete struct, so
// callers get typed field access.
func decodeInto(raw any, out any) error {
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}
