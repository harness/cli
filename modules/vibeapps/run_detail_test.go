// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"bytes"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/extractutil"
)

func renderVibeRunDetailForTest(t *testing.T, item map[string]any) string {
	t.Helper()
	var out bytes.Buffer
	if err := formatVibeRunDetail(&out, extractutil.MakeDataAccessor(nil, item)); err != nil {
		t.Fatal(err)
	}
	assertCleanVibeText(t, out.String())
	return out.String()
}

func TestFormatVibeRunDetailSuccess(t *testing.T) {
	output := renderVibeRunDetailForTest(t, map[string]any{
		"id": "run", "appId": "app", "sourceId": "source", "sourceVersionId": "version",
		"status": "COMPLETED", "progressStatus": "SUCCESS", "previewReady": true,
		"createdBy": "creator", "createdAt": "created", "updatedAt": "updated",
		"execution":  map[string]any{"executionId": "execution", "pipelineIdentifier": "pipeline", "url": nil},
		"repository": map[string]any{"sourceType": "ZIP_UPLOAD", "repositoryUrl": "https://example.invalid/repo", "branchName": "main"},
		"stages": []any{
			map[string]any{"key": "BUILD", "status": "SUCCESS", "steps": []any{
				map[string]any{"key": "BUILD_APP", "status": "SUCCESS"},
			}},
			map[string]any{"key": "SECURITY", "status": "SUCCESS", "message": map[string]any{"content": "Security checks passed"}, "details": map[string]any{
				"status": "PASSED", "scans": map[string]any{"SAST": map[string]any{"critical": 0, "high": 1, "medium": 2, "low": 3}},
				"secretsFindings": 0, "violations": []any{},
			}},
		},
	})
	normalized := strings.Join(strings.Fields(output), " ")
	for _, expected := range []string{
		"Status: SUCCESS", "Record Status: COMPLETED", "Preview Ready: true", "Execution ID: execution",
		"Source Repository URL: https://example.invalid/repo", "Stages: 2", "BUILD: SUCCESS", "BUILD_APP: SUCCESS",
		"Security: PASSED", "SAST: critical=0 high=1 medium=2 low=3", "Secrets Findings: 0", "Violations: 0",
	} {
		if !strings.Contains(normalized, expected) {
			t.Errorf("output missing %q:\n%s", expected, output)
		}
	}
	for _, absent := range []string{"Execution URL:", "Failure:", "Suggested fix:"} {
		if strings.Contains(output, absent) {
			t.Errorf("output contains absent value %q:\n%s", absent, output)
		}
	}
}

func TestFormatVibeRunDetailWaiting(t *testing.T) {
	for _, test := range []struct {
		name     string
		item     map[string]any
		commands []string
	}{
		{
			name: "onboarding publish gate",
			item: map[string]any{"id": "run", "appId": "app", "sourceVersionId": "version", "progressStatus": "WAITING", "stages": []any{
				map[string]any{"key": "PUBLISH_GATE", "status": "WAITING"},
			}},
			commands: []string{"harness execute vibeapp_onboarding:approve app/run", "harness execute vibeapp_onboarding:reject app/run"},
		},
		{
			name: "deployment security gate",
			item: map[string]any{"id": "run", "appId": "app", "progressStatus": "WAITING", "stages": []any{
				map[string]any{"key": "SECURITY", "status": "WAITING", "details": map[string]any{"awaitingApproval": true}},
			}},
			commands: []string{"harness execute vibeapp_deployment:approve app/run --gate security", "harness execute vibeapp_deployment:reject app/run --gate security"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			output := renderVibeRunDetailForTest(t, test.item)
			for _, command := range test.commands {
				if !strings.Contains(output, command+"\n") {
					t.Errorf("output missing exact command %q:\n%s", command, output)
				}
			}
		})
	}
}

func TestFormatVibeRunDetailFailure(t *testing.T) {
	output := renderVibeRunDetailForTest(t, map[string]any{
		"id": "run", "appId": "app", "progressStatus": "FAILED", "previewReady": false,
		"failure": nil,
		"stages": []any{map[string]any{
			"key": "BUILD", "status": "FAILED", "failure": map[string]any{"shortSummary": "build failed", "suggestedFix": "fix the package"},
		}},
	})
	normalized := strings.Join(strings.Fields(output), " ")
	for _, expected := range []string{"Failure: build failed", "Suggested fix: fix the package", "Preview Ready: false"} {
		if !strings.Contains(normalized, expected) {
			t.Errorf("output missing %q:\n%s", expected, output)
		}
	}
}

func TestFormatVibeRunDetailRunningFollowCommand(t *testing.T) {
	output := renderVibeRunDetailForTest(t, map[string]any{
		"id": "run", "appId": "app", "progressStatus": "RUNNING", "stages": []any{},
	})
	if !strings.Contains(output, "harness get vibeapp_deployment:log app/run --follow\n") {
		t.Fatalf("follow command missing:\n%s", output)
	}
}
