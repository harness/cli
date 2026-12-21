// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/format"
)

const vibeRunDetailFormatterID = "vibe_run_detail"

type vibeRunExecution struct {
	ExecutionID        string `json:"executionId"`
	PipelineIdentifier string `json:"pipelineIdentifier"`
	URL                string `json:"url"`
	StartedAt          string `json:"startedAt"`
}

type vibeRunRepository struct {
	SourceType    string `json:"sourceType"`
	Provider      string `json:"provider"`
	RepositoryURL string `json:"repositoryUrl"`
	Ref           string `json:"ref"`
	BranchName    string `json:"branchName"`
}

type vibeRunDetail struct {
	ID                string             `json:"id"`
	AppID             string             `json:"appId"`
	SourceID          string             `json:"sourceId"`
	SourceVersionID   string             `json:"sourceVersionId"`
	WorkloadVersionID string             `json:"workloadVersionId"`
	VersionTag        string             `json:"versionTag"`
	VersionNumber     int                `json:"versionNumber"`
	Kind              string             `json:"kind"`
	Status            string             `json:"status"`
	ProgressStatus    string             `json:"progressStatus"`
	AwaitingDecision  bool               `json:"awaitingDecision"`
	PreviewReady      bool               `json:"previewReady"`
	CreatedBy         string             `json:"createdBy"`
	CreatedAt         string             `json:"createdAt"`
	UpdatedAt         string             `json:"updatedAt"`
	Execution         *vibeRunExecution  `json:"execution"`
	Repository        *vibeRunRepository `json:"repository"`
	Failure           *vibeFailure       `json:"failure"`
	Stages            []vibeRunStage     `json:"stages"`
}

func formatVibeRunDetail(w io.Writer, d cmdctx.DataAccessor) error {
	var run vibeRunDetail
	if err := decodeInto(d.GetData(), &run); err != nil {
		return fmt.Errorf("parsing run detail: %w", err)
	}
	status := run.ProgressStatus
	if status == "" {
		status = run.Status
	}
	values := []format.LabeledValue{
		{Label: "ID", Value: run.ID},
		{Label: "App ID", Value: run.AppID},
		{Label: "Kind", Value: run.Kind},
		{Label: "Status", Value: status},
		{Label: "Preview Ready", Value: strconv.FormatBool(run.PreviewReady)},
		{Label: "Version Tag", Value: run.VersionTag},
		{Label: "Workload Version ID", Value: run.WorkloadVersionID},
		{Label: "Source ID", Value: run.SourceID},
		{Label: "Source Version ID", Value: run.SourceVersionID},
		{Label: "Created By", Value: run.CreatedBy},
		{Label: "Created", Value: run.CreatedAt},
		{Label: "Updated", Value: run.UpdatedAt},
	}
	if run.VersionNumber > 0 {
		values = append(values, format.LabeledValue{Label: "Version", Value: strconv.Itoa(run.VersionNumber)})
	}
	if run.ProgressStatus != "" && run.Status != "" && run.ProgressStatus != run.Status {
		values = append(values, format.LabeledValue{Label: "Record Status", Value: run.Status})
	}
	if run.AwaitingDecision {
		values = append(values, format.LabeledValue{Label: "Awaiting Decision", Value: "true"})
	}
	if run.Execution != nil {
		values = append(values,
			format.LabeledValue{Label: "Pipeline", Value: run.Execution.PipelineIdentifier},
			format.LabeledValue{Label: "Execution ID", Value: run.Execution.ExecutionID},
			format.LabeledValue{Label: "Execution URL", Value: run.Execution.URL},
			format.LabeledValue{Label: "Execution Started", Value: run.Execution.StartedAt},
		)
	}
	if run.Repository != nil {
		values = append(values,
			format.LabeledValue{Label: "Source Type", Value: run.Repository.SourceType},
			format.LabeledValue{Label: "Source Provider", Value: run.Repository.Provider},
			format.LabeledValue{Label: "Source Repository URL", Value: run.Repository.RepositoryURL},
			format.LabeledValue{Label: "Source Ref", Value: run.Repository.Ref},
			format.LabeledValue{Label: "Source Branch", Value: run.Repository.BranchName},
		)
	}
	values = append(values, format.LabeledValue{Label: "Stages", Value: strconv.Itoa(len(run.Stages))})
	writeVibeLabeledValues(w, values)

	newVibeProgressPrinter(w).Print(&vibeRunStatus{Stages: run.Stages})
	for _, stage := range run.Stages {
		if stage.Key == "SECURITY" {
			writeVibeSecuritySummary(w, stage.Details)
		}
	}
	printVibeRunFailure(w, &vibeRunStatus{Failure: run.Failure, Stages: run.Stages})

	owner := vibeRunDeployment
	if run.SourceID != "" || run.SourceVersionID != "" {
		owner = vibeRunOnboarding
	}
	if run.AppID == "" || run.ID == "" {
		return nil
	}
	statusForRun := &vibeRunStatus{Status: status, Stages: run.Stages}
	if gate := vibeRunWaitingGate(statusForRun); gate != "" {
		fmt.Fprintln(w)
		printVibeGateCommands(w, owner, run.AppID, run.ID, gate)
	} else if status == "PENDING" || status == "RUNNING" {
		fmt.Fprintf(w, "\nFollow this run with\nharness get %s:log %s/%s --follow\n", owner.noun(), run.AppID, run.ID)
	}
	return nil
}

func writeVibeSecuritySummary(w io.Writer, details vibeSecurityDetails) {
	if details.Status == "" && details.Scans == nil && details.SecretsFindings == nil && details.Violations == nil {
		return
	}
	values := []format.LabeledValue{{Label: "Security", Value: details.Status}}
	if details.SecretsFindings != nil {
		values = append(values, format.LabeledValue{Label: "Secrets Findings", Value: strconv.Itoa(*details.SecretsFindings)})
	}
	if details.Violations != nil {
		values = append(values, format.LabeledValue{Label: "Violations", Value: strconv.Itoa(len(details.Violations))})
	}
	writeVibeLabeledValues(w, values)
	names := make([]string, 0, len(details.Scans))
	for name := range details.Scans {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		scan := details.Scans[name]
		parts := make([]string, 0, 5)
		if scan.Status != "" {
			parts = append(parts, "status="+scan.Status)
		}
		for _, count := range []struct {
			name  string
			value *int
		}{{"critical", scan.Critical}, {"high", scan.High}, {"medium", scan.Medium}, {"low", scan.Low}} {
			if count.value != nil {
				parts = append(parts, count.name+"="+strconv.Itoa(*count.value))
			}
		}
		if len(parts) > 0 {
			fmt.Fprintf(w, "  %s: %s\n", name, strings.Join(parts, " "))
		}
	}
}
