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
	ciStageIDEnv         = "HARNESS_STAGE_ID"
	ciReceiptDirSuffix   = ".telemetry"
)

type CIReceipt struct {
	CLITelemetryData *CLITelemetryData `json:"cli_telemetry_data,omitempty"`
}

type CLITelemetryData struct {
	HarnessCLIUsed bool `json:"harness_cli_used,omitempty"`
}

// StartCIReceipt records unified CLI usage immediately so a failed command is
// still reported.
func StartCIReceipt() {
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
	if strings.TrimSpace(os.Getenv(hbase.EnvPipelineID)) == "" && strings.TrimSpace(os.Getenv(ciStageIDEnv)) == "" {
		return ""
	}
	return annotationsFile + ciReceiptDirSuffix
}

func writeCIReceiptFile(dir string, receipt CIReceipt) error {
	payload, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "receipt-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	path := strings.TrimSuffix(tmp.Name(), ".tmp") + ".json"
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
