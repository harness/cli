// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"testing"

	"github.com/harness/cli/v3/modules/ci/coverage/repopath"
)

func TestNewCoverageParser(t *testing.T) {
	for _, format := range []string{
		FormatGo, FormatLCOV, FormatJacoco,
		FormatClover, FormatCobertura, FormatCoveralls,
	} {
		if _, err := NewParser(format); err != nil {
			t.Errorf("NewParser(%q) = %v, want nil error", format, err)
		}
	}

	for _, format := range []string{"unknown", ""} {
		if _, err := NewParser(format); err == nil {
			t.Errorf("NewParser(%q) = nil error, want error", format)
		}
	}
}

func TestParserPathRules(t *testing.T) {
	tests := []struct {
		format string
		want   repopath.Rules
	}{
		{format: FormatGo, want: repopath.Rules{StopOnManifestMiss: true}},
		{format: FormatTIRunner, want: repopath.Rules{AllowBasenameMatch: true}},
		{format: FormatLCOV},
		{format: FormatJacoco},
		{format: FormatClover},
		{format: FormatCobertura},
		{format: FormatCoveralls},
	}
	for _, tt := range tests {
		t.Run(tt.format, func(t *testing.T) {
			parser, err := NewParser(tt.format)
			if err != nil {
				t.Fatal(err)
			}
			if got := parser.PathRules(); got != tt.want {
				t.Errorf("%s parser PathRules() = %+v, want %+v", tt.format, got, tt.want)
			}
		})
	}
}
