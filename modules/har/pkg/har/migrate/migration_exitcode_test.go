package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/harness/cli/modules/har/pkg/har/migrate/adapter/jfrog"
	"github.com/harness/cli/modules/har/pkg/har/migrate/adapter/mock_jfrog"
	"github.com/harness/cli/modules/har/pkg/har/migrate/types"

	"github.com/google/go-containerregistry/pkg/authn"
)

// fakeDestAdapter is a destination Adapter that records uploads and can be
// instructed to fail (or already-exist) per URI. Source-side methods are
// unused and return zero values.
type fakeDestAdapter struct {
	mu       sync.Mutex
	uploads  []fakeUpload     // files successfully uploaded
	failWith map[string]error // uri -> error to return from UploadFile
	failAll  error            // when non-nil, every upload fails
	indexErr error            // returned by BuildExistingIndex
	lose     map[string]bool  // uri -> upload reports success but the file never lands
}

type fakeUpload struct {
	uri, pkg, version string
}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "validation-output")
	if err != nil {
		panic(err)
	}
	validationOutputDir = dir
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func (f *fakeDestAdapter) GetKeyChain(string) (authn.Keychain, error) { return nil, nil }
func (f *fakeDestAdapter) GetConfig() types.RegistryConfig            { return types.RegistryConfig{} }
func (f *fakeDestAdapter) ValidateCredentials() (bool, error)         { return true, nil }
func (f *fakeDestAdapter) GetRegistry(context.Context, string) (types.RegistryInfo, error) {
	return types.RegistryInfo{Type: "HAR", Path: "dst-reg"}, nil
}
func (f *fakeDestAdapter) CreateRegistryIfDoesntExist(string) (bool, error) { return false, nil }
func (f *fakeDestAdapter) GetPackages(string, types.ArtifactType, *types.TreeNode) ([]types.Package, error) {
	return nil, nil
}
func (f *fakeDestAdapter) GetVersions(types.Package, *types.TreeNode, string, string, types.ArtifactType) ([]types.Version, error) {
	return nil, nil
}
func (f *fakeDestAdapter) GetFiles(string) ([]types.File, error) { return nil, nil }
func (f *fakeDestAdapter) SearchFiles(string) ([]types.SearchedFile, error) {
	return nil, nil
}
func (f *fakeDestAdapter) DownloadFile(string, string) (io.ReadCloser, http.Header, error) {
	return nil, nil, errors.New("fakeDestAdapter: DownloadFile not supported")
}
func (f *fakeDestAdapter) UploadFile(_ string, _ io.ReadCloser, file *types.File, _ http.Header, pkg, version string, _ types.ArtifactType, _ map[string]interface{}) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failAll != nil {
		return f.failAll
	}
	if err, ok := f.failWith[file.Uri]; ok {
		return err
	}
	if f.lose[file.Uri] {
		return nil
	}
	f.uploads = append(f.uploads, fakeUpload{uri: file.Uri, pkg: pkg, version: version})
	return nil
}

// present reports whether uri is at the destination: uploaded, or rejected as already existing.
func (f *fakeDestAdapter) present(uri string) bool {
	f.mu.Lock()
	err := f.failWith[uri]
	f.mu.Unlock()
	return errors.Is(err, types.ErrArtifactAlreadyExists) || f.uploaded(uri)
}

func (f *fakeDestAdapter) uploaded(uri string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.uploads {
		if u.uri == uri {
			return true
		}
	}
	return false
}
func (f *fakeDestAdapter) GetOCIImagePath(string, string, string) (string, error) { return "", nil }
func (f *fakeDestAdapter) AddNPMTag(string, string, string, string) error         { return nil }
func (f *fakeDestAdapter) VersionExists(context.Context, types.Package, string, string, string, types.ArtifactType) (bool, error) {
	return false, nil
}
func (f *fakeDestAdapter) FileExists(_ context.Context, _, _, _ string, file *types.File, _ types.ArtifactType) (bool, error) {
	return f.present(file.Uri), nil
}

func (f *fakeDestAdapter) UploadExists(_ context.Context, _ string, file *types.File, _, _ string, _ types.ArtifactType, _ map[string]interface{}) (bool, error) {
	return f.present(file.Uri), nil
}

// GetAllFilesForVersion lists the source-relative URIs uploaded under pkg/version,
// which is the form the per-version lookup matches for GENERIC and NUGET.
func (f *fakeDestAdapter) GetAllFilesForVersion(_ context.Context, _, pkg, version string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for _, u := range f.uploads {
		if strings.EqualFold(u.pkg, pkg) && strings.EqualFold(u.version, version) {
			names = append(names, u.uri)
		}
	}
	for uri, err := range f.failWith {
		if errors.Is(err, types.ErrArtifactAlreadyExists) {
			names = append(names, uri)
		}
	}
	return names, nil
}
func (f *fakeDestAdapter) BuildExistingIndex(context.Context, string, int) (*types.ExistingIndex, error) {
	return nil, f.indexErr
}
func (f *fakeDestAdapter) CreateVersion(string, string, string, types.ArtifactType, []*types.PackageFiles, map[string]interface{}) error {
	return nil
}

