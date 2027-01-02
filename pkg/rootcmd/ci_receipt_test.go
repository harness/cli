// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package rootcmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"

	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/registry"
)

func TestSetupRootCommandsWriteCIReceipt(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*cobra.Command)
	}{
		{name: "main and in-process modules", setup: func(root *cobra.Command) {
			SetupAndExecuteRootCmd(root, registry.New())
		}},
		{name: "external plugin root", setup: func(root *cobra.Command) {
			SetupAndExecutePluginRootCmd(root, registry.New(), "test", nil)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			annotationsFile := filepath.Join(t.TempDir(), "annotations.json")
			t.Setenv("HARNESS_ANNOTATIONS_FILE", annotationsFile)
			t.Setenv(hbase.EnvPipelineID, "pipeline")
			t.Setenv(hbase.EnvNoTelemetry, "")
			t.Setenv(hbase.EnvCLIHome, t.TempDir())
			executed := false
			root := &cobra.Command{Use: "harness", RunE: func(*cobra.Command, []string) error {
				executed = true
				return nil
			}}
			root.SetArgs([]string{})

			tt.setup(root)

			if !executed {
				t.Fatal("root command was not executed")
			}
			assertHarnessCLIReceipt(t, annotationsFile)
		})
	}
}

func TestExecuteRootWritesCIReceiptForUnsuccessfulInvocation(t *testing.T) {
	annotationsFile := filepath.Join(t.TempDir(), "annotations.json")
	t.Setenv("HARNESS_ANNOTATIONS_FILE", annotationsFile)
	t.Setenv(hbase.EnvPipelineID, "pipeline")
	t.Setenv(hbase.EnvNoTelemetry, "")
	preRunCalled := false
	commandErr := errors.New("command failed")
	root := &cobra.Command{
		Use: "harness",
		PersistentPreRunE: func(*cobra.Command, []string) error {
			preRunCalled = true
			return nil
		},
		RunE: func(*cobra.Command, []string) error {
			return commandErr
		},
	}

	root.SetArgs([]string{})
	if err := executeRoot(root); !errors.Is(err, commandErr) {
		t.Fatalf("got error %v, want the original command error", err)
	}
	if !preRunCalled {
		t.Fatal("existing persistent pre-run hook was not preserved")
	}
	assertHarnessCLIReceipt(t, annotationsFile)
}

func TestExecuteRootIgnoresReceiptWriteFailure(t *testing.T) {
	dir := t.TempDir()
	blockingFile := filepath.Join(dir, "blocking-file")
	if err := os.WriteFile(blockingFile, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HARNESS_ANNOTATIONS_FILE", filepath.Join(blockingFile, "annotations.json"))
	t.Setenv(hbase.EnvPipelineID, "pipeline")
	executed := false
	root := &cobra.Command{Use: "harness", RunE: func(*cobra.Command, []string) error {
		executed = true
		return nil
	}}
	root.SetArgs([]string{})

	if err := executeRoot(root); err != nil {
		t.Fatalf("receipt failure changed the command result: %v", err)
	}
	if !executed {
		t.Fatal("receipt failure prevented command execution")
	}
}

func assertHarnessCLIReceipt(t *testing.T, annotationsFile string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(annotationsFile+".telemetry", "receipt-*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("got receipts %v, err %v; want one", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"cli_telemetry_data":{"harness_cli_used":true}}`
	if string(data) != want {
		t.Fatalf("receipt = %s, want exactly %s", data, want)
	}
}
