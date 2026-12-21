// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"bytes"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/extractutil"
)

func assertCleanVibeText(t *testing.T, output string) {
	t.Helper()
	for _, unwanted := range []string{"map[", "<nil>"} {
		if strings.Contains(output, unwanted) {
			t.Errorf("output contains %q:\n%s", unwanted, output)
		}
	}
	for _, line := range strings.Split(output, "\n") {
		if strings.HasSuffix(strings.TrimSpace(line), ":") {
			t.Errorf("output contains an empty labeled value %q:\n%s", line, output)
		}
	}
}

func TestFormatVibeSpaceDetail(t *testing.T) {
	item := map[string]any{
		"id": "space", "status": "ACTIVE", "scope": map[string]any{"level": "PROJECT"},
		"account": map[string]any{"identifier": "account"}, "organization": map[string]any{"identifier": "org"},
		"project": map[string]any{"identifier": "project"}, "createdBy": "creator", "createdAt": "created",
		"harnessObjects": []any{
			map[string]any{"entityType": "SERVICE_ACCOUNT", "identifier": "vibe_sat", "purpose": "SAT_SERVICE_ACCOUNT", "scope": "PROJECT", "url": nil},
			map[string]any{"entityType": "PIPELINE", "identifier": "pipeline", "purpose": "COMMON_PIPELINE", "scope": "PROJECT", "url": "https://example.invalid/pipeline"},
		},
	}
	var out bytes.Buffer
	if err := formatVibeSpaceDetail(&out, extractutil.MakeDataAccessor(nil, item)); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"Harness Objects:  2", "SERVICE_ACCOUNT | vibe_sat | SAT_SERVICE_ACCOUNT | PROJECT",
		"URL: https://example.invalid/pipeline", "Project:          project",
	} {
		if !strings.Contains(out.String(), expected) {
			t.Errorf("output missing %q:\n%s", expected, out.String())
		}
	}
	if strings.Count(out.String(), "URL:") != 1 {
		t.Errorf("missing object URL was printed:\n%s", out.String())
	}
	assertCleanVibeText(t, out.String())
}

func TestFormatVibeAppDetailOmitsEmptyFields(t *testing.T) {
	item := map[string]any{
		"id": "app", "spaceId": "space", "identifier": "app-identifier", "name": "App", "description": "",
		"status": "ACTIVE", "size": "", "previewUrl": "https://example.invalid/preview",
		"source":         map[string]any{"id": "source", "repositoryUrl": nil, "branch": "main", "origin": "zip"},
		"versions":       map[string]any{"latestVersion": "v1", "lastDeployedAt": nil},
		"subdomain":      map[string]any{"slug": "slug", "maxLength": 26},
		"latestProgress": map[string]any{"id": nil, "status": nil},
	}
	var out bytes.Buffer
	if err := formatVibeAppDetail(&out, extractutil.MakeDataAccessor(nil, item)); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"Source ID:", "Source Branch:", "Source Origin:", "Subdomain Max Length:  26", "Preview URL:"} {
		if !strings.Contains(out.String(), expected) {
			t.Errorf("output missing %q:\n%s", expected, out.String())
		}
	}
	for _, absent := range []string{"Description:", "Size:", "Source Repository URL:", "Last Deployed At:", "Latest Run ID:", "Latest Run Status:"} {
		if strings.Contains(out.String(), absent) {
			t.Errorf("output contains empty field %q:\n%s", absent, out.String())
		}
	}
	assertCleanVibeText(t, out.String())
}
