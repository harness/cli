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
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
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
	return file.Close()
}
