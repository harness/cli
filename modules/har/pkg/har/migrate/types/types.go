package types

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// Common errors
var (
	ErrUnsupportedRegistryType = errors.New("unsupported ar type")
	ErrArtifactNotFound        = errors.New("artifact not found")
	ErrRegistryNotFound        = errors.New("ar not found")
	ErrInvalidCredentials      = errors.New("invalid credentials")
	ErrArtifactAlreadyExists   = errors.New("artifact already exists")
)

// StatusError is a non-success HTTP response from the destination.
type StatusError struct {
	StatusCode int
	Msg        string
}

func (e *StatusError) Error() string { return e.Msg }

func NewStatusError(statusCode int, format string, args ...any) error {
	return &StatusError{StatusCode: statusCode, Msg: fmt.Sprintf(format, args...)}
}

// PermanentStatus reports a 4xx status that a retry cannot fix. 408 and 429 are transient.
func PermanentStatus(code int) bool {
	return code >= 400 && code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests
}

// ErrRetriesExhausted marks a failure the producer already retried. Callers must not
// retry the whole operation again, which would multiply the load on the destination.
var ErrRetriesExhausted = errors.New("retries exhausted")

type File struct {
	Name         string
	Registry     string
	Uri          string
	Folder       bool
	Size         int
	LastModified string
	SHA1         string
	SHA2         string
}

type TreeNode struct {
	Name     string
	Key      string
	Children []TreeNode
	IsLeaf   bool
	File     *File
}

type Package struct {
	Registry string
	Path     string
	Name     string
	Size     int
	URL      string
	Version  string
	Metadata map[string]string
}

type Version struct {
	Registry string
	Pkg      string
	Name     string
	Path     string
	Size     int
}

type Artifact struct {
	Name       string
	Version    string
	Type       string
	Registry   string
	Size       int64
	Properties map[string]string
}

type Status string

const (
	StatusSuccess Status = "Success"
	StatusSkip    Status = "Skipped"
	StatusFail    Status = "Failed"
)

// Skip reasons recorded in FileStat.Reason when Status == StatusSkip, so
// reconciliation tooling can tell WHY a coordinate was skipped instead of
// treating every skip alike.
const (
	// SkipReasonAlreadyExists marks skips caused by the destination already
	// holding the coordinate (destination index hit, HEAD 200, or an
	// idempotent upload conflict). Safe to ignore on re-run.
	SkipReasonAlreadyExists = "already_exists"
	// SkipReasonNoContent marks skips where the source coordinate resolved to
	// nothing migratable (e.g. an OCI repository with no tags).
	SkipReasonNoContent = "no_content"
	// SkipReasonNotInSearchIndex marks an artifact folder the parallel Nexus listing
	// found in the browse tree but search returned no components for. Its files were
	// not migrated; Uri is the folder path.
	SkipReasonNotInSearchIndex = "not_in_search_index"
)

type FileStat struct {
	Name     string `json:"name"`
	Registry string `json:"registry"`
	Uri      string `json:"uri"`
	Status   Status `json:"status"`
	Size     int64  `json:"size"`
	Error    string `json:"error,omitempty"`
	// Reason classifies StatusSkip rows (see SkipReason* constants). Empty for
	// non-skip rows and for skips recorded before a reason was set.
	Reason string `json:"reason,omitempty"`
}

type TransferStats struct {
	mu        sync.Mutex
	FileStats []FileStat
	expecting bool
	expected  []ExpectedArtifact
}

// RecordExpected makes Expect keep coordinates; without it Expect discards them.
func (s *TransferStats) RecordExpected() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expecting = true
}

// Expect records a coordinate for post-migration validation.
func (s *TransferStats) Expect(a ExpectedArtifact) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.expecting {
		s.expected = append(s.expected, a)
	}
}

// ExpectedArtifacts returns a copy of the coordinates recorded with Expect.
func (s *TransferStats) ExpectedArtifacts() []ExpectedArtifact {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ExpectedArtifact, len(s.expected))
	copy(out, s.expected)
	return out
}

// Add appends a single FileStat under the lock. Safe for concurrent use across
// many file jobs since TransferStats is always shared via a pointer.
func (s *TransferStats) Add(stat FileStat) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.FileStats = append(s.FileStats, stat)
}

// Snapshot returns an independent copy of the current FileStats under the
// lock. Always returns a non-nil slice (len 0 for a fresh/nil TransferStats)
// so downstream marshalling/reporting never has to nil-check.
func (s *TransferStats) Snapshot() []FileStat {
	if s == nil {
		return make([]FileStat, 0)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]FileStat, len(s.FileStats))
	copy(out, s.FileStats)
	return out
}

type RegistryInfo struct {
	Type string
	URL  string
	Path string
}

const (
	ChartLayerMediaType = "application/vnd.cncf.helm.chart.layer.v1.tar+gzip"
	ConfigMediaType     = "application/vnd.cncf.helm.config.v1+json"
)

type HelmOCIConfig struct {
	APIVersion  string            `json:"apiVersion"`
	Created     time.Time         `json:"created"`
	Annotations map[string]string `json:"annotations"`
}

