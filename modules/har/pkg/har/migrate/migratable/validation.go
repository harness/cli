package migratable

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/rs/zerolog/log"

	"github.com/harness/cli/modules/har/pkg/har/migrate/adapter"
	"github.com/harness/cli/modules/har/pkg/har/migrate/types"
)

// indexCovered reports the types whose files are looked up in the destination index,
// both to skip existing files and to validate the migration.
func indexCovered(t types.ArtifactType) bool {
	switch t {
	case types.GENERIC, types.RAW, types.MAVEN, types.PYTHON,
		types.NUGET, types.NPM, types.DART, types.PUPPET:
		return true
	}
	return false
}

// reportsPresent reports whether stat says the coordinate is at the destination.
func reportsPresent(stat types.FileStat) bool {
	return stat.Status == types.StatusSuccess ||
		(stat.Status == types.StatusSkip && stat.Reason == types.SkipReasonAlreadyExists)
}

// expectFile records a file migrated by a version or file job. Index-covered types are
// validated against the destination index; the others are checked file by file.
func expectFile(
	stats *types.TransferStats,
	dest adapter.Adapter,
	registryPath string,
	artifactType types.ArtifactType,
	pkg string,
	version types.Version,
	file *types.File,
	stat types.FileStat,
) {
	if !reportsPresent(stat) || file == nil {
		return
	}
	// HAR's artifact listing omits RAW files, so they are checked like File.Pre does.
	if indexCovered(artifactType) && artifactType != types.RAW {
		e := types.ExpectedArtifact{
			Stat:         stat,
			ArtifactType: artifactType,
			DestRegistry: registryPath,
			Pkg:          pkg,
			Version:      version.Name,
			File:         file,
		}
		// Version.Pre has no per-version lookup for MAVEN and NPM either.
		if artifactType != types.MAVEN && artifactType != types.NPM {
			e.Fallback = func(ctx context.Context) (bool, error) {
				return existsInVersionListing(ctx, dest, registryPath, artifactType, pkg, version, file)
			}
		}
		stats.Expect(e)
		return
	}
	expectPresent(stats, artifactType, stat, func(ctx context.Context) (bool, error) {
		return dest.FileExists(ctx, registryPath, pkg, version.Name, file, artifactType)
	})
}

// existsInVersionListing repeats the lookup Version.Pre and File.Pre make when there
// is no destination index.
func existsInVersionListing(
	ctx context.Context,
	dest adapter.Adapter,
	registryPath string,
	artifactType types.ArtifactType,
	pkg string,
	version types.Version,
	file *types.File,
) (bool, error) {
	destPkg, destVersion := destCoordinates(artifactType, pkg, version)
	names, err := dest.GetAllFilesForVersion(ctx, registryPath, destPkg, destVersion)
	if err != nil {
		return false, err
	}
	fileName := strings.ToLower(file.Name)
	fileURI := strings.TrimPrefix(strings.ToLower(file.Uri), "/")
	for _, n := range names {
		lower := strings.TrimPrefix(strings.ToLower(n), "/")
		if lower == fileName || lower == fileURI ||
			(artifactType == types.DART && strings.HasSuffix(lower, ".tar.gz")) {
			return true, nil
		}
	}
	return false, nil
}

// expectPresent records a coordinate validated by an existence check.
func expectPresent(
	stats *types.TransferStats,
	artifactType types.ArtifactType,
	stat types.FileStat,
	exists func(ctx context.Context) (bool, error),
) {
	if !reportsPresent(stat) {
		return
	}
	stats.Expect(types.ExpectedArtifact{
		Stat:         stat,
		ArtifactType: artifactType,
		Check: func(ctx context.Context) types.ValidationResult {
			return presenceResult(checkExistsWithRetry(ctx, log.Logger, func() (bool, error) { return exists(ctx) }))
		},
	})
}

func presenceResult(found bool, err error) types.ValidationResult {
	switch {
	case err != nil:
		return types.ValidationResult{Status: types.ValidationError, Error: err.Error()}
	case !found:
		return types.ValidationResult{Status: types.ValidationMissing, Error: "not found at destination"}
	}
	return types.ValidationResult{Status: types.ValidationVerified}
}

// expectOCI records an OCI repository whose tags must all be at the destination with
// the source manifest digest.
func expectOCI(
	stats *types.TransferStats,
	artifactType types.ArtifactType,
	stat types.FileStat,
	srcImage, dstImage string,
	craneOpts []crane.Option,
	concurrency int,
) {
	if !reportsPresent(stat) {
		return
	}
	stats.Expect(types.ExpectedArtifact{
		Stat:         stat,
		ArtifactType: artifactType,
		Check: func(context.Context) types.ValidationResult {
			return validateOCITags(srcImage, dstImage, craneOpts, concurrency)
		},
	})
}

