// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package upload

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteTelemetryMarker(t *testing.T) {
	params := &uploadParams{provider: "GitHub", owner: "o", identifier: "r", commitID: "abc"}
	path := filepath.Join(t.TempDir(), "sub", "m.json")

	t.Setenv(telemetryFileEnv, "")
	writeTelemetryMarker(params, 2)

	t.Setenv(telemetryFileEnv, path)
	writeTelemetryMarker(params, 0)
	if _, err := os.Stat(path); err == nil {
		t.Fatal("marker written with zero uploads")
	}

	t.Setenv(telemetryFileEnv, "relative.json")
	writeTelemetryMarker(params, 1)
	if _, err := os.Stat("relative.json"); err == nil {
		_ = os.Remove("relative.json")
		t.Fatal("marker written to relative path")
	}

	t.Setenv(telemetryFileEnv, path)
	writeTelemetryMarker(params, 2)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m telemetryMarker
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if !m.Uploaded || m.ReportCount != 2 || m.Provider != "github" || m.Owner != "o" ||
		m.Identifier != "r" || m.Commit != "abc" || m.UploadedAt == 0 {
		t.Fatalf("unexpected marker %+v", m)
	}
}

func TestWriteTelemetryMarkerAccumulates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.json")
	t.Setenv(telemetryFileEnv, path)
	read := func() telemetryMarker {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var m telemetryMarker
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	writeTelemetryMarker(&uploadParams{provider: "github", commitID: "a"}, 2)
	writeTelemetryMarker(&uploadParams{provider: "gitlab", commitID: "b"}, 1)
	if m := read(); m.ReportCount != 3 || m.Provider != "gitlab" || m.Commit != "b" {
		t.Fatalf("second upload in a step must add to the first: %+v", m)
	}

	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTelemetryMarker(&uploadParams{provider: "github"}, 1)
	if m := read(); m.ReportCount != 1 {
		t.Fatalf("corrupt previous marker must be ignored: %+v", m)
	}
}
