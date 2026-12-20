// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

func TestAgentUpdateFileMutations(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		want    []string
		wantErr string
	}{
		{"description and tags", "description: d\ntags:\n  b: \"2\"\n  a: \"1\"\n", []string{"description=d", "tags.a=1", "tags.b=2"}, ""},
		{"empty description is a clear", "description: \"\"\n", []string{"description="}, ""},
		{"create-only key", "description: d\nmetadata:\n  namespace: x\n", nil, "only accepts description and tags (got: [metadata])"},
		{"nothing to update", "{}\n", nil, "nothing to update"},
		{"non-string tag", "tags:\n  a: 1\n", nil, `tag "a" must be a string`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "a.yaml")
			if err := os.WriteFile(file, []byte(tt.body), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx := &cmdctx.Ctx{FlagValues: map[string]any{"file": file}}
			ops, err := agentUpdateFileMutations(ctx, file)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, op := range ops {
				got = append(got, op.Raw)
			}
			if strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("ops = %v, want %v", got, tt.want)
			}
		})
	}
}