func (f *fakeDestAdapter) uploadedURIs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.uploads))
	for i, u := range f.uploads {
		out[i] = u.uri
	}
	return out
}

// newMockBackedService builds a MigrationService with the real jfrog adapter
// backed by the mock client as source and the given fake destination.
func newMockBackedService(cfg *types.Config, dest *fakeDestAdapter) *MigrationService {
	src := jfrog.NewAdapterWithClient(
		types.RegistryConfig{Type: types.MOCK_JFROG, Endpoint: "http://mock"},
		mock_jfrog.NewMockClient(),
	)
	return &MigrationService{config: cfg, source: src, destination: dest}
}

func baseMapping(at types.ArtifactType, srcReg string) types.RegistryMapping {
	return types.RegistryMapping{
		ArtifactType:        at,
		SourceRegistry:      srcReg,
		DestinationRegistry: "dst-reg",
	}
}

// TestRunReturnsErrorOnUploadFailures verifies bug 1: per-coordinate upload
// failures are recorded as StatusFail stats, and Run now fails the process
// instead of always returning nil.
func TestRunReturnsErrorOnUploadFailures(t *testing.T) {
	cfg := &types.Config{
		Concurrency: 1,
		Overwrite:   true,
		Mappings:    []types.RegistryMapping{baseMapping(types.NUGET, "nuget-local")},
	}
	dest := &fakeDestAdapter{failAll: errors.New("boom: destination unavailable")}
	svc := newMockBackedService(cfg, dest)

	err := svc.Run(context.Background())
	if err == nil {
		t.Fatal("expected non-nil error when uploads fail, got nil")
	}
	if !strings.Contains(err.Error(), "failed to migrate") {
		t.Errorf("error %q does not mention failed artifact count", err.Error())
	}
}

// TestRunSucceedsOnCleanMigration is the corresponding happy-path check: a
// migration with no failures still returns nil (bug 1's fix must not make
// successful runs fail).
func TestRunSucceedsOnCleanMigration(t *testing.T) {
	cfg := &types.Config{
		Concurrency: 1,
		Overwrite:   true,
		Mappings:    []types.RegistryMapping{baseMapping(types.NUGET, "nuget-local")},
	}
	dest := &fakeDestAdapter{}
	svc := newMockBackedService(cfg, dest)

	if err := svc.Run(context.Background()); err != nil {
		t.Fatalf("expected nil error for clean migration, got: %v", err)
	}
	// nuget-local: 1.0.0.nupkg, 2.0.0.nupkg, 2.0.0.snupkg parse as package files.
	uploads := dest.uploadedURIs()
	if len(uploads) != 3 {
		t.Fatalf("expected 3 uploads, got %d: %v", len(uploads), uploads)
	}
}

// TestRunFailsValidationForLostUpload covers an upload the destination accepted but
// does not hold: the migration stats report success, validation reports it missing,
// the report is written and the run fails.
func TestRunFailsValidationForLostUpload(t *testing.T) {
	lost := "/foo/company.grpc.pkg/2.0.0/company.grpc.pkg.2.0.0.nupkg"
	cfg := &types.Config{
		Concurrency: 1,
		Overwrite:   true,
		Validate:    true,
		Mappings:    []types.RegistryMapping{baseMapping(types.NUGET, "nuget-local")},
	}
	dest := &fakeDestAdapter{lose: map[string]bool{lost: true}}

	err := newMockBackedService(cfg, dest).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "1 of 3 migrated artifact(s) failed post-migration validation") {
		t.Fatalf("err = %v, want a validation failure for the lost upload", err)
	}

	reports, _ := filepath.Glob(filepath.Join(validationOutputDir, "validation_report_*.json"))
	if len(reports) == 0 {
		t.Fatal("no validation report written")
	}
	sort.Strings(reports)
	data, readErr := os.ReadFile(reports[len(reports)-1])
	if readErr != nil {
		t.Fatalf("read report: %v", readErr)
	}
	var report validationReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatalf("parse report: %v", err)
	}
	if report.Summary.Missing != 1 || report.Summary.Verified != 2 {
		t.Fatalf("summary = %+v, want 1 missing and 2 verified", report.Summary)
	}
	for _, r := range report.Results {
		if (r.Uri == lost) != (r.Status == types.ValidationMissing) {
			t.Errorf("result %+v: only %s should be missing", r, lost)
		}
	}
}

