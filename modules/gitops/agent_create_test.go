// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

func TestValidateAgentCreateInput(t *testing.T) {
	tests := []struct {
		name    string
		flags   map[string]any
		set     map[string]string
		wantErr string
	}{
		{"plain set", nil, map[string]string{"namespace": "argocd"}, ""},
		{"file only", map[string]any{"file": "a.yaml"}, nil, ""},
		{"file with set", map[string]any{"file": "a.yaml"}, map[string]string{"ha": "true"}, "cannot be combined"},
		{"dr pair", nil, map[string]string{"dr_id": "d", "dr_type": "primary"}, ""},
		{"dr_id alone", nil, map[string]string{"dr_id": "d"}, "given together"},
		{"dr_type alone", nil, map[string]string{"dr_type": "primary"}, "given together"},
		{"install and no-install", map[string]any{"install": "helm", "no-install": true}, nil, "cannot be combined"},
		{"unsupported install method", map[string]any{"install": "docker"}, nil, "invalid --install"},
		{"helm install", map[string]any{"install": "helm"}, nil, ""},
		{"yaml install", map[string]any{"install": "yaml"}, nil, ""},
		{"operator install", map[string]any{"install": "operator"}, nil, ""},
		{"apply without install", map[string]any{"apply": true}, nil, "--apply requires"},
		{"apply with helm", map[string]any{"install": "helm", "apply": true}, nil, "--apply requires"},
		{"apply with yaml", map[string]any{"install": "yaml", "apply": true}, nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateAgentCreateInput(&cmdctx.Ctx{FlagValues: tt.flags, SetArgs: tt.set})
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}