type PackageFiles struct {
	File         *File
	DownloadFile io.ReadCloser
	Header       *http.Header
}

// DryRunFileEntry represents a single file entry for dry-run output (from GetFiles)
type DryRunFileEntry struct {
	Registry     string `json:"registry"`
	Name         string `json:"name"`
	Uri          string `json:"uri"`
	Size         int    `json:"size"`
	LastModified string `json:"lastModified,omitempty"`
}

// DryRunDirectoryEntry represents the directory structure for dry-run output
type DryRunDirectoryEntry struct {
	Registry string                         `json:"registry"`
	Packages map[string]*DryRunPackageEntry `json:"packages"`
}

// DryRunPackageEntry represents a package in the directory structure
type DryRunPackageEntry struct {
	Name     string                         `json:"name"`
	Versions map[string]*DryRunVersionEntry `json:"versions"`
}

// DryRunVersionFileEntry represents a file with full details in the directory structure
type DryRunVersionFileEntry struct {
	Name         string `json:"name"`
	Registry     string `json:"registry"`
	Uri          string `json:"uri"`
	Size         int    `json:"size"`
	LastModified string `json:"lastModified,omitempty"`
}

// DryRunVersionEntry represents a version in the directory structure
type DryRunVersionEntry struct {
	Name  string                   `json:"name"`
	Files []DryRunVersionFileEntry `json:"files"`
}

// SearchedFile represents a file entry returned by the JFrog AQL search API.
type SearchedFile struct {
	Repo     string         `json:"repo"`
	Path     string         `json:"path"`
	Name     string         `json:"name"`
	Created  string         `json:"created"`
	Modified string         `json:"modified"`
	Stats    []DownloadStat `json:"stats"`
}

// DownloadStat holds a single download timestamp for a SearchedFile.
type DownloadStat struct {
	Downloaded string `json:"downloaded"`
}

// DryRunStats holds the dry-run statistics.
//
// A single DryRunStats is shared across the registry/package/version/file jobs
// that the migration engine runs concurrently, so all access to the Files slice
// and the Directories map (and the nested maps/slices) must go through the
// methods below, which are guarded by mu.
type DryRunStats struct {
	mu          sync.Mutex
	Files       []DryRunFileEntry                // All files from GetFiles
	Directories map[string]*DryRunDirectoryEntry // Directory structure built incrementally
}

// AddFiles appends the given file entries to the shared Files slice.
func (s *DryRunStats) AddFiles(entries ...DryRunFileEntry) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Files = append(s.Files, entries...)
}

func (s *DryRunStats) ensureRegistryLocked(registry string) *DryRunDirectoryEntry {
	if s.Directories == nil {
		s.Directories = make(map[string]*DryRunDirectoryEntry)
	}
	dirEntry := s.Directories[registry]
	if dirEntry == nil {
		dirEntry = &DryRunDirectoryEntry{
			Registry: registry,
			Packages: make(map[string]*DryRunPackageEntry),
		}
		s.Directories[registry] = dirEntry
	}
	return dirEntry
}

// EnsureRegistry creates the directory entry for the given registry if it does
// not already exist.
func (s *DryRunStats) EnsureRegistry(registry string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureRegistryLocked(registry)
}

// EnsurePackage creates the registry and package entries if they do not already exist.
func (s *DryRunStats) EnsurePackage(registry, pkg string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dirEntry := s.ensureRegistryLocked(registry)
	if dirEntry.Packages[pkg] == nil {
		dirEntry.Packages[pkg] = &DryRunPackageEntry{
			Name:     pkg,
			Versions: make(map[string]*DryRunVersionEntry),
		}
	}
}

// EnsureVersion creates the registry, package and version entries if they do not already exist.
func (s *DryRunStats) EnsureVersion(registry, pkg, version string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureVersionLocked(registry, pkg, version)
}

func (s *DryRunStats) ensureVersionLocked(registry, pkg, version string) *DryRunVersionEntry {
	dirEntry := s.ensureRegistryLocked(registry)
	pkgEntry := dirEntry.Packages[pkg]
	if pkgEntry == nil {
		pkgEntry = &DryRunPackageEntry{
			Name:     pkg,
			Versions: make(map[string]*DryRunVersionEntry),
		}
		dirEntry.Packages[pkg] = pkgEntry
	}
	versionEntry := pkgEntry.Versions[version]
	if versionEntry == nil {
		versionEntry = &DryRunVersionEntry{
			Name:  version,
			Files: make([]DryRunVersionFileEntry, 0),
		}
		pkgEntry.Versions[version] = versionEntry
	}
	return versionEntry
}

// AddVersionFile appends a file entry to the given registry/package/version,
// creating the intermediate entries if necessary.
func (s *DryRunStats) AddVersionFile(registry, pkg, version string, file DryRunVersionFileEntry) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	versionEntry := s.ensureVersionLocked(registry, pkg, version)
	versionEntry.Files = append(versionEntry.Files, file)
}