// TestRunSkipsValidationUnlessRequested covers the default: without Validate the lost
// upload goes unnoticed and no report is written.
func TestRunSkipsValidationUnlessRequested(t *testing.T) {
	lost := "/foo/company.grpc.pkg/2.0.0/company.grpc.pkg.2.0.0.nupkg"
	cfg := &types.Config{
		Concurrency: 1,
		Overwrite:   true,
		Mappings:    []types.RegistryMapping{baseMapping(types.NUGET, "nuget-local")},
	}
	before, _ := filepath.Glob(filepath.Join(validationOutputDir, "validation_report_*.json"))

	if err := newMockBackedService(cfg, &fakeDestAdapter{lose: map[string]bool{lost: true}}).Run(context.Background()); err != nil {
		t.Fatalf("err = %v, want nil with validation off", err)
	}
	if after, _ := filepath.Glob(filepath.Join(validationOutputDir, "validation_report_*.json")); len(after) != len(before) {
		t.Errorf("validation report written with validation off: %v", after)
	}
}

func TestRunIndexFailure(t *testing.T) {
	tests := []struct {
		artifactType types.ArtifactType
		srcReg       string
		wantErr      bool
	}{
		{types.MAVEN, "maven-local", true},
		{types.NPM, "npm-local", true},
		{types.NUGET, "nuget-local", false},
	}
	for _, tt := range tests {
		t.Run(string(tt.artifactType), func(t *testing.T) {
			cfg := &types.Config{
				Concurrency: 1,
				Mappings:    []types.RegistryMapping{baseMapping(tt.artifactType, tt.srcReg)},
			}
			dest := &fakeDestAdapter{indexErr: types.NewStatusError(http.StatusForbidden, "forbidden")}

			err := newMockBackedService(cfg, dest).Run(context.Background())
			uploads := dest.uploadedURIs()
			if tt.wantErr && (err == nil || len(uploads) != 0) {
				t.Fatalf("err = %v, uploads = %v; want an error and no uploads", err, uploads)
			}
			if !tt.wantErr && (err != nil || len(uploads) == 0) {
				t.Fatalf("err = %v, uploads = %v; want per-version fallback to migrate", err, uploads)
			}
		})
	}
}

// TestRunPackageFiltersVersionSelector verifies bug 2 end-to-end: a
// packageFilters entry naming a specific version narrows the migrated files
// to that version only.
func TestRunPackageFiltersVersionSelector(t *testing.T) {
	cfg := &types.Config{
		Concurrency: 1,
		Overwrite:   true,
		Mappings: []types.RegistryMapping{{
			ArtifactType:        types.NUGET,
			SourceRegistry:      "nuget-local",
			DestinationRegistry: "dst-reg",
			PackageFilters: []types.PackageSelector{
				{Package: "company.grpc.pkg", Versions: []string{"1.0.0"}},
			},
		}},
	}
	dest := &fakeDestAdapter{}
	svc := newMockBackedService(cfg, dest)

	if err := svc.Run(context.Background()); err != nil {
		t.Fatalf("expected nil error, got: %v", err)
	}
	uploads := dest.uploadedURIs()
	if len(uploads) != 1 || !strings.Contains(uploads[0], "1.0.0") {
		t.Fatalf("expected only the 1.0.0 version to upload, got: %v", uploads)
	}
}

// TestRunPackageFiltersFileSelector verifies bug 2 end-to-end at file
// granularity: a packageFilters entry naming a specific file narrows the
// migrated files to that file only, across versions.
func TestRunPackageFiltersFileSelector(t *testing.T) {
	cfg := &types.Config{
		Concurrency: 1,
		Overwrite:   true,
		Mappings: []types.RegistryMapping{{
			ArtifactType:        types.NUGET,
			SourceRegistry:      "nuget-local",
			DestinationRegistry: "dst-reg",
			PackageFilters: []types.PackageSelector{
				{Package: "company.grpc.pkg", Files: []string{"company.grpc.pkg.2.0.0.snupkg"}},
			},
		}},
	}
	dest := &fakeDestAdapter{}
	svc := newMockBackedService(cfg, dest)

	if err := svc.Run(context.Background()); err != nil {
		t.Fatalf("expected nil error, got: %v", err)
	}
	uploads := dest.uploadedURIs()
	if len(uploads) != 1 || !strings.Contains(uploads[0], "snupkg") {
		t.Fatalf("expected only the .snupkg file to upload, got: %v", uploads)
	}
}

// TestRunPackageFiltersUnmatchedPackageMigratesNothing verifies bug 2: when
// packageFilters is set and the source package is not named in it, nothing
// migrates (the allow-list blocks it).
func TestRunPackageFiltersUnmatchedPackageMigratesNothing(t *testing.T) {
	cfg := &types.Config{
		Concurrency: 1,
		Overwrite:   true,
		Mappings: []types.RegistryMapping{{
			ArtifactType:        types.NUGET,
			SourceRegistry:      "nuget-local",
			DestinationRegistry: "dst-reg",
			PackageFilters: []types.PackageSelector{
				{Package: "some-other-package"},
			},
		}},
	}
	dest := &fakeDestAdapter{}
	svc := newMockBackedService(cfg, dest)

	if err := svc.Run(context.Background()); err != nil {
		t.Fatalf("expected nil error, got: %v", err)
	}
	if uploads := dest.uploadedURIs(); len(uploads) != 0 {
		t.Fatalf("expected no uploads, got: %v", uploads)
	}
}
