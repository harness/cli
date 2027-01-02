// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package telemetry

import (
	"errors"
	"os"
	"path/filepath"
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
		{name: "missing pipeline signal", handoff: "absolute"},
		{name: "blank pipeline signal", handoff: "absolute", pipelineID: " "},
		{name: "stage only", handoff: "absolute", stageID: "stage"},
		{name: "pipeline signal", handoff: "absolute", pipelineID: "pipeline", wantFiles: 1},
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
			t.Setenv(hbase.EnvNoTelemetry, "")
			t.Setenv("HARNESS_STAGE_ID", tt.stageID)

			StartCIReceipt()

			files, err := filepath.Glob(filepath.Join(dir, "annotations.json"+ciReceiptDirSuffix, "receipt-*.json"))
			if err != nil {
				t.Fatal(err)
			}
			if len(files) != tt.wantFiles {
				t.Fatalf("got %d receipts %v, want %d", len(files), files, tt.wantFiles)
			}
			if tt.wantFiles == 1 {
				assertCIReceipt(t, files[0])
				if _, err := os.Stat(annotationsFile); !os.IsNotExist(err) {
					t.Fatalf("telemetry-only receipt must not create the annotations file: %v", err)
				}
			}
		})
	}
}

func TestStartCIReceiptWritesUniqueFiles(t *testing.T) {
	dir := t.TempDir()
	annotationsFile := filepath.Join(dir, "annotations.json")
	t.Setenv(ciAnnotationsFileEnv, annotationsFile)
	t.Setenv(hbase.EnvPipelineID, "pipeline")
	t.Setenv(hbase.EnvNoTelemetry, "")
	t.Setenv("HARNESS_STAGE_ID", "stage")

	StartCIReceipt()
	StartCIReceipt()

	files, err := filepath.Glob(filepath.Join(annotationsFile+ciReceiptDirSuffix, "receipt-*.json"))
	if err != nil || len(files) != 2 {
		t.Fatalf("got receipts %v, err %v; want two unique files", files, err)
	}
	for _, path := range files {
		assertCIReceipt(t, path)
	}
}

func TestStartCIReceiptHonorsOptOut(t *testing.T) {
	for _, tt := range []struct{ name, env, config string }{
		{name: "environment", env: "1"},
		{name: "config", config: "disable_telemetry: true\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			annotationsFile := filepath.Join(dir, "annotations.json")
			t.Setenv(ciAnnotationsFileEnv, annotationsFile)
			t.Setenv(hbase.EnvPipelineID, "pipeline")
			t.Setenv(hbase.EnvNoTelemetry, tt.env)
			t.Setenv(hbase.EnvCLIHome, dir)
			if err := os.WriteFile(filepath.Join(dir, hbase.ConfigFileName), []byte(tt.config), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { SetDisabled(false) })

			Init()()
			StartCIReceipt()

			if _, err := os.Stat(annotationsFile + ciReceiptDirSuffix); !os.IsNotExist(err) {
				t.Fatalf("opt-out must not create the receipt directory: %v", err)
			}
		})
	}
}

func TestWriteCIReceiptFileCreateFailure(t *testing.T) {
	wantErr := errors.New("create failed")
	original := createCIReceiptTemp
	createCIReceiptTemp = func(string, string) (*os.File, error) { return nil, wantErr }
	t.Cleanup(func() { createCIReceiptTemp = original })

	err := writeCIReceiptFile(t.TempDir(), CIReceipt{})
	if !errors.Is(err, wantErr) {
		t.Fatalf("got error %v, want %v", err, wantErr)
	}
}

func TestWriteCIReceiptFileWriteFailure(t *testing.T) {
	dir := t.TempDir()
	original := createCIReceiptTemp
	createCIReceiptTemp = func(dir, _ string) (*os.File, error) {
		path := filepath.Join(dir, "receipt-failed.json")
		if err := os.WriteFile(path, []byte("partial"), 0o600); err != nil {
			return nil, err
		}
		return os.Open(path)
	}
	t.Cleanup(func() { createCIReceiptTemp = original })

	if err := writeCIReceiptFile(dir, CIReceipt{}); err == nil {
		t.Fatal("got nil error, want write failure")
	}
	if _, err := os.Stat(filepath.Join(dir, "receipt-failed.json")); !os.IsNotExist(err) {
		t.Fatalf("partial receipt was not removed: %v", err)
	}
}

func assertCIReceipt(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"cli_telemetry_data":{"harness_cli_used":true}}`
	if string(data) != want {
		t.Fatalf("receipt = %s, want exactly %s", data, want)
	}
}
