// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
)

func TestCoverageRepositoryPathResolver_AmbiguousDroppedInFullFailsInPatch(t *testing.T) {
	tree := env.NewTree([]string{
		"a/com/example/Foo.java",
		"b/com/example/Foo.java",
	})

	full := NewRepositoryPathResolver(RepositoryPathOptions{Tree: tree})
	choice, err := full.Resolve("com/example/Foo.java")
	if err != nil {
		t.Fatalf("full mode error = %v, want nil (ambiguous files are dropped, not failed)", err)
	}
	if choice != "" {
		t.Fatalf("full mode choice = %q, want \"\" (dropped)", choice)
	}

	patch := NewRepositoryPathResolver(RepositoryPathOptions{Tree: tree, Patch: true})
	if _, err := patch.Resolve("com/example/Foo.java"); err == nil {
		t.Fatal("patch mode error = nil, want error for an ambiguous match")
	}
}

func TestCoverageRepositoryPathResolver_BasenameOnlyUniqueMatchRefused(t *testing.T) {
	tree := env.NewTree([]string{"pkg/bar.go"})

	full := NewRepositoryPathResolver(RepositoryPathOptions{Tree: tree})
	choice, err := full.Resolve("bar.go")
	if err != nil {
		t.Fatalf("full mode error = %v", err)
	}
	if choice != "bar.go" {
		t.Fatalf("full mode choice = %q, want the stored bare name %q (basename-only match refused)", choice, "bar.go")
	}

	patch := NewRepositoryPathResolver(RepositoryPathOptions{Tree: tree, Patch: true})
	if _, err := patch.Resolve("bar.go"); err == nil {
		t.Fatal("patch mode error = nil, want error for a basename-only match")
	}
}

func TestCoverageRepositoryPathResolver_TIAcceptsBasenameOnlyMatch(t *testing.T) {
	tree := env.NewTree([]string{"app/calc.go"})
	for _, patch := range []bool{false, true} {
		paths := NewRepositoryPathResolver(RepositoryPathOptions{Tree: tree, PathRules: PathRules{AllowBasenameMatch: true}, Patch: patch})
		got, err := paths.Resolve("calc.go")
		if err != nil || got != "app/calc.go" {
			t.Errorf("patch=%v: Resolve() = %q, %v, want %q", patch, got, err, "app/calc.go")
		}
	}
}

func TestCoverageRepositoryPathResolver_StopOnManifestMiss(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree := env.NewTree([]string{"svc/package.json", "other/pkg/foo.go"})
	tests := []struct {
		name string
		stop bool
		want string
	}{
		{name: "miss under the manifest stays unresolved", stop: true, want: "pkg/foo.go"},
		{name: "miss under the manifest falls back to a unique suffix", stop: false, want: "other/pkg/foo.go"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			paths := NewRepositoryPathResolver(RepositoryPathOptions{
				Tree:      tree,
				GitRoot:   root,
				HintDirs:  []string{filepath.Join(root, "svc")},
				PathRules: PathRules{StopOnManifestMiss: tt.stop},
			})
			got, err := paths.Resolve("pkg/foo.go")
			if err != nil || got != tt.want {
				t.Errorf("Resolve() = %q, %v, want %q", got, err, tt.want)
			}
		})
	}
}

