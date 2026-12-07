// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package migratable

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/harness/cli/modules/har/pkg/har/migrate/types"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/rs/zerolog"
)

// noopIndexAdapter provides zero-value implementations of every adapter.Adapter
// method so tests only need to override what they exercise.
type noopIndexAdapter struct{}

func (noopIndexAdapter) GetKeyChain(string) (authn.Keychain, error) { return nil, nil }
func (noopIndexAdapter) GetConfig() types.RegistryConfig            { return types.RegistryConfig{} }
func (noopIndexAdapter) ValidateCredentials() (bool, error)         { return false, nil }
func (noopIndexAdapter) GetRegistry(context.Context, string) (types.RegistryInfo, error) {
	return types.RegistryInfo{}, nil
}
func (noopIndexAdapter) CreateRegistryIfDoesntExist(string) (bool, error) { return false, nil }
func (noopIndexAdapter) GetPackages(string, types.ArtifactType, *types.TreeNode) ([]types.Package, error) {
	return nil, nil
}
func (noopIndexAdapter) GetVersions(types.Package, *types.TreeNode, string, string, types.ArtifactType) ([]types.Version, error) {
	return nil, nil
}
func (noopIndexAdapter) GetFiles(string) ([]types.File, error) { return nil, nil }
func (noopIndexAdapter) DownloadFile(string, string) (io.ReadCloser, http.Header, error) {
	return nil, nil, nil
}
func (noopIndexAdapter) UploadFile(string, io.ReadCloser, *types.File, http.Header, string, string, types.ArtifactType, map[string]interface{}) error {
	return nil
}
func (noopIndexAdapter) GetOCIImagePath(string, string, string) (string, error) { return "", nil }
func (noopIndexAdapter) AddNPMTag(string, string, string, string) error         { return nil }
func (noopIndexAdapter) VersionExists(context.Context, types.Package, string, string, string, types.ArtifactType) (bool, error) {
	return false, nil
}
func (noopIndexAdapter) FileExists(context.Context, string, string, string, *types.File, types.ArtifactType) (bool, error) {
	return false, nil
}

func (noopIndexAdapter) UploadExists(context.Context, string, *types.File, string, string, types.ArtifactType, map[string]interface{}) (bool, error) {
	return false, nil
}
func (noopIndexAdapter) GetAllFilesForVersion(context.Context, string, string, string) ([]string, error) {
	return nil, nil
}
func (noopIndexAdapter) CreateVersion(string, string, string, types.ArtifactType, []*types.PackageFiles, map[string]interface{}) error {
	return nil
}
func (noopIndexAdapter) SearchFiles(string) ([]types.SearchedFile, error) { return nil, nil }
func (noopIndexAdapter) BuildExistingIndex(context.Context, string, int) (*types.ExistingIndex, error) {
	return nil, nil
}

// indexFakeSrc serves file bytes keyed by URI for the Version.Migrate file loop.
type indexFakeSrc struct {
	noopIndexAdapter
	content map[string][]byte
}

func (s *indexFakeSrc) DownloadFile(_ string, uri string) (io.ReadCloser, http.Header, error) {
	b, ok := s.content[uri]
	if !ok {
		return nil, nil, io.ErrUnexpectedEOF
	}
	return io.NopCloser(strings.NewReader(string(b))), http.Header{}, nil
}

// indexFakeDest records the f.Name of every file it is asked to upload.
type indexFakeDest struct {
	noopIndexAdapter
	uploaded []string
}

func (d *indexFakeDest) UploadFile(
	_ string,
	file io.ReadCloser,
	f *types.File,
	_ http.Header,
	_ string,
	_ string,
	_ types.ArtifactType,
	_ map[string]interface{},
) error {
	if file != nil {
		_, _ = io.Copy(io.Discard, file)
		_ = file.Close()
	}
	d.uploaded = append(d.uploaded, f.Name)
	return nil
}

// nugetFileTree builds a tree of leaf file nodes so Version.Migrate's
// tree.GetAllFiles walk yields exactly those files, each keyed by its full Uri.
func nugetFileTree(uris ...string) *types.TreeNode {
	root := &types.TreeNode{Name: "root", Key: "/", IsLeaf: false}
	for _, uri := range uris {
		name := uri[strings.LastIndex(uri, "/")+1:]
		f := &types.File{Name: name, Uri: uri, Size: len(uri)}
		root.Children = append(root.Children, types.TreeNode{
			Name:   name,
			Key:    uri,
			IsLeaf: true,
			File:   f,
		})
	}
	return root
}

