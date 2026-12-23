// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import "testing"

func TestCoverageRepoRelativePath(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"backslashes become slashes", `com\example\Foo.java`, "com/example/Foo.java"},
		{"leading dot segments are dropped", "././com/Foo.java", "com/Foo.java"},
		{"leading slashes are dropped", "//com/Foo.java", "com/Foo.java"},
		{"parent segment is rejected", "../Foo.java", ""},
		{"backslash parent segment is rejected", `com\..\Foo.java`, ""},
		{"empty stays empty", "", ""},
		{"current directory is empty", "./", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := repoRelativePath(tt.in); got != tt.want {
				t.Errorf("repoRelativePath(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
