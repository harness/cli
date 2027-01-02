// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package harnessapp

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/hbase"
)

func TestRunRecordsCIReceiptWhenSpecLoadFails(t *testing.T) {
	if os.Getenv("HARNESSAPP_TEST_RUN") == "1" {
		os.Args = []string{"harness", "version"}
		Run(Options{})
		return
	}
	if runtime.GOOS == "windows" {
		t.Skip("reading a file as a directory reports not-exist on Windows")
	}
	for _, tt := range []struct {
		name, env, config string
		wantReceipts      int
	}{
		{name: "enabled", wantReceipts: 1},
		{name: "environment opt-out", env: "1"},
		{name: "config opt-out", config: "disable_telemetry: true\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			// A regular file in place of the spec directory is unreadable even for root.
			for name, content := range map[string]string{"spec": "", hbase.ConfigFileName: tt.config} {
				if err := os.WriteFile(filepath.Join(home, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			annotationsFile := filepath.Join(home, "annotations.json")
			cmd := exec.Command(os.Args[0], "-test.run=^TestRunRecordsCIReceiptWhenSpecLoadFails$")
			cmd.Env = append(os.Environ(),
				"HARNESSAPP_TEST_RUN=1",
				hbase.EnvCLIHome+"="+home,
				hbase.EnvNoTelemetry+"="+tt.env,
				hbase.EnvPipelineID+"=pipeline",
				"HARNESS_ANNOTATIONS_FILE="+annotationsFile,
			)

			out, err := cmd.CombinedOutput()

			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || !strings.Contains(string(out), "read home spec dir") {
				t.Fatalf("got err %v, output %q; want exit 1 from the spec load", err, out)
			}
			files, err := filepath.Glob(filepath.Join(annotationsFile+".telemetry", "receipt-*.json"))
			if err != nil || len(files) != tt.wantReceipts {
				t.Fatalf("got receipts %v, err %v; want %d", files, err, tt.wantReceipts)
			}
		})
	}
}