func TestCoverageRepositoryPathResolver_SelectCandidates(t *testing.T) {
	roots := []string{"", "src/main/java", "src/test/java"}
	tests := []struct {
		name     string
		tracked  []string
		raw      string
		hint     PathHint
		patch    bool
		wantPath string // "" when the file is skipped
		wantErr  bool
	}{
		{
			name:     "cobertura first tracked source wins",
			tracked:  []string{"first/pkg/Foo.cs", "second/pkg/Foo.cs"},
			raw:      "Foo.cs",
			hint:     PathHint{Candidates: []string{"first/pkg/Foo.cs", "second/pkg/Foo.cs"}},
			wantPath: "first/pkg/Foo.cs",
		},
		{
			name:     "jacoco qualified exact match wins",
			tracked:  []string{"moduleA/src/main/java/com/example/Foo.java", "moduleB/src/main/java/com/example/Foo.java"},
			raw:      "com/example/Foo.java",
			hint:     PathHint{Module: "moduleA", SourceRoots: roots},
			wantPath: "moduleA/src/main/java/com/example/Foo.java",
		},
		{
			name:    "jacoco ambiguous source root is skipped in full mode",
			tracked: []string{"moduleA/src/main/java/com/example/Foo.java", "moduleB/src/main/java/com/example/Foo.java"},
			raw:     "com/example/Foo.java",
			hint:    PathHint{SourceRoots: roots},
		},
		{
			name:    "jacoco ambiguous source root fails patch",
			tracked: []string{"moduleA/src/main/java/com/example/Foo.java", "moduleB/src/main/java/com/example/Foo.java"},
			raw:     "com/example/Foo.java",
			hint:    PathHint{SourceRoots: roots},
			patch:   true,
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolver := NewRepositoryPathResolver(RepositoryPathOptions{
				Tree:  env.NewTree(tt.tracked),
				Patch: tt.patch,
			})
			choice, err := resolver.Select(tt.raw, tt.hint)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Select() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			if choice.Path != tt.wantPath || choice.Skip != (tt.wantPath == "") {
				t.Fatalf("Select() = %+v, want path %q", choice, tt.wantPath)
			}
		})
	}
}

func TestCoverageRepositoryPathResolver_CoberturaSourceCandidatesTryInOrder(t *testing.T) {
	tree := env.NewTree([]string{"src/main/pkg/Foo.cs"})
	resolver := NewRepositoryPathResolver(RepositoryPathOptions{Tree: tree})

	choice, err := resolver.Select("Foo.cs", PathHint{Candidates: []string{"other/pkg/Foo.cs", "src/main/pkg/Foo.cs"}})
	if err != nil {
		t.Fatalf("Select() error = %v", err)
	}
	if choice.Path != "src/main/pkg/Foo.cs" {
		t.Fatalf("choice.Path = %q, want src/main/pkg/Foo.cs (first untracked candidate skipped)", choice.Path)
	}
}

func TestCoverageRepositoryPathResolver_ProductionSourceRootWinsOverTestRoot(t *testing.T) {
	// The production root is listed before the test root, and matchSourceRoot
	// stops at the first unique match, so it must never fall through to the test root.
	tree := env.NewTree([]string{
		"moduleA/src/main/java/com/example/Foo.java",
		"moduleA/src/test/java/com/example/Foo.java",
	})
	resolver := NewRepositoryPathResolver(RepositoryPathOptions{Tree: tree})

	choice, err := resolver.Select("com/example/Foo.java", PathHint{SourceRoots: []string{"", "src/main/java", "src/test/java"}})
	if err != nil {
		t.Fatalf("Select() error = %v", err)
	}
	if choice.Skip || choice.Path != "moduleA/src/main/java/com/example/Foo.java" {
		t.Fatalf("choice = %+v, want the production source root, not the test root", choice)
	}
}

func TestCoverageRepositoryPathResolver_ManifestPrefixRejectsParentTraversal(t *testing.T) {
	tree := env.NewTree([]string{"pkg.json", "sub/pkg/foo.js"})
	resolver := &RepositoryPathResolver{
		opts:         RepositoryPathOptions{Tree: tree},
		choices:      make(map[string]cachedChoice),
		manifestRels: []string{"../escape"},
	}
	if exact, err := resolver.matchManifestPrefixes("foo.js", "foo.js", []string{"../escape"}); err != nil || exact != "" {
		t.Fatalf("matchManifestPrefixes() = (%q, %v), want (\"\", nil) when the manifest dir escapes the repo", exact, err)
	}
}

func TestCoverageRepositoryPathResolver_GoModuleResolvesImportPath(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/app\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "pkg", "foo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "foo", "bar.go"), []byte("package foo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	tree := env.NewTree([]string{"go.mod", "pkg/foo/bar.go"})
	resolver := NewRepositoryPathResolver(RepositoryPathOptions{
		Tree:      tree,
		GitRoot:   root,
		PathRules: PathRules{StopOnManifestMiss: true},
	})

	choice, err := resolver.Resolve("example.com/app/pkg/foo/bar.go")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if choice != "pkg/foo/bar.go" {
		t.Fatalf("choice = %q, want pkg/foo/bar.go (import path resolved via go.mod module name)", choice)
	}
}
