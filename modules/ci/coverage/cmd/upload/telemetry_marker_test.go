// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package upload

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestWriteTelemetryMarkerSkipsZeroCount(t *testing.T) {
	params := &uploadParams{provider: "GitHub", owner: "o", identifier: "r", commitID: "abc"}
	path := filepath.Join(t.TempDir(), "sub", "m.json")
	t.Setenv(telemetryFileEnv, path)

	writeTelemetryMarker(params, 0)

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected no file, stat err = %v", err)
	}
}

func TestWriteTelemetryMarkerIgnoresRelativeEnv(t *testing.T) {
	params := &uploadParams{provider: "GitHub", owner: "o", identifier: "r", commitID: "abc"}
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv(telemetryFileEnv, "relative.json")

	writeTelemetryMarker(params, 1)

	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("a relative path must not create a file in the cwd: %v (err %v)", entries, err)
	}
}

func TestWriteTelemetryMarkerWritesJSON(t *testing.T) {
	params := &uploadParams{provider: "GitHub", owner: "o", identifier: "r", commitID: "abc"}
	path := filepath.Join(t.TempDir(), "sub", "m.json")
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
	if !m.Uploaded || len(m.Targets) != 1 {
		t.Fatalf("unexpected marker %+v", m)
	}
	if got := m.Targets[0]; got.ReportCount != 2 || got.Provider != "github" || got.Owner != "o" ||
		got.Identifier != "r" || got.Commit != "abc" || got.UploadedAt == 0 {
		t.Fatalf("unexpected target %+v", got)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o644 {
			t.Fatalf("marker mode = %v, want 0644 so the reader in another container can open it", info.Mode().Perm())
		}
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".coverage-telemetry-*.tmp"))
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("temp files left behind: %v (err %v)", leftovers, err)
	}
}

func TestWriteTelemetryMarkerJSONKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.json")
	t.Setenv(telemetryFileEnv, path)

	writeTelemetryMarker(&uploadParams{provider: "github", owner: "o", identifier: "r", commitID: "abc"}, 1)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Uploaded *bool            `json:"uploaded"`
		Targets  []map[string]any `json:"targets"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if m.Uploaded == nil || len(m.Targets) != 1 {
		t.Fatalf("lite-engine and the addon read \"uploaded\" and \"targets\": %s", data)
	}
	got := slices.Sorted(maps.Keys(m.Targets[0]))
	want := []string{"commit", "identifier", "owner", "provider", "report_count", "uploaded_at"}
	if !slices.Equal(got, want) {
		t.Fatalf("target keys = %v, want %v; lite-engine and the addon depend on them", got, want)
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

	writeTelemetryMarker(&uploadParams{provider: "github", owner: "o", identifier: "r", commitID: "a"}, 2)
	writeTelemetryMarker(&uploadParams{provider: "GitHub", owner: "o", identifier: "r", commitID: "b"}, 1)
	writeTelemetryMarker(&uploadParams{provider: "github", owner: "o", identifier: "r", commitID: "a"}, 4)
	m := read()
	if len(m.Targets) != 2 {
		t.Fatalf("want one target per repo commit, got %+v", m.Targets)
	}
	if a, b := m.Targets[0], m.Targets[1]; a.Commit != "a" || a.ReportCount != 6 || b.Commit != "b" || b.ReportCount != 1 {
		t.Fatalf("uploads of the same commit must merge and others stay separate: %+v", m.Targets)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTelemetryMarker(&uploadParams{provider: "github"}, 1)
	if m := read(); len(m.Targets) != 1 || m.Targets[0].ReportCount != 1 {
		t.Fatalf("corrupt previous marker must be ignored: %+v", m)
	}
}

func TestTelemetryMarkerAddKeepsLatestUploadTime(t *testing.T) {
	m := telemetryMarker{Targets: []telemetryTarget{{Commit: "a", ReportCount: 1, UploadedAt: 9}}}
	m.add(telemetryTarget{Commit: "a", ReportCount: 1, UploadedAt: 5})
	if got := m.Targets[0]; got.ReportCount != 2 || got.UploadedAt != 9 {
		t.Fatalf("merge must sum counts and keep the latest upload time, got %+v", got)
	}
}

func TestWriteTelemetryMarkerSkipsOversizedMarker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.json")
	t.Setenv(telemetryFileEnv, path)
	writeTelemetryMarker(&uploadParams{provider: "github", commitID: "a"}, 1)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	writeTelemetryMarker(&uploadParams{provider: "github", owner: strings.Repeat("o", maxTelemetryMarkerBytes)}, 1)

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, before) {
		t.Fatalf("an oversized write must leave the previous marker intact:\nbefore %s\nafter  %s", before, after)
	}
}

func TestWriteTelemetryMarkerNormalizesPreviousMarker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.json")
	t.Setenv(telemetryFileEnv, path)
	prev := `{"uploaded":true,"targets":[` +
		`{"provider":"GitHub","owner":"o","identifier":"r","commit":"a","report_count":1},` +
		`{"provider":"github","owner":"o","identifier":"r","commit":"a","report_count":2},` +
		`{"provider":"github","owner":"o","identifier":"r","commit":"zero","report_count":0},` +
		`{"provider":"github","owner":"o","identifier":"r","commit":"neg","report_count":-3}]}`
	if err := os.WriteFile(path, []byte(prev), 0o600); err != nil {
		t.Fatal(err)
	}

	writeTelemetryMarker(&uploadParams{provider: "github", owner: "o", identifier: "r", commitID: "a"}, 1)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m telemetryMarker
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Targets) != 1 || m.Targets[0].ReportCount != 4 {
		t.Fatalf("previous entries must be normalized and merged, invalid ones dropped: %+v", m.Targets)
	}
}

func TestWriteTelemetryMarkerCapsTargets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.json")
	t.Setenv(telemetryFileEnv, path)
	for i := 0; i <= maxTelemetryTargets; i++ {
		writeTelemetryMarker(&uploadParams{provider: "github", commitID: strconv.Itoa(i)}, 1)
	}
	writeTelemetryMarker(&uploadParams{provider: "github", commitID: "0"}, 1)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m telemetryMarker
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Targets) != maxTelemetryTargets || m.Targets[0].ReportCount != 2 {
		t.Fatalf("full marker must drop new targets but still merge known ones: len=%d first=%+v", len(m.Targets), m.Targets[0])
	}
}

func TestWriteMarkerFileCreateDirectoryError(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(parent, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := writeMarkerFile(filepath.Join(parent, "m.json"), telemetryMarker{Uploaded: true})
	if err == nil {
		t.Fatal("writeMarkerFile() succeeded with a regular file as its parent, want error")
	}
}

func TestWriteMarkerFileRenameErrorCleansUp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "m.json")
	if err := os.Mkdir(path, 0o750); err != nil {
		t.Fatal(err)
	}

	err := writeMarkerFile(path, telemetryMarker{Uploaded: true})
	if err == nil {
		t.Fatal("writeMarkerFile() succeeded with a directory as its destination, want rename error")
	}
	leftovers, err := filepath.Glob(filepath.Join(dir, ".coverage-telemetry-*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("temp files left behind after rename failure: %v", leftovers)
	}
}
