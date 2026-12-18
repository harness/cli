// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/harness/cli/v3/modules/ci/coverage/env"
)

func TestCoverageRepositoryPathResolver_AmbiguousDroppedInFullFailsInPatch(t *testing.T) {
	tree := env.NewTree([]string{
		"a/com/example/Foo.java",
		"b/com/example/Foo.java",
	})

	full := NewRepositoryPathResolver(RepositoryPathOptions{Tree: tree, Format: FormatJacoco})
	choice, err := full.Resolve("com/example/Foo.java")
	if err != nil {
		t.Fatalf("full mode error = %v, want nil (ambiguous files are dropped, not failed)", err)
	}
	if choice != "" {
		t.Fatalf("full mode choice = %q, want \"\" (dropped)", choice)
	}

	patch := NewRepositoryPathResolver(RepositoryPathOptions{Tree: tree, Format: FormatJacoco, Patch: true})
	if _, err := patch.Resolve("com/example/Foo.java"); err == nil {
		t.Fatal("patch mode error = nil, want error for an ambiguous match")
	}
}

func TestCoverageRepositoryPathResolver_BasenameOnlyUniqueMatchRefused(t *testing.T) {
	tree := env.NewTree([]string{"pkg/bar.go"})

	full := NewRepositoryPathResolver(RepositoryPathOptions{Tree: tree, Format: FormatGo})
	choice, err := full.Resolve("bar.go")
	if err != nil {
		t.Fatalf("full mode error = %v", err)
	}
	if choice != "bar.go" {
		t.Fatalf("full mode choice = %q, want the stored bare name %q (basename-only match refused)", choice, "bar.go")
	}

	patch := NewRepositoryPathResolver(RepositoryPathOptions{Tree: tree, Format: FormatGo, Patch: true})
	if _, err := patch.Resolve("bar.go"); err == nil {
		t.Fatal("patch mode error = nil, want error for a basename-only match")
	}
}

