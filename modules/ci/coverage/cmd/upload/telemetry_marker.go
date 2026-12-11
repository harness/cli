// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package upload

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/harness/cli/v3/pkg/hlog"
)

const telemetryFileEnv = "HARNESS_COVERAGE_TELEMETRY_FILE"

// telemetryMarker is read by the CI addon and lite-engine and forwarded to
// ci_built; keep the JSON keys in sync with them.
type telemetryMarker struct {
	Uploaded    bool   `json:"uploaded"`
	ReportCount int    `json:"report_count"`
	UploadedAt  int64  `json:"uploaded_at"`
	Provider    string `json:"provider"`
	Owner       string `json:"owner"`
	Identifier  string `json:"identifier"`
	Commit      string `json:"commit"`
}

// writeTelemetryMarker is best-effort: telemetry must never fail an upload.
// The marker is per step, so a step that uploads several times adds to the
// count of the earlier uploads instead of replacing it.
func writeTelemetryMarker(params *uploadParams, uploaded int) {
	path := strings.TrimSpace(os.Getenv(telemetryFileEnv))
	if path == "" || uploaded < 1 {
		return
	}
	m := telemetryMarker{
		Uploaded:    true,
		ReportCount: uploaded + previousReportCount(path),
		UploadedAt:  time.Now().UnixMilli(),
		Provider:    strings.ToLower(params.provider),
		Owner:       params.owner,
		Identifier:  params.identifier,
		Commit:      params.commitID,
	}
	if err := writeMarkerFile(path, m); err != nil {
		hlog.Warn("failed to write coverage telemetry marker", "path", path, "err", err)
	}
}

func previousReportCount(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	var prev telemetryMarker
	if json.Unmarshal(data, &prev) != nil || prev.ReportCount < 0 {
		return 0
	}
	return prev.ReportCount
}

func writeMarkerFile(path string, m telemetryMarker) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("path must be absolute: %q", path)
	}
	payload, err := json.Marshal(m)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".coverage-telemetry-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// The step container runs the CLI as root, but the lite-engine container
	// reads the marker as the harness user, so the file must be world-readable.
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