func validateOCITags(srcImage, dstImage string, craneOpts []crane.Option, concurrency int) types.ValidationResult {
	tags, err := crane.ListTags(srcImage, craneOpts...)
	if err != nil {
		return types.ValidationResult{Status: types.ValidationError,
			Error: fmt.Sprintf("list source tags for %s: %v", srcImage, err)}
	}
	srcHost := ""
	if srcRepo, perr := name.NewRepository(srcImage, crane.GetOptions(craneOpts...).Name...); perr == nil {
		srcHost = srcRepo.RegistryStr()
	}

	var (
		mu                         sync.Mutex
		missing, mismatched, fails []string
		wg                         sync.WaitGroup
	)
	sem := make(chan struct{}, workerLimit(concurrency))
	for _, tag := range tags {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			srcDigest, err := crane.Digest(srcImage+":"+tag, craneOpts...)
			if err != nil {
				if !isStaleSourceManifestErr(err, srcHost) {
					mu.Lock()
					fails = append(fails, fmt.Sprintf("%s: resolve source digest: %v", tag, err))
					mu.Unlock()
				}
				return
			}
			dstDigest, err := crane.Digest(dstImage+":"+tag, craneOpts...)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case isNotFound(err):
				missing = append(missing, tag)
			case err != nil:
				fails = append(fails, fmt.Sprintf("%s: resolve destination digest: %v", tag, err))
			case dstDigest != srcDigest:
				mismatched = append(mismatched, fmt.Sprintf("%s (source %s, destination %s)", tag, srcDigest, dstDigest))
			}
		}()
	}
	wg.Wait()

	switch {
	case len(fails) > 0:
		sort.Strings(fails)
		return types.ValidationResult{Status: types.ValidationError, Error: strings.Join(fails, "; ")}
	case len(missing) > 0:
		sort.Strings(missing)
		return types.ValidationResult{Status: types.ValidationMissing,
			Error: fmt.Sprintf("%d of %d tag(s) not found at destination: %s", len(missing), len(tags), strings.Join(missing, ", "))}
	case len(mismatched) > 0:
		sort.Strings(mismatched)
		return types.ValidationResult{Status: types.ValidationChecksumMismatch, Checksum: types.ChecksumDigest,
			Error: fmt.Sprintf("%d of %d tag(s) differ: %s", len(mismatched), len(tags), strings.Join(mismatched, ", "))}
	}
	return types.ValidationResult{Status: types.ValidationVerified, Checksum: types.ChecksumDigest}
}

func isNotFound(err error) bool {
	var terr *transport.Error
	return errors.As(err, &terr) && terr.StatusCode == http.StatusNotFound
}

func workerLimit(concurrency int) int {
	if concurrency <= 0 {
		return 4
	}
	return concurrency
}

// Validate checks every expected coordinate at the destination once the migration
// has finished. Index-covered files are looked up in one fresh index per destination
// registry and their checksums compared with the source's; every other coordinate
// runs its own check.
func Validate(
	ctx context.Context,
	dest adapter.Adapter,
	expected []types.ExpectedArtifact,
	concurrency int,
) []types.ValidationResult {
	results := make([]types.ValidationResult, len(expected))
	byRegistry := map[string][]int{}
	var checked []int
	for i, e := range expected {
		if e.Check != nil {
			checked = append(checked, i)
		} else {
			byRegistry[e.DestRegistry] = append(byRegistry[e.DestRegistry], i)
		}
	}

	for registry, members := range byRegistry {
		idx, err := checkExistsWithRetry(ctx, log.Logger, func() (*types.ExistingIndex, error) {
			return dest.BuildExistingIndex(ctx, registry, concurrency)
		})
		if err == nil && idx != nil {
			for _, i := range members {
				results[i] = validateIndexed(expected[i], idx)
			}
			continue
		}
		if err != nil {
			log.Warn().Err(err).Str("registry", registry).
				Msg("Could not index destination registry for validation; checking per version")
		}
		for _, i := range members {
			e := expected[i]
			if e.Fallback == nil {
				checked = append(checked, i)
				continue
			}
			expected[i].Check = func(ctx context.Context) types.ValidationResult {
				return presenceResult(checkExistsWithRetry(ctx, log.Logger, func() (bool, error) { return e.Fallback(ctx) }))
			}
			checked = append(checked, i)
		}
	}

	var wg sync.WaitGroup
	sem := make(chan struct{}, workerLimit(concurrency))
	for _, i := range checked {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if expected[i].Check == nil {
				results[i] = types.ValidationResult{Status: types.ValidationError,
					Error: fmt.Sprintf("could not index destination registry %s", expected[i].DestRegistry)}
				return
			}
			results[i] = expected[i].Check(ctx)
		}()
	}
	wg.Wait()

	for i, e := range expected {
		results[i].Name = e.Stat.Name
		results[i].Registry = e.Stat.Registry
		results[i].Uri = e.Stat.Uri
		results[i].ArtifactType = e.ArtifactType
	}
	return results
}

func validateIndexed(e types.ExpectedArtifact, idx *types.ExistingIndex) types.ValidationResult {
	digest, ok := idx.LookupFile(e.Pkg, e.Version, e.File.Uri, e.ArtifactType)
	if !ok {
		return types.ValidationResult{Status: types.ValidationMissing, Error: "not found at destination"}
	}
	algorithm, match, compared := types.CompareDigest(e.File, digest)
	if compared && !match {
		src, dst := e.File.SHA1, digest.SHA1
		if algorithm == types.ChecksumSHA256 {
			src, dst = e.File.SHA2, digest.SHA256
		}
		return types.ValidationResult{Status: types.ValidationChecksumMismatch, Checksum: algorithm,
			Error: fmt.Sprintf("%s differs: source %s, destination %s", algorithm, strings.ToLower(src), dst)}
	}
	return types.ValidationResult{Status: types.ValidationVerified, Checksum: algorithm}
}