// Excludes are applied after resolution, so they never change which file a
// coverage path maps to: an excluded pick is dropped, not replaced.
func TestCoverageRepositoryPathResolver_ExcludesDoNotChangeChoice(t *testing.T) {
	tests := []struct {
		name     string
		format   string
		tracked  []string
		raw      string
		extra    []string
		patch    bool
		excludes []string
		wantPath string // "" when the file is skipped
		wantErr  bool
		wantKept bool // after the exclude filter
	}{
		{
			name:     "cobertura first tracked source wins even when excluded",
			format:   FormatCobertura,
			tracked:  []string{"excluded/pkg/Foo.cs", "kept/pkg/Foo.cs"},
			raw:      "Foo.cs",
			extra:    []string{"excluded/pkg/Foo.cs", "kept/pkg/Foo.cs"},
			excludes: []string{"excluded/**"},
			wantPath: "excluded/pkg/Foo.cs",
		},
		{
			name:     "cobertura first tracked source kept when not excluded",
			format:   FormatCobertura,
			tracked:  []string{"excluded/pkg/Foo.cs", "kept/pkg/Foo.cs"},
			raw:      "Foo.cs",
			extra:    []string{"excluded/pkg/Foo.cs", "kept/pkg/Foo.cs"},
			excludes: []string{"other/**"},
			wantPath: "excluded/pkg/Foo.cs",
			wantKept: true,
		},
		{
			name:     "cobertura only source excluded",
			format:   FormatCobertura,
			tracked:  []string{"excluded/pkg/Foo.cs"},
			raw:      "Foo.cs",
			extra:    []string{"excluded/pkg/Foo.cs"},
			excludes: []string{"excluded/**"},
			wantPath: "excluded/pkg/Foo.cs",
		},
		{
			name:     "jacoco qualified exact match wins even when excluded",
			format:   FormatJacoco,
			tracked:  []string{"moduleA/src/main/java/com/example/Foo.java", "moduleB/src/main/java/com/example/Foo.java"},
			raw:      "com/example/Foo.java",
			extra:    []string{"moduleA/src/main/java/com/example/Foo.java"},
			excludes: []string{"moduleA/**"},
			wantPath: "moduleA/src/main/java/com/example/Foo.java",
		},
		{
			name:     "jacoco ambiguous source root stays ambiguous in full mode",
			format:   FormatJacoco,
			tracked:  []string{"moduleA/src/main/java/com/example/Foo.java", "moduleB/src/main/java/com/example/Foo.java"},
			raw:      "com/example/Foo.java",
			extra:    []string{"unused-jacoco-candidate"},
			excludes: []string{"moduleA/**"},
		},
		{
			name:     "jacoco ambiguous source root fails patch",
			format:   FormatJacoco,
			tracked:  []string{"moduleA/src/main/java/com/example/Foo.java", "moduleB/src/main/java/com/example/Foo.java"},
			raw:      "com/example/Foo.java",
			extra:    []string{"unused-jacoco-candidate"},
			patch:    true,
			excludes: []string{"moduleA/**"},
			wantErr:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			patterns, err := compileExcludePatterns(tt.excludes)
			if err != nil {
				t.Fatalf("compileExcludePatterns() error = %v", err)
			}
			exclusions := NewExclusions(patterns)
			for _, withExcludes := range []bool{false, true} {
				resolver := NewRepositoryPathResolver(RepositoryPathOptions{
					Tree:   env.NewTree(tt.tracked),
					Format: tt.format,
					Patch:  tt.patch,
				})
				choice, err := resolver.Select(tt.raw, tt.extra...)
				if (err != nil) != tt.wantErr {
					t.Fatalf("Select() error = %v, wantErr %v", err, tt.wantErr)
				}
				if err != nil {
					continue
				}
				if choice.Path != tt.wantPath || choice.Skip != (tt.wantPath == "") {
					t.Fatalf("Select() = %+v, want path %q", choice, tt.wantPath)
				}
				if !withExcludes {
					continue
				}
				kept := !choice.Skip && !exclusions.IsPathExcluded(choice.Path)
				if kept != tt.wantKept {
					t.Fatalf("kept after excludes = %v, want %v", kept, tt.wantKept)
				}
			}
		})
	}
}

func TestCoverageRepositoryPathResolver_CoberturaSourceCandidatesTryInOrder(t *testing.T) {
	tree := env.NewTree([]string{"src/main/pkg/Foo.cs"})
	resolver := NewRepositoryPathResolver(RepositoryPathOptions{Tree: tree, Format: FormatCobertura})

	choice, err := resolver.Select("Foo.cs", "other/pkg/Foo.cs", "src/main/pkg/Foo.cs")
	if err != nil {
		t.Fatalf("Select() error = %v", err)
	}
	if choice.Path != "src/main/pkg/Foo.cs" {
		t.Fatalf("choice.Path = %q, want src/main/pkg/Foo.cs (first untracked candidate skipped)", choice.Path)
	}
}

func TestCoverageRepositoryPathResolver_ProductionSourceRootWinsOverTestRoot(t *testing.T) {
	// src/main/* layouts are listed before src/test/* in sourceRootLayouts;
	// matchSourceRoot must stop at the first non-"next" result, so a unique
	// production-root match must never fall through to the test root.
	tree := env.NewTree([]string{
		"moduleA/src/main/java/com/example/Foo.java",
		"moduleA/src/test/java/com/example/Foo.java",
	})
	resolver := NewRepositoryPathResolver(RepositoryPathOptions{Tree: tree, Format: FormatJacoco})

	choice, err := resolver.Select("com/example/Foo.java", "unused-jacoco-candidate")
	if err != nil {
		t.Fatalf("Select() error = %v", err)
	}
	if choice.Skip || choice.Path != "moduleA/src/main/java/com/example/Foo.java" {
		t.Fatalf("choice = %+v, want the production source root, not the test root", choice)
	}
}