func newVersionJobForIndexTest(src *indexFakeSrc, dest *indexFakeDest, node *types.TreeNode, stats *types.TransferStats, idx *types.ExistingIndex) *Version {
	return &Version{
		srcRegistry:   "src-reg",
		destRegistry:  "dst-reg",
		srcAdapter:    src,
		destAdapter:   dest,
		artifactType:  types.NUGET,
		logger:        zerolog.Nop(),
		pkg:           types.Package{Name: "hello.foo.bar.xxx.yyy"},
		version:       types.Version{Name: "3.203.0-pr-280.a52f7f9.1"},
		node:          node,
		stats:         stats,
		config:        &types.Config{Concurrency: 1, DryRun: false, Overwrite: false},
		existingIndex: idx,
	}
}

func disableExistenceBackoff(t *testing.T) {
	t.Helper()
	saved := existenceCheckBackoff
	existenceCheckBackoff = make([]time.Duration, len(saved))
	t.Cleanup(func() { existenceCheckBackoff = saved })
}

type failingLookupDest struct {
	indexFakeDest
	lookups int
}

func (d *failingLookupDest) GetAllFilesForVersion(context.Context, string, string, string) ([]string, error) {
	d.lookups++
	return nil, errors.New("context deadline exceeded")
}

func TestVersionDoesNotUploadWhenExistenceLookupFails(t *testing.T) {
	disableExistenceBackoff(t)
	const uri = "/hello.foo.bar.xxx.yyy.3.203.0-pr-280.a52f7f9.1.nupkg"
	src := &indexFakeSrc{content: map[string][]byte{uri: []byte("pkg")}}
	dest := &failingLookupDest{}
	stats := &types.TransferStats{}
	job := newVersionJobForIndexTest(src, &dest.indexFakeDest, nugetFileTree(uri), stats, nil)
	job.destAdapter = dest

	if err := job.Pre(context.Background()); err != nil {
		t.Fatalf("Pre() failed: %v", err)
	}
	if err := job.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate() failed: %v", err)
	}

	if dest.lookups != 3 {
		t.Errorf("lookups = %d, want 3 (one attempt plus two retries)", dest.lookups)
	}
	if len(dest.uploaded) != 0 {
		t.Errorf("uploaded %v, want nothing when existence is unknown", dest.uploaded)
	}
	if len(stats.FileStats) != 1 || stats.FileStats[0].Status != types.StatusFail {
		t.Errorf("stats = %+v, want one failed stat", stats.FileStats)
	}
}

type listingDest struct {
	indexFakeDest
	files []string
}

func (d *listingDest) GetAllFilesForVersion(context.Context, string, string, string) ([]string, error) {
	return d.files, nil
}

func TestVersionLookupMatchesSourceRelativePaths(t *testing.T) {
	const file = "hello.foo.bar.xxx.yyy.3.203.0-pr-280.a52f7f9.1.nupkg"
	const present, absent = "/a/" + file, "/b/" + file
	src := &indexFakeSrc{content: map[string][]byte{present: []byte("a"), absent: []byte("b")}}
	dest := &listingDest{files: []string{"a/" + file}}
	stats := &types.TransferStats{}
	job := newVersionJobForIndexTest(src, &dest.indexFakeDest, nugetFileTree(present, absent), stats, nil)
	job.destAdapter = dest
	job.existingFileMap = map[string]bool{}

	if err := job.Pre(context.Background()); err != nil {
		t.Fatalf("Pre() failed: %v", err)
	}
	if err := job.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate() failed: %v", err)
	}

	if len(dest.uploaded) != 1 {
		t.Fatalf("uploaded %v, want only the file missing from the listing", dest.uploaded)
	}
	for _, s := range stats.FileStats {
		if s.Status == types.StatusSkip && s.Uri != present {
			t.Errorf("skipped %s, want only %s skipped", s.Uri, present)
		}
	}
}

func TestNpmTarballBelongsToVersion(t *testing.T) {
	cases := []struct {
		pkg, version, file string
		want               bool
	}{
		{"@acme/demo", "1.0.1", "demo-1.0.1.tgz", true},
		{"@acme/demo", "1.0.1", "demo-1.0.0.tgz", false},
		{"@acme/demo", "0.1", "demo-1.0.1.tgz", false},
		{"lodash", "4.17.21", "lodash-4.17.21.tgz", true},
		{"", "", "anything-1.0.0.tgz", true},
	}
	for _, c := range cases {
		if got := npmTarballBelongsToVersion(c.pkg, c.version, c.file); got != c.want {
			t.Errorf("npmTarballBelongsToVersion(%q, %q, %q) = %v, want %v", c.pkg, c.version, c.file, got, c.want)
		}
	}
}

