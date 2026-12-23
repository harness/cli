// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"bufio"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/harness/cli/v3/pkg/hlog"
)

// goModule is a go.mod directory and the import path it declares.
type goModule struct {
	rel  string
	name string
}

var projectManifestNames = map[string]struct{}{
	"go.mod": {}, "package.json": {}, "pom.xml": {}, "build.gradle": {},
	"build.gradle.kts": {}, "pyproject.toml": {}, "setup.py": {},
	"Cargo.toml": {}, "composer.json": {},
}

func discoverModules(opts RepositoryPathOptions) ([]goModule, []string) {
	if opts.Tree == nil || !opts.Tree.Available() {
		return nil, nil
	}
	gitRoot := resolvedDir(opts.GitRoot)
	tracked := opts.Tree.Files()
	manifestDirs := make(map[string]struct{})
	var modules []goModule
	for _, trackedPath := range tracked {
		base := path.Base(trackedPath)
		if _, ok := projectManifestNames[base]; !ok {
			continue
		}
		rel := path.Dir(trackedPath)
		if rel == "." {
			rel = ""
		}
		manifestDirs[rel] = struct{}{}
		if base != "go.mod" || gitRoot == "" {
			continue
		}
		name, err := readGoModuleName(filepath.Join(gitRoot, filepath.FromSlash(trackedPath)))
		if err != nil {
			hlog.Warn("failed to read module name", "file", trackedPath, "err", err)
			continue
		}
		if name != "" {
			modules = append(modules, goModule{rel: rel, name: name})
		}
	}

	// A report directory that belongs to a tracked module is authoritative.
	// The working directory is only a fallback when no report hint identifies
	// a module.
	var reportRels []string
	for _, hint := range opts.HintDirs {
		if rel, ok := pathRelativeToRoot(hint, gitRoot); ok {
			if moduleRel, found := nearestManifestDir(rel, manifestDirs); found {
				reportRels = appendUnique(reportRels, moduleRel)
			}
		}
	}
	if len(reportRels) > 0 {
		return modules, reportRels
	}
	if wd, err := os.Getwd(); err == nil {
		if rel, ok := repositoryRelative(wd, gitRoot); ok {
			if moduleRel, found := nearestManifestDir(rel, manifestDirs); found {
				return modules, []string{moduleRel}
			}
		}
	}
	return modules, nil
}

func pathRelativeToRoot(candidate, gitRoot string) (string, bool) {
	if candidate == "" || gitRoot == "" {
		return "", false
	}
	if !filepath.IsAbs(candidate) {
		absolute, err := filepath.Abs(candidate)
		if err != nil {
			return "", false
		}
		candidate = absolute
	}
	return repositoryRelative(candidate, gitRoot)
}

func nearestManifestDir(rel string, manifests map[string]struct{}) (string, bool) {
	rel = strings.Trim(filepath.ToSlash(rel), "/")
	for {
		if _, ok := manifests[rel]; ok {
			return rel, true
		}
		if rel == "" {
			return "", false
		}
		parent := path.Dir(rel)
		if parent == "." || parent == rel {
			rel = ""
		} else {
			rel = parent
		}
	}
}

func appendUnique(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

func readGoModuleName(modPath string) (string, error) {
	moduleFile, err := os.Open(modPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = moduleFile.Close() }()

	scanner := bufio.NewScanner(moduleFile)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "module ") {
			continue
		}
		name := strings.TrimSpace(strings.TrimPrefix(line, "module "))
		if comment := strings.Index(name, "//"); comment >= 0 {
			name = strings.TrimSpace(name[:comment])
		}
		name = strings.Trim(name, `"`)
		if name == "" {
			return "", fmt.Errorf("empty module name in %s", modPath)
		}
		return name, nil
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("module name not found in %s", modPath)
}

func modulePath(module goModule, importPath string) string {
	if module.name == "" || importPath == module.name {
		return module.rel
	}
	prefix := module.name + "/"
	if !strings.HasPrefix(importPath, prefix) {
		return ""
	}
	rest := strings.TrimPrefix(importPath, prefix)
	if module.rel == "" {
		return rest
	}
	return path.Join(module.rel, rest)
}