func TestCoverageReadGoModuleName_StripsTrailingComment(t *testing.T) {
	root := t.TempDir()
	modPath := filepath.Join(root, "go.mod")
	if err := os.WriteFile(modPath, []byte("module example.com/app // some comment\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	name, err := readGoModuleName(modPath)
	if err != nil {
		t.Fatalf("readGoModuleName() error = %v", err)
	}
	if name != "example.com/app" {
		t.Fatalf("name = %q, want example.com/app (trailing comment stripped)", name)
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
		Tree:    tree,
		GitRoot: root,
		Format:  FormatGo,
	})

	choice, err := resolver.Resolve("example.com/app/pkg/foo/bar.go")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if choice != "pkg/foo/bar.go" {
		t.Fatalf("choice = %q, want pkg/foo/bar.go (import path resolved via go.mod module name)", choice)
	}
}

func TestPathResolutionSummary_ImperfectMatchesAreOneLine(t *testing.T) {
	paths := NewRepositoryPathResolver(RepositoryPathOptions{Tree: env.NewTree([]string{
		"moda/temp.go",
		"ti-service/pkg/bar/service.go",
	})})
	for raw, want := range map[string]string{
		"moda/temp.go":        "moda/temp.go",
		"pkg/bar/service.go":  "ti-service/pkg/bar/service.go",
		"missing.go":          "missing.go",
		"also/missing/foo.go": "also/missing/foo.go",
	} {
		if got, err := paths.Resolve(raw); err != nil || got != want {
			t.Fatalf("Resolve(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}

	msg, quiet := paths.PathResolution().summary("cover.out", "ext-1", true)
	if quiet {
		t.Fatal("imperfect matches must be logged above debug")
	}
	for _, want := range []string{
		"file=cover.out", "external_id=ext-1",
		"1 matched the repository exactly",
		"1 matched by path suffix",
		"2 were not in the repository and were stored as reported",
		"Examples: ", "pkg/bar/service.go", "missing.go",
		"The coverage upload was not stopped because of these paths",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("summary %q missing %q", msg, want)
		}
	}
}

func TestPathResolutionSummary_DroppedAndFailedOmitReassurance(t *testing.T) {
	paths := NewRepositoryPathResolver(RepositoryPathOptions{Tree: env.NewTree([]string{
		"moda/temp.go",
		"modb/temp.go",
	})})
	for _, raw := range []string{"temp.go", "../secret.go"} {
		if got, err := paths.Resolve(raw); err != nil || got != "" {
			t.Fatalf("Resolve(%q) = %q, %v; want dropped", raw, got, err)
		}
	}
	msg, quiet := paths.PathResolution().summary("", "", true)
	if quiet || !strings.Contains(msg, "2 were dropped") {
		t.Fatalf("summary = %q (quiet=%v), want it to report 2 dropped", msg, quiet)
	}
	if strings.Contains(msg, "was not stopped") {
		t.Errorf("a report that dropped files must not be reassured: %q", msg)
	}

	missing := NewRepositoryPathResolver(RepositoryPathOptions{Tree: env.NewTree([]string{"moda/temp.go"})})
	if _, err := missing.Resolve("missing.go"); err != nil {
		t.Fatal(err)
	}
	msg, _ = missing.PathResolution().summary("cover.out", "ext-1", false)
	if strings.Contains(msg, "was not stopped") {
		t.Errorf("a failed report must not be reassured: %q", msg)
	}
}

func TestPathResolutionSummary_ExactOnlyStaysQuiet(t *testing.T) {
	paths := NewRepositoryPathResolver(RepositoryPathOptions{Tree: env.NewTree([]string{"moda/temp.go"})})
	if _, err := paths.Resolve("moda/temp.go"); err != nil {
		t.Fatal(err)
	}
	if _, quiet := paths.PathResolution().summary("", "", true); !quiet {
		t.Error("an all-exact report must log at debug only")
	}
	if msg, _ := NewRepositoryPathResolver(RepositoryPathOptions{}).PathResolution().summary("", "", true); msg != "" {
		t.Errorf("a report with no paths must log nothing, got %q", msg)
	}
}
