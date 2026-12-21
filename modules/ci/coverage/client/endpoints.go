// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package client

import "fmt"

const apiPrefix = "/coverage/api/v1"

func EnsureRepoPath(accountID string) string {
	return fmt.Sprintf(apiPrefix+"/accounts/%s/repos", accountID)
}

func RepoSettingsPath(accountID string, repoID int64) string {
	return fmt.Sprintf(apiPrefix+"/accounts/%s/repos/%d/settings", accountID, repoID)
}

func ReportUploadPath(accountID string) string {
	return fmt.Sprintf(apiPrefix+"/accounts/%s/reports/upload", accountID)
}

func ReportCompletePath(accountID, externalID string) string {
	return fmt.Sprintf(apiPrefix+"/accounts/%s/reports/%s/complete", accountID, externalID)
}

func ExecutionStatusPath(accountID, executionID string) string {
	return fmt.Sprintf(apiPrefix+"/accounts/%s/executions/%s/status", accountID, executionID)
}

func ExecutionTreePath(accountID, executionID string) string {
	return fmt.Sprintf(apiPrefix+"/accounts/%s/executions/%s/tree/", accountID, executionID)
}
