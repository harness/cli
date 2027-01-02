// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/hlog"
)

const (
	ciAnnotationsFileEnv = "HARNESS_ANNOTATIONS_FILE"
	ciReceiptDirSuffix   = ".telemetry"
)

var createCIReceiptTemp = os.CreateTemp

type CIReceipt struct {
	CLITelemetryData *CLITelemetryData `json:"cli_telemetry_data,omitempty"`
}

type CLITelemetryData struct {
	HarnessCLIUsed bool `json:"harness_cli_used,omitempty"`
}

// StartCIReceipt records unified CLI usage immediately so a failed command is
// still reported.
func StartCIReceipt() {
	if Disabled() {
		return
	}
	dir := ciReceiptDirectoryFromEnv()
	if dir == "" {
		return
	}
	receipt := CIReceipt{CLITelemetryData: &CLITelemetryData{HarnessCLIUsed: true}}
	if err := writeCIReceiptFile(dir, receipt); err != nil {
		hlog.Debug("failed to write CI telemetry receipt", "err", err)
	}
}

func ciReceiptDirectoryFromEnv() string {
	annotationsFile := strings.TrimSpace(os.Getenv(ciAnnotationsFileEnv))
	if annotationsFile == "" || !filepath.IsAbs(annotationsFile) {
		return ""
	}
	if strings.TrimSpace(os.Getenv(hbase.EnvPipelineID)) == "" {
		return ""
	}
	return annotationsFile + ciReceiptDirSuffix
}

func writeCIReceiptFile(dir string, receipt CIReceipt) (err error) {
	payload, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	// The engine may read as another user, so permissions must not depend on the umask.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Chmod fails if another user created the directory, which may still be writable.
	if err := os.Chmod(dir, 0o755); err != nil {
		hlog.Debug("failed to set CI telemetry directory permissions", "err", err)
	}
	file, err := createCIReceiptTemp(dir, "receipt-*.json")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(file.Name())
		}
	}()
	if _, err = file.Write(payload); err != nil {
		_ = file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	return os.Chmod(file.Name(), 0o644)
}