// TestVersionMigrateSkipsFileByUriNotBasename is a regression guard: HasFile
// must be queried with the file's full source-relative Uri, not its basename.
// Two files sharing a basename but living under different nested JFrog
// folders must be distinguished — a basename-only query would either miss
// (re-upload an already-migrated file) or collide (skip a file that was
// never migrated). NuGet's ambiguous package layout makes this the type most
// likely to hit nested folders with repeated basenames.
func TestVersionMigrateSkipsFileByUriNotBasename(t *testing.T) {
	idx := types.NewExistingIndex()
	// Only the nested-folder copy is recorded as already migrated.
	idx.AddFile("hello.foo.bar.xxx.yyy", "3.203.0-pr-280.a52f7f9.1",
		"/hello/hello.foo.bar.xxx.yyy/3.203.0-INTEGRATION/hello.foo.bar.xxx.yyy.3.203.0-pr-280.a52f7f9.1.nupkg")

	const rootURI = "/hello.foo.bar.xxx.yyy.3.203.0-pr-280.a52f7f9.1.nupkg"
	const nestedURI = "/hello/hello.foo.bar.xxx.yyy/3.203.0-INTEGRATION/hello.foo.bar.xxx.yyy.3.203.0-pr-280.a52f7f9.1.nupkg"

	src := &indexFakeSrc{content: map[string][]byte{
		rootURI:   []byte("root-copy"),
		nestedURI: []byte("nested-copy"),
	}}
	dest := &indexFakeDest{}
	stats := &types.TransferStats{}

	node := nugetFileTree(rootURI, nestedURI)
	job := newVersionJobForIndexTest(src, dest, node, stats, idx)

	if err := job.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate() failed: %v", err)
	}

	// Only the root-level file (not in the index) should have been uploaded;
	// the nested one is already recorded and must be skipped.
	if len(dest.uploaded) != 1 || dest.uploaded[0] != "hello.foo.bar.xxx.yyy.3.203.0-pr-280.a52f7f9.1.nupkg" {
		t.Errorf("dest uploads = %v, want exactly the root-level file", dest.uploaded)
	}

	var skipped, uploaded int
	for _, s := range stats.FileStats {
		switch s.Status {
		case types.StatusSkip:
			skipped++
			if s.Uri != nestedURI {
				t.Errorf("skip stat for unexpected file %q, want %q", s.Uri, nestedURI)
			}
			if s.Reason != types.SkipReasonAlreadyExists {
				t.Errorf("Reason = %q, want %q", s.Reason, types.SkipReasonAlreadyExists)
			}
		case types.StatusSuccess:
			uploaded++
			if s.Uri != rootURI {
				t.Errorf("upload stat for unexpected file %q, want %q", s.Uri, rootURI)
			}
		}
	}
	if skipped != 1 {
		t.Errorf("skipped = %d, want 1", skipped)
	}
	if uploaded != 1 {
		t.Errorf("uploaded = %d, want 1", uploaded)
	}
}

// validationDest serves a prepared destination index, or fails to build one and
// answers the per-version listing instead.
type validationDest struct {
	noopIndexAdapter
	index    *types.ExistingIndex
	indexErr error
	listed   map[string][]string // "<pkg>/<version>" -> file names
	headOK   bool                // FileExists result
}

func (d validationDest) FileExists(context.Context, string, string, string, *types.File, types.ArtifactType) (bool, error) {
	return d.headOK, nil
}

func (d validationDest) BuildExistingIndex(context.Context, string, int) (*types.ExistingIndex, error) {
	return d.index, d.indexErr
}

func (d validationDest) GetAllFilesForVersion(_ context.Context, _, pkg, version string) ([]string, error) {
	return d.listed[pkg+"/"+version], nil
}

