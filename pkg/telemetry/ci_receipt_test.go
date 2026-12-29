// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package telemetry

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/harness/cli/v3/pkg/hbase"
)

func TestStartCIReceiptGating(t *testing.T) {
	tests := []struct {
		name       string
		handoff    string
		pipelineID string
		stageID    string
		wantFiles  int
	}{
		{name: "missing handoff", pipelineID: "pipeline"},
		{name: "relative handoff", handoff: "relative", pipelineID: "pipeline"},
		{name: "missing CI signal", handoff: "absolute"},
		{name: "blank CI signals", handoff: "absolute", pipelineID: " ", stageID: " "},
		{name: "pipeline signal", handoff: "absolute", pipelineID: "pipeline", wantFiles: 1},
		{name: "stage signal", handoff: "absolute", stageID: "stage", wantFiles: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			annotationsFile := ""
			if tt.handoff == "absolute" {
				annotationsFile = filepath.Join(dir, "annotations.json")
			} else if tt.handoff == "relative" {
				annotationsFile = "annotations.json"
			}
			t.Setenv(ciAnnotationsFileEnv, annotationsFile)
			t.Setenv(hbase.EnvPipelineID, tt.pipelineID)
			t.Setenv(ciStageIDEnv, tt.stageID)

			StartCIReceipt()

			files, err := filepath.Glob(filepath.Join(dir, "annotations.json"+ciReceiptDirSuffix, "receipt-*.json"))
			if err != nil {
				t.Fatal(err)
			}
			if len(files) != tt.wantFiles {
				t.Fatalf("got %d receipts %v, want %d", len(files), files, tt.wantFiles)
			}
			if tt.wantFiles == 1 {
				receipt := decodeCIReceipt(t, files[0])
				if receipt.CLITelemetryData == nil || !receipt.CLITelemetryData.HarnessCLIUsed {
					t.Fatalf("unified CLI usage missing: %+v", receipt)
				}
				if _, err := os.Stat(annotationsFile); !os.IsNotExist(err) {
					t.Fatalf("telemetry-only receipt must not create the annotations file: %v", err)
				}
			}
		})
	}
}

func TestCIReceiptJSONFieldNames(t *testing.T) {
	data, err := json.Marshal(CIReceipt{CLITelemetryData: &CLITelemetryData{HarnessCLIUsed: true}})
	if err != nil {
		t.Fatal(err)
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatal(err)
	}
	assertJSONKeys(t, top, "cli_telemetry_data")

	var cli map[string]json.RawMessage
	if err := json.Unmarshal(top["cli_telemetry_data"], &cli); err != nil {
		t.Fatal(err)
	}
	assertJSONKeys(t, cli, "harness_cli_used")
}

func TestStartCIReceiptWritesUniqueAtomicFiles(t *testing.T) {
	dir := t.TempDir()
	annotationsFile := filepath.Join(dir, "annotations.json")
	t.Setenv(ciAnnotationsFileEnv, annotationsFile)
	t.Setenv(hbase.EnvPipelineID, "pipeline")
	t.Setenv(ciStageIDEnv, "")

	StartCIReceipt()
	StartCIReceipt()

	files, err := filepath.Glob(filepath.Join(annotationsFile+ciReceiptDirSuffix, "receipt-*.json"))
	if err != nil || len(files) != 2 {
		t.Fatalf("got receipts %v, err %v; want two unique files", files, err)
	}
	for _, path := range files {
		receipt := decodeCIReceipt(t, path)
		if receipt.CLITelemetryData == nil || !receipt.CLITelemetryData.HarnessCLIUsed {
			t.Fatalf("unified CLI usage missing: %+v", receipt)
		}
	}
	leftovers, err := filepath.Glob(filepath.Join(annotationsFile+ciReceiptDirSuffix, "receipt-*.tmp"))
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("temporary receipt files remain: %v (err %v)", leftovers, err)
	}
}

func decodeCIReceipt(t *testing.T, path string) CIReceipt {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var receipt CIReceipt
	if err := json.Unmarshal(data, &receipt); err != nil {
		t.Fatalf("invalid receipt %s: %v", data, err)
	}
	return receipt
}

func assertJSONKeys(t *testing.T, fields map[string]json.RawMessage, want ...string) {
	t.Helper()
	got := slices.Sorted(maps.Keys(fields))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("JSON keys = %v, want exactly %v", got, want)
	}
}
