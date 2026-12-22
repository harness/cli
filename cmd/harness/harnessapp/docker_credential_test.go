// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package harnessapp

import (
	"reflect"
	"testing"
)

func TestDockerCredentialArgs(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{name: "empty", args: nil, want: nil},
		{name: "harness", args: []string{"harness", "version"}, want: []string{"harness", "version"}},
		{name: "helper", args: []string{"docker-credential-harness", "get"}, want: []string{"docker-credential-harness", "auth", "docker-helper", "get"}},
		{name: "executable suffix", args: []string{"/opt/harness/Docker-Credential-Harness.EXE", "list"}, want: []string{"/opt/harness/Docker-Credential-Harness.EXE", "auth", "docker-helper", "list"}},
		{name: "Unix path", args: []string{"/opt/harness/docker-credential-harness", "erase"}, want: []string{"/opt/harness/docker-credential-harness", "auth", "docker-helper", "erase"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := dockerCredentialArgs(tt.args); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("dockerCredentialArgs() = %q, want %q", got, tt.want)
			}
		})
	}
}