func TestValidate(t *testing.T) {
	forbidden := types.NewStatusError(http.StatusForbidden, "forbidden")
	nugetDest := validationDest{indexErr: forbidden, listed: map[string][]string{"pkg.a/1.0.0": {"Pkg.A.1.0.0.nupkg"}}}
	mavenDest := validationDest{indexErr: forbidden}
	index := types.NewExistingIndex()
	index.AddFileDigest("lib", "1.0", "/lib/1.0/lib.bin", types.FileDigest{SHA1: "AA11", SHA256: "BB22"})
	indexed := func(name, sha1, sha2 string) types.ExpectedArtifact {
		return types.ExpectedArtifact{
			Stat:         types.FileStat{Name: name, Uri: "/" + name},
			ArtifactType: types.GENERIC,
			DestRegistry: "dst",
			Pkg:          "lib",
			Version:      "1.0",
			File:         &types.File{Name: name, Uri: "/" + name, SHA1: sha1, SHA2: sha2},
		}
	}
	tests := []struct {
		name         string
		dest         validationDest
		expected     types.ExpectedArtifact
		wantStatus   types.ValidationStatus
		wantChecksum string
	}{
		{"sha256 matches", validationDest{index: index}, indexed("lib.bin", "", "bb22"),
			types.ValidationVerified, types.ChecksumSHA256},
		{"sha256 preferred over a matching sha1", validationDest{index: index}, indexed("lib.bin", "aa11", "ff00"),
			types.ValidationChecksumMismatch, types.ChecksumSHA256},
		{"sha1 used when source has no sha256", validationDest{index: index}, indexed("lib.bin", "AA11", ""),
			types.ValidationVerified, types.ChecksumSHA1},
		{"source without checksums is checked for presence", validationDest{index: index}, indexed("lib.bin", "", ""),
			types.ValidationVerified, ""},
		{"file absent from the index", validationDest{index: index}, indexed("other.bin", "", ""),
			types.ValidationMissing, ""},
		{"index failure falls back to the per-version listing with destination coordinates",
			nugetDest,
			func() types.ExpectedArtifact {
				f := &types.File{Name: "Pkg.A.1.0.0.nupkg", Uri: "/Pkg.A/1.0.0/Pkg.A.1.0.0.nupkg"}
				var stats types.TransferStats
				stats.RecordExpected()
				expectFile(&stats, nugetDest, "dst", types.NUGET, "Pkg.A",
					types.Version{Name: "1.0.0"}, f, types.FileStat{Name: f.Name, Status: types.StatusSuccess})
				return stats.ExpectedArtifacts()[0]
			}(),
			types.ValidationVerified, ""},
		{"raw is checked with HEAD because HAR's artifact listing omits raw files",
			validationDest{index: types.NewExistingIndex(), headOK: true},
			func() types.ExpectedArtifact {
				var stats types.TransferStats
				stats.RecordExpected()
				expectFile(&stats, validationDest{headOK: true}, "dst", types.RAW, "", types.Version{},
					&types.File{Name: "readme.txt", Uri: "/docs/readme.txt"}, types.FileStat{Status: types.StatusSuccess})
				return stats.ExpectedArtifacts()[0]
			}(),
			types.ValidationVerified, ""},
		{"maven cannot be checked without the index",
			mavenDest,
			func() types.ExpectedArtifact {
				var stats types.TransferStats
				stats.RecordExpected()
				expectFile(&stats, mavenDest, "dst", types.MAVEN, "g:a", types.Version{Name: "1"},
					&types.File{Name: "a-1.jar", Uri: "/g/a/1/a-1.jar"}, types.FileStat{Status: types.StatusSuccess})
				return stats.ExpectedArtifacts()[0]
			}(),
			types.ValidationError, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Validate(context.Background(), tt.dest, []types.ExpectedArtifact{tt.expected}, 1)
			if len(got) != 1 {
				t.Fatalf("got %d results, want 1", len(got))
			}
			if got[0].Status != tt.wantStatus || got[0].Checksum != tt.wantChecksum {
				t.Fatalf("result = %+v, want status %s checksum %q", got[0], tt.wantStatus, tt.wantChecksum)
			}
			if got[0].Name != tt.expected.Stat.Name || got[0].ArtifactType != tt.expected.ArtifactType {
				t.Errorf("result %+v does not identify the expected coordinate", got[0])
			}
		})
	}
}

func TestExpectOnlyRecordsCoordinatesAtTheDestination(t *testing.T) {
	var stats types.TransferStats
	stats.RecordExpected()
	file := &types.File{Name: "a.bin", Uri: "/a.bin"}
	for _, stat := range []types.FileStat{
		{Status: types.StatusSuccess},
		{Status: types.StatusSkip, Reason: types.SkipReasonAlreadyExists},
		{Status: types.StatusSkip, Reason: types.SkipReasonNoContent},
		{Status: types.StatusFail},
	} {
		expectFile(&stats, noopIndexAdapter{}, "dst", types.GENERIC, "p", types.Version{Name: "1"}, file, stat)
		expectPresent(&stats, types.CONDA, stat, func(context.Context) (bool, error) { return true, nil })
	}
	if got := len(stats.ExpectedArtifacts()); got != 4 {
		t.Fatalf("expected %d coordinates, want 4 (success and already-exists, for both helpers)", got)
	}
}
