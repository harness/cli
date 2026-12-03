package types

import (
	"path"
	"strings"
	"sync"
)

// ExistingIndex is a read-only-after-build snapshot of what already exists at the
// destination registry: pkg -> version -> set of LOWERCASED destination (HAR)
// file paths, exactly as returned by GetArtifactFiles.
//
// Lookups query by source-relative path (types.File.Uri); HasFile owns the
// reverse conversion from a stored HAR path back to source form (see
// harToSourcePath), so every package-type path rewrite lives in one place and
// the index build can store HAR paths verbatim.
//
// Concurrency: AddFile takes mu during the concurrent build. After
// BuildExistingIndex returns, the struct is treated as immutable and all reads
// are lock-free.
type ExistingIndex struct {
	files map[string]map[string]map[string]struct{}
	// flat holds destination paths of types that are matched by path alone
	// (MAVEN), lowercased and without a leading slash.
	flat map[string]struct{}
	mu   sync.Mutex
}

func NewExistingIndex() *ExistingIndex {
	return &ExistingIndex{
		files: map[string]map[string]map[string]struct{}{},
	}
}

// AddFile records a destination (HAR) file path under (pkg, version); the path
// is lowercased for case-insensitive matching.
func (i *ExistingIndex) AddFile(pkg, version, harPath string) {
	lowerPkg := strings.ToLower(pkg)
	lowerVersion := strings.ToLower(version)
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.files[lowerPkg] == nil {
		i.files[lowerPkg] = map[string]map[string]struct{}{}
	}
	if i.files[lowerPkg][lowerVersion] == nil {
		i.files[lowerPkg][lowerVersion] = map[string]struct{}{}
	}
	i.files[lowerPkg][lowerVersion][strings.ToLower(harPath)] = struct{}{}
}

// AddFlatFile records a destination path that is matched by path alone.
func (i *ExistingIndex) AddFlatFile(harPath string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.flat == nil {
		i.flat = map[string]struct{}{}
	}
	i.flat[flatKey(harPath)] = struct{}{}
}

func flatKey(p string) string {
	return strings.TrimPrefix(strings.ToLower(p), "/")
}

// Stats reports how much the index holds: distinct packages, versions across
// all packages, and files across all versions. A nil index reports zeros.
func (i *ExistingIndex) Stats() (packages, versions, files int) {
	if i == nil {
		return 0, 0, 0
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	packages = len(i.files)
	files = len(i.flat)
	for _, versionFiles := range i.files {
		versions += len(versionFiles)
		for _, fileSet := range versionFiles {
			files += len(fileSet)
		}
	}
	return packages, versions, files
}

// HasFile reports whether the source-relative filePath already exists at the
// destination. The index stores destination (HAR) paths, so HasFile converts
// stored paths back to source form (harToSourcePath) before comparing; the
// query is lowercased to match the lowercased stored paths.
func (i *ExistingIndex) HasFile(pkg, version, filePath string, artifactType ArtifactType) bool {
	lower := strings.ToLower(filePath)
	lowerPkg := strings.ToLower(pkg)
	lowerVersion := strings.ToLower(version)

	// NPM and MAVEN flatten all packages/versions under one pseudo-bucket in
	// the source tree; scan every bucket converting stored HAR paths back.
	if artifactType == MAVEN {
		if _, ok := i.flat[flatKey(filePath)]; ok {
			return true
		}
		if len(i.files) == 0 {
			return false
		}
	}
	if artifactType == NPM {
		lower = npmTarballKey(lower)
	}
	if artifactType == NPM || artifactType == MAVEN {
		for p, fv := range i.files {
			for v, fs := range fv {
				for harPath := range fs {
					src := harToSourcePath(artifactType, harPath, p, v)
					if artifactType == NPM {
						src = npmTarballKey(src)
					}
					if src == lower {
						return true
					}
				}
			}
		}
		return false
	}

	if artifactType == DART {
		name, ver, ok := DartCoordinates(lowerVersion, lower)
		if !ok {
			return false
		}
		for harPath := range i.files[name][ver] {
			if strings.HasSuffix(harPath, ".tar.gz") {
				return true
			}
		}
		return false
	}

	fs := i.files[lowerPkg][lowerVersion]
	if fs != nil {
		// O(1) direct lookup covers RAW/PYTHON/CONAN etc.
		if _, ok := fs[lower]; ok {
			return true
		}

		switch artifactType {
		case GENERIC:
			// Generic uploads land at "<pkg>/<version>/<source path>".
			if _, ok := fs["/"+lowerPkg+"/"+lowerVersion+"/"+strings.TrimPrefix(lower, "/")]; ok {
				return true
			}
		case PUPPET:
			// HAR stores the module tarball at "/<module>/<version>/<file>"; a version holds one tarball.
			for harPath := range fs {
				if path.Base(harPath) == path.Base(lower) {
					return true
				}
			}
		}

		// Types with a HAR prefix rewrite (NUGET) need per-entry conversion.
		if needsPathRewrite(artifactType) {
			for harPath := range fs {
				if harToSourcePath(artifactType, harPath, lowerPkg, lowerVersion) == lower {
					return true
				}
			}
		}
	}

	// Some NuGet artifacts have malformed or ambiguous names that cause the
	// source and HAR sides to derive different package/version buckets. If the
	// normal lookup misses, scan the complete index and compare the full
	// source-relative path after stripping HAR's package/version prefix. Keep
	// the parent path in the identity check: the same NuGet filename can exist
	// in multiple JFrog folders.
	if artifactType == NUGET {
		for _, versions := range i.files {
			for _, files := range versions {
				for harPath := range files {
					if harToSourcePath(NUGET, harPath, "", "") == lower {
						return true
					}
				}
			}
		}
	}
	return false
}

// harToSourcePath converts a stored HAR file path back to source-relative form
// so HasFile can compare against a source-tree query.
func harToSourcePath(artifactType ArtifactType, harPath, pkg, version string) string {
	switch artifactType {
	case NUGET:
		return stripLeadingSegments(harPath, 2)
	case NPM:
		prefix := "/" + pkg + "/" + version + "/"
		if rest, ok := strings.CutPrefix(harPath, prefix); ok {
			return "/" + pkg + "/-/" + rest
		}
		return harPath
	default:
		return harPath
	}
}

// npmTarballKey reduces an npm tarball path to "/<package>/-/<basename>" so source
// layouts with or without a leading slash or a scope in the file name compare equal.
func npmTarballKey(p string) string {
	p = "/" + strings.TrimPrefix(p, "/")
	dir, file, ok := strings.Cut(p, "/-/")
	if !ok {
		return p
	}
	return dir + "/-/" + path.Base(file)
}

// DartCoordinates returns the HAR package and version for a source Dart archive. The
// JFrog adapter puts every archive under one "default" package with a
// "<name>-<version>" version; Dart package names cannot contain "-".
func DartCoordinates(version, uri string) (string, string, bool) {
	parts := strings.Split(strings.Trim(uri, "/"), "/")
	if n := len(parts); n >= 3 && parts[n-2] == "versions" && strings.HasSuffix(parts[n-1], ".tar.gz") {
		return parts[n-3], strings.TrimSuffix(parts[n-1], ".tar.gz"), true
	}
	name, ver, ok := strings.Cut(version, "-")
	return name, ver, ok && name != "" && ver != ""
}

func needsPathRewrite(artifactType ArtifactType) bool {
	return artifactType == NUGET
}

func stripLeadingSegments(p string, n int) string {
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	if len(parts) <= n {
		return p
	}
	return "/" + strings.Join(parts[n:], "/")
}
