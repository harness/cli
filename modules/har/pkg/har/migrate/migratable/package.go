package migratable

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/harness/cli/modules/har/pkg/har/migrate/adapter"
	"github.com/harness/cli/modules/har/pkg/har/migrate/engine"
	"github.com/harness/cli/modules/har/pkg/har/migrate/lib"
	"github.com/harness/cli/modules/har/pkg/har/migrate/migratable/sizeutil"
	"github.com/harness/cli/modules/har/pkg/har/migrate/tree"
	"github.com/harness/cli/modules/har/pkg/har/migrate/types"
	"github.com/harness/cli/modules/har/pkg/har/migrate/util"

	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/static"
	types2 "github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/google/uuid"
	"github.com/pterm/pterm"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"golang.org/x/sync/errgroup"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
)

type Package struct {
	srcRegistry           string
	sourcePackageHostname string
	destRegistry          string
	srcAdapter            adapter.Adapter
	destAdapter           adapter.Adapter
	artifactType          types.ArtifactType
	logger                zerolog.Logger
	pkg                   types.Package
	node                  *types.TreeNode
	stats                 *types.TransferStats
	skipMigration         bool
	skipReason            string
	mapping               *types.RegistryMapping
	config                *types.Config
	registry              types.RegistryInfo
	dryRunStats           *types.DryRunStats
	unfilteredRoot        *types.TreeNode
	existingIndex         *types.ExistingIndex
	files                 []types.File
}

func NewPackageJob(
	src adapter.Adapter,
	dest adapter.Adapter,
	srcRegistry string,
	sourcePackageHostname string,
	destRegistry string,
	artifactType types.ArtifactType,
	pkg types.Package,
	node *types.TreeNode,
	stats *types.TransferStats,
	mapping *types.RegistryMapping,
	config *types.Config,
	registry types.RegistryInfo,
	dryRunStats *types.DryRunStats,
	unfilteredRoot *types.TreeNode,
	existingIndex *types.ExistingIndex,
	files []types.File,
) engine.Job {
	jobID := uuid.New().String()

	jobLogger := log.With().
		Str("job_type", "package").
		Str("job_id", jobID).
		Str("source_registry", srcRegistry).
		Str("dest_registry", destRegistry).
		Str("package", pkg.Name).
		Logger()

	return &Package{
		srcRegistry:           srcRegistry,
		sourcePackageHostname: sourcePackageHostname,
		destRegistry:          destRegistry,
		srcAdapter:            src,
		destAdapter:           dest,
		artifactType:          artifactType,
		logger:                jobLogger,
		pkg:                   pkg,
		node:                  node,
		stats:                 stats,
		mapping:               mapping,
		config:                config,
		registry:              registry,
		dryRunStats:           dryRunStats,
		unfilteredRoot:        unfilteredRoot,
		existingIndex:         existingIndex,
		files:                 files,
	}
}

func (r *Package) Info() string {
	return r.srcRegistry + " " + r.pkg.Name + " " + r.pkg.Version
}

// Pre Create package at destination if it doesn't exist
func (r *Package) Pre(ctx context.Context) error {
	// Extract trace ID from context if available
	traceID, _ := ctx.Value("trace_id").(string)
	logger := r.logger.With().
		Str("step", "pre").
		Str("trace_id", traceID).
		Logger()
	logger.Info().Msg("Starting package pre-migration step")
	startTime := time.Now()

	// Skip destination checks in dry-run mode
	if r.config.DryRun {
		logger.Info().Msg("Dry-run mode: skipping destination package checks")
		logger.Info().
			Dur("duration", time.Since(startTime)).
			Msg("Completed package pre-migration step (dry-run)")
		return nil
	}

	if !r.config.Overwrite && ((r.artifactType == types.HELM_LEGACY || r.artifactType == types.HELM_HTTP) && r.pkg.Name != "" && r.pkg.Version != "") {
		exists, err := checkExistsWithRetry(ctx, logger, func() (bool, error) {
			return r.helmVersionExists(ctx)
		})
		if err != nil {
			logger.Error().Err(err).Msgf("Failed to check if version exists Registry [%s], Package [%s/%s]",
				r.destRegistry,
				r.pkg.Name, r.pkg.Version)
			r.skipMigration = true
			r.skipReason = "destination existence check failed"
			r.stats.Add(types.FileStat{
				Name:     r.pkg.Name,
				Registry: r.srcRegistry,
				Uri:      r.pkg.Version,
				Size:     int64(r.pkg.Size),
				Status:   types.StatusFail,
				Error:    existenceCheckError(err).Error(),
			})
			return nil
		}
		if exists {
			util.GetSkipPrinter().Println(fmt.Sprintf("Registry [%s], Package [%s/%s] already exists", r.destRegistry,
				r.pkg.Name, r.pkg.Version))
			r.skipMigration = true
			r.skipReason = "version already exists in destination registry"
			stat := types.FileStat{
				Name:     r.pkg.Name,
				Registry: r.srcRegistry,
				Uri:      r.pkg.Version,
				Size:     int64(r.pkg.Size),
				Status:   types.StatusSkip,
				Reason:   types.SkipReasonAlreadyExists,
			}
			r.stats.Add(stat)
			expectPresent(r.stats, r.artifactType, stat, r.helmVersionExists)
			return nil
		}
	}

	if !r.config.Overwrite && (r.artifactType == types.DOCKER || r.artifactType == types.HELM) {
		srcImage, dstImage, err := r.ociImagePaths()
		if err != nil {
			logger.Error().Ctx(ctx).Err(err).Msg("Failed to resolve OCI image paths")
			return r.recordFailure(r.pkg.Name, err)
		}
		logger.Info().Ctx(ctx).Msgf("Checking if should be skipped -- repository %s to %s", srcImage, dstImage)

		keyChain, err := lib.CreateCraneKeychain(r.srcAdapter, r.destAdapter, r.sourcePackageHostname)
		if err != nil {
			log.Error().Ctx(ctx).Err(err).Msgf("Failed to create keyChain: %v", err)
			pterm.Error.Println(fmt.Sprintf("Failed to create keyChain: %v", err))
			return r.recordFailure(r.pkg.Name, err)
		}

		craneOpts := []crane.Option{
			crane.WithContext(ctx),
			crane.WithJobs(r.config.Concurrency),
			crane.WithNoClobber(!r.config.Overwrite),
			crane.WithAuthFromKeychain(keyChain),
			crane.WithUserAgent(util.UserAgentString()),
		}
		if r.srcAdapter.GetConfig().Insecure {
			craneOpts = append(craneOpts, crane.Insecure)
		}

		tags, err := crane.ListTags(srcImage, craneOpts...)
		co := crane.GetOptions(craneOpts...)
		remoteOpts := co.Remote
		if err != nil {
			return r.recordFailure(r.pkg.Name, fmt.Errorf("list source tags for %s: %w", srcImage, err))
		}
		for _, tag := range tags {
			dst := fmt.Sprintf("%s:%s", dstImage, tag)
			// HEAD the destination tag – 200 ⇒ already present.
			logger.Info().Ctx(ctx).Msgf("Checking if dst %s already exists", dst)
			reference, err := name.ParseReference(dst)
			if err != nil {
				logger.Error().Err(err).Str("dst", dst).Msgf("Failed to parse destination reference %q, skipping tag",
					dst)
				continue
			}
			if _, err := remote.Head(reference, remoteOpts...); err == nil {
				util.GetSkipPrinter().Println(fmt.Sprintf("Registry [%s], Package [%s:%s] already exists",
					r.destRegistry,
					r.pkg.Name, tag))
				stat := types.FileStat{
					Name:     r.pkg.Name,
					Registry: r.srcRegistry,
					Uri:      r.pkg.Name + ":" + tag,
					Size:     0,
					Status:   types.StatusSkip,
					Reason:   types.SkipReasonAlreadyExists,
				}
				r.stats.Add(stat)
			}
		}

	}

	logger.Info().
		Dur("duration", time.Since(startTime)).
		Msg("Completed registry pre-migration step")
	return nil
}

// Migrate Create down stream packages and migrate them
func (r *Package) Migrate(ctx context.Context) error {
	traceID, _ := ctx.Value("trace_id").(string)
	logger := r.logger.With().
		Str("step", "migrate").
		Str("trace_id", traceID).
		Logger()

	logger.Info().Msg("Starting registry migration step")

	startTime := time.Now()

	if r.skipMigration {
		logger.Info().Msgf("Skipping migration: %s", r.skipReason)
		return nil
	}

	// In dry-run mode, add package to directory structure
	if r.config.DryRun && r.dryRunStats != nil {
		r.addPackageToDryRunDirectory()
		logger.Info().Msgf("Dry-run: processing package %s", r.pkg.Name)
	}

	if r.artifactType == types.DOCKER || r.artifactType == types.HELM {
		if r.config.DryRun {
			logger.Info().Msgf("Dry-run: would copy repository %s/%s to %s", r.srcRegistry, r.pkg.Name, r.destRegistry)
			return nil
		}

		r.migrateOCI(ctx, logger)

	} else if r.artifactType == types.HELM_LEGACY {
		// TODO: Replace by providing function to this migration job instead of complete implementation here.
		r.migrateLegacyHelm(ctx)
	} else if r.artifactType == types.HELM_HTTP {
		r.migrateHelmHTTP(ctx)
	} else if r.artifactType == types.DEBIAN {
		r.migrateDebian(ctx)
	} else if r.artifactType == types.CONAN {
		r.migrateConan(ctx)
	} else if r.artifactType == types.RPM {
		r.migrateRPM(ctx)
	} else if r.artifactType == types.CONDA {
		r.migrateConda(ctx)
	} else if r.artifactType == types.COMPOSER {
		r.migrateComposer(ctx)
	} else if r.artifactType == types.SWIFT {
		r.migrateSwift(ctx)
	} else if r.artifactType == types.CRAN {
		r.migrateCran(ctx)
	} else {
		versions, err := r.srcAdapter.GetVersions(r.pkg, r.node, r.srcRegistry, r.pkg.Name, r.artifactType)
		if err != nil {
			logger.Error().Err(err).Msg("Failed to get versions")
			return r.recordFailure(r.pkg.Name, fmt.Errorf("get versions failed: %w", err))
		}

		// Apply the opt-in version selector (packageFilters[].versions). When the
		// current package is named in packageFilters with a non-empty versions list,
		// only the named versions are migrated.
		if sel, hasFilters, matched := util.SelectorForPackage(r.mapping, r.pkg.Name); hasFilters && matched && len(sel.Versions) > 0 {
			originalCount := len(versions)
			filtered := versions[:0:0]
			for _, v := range versions {
				if util.VersionSelectedBySelector(sel, v.Name) {
					filtered = append(filtered, v)
				}
			}
			versions = filtered
			logger.Info().Msgf("Version selector filter for package %s: %d -> %d versions", r.pkg.Name, originalCount, len(versions))
		}

		var jobs []engine.Job
		for _, version := range versions {
			versionNode, err := tree.GetNodeForPath(r.node, version.Path)
			if err != nil {
				if !r.filtersMayPruneTree() {
					logger.Error().Err(err).Str("version", version.Name).Msg("Failed to get node for version")
					return r.recordFailure(r.pkg.Name+"/"+version.Name,
						fmt.Errorf("get node for version %s of package %s failed: %w", version.Name, r.pkg.Name, err))
				}
				logger.Debug().Str("version", version.Name).Msg("version not in filtered tree, skipping (out of date-filter window)")
				continue
			}
			job := NewVersionJob(r.srcAdapter, r.destAdapter, r.srcRegistry, r.destRegistry, r.artifactType, r.pkg,
				version, versionNode, r.stats, r.mapping, r.config, r.registry, r.dryRunStats, r.unfilteredRoot, r.existingIndex)
			jobs = append(jobs, job)
		}

		log.Info().Msgf("Jobs length: %d", len(jobs))

		eng := engine.NewEngine(r.config.Concurrency, jobs)
		err = eng.Execute(ctx)
		if err != nil {
			logger.Error().Err(err).Msg("Engine execution saw following errors")
			return fmt.Errorf("package %s: version migration errors: %w", r.pkg.Name, err)
		}
	}

	logger.Info().
		Dur("duration", time.Since(startTime)).
		Msg("Completed package migration step")
	return nil
}

// recordFailure makes a step error that aborts the package visible in the result
// file and summary; the engine alone only joins it into the aggregate error.
func (r *Package) recordFailure(uri string, err error) error {
	r.stats.Add(types.FileStat{
		Name:     r.pkg.Name,
		Registry: r.srcRegistry,
		Uri:      uri,
		Status:   types.StatusFail,
		Error:    err.Error(),
	})
	return err
}

func (r *Package) filtersMayPruneTree() bool {
	return util.IsTimeBasedFilterPresent(r.mapping) ||
		len(r.mapping.IncludePatterns) > 0 || len(r.mapping.ExcludePatterns) > 0
}

func (r *Package) ociImagePaths() (srcImage, dstImage string, err error) {
	if srcImage, err = r.srcAdapter.GetOCIImagePath(r.srcRegistry, r.sourcePackageHostname, r.pkg.Name); err != nil {
		return "", "", fmt.Errorf("resolve source image path for %s: %w", r.pkg.Name, err)
	}
	if dstImage, err = r.destAdapter.GetOCIImagePath(r.destRegistry, "", r.pkg.Name); err != nil {
		return "", "", fmt.Errorf("resolve destination image path for %s: %w", r.pkg.Name, err)
	}
	return srcImage, dstImage, nil
}

// migrateOCI copies a Docker/Helm-OCI repository from source to destination.
// Overwrite=true uses crane.CopyRepository (fast, parallel) with per-tag
// fallback on failure. Overwrite=false skips the bulk path and goes straight
// to per-tag digest comparison — crane's name-based no-clobber cannot detect
// a tag re-pointed to a different digest, so digest comparison is required.
// Either path records exactly one stat for the whole image.
func (r *Package) migrateOCI(ctx context.Context, logger zerolog.Logger) {
	srcImage, dstImage, pathErr := r.ociImagePaths()
	if pathErr != nil {
		log.Error().Ctx(ctx).Err(pathErr).Msgf("Failed to resolve OCI image paths for %s", r.pkg.Name)
		pterm.Error.Println(fmt.Sprintf("Failed to resolve image paths for %s: %v", r.pkg.Name, pathErr))
		r.stats.Add(types.FileStat{
			Name:     r.pkg.Name,
			Registry: r.srcRegistry,
			Uri:      r.pkg.Name,
			Status:   types.StatusFail,
			Error:    pathErr.Error(),
		})
		return
	}

	pterm.Info.Println(fmt.Sprintf("Copying repository %s to %s", srcImage, dstImage))
	logger.Info().Ctx(ctx).Msgf("Copying repository %s to %s", srcImage, dstImage)

	stat := types.FileStat{
		Name:     r.pkg.Name,
		Registry: r.srcRegistry,
		Uri:      srcImage,
		Size:     0,
		Status:   types.StatusSuccess,
	}

	keyChain, err := lib.CreateCraneKeychain(r.srcAdapter, r.destAdapter, r.sourcePackageHostname)
	if err != nil {
		// Without a keychain the copy can only fall back to anonymous auth,
		// which either fails with a misleading "unauthorized" that buries
		// this root cause, or succeeds and contradicts the failed stat.
		log.Error().Ctx(ctx).Err(err).Msgf("Failed to create keyChain: %v", err)
		pterm.Error.Println(fmt.Sprintf("Failed to create keyChain: %v", err))
		stat.Error = err.Error()
		stat.Status = types.StatusFail
		r.stats.Add(stat)
		return
	}

	craneOpts := []crane.Option{
		crane.WithUserAgent(util.UserAgentString()),
		crane.WithContext(ctx),
		crane.WithJobs(r.config.Concurrency),
		crane.WithNoClobber(!r.config.Overwrite),
		crane.WithAuthFromKeychain(keyChain),
	}
	if r.srcAdapter.GetConfig().Insecure {
		craneOpts = append(craneOpts, crane.Insecure)
	}

	if !r.config.Overwrite {
		res, tagErr := r.copyTagsIndividually(ctx, logger, srcImage, dstImage, craneOpts)
		r.finishOCICopy(ctx, &stat, res, tagErr, srcImage, dstImage)
		r.recordOCI(stat, srcImage, dstImage, craneOpts)
		return
	}

	// Fast path: bulk parallel copy of every tag.
	if err := crane.CopyRepository(srcImage, dstImage, craneOpts...); err == nil {
		pterm.Success.Println(fmt.Sprintf("Copy repository %s to %s completed", srcImage, dstImage))
		r.recordOCI(stat, srcImage, dstImage, craneOpts)
		return
	}
	log.Warn().Ctx(ctx).
		Msgf("Bulk copy of %s failed; retrying tag-by-tag to isolate stale/orphaned tags", srcImage)
	pterm.Warning.Println(fmt.Sprintf("Bulk copy of %s failed; retrying tag-by-tag", srcImage))

	// Slow path: a bad tag took down the bulk copy. Retry per tag so orphaned
	// source manifests are skipped and the rest of the image still migrates.
	res, tagErr := r.copyTagsIndividually(ctx, logger, srcImage, dstImage, craneOpts)
	r.finishOCICopy(ctx, &stat, res, tagErr, srcImage, dstImage)
	r.recordOCI(stat, srcImage, dstImage, craneOpts)
}

// recordOCI adds the image stat and queues its tags for validation.
func (r *Package) recordOCI(stat types.FileStat, srcImage, dstImage string, craneOpts []crane.Option) {
	r.stats.Add(stat)
	expectOCI(r.stats, r.artifactType, stat, srcImage, dstImage, craneOpts, r.config.Concurrency)
}

// finishOCICopy sets stat's Status/Error from a copyTagsIndividually result,
// preserving the single-stat-per-image contract described on migrateOCI:
// Success when at least one tag migrated or all tags were already in
// sync/skipped, Skip when there was nothing to do at all, Fail on a genuine
// per-tag failure.
func (r *Package) finishOCICopy(
	ctx context.Context, stat *types.FileStat, res copyResult, err error, srcImage, dstImage string,
) {
	switch {
	case err != nil:
		log.Error().Ctx(ctx).Err(err).Msgf("Failed to copy repository %s to %s", srcImage, dstImage)
		pterm.Error.Println(fmt.Sprintf("Failed to copy repository %s to %s", srcImage, dstImage))
		stat.Error = err.Error()
		stat.Status = types.StatusFail
	case res.migrated == 0 && res.skipped == 0:
		// No tags at all: nothing was copied and nothing was pre-existing.
		// Recording Success here would mask a source that resolved to an empty
		// repository, so mark it Skip instead.
		stat.Status = types.StatusSkip
		stat.Reason = types.SkipReasonNoContent
		pterm.Warning.Println(fmt.Sprintf("Repository %s had no tags to copy", srcImage))
	case res.migrated == 0:
		// Every tag was already in sync (or an orphaned source we skipped); the
		// image is effectively up to date, so this is a success.
		pterm.Success.Println(fmt.Sprintf(
			"Copy repository %s to %s completed (all %d tags already in sync/skipped)", srcImage, dstImage, res.skipped))
	default:
		pterm.Success.Println(fmt.Sprintf("Copy repository %s to %s completed", srcImage, dstImage))
	}
}

// copyResult summarises the outcome of a per-tag copy pass so the caller can
// choose a single honest image-level stat.
type copyResult struct {
	migrated int
	skipped  int
	failed   int
	total    int
}

// copyTagsIndividually copies tags in parallel with per-tag isolation: one
// failed tag never cancels siblings. Skips by digest comparison rather than
// name, so moved tags are corrected. Does not touch r.stats — returns a
// summary and a non-nil error when at least one tag genuinely failed.
func (r *Package) copyTagsIndividually(
	ctx context.Context, logger zerolog.Logger, srcImage, dstImage string, craneOpts []crane.Option,
) (copyResult, error) {
	var res copyResult

	// Resolve the SOURCE registry host once. crane.Copy conflates source-fetch
	// and destination-push errors into one *transport.Error, so we key the
	// stale-manifest classifier on the failing request's host: only a not-found
	// against the SOURCE is a stale/orphaned manifest we may skip.
	srcHost := ""
	if srcRepo, perr := name.NewRepository(srcImage, crane.GetOptions(craneOpts...).Name...); perr == nil {
		srcHost = srcRepo.RegistryStr()
	}

	// Enumerate source tags. A failure here is a genuine image-level failure
	// (auth, DNS, repository gone) — there is nothing to iterate.
	tags, err := crane.ListTags(srcImage, craneOpts...)
	if err != nil {
		log.Error().Ctx(ctx).Err(err).Msgf("Failed to list tags for %s", srcImage)
		return res, fmt.Errorf("list source tags for %s: %w", srcImage, err)
	}
	res.total = len(tags)

	// Push must be able to overwrite a destination tag whose digest differs
	// from the source, so no-clobber is dropped here — the digest comparison
	// below is what decides whether a push happens, replacing name-based
	// no-clobber as the skip mechanism.
	pushOpts := withoutNoClobber(craneOpts)

	var (
		mu         sync.Mutex
		failedErrs []error
	)
	g, _ := errgroup.WithContext(ctx)
	if r.config.Concurrency > 0 {
		g.SetLimit(r.config.Concurrency)
	}

	for _, tag := range tags {
		g.Go(func() error {
			src := fmt.Sprintf("%s:%s", srcImage, tag)
			dst := fmt.Sprintf("%s:%s", dstImage, tag)

			srcDigest, digestErr := crane.Digest(src, craneOpts...)
			if digestErr != nil {
				mu.Lock()
				defer mu.Unlock()
				if isStaleSourceManifestErr(digestErr, srcHost) {
					res.skipped++
					logger.Warn().Ctx(ctx).Err(digestErr).
						Msgf("Skipping tag %s: source manifest missing/orphaned", src)
					pterm.Warning.Println(fmt.Sprintf("Skipping %s: source manifest missing/orphaned (%v)", src, digestErr))
				} else {
					failedErrs = append(failedErrs, fmt.Errorf("%s: resolve source digest: %w", tag, digestErr))
					logger.Error().Ctx(ctx).Err(digestErr).Msgf("Failed to resolve source digest for %s", src)
					pterm.Error.Println(fmt.Sprintf("Failed to resolve source digest for %s", src))
				}
				return nil
			}

			dstDigest, dstErr := crane.Digest(dst, craneOpts...)
			if dstErr == nil && dstDigest == srcDigest {
				mu.Lock()
				res.skipped++
				logger.Info().Ctx(ctx).Msgf("Skipping %s: destination already in sync (%s)", dst, dstDigest)
				mu.Unlock()
				return nil
			}

			// Destination tag missing, or present with a different digest (e.g.
			// the tag was moved to a new image at the source) — push to bring it
			// in sync.
			copyErr := crane.Copy(src, dst, pushOpts...)

			mu.Lock()
			defer mu.Unlock()
			switch {
			case copyErr == nil:
				res.migrated++
				pterm.Success.Println(fmt.Sprintf("Copied %s to %s", src, dst))
			case isStaleSourceManifestErr(copyErr, srcHost):
				// Orphaned/stale SOURCE manifest — the registry tag references a
				// manifest digest that no longer exists at the source. Skip this
				// tag and keep migrating the rest of the image.
				res.skipped++
				logger.Warn().Ctx(ctx).Err(copyErr).
					Msgf("Skipping tag %s: source manifest missing/orphaned", src)
				pterm.Warning.Println(fmt.Sprintf("Skipping %s: source manifest missing/orphaned (%v)", src, copyErr))
			default:
				failedErrs = append(failedErrs, fmt.Errorf("%s: %w", tag, copyErr))
				logger.Error().Ctx(ctx).Err(copyErr).Msgf("Failed to copy tag %s to %s", src, dst)
				pterm.Error.Println(fmt.Sprintf("Failed to copy %s to %s", src, dst))
			}
			// Never return the error: a per-tag failure must not cancel the
			// group and abort the remaining tags — isolation is the whole point.
			return nil
		})
	}
	_ = g.Wait()
	res.failed = len(failedErrs)

	logger.Info().Ctx(ctx).
		Int("migrated", res.migrated).
		Int("skipped", res.skipped).
		Int("failed", res.failed).
		Int("total_tags", res.total).
		Msgf("Completed per-tag OCI repository copy %s to %s", srcImage, dstImage)
	pterm.Info.Println(fmt.Sprintf(
		"Repository %s: %d migrated, %d skipped, %d failed (of %d tags)",
		r.pkg.Name, res.migrated, res.skipped, res.failed, res.total))

	if len(failedErrs) > 0 {
		return res, fmt.Errorf("%d of %d tags failed to copy: %w", len(failedErrs), res.total, errors.Join(failedErrs...))
	}
	return res, nil
}

// withoutNoClobber returns craneOpts with no-clobber forced off, appended
// last so it wins over any earlier WithNoClobber(true) in the slice. Used for
// the actual push once the digest comparison in copyTagsIndividually has
// already decided a push is needed — no-clobber must not then refuse it.
func withoutNoClobber(craneOpts []crane.Option) []crane.Option {
	out := make([]crane.Option, len(craneOpts), len(craneOpts)+1)
	copy(out, craneOpts)
	return append(out, crane.WithNoClobber(false))
}

// isStaleSourceManifestErr reports whether err is a missing/orphaned SOURCE
// manifest that is safe to skip. crane.Copy surfaces source-fetch and
// destination-push errors as the same *transport.Error type, so we require
// the failing request to target srcHost before treating it as a skippable
// stale source — the same codes from a destination push must not be swallowed.
func isStaleSourceManifestErr(err error, srcHost string) bool {
	if err == nil {
		return false
	}
	var terr *transport.Error
	if !errors.As(err, &terr) {
		return false
	}
	if srcHost != "" && terr.Request != nil && terr.Request.URL != nil &&
		terr.Request.URL.Host != srcHost {
		// The failing request went to a registry other than the source (i.e. the
		// destination push) — not a stale source manifest.
		return false
	}
	for _, d := range terr.Errors {
		switch d.Code {
		case transport.ManifestUnknownErrorCode,
			transport.ManifestBlobUnknownErrorCode,
			transport.BlobUnknownErrorCode,
			transport.NameUnknownErrorCode:
			return true
		}
	}
	// A 404 with no machine-readable error body (some registries/proxies return
	// a bare Not Found) is treated as a missing source manifest too.
	if len(terr.Errors) == 0 && terr.StatusCode == http.StatusNotFound {
		return true
	}
	return false
}

// helmVersionExists checks the destination for the chart version this package migrates.
func (r *Package) helmVersionExists(ctx context.Context) (bool, error) {
	if r.artifactType == types.HELM_LEGACY {
		return r.helmChartTagExists(ctx)
	}
	return r.destAdapter.VersionExists(ctx, r.pkg, r.registry.Path, r.pkg.Name, r.pkg.Version, r.artifactType)
}

// helmChartTagExists HEADs <chart>:<version> at the destination. HAR lists OCI
// versions by manifest digest, so the version-list lookup never matches a chart tag.
func (r *Package) helmChartTagExists(ctx context.Context) (bool, error) {
	image, err := r.destAdapter.GetOCIImagePath(r.destRegistry, r.sourcePackageHostname, r.pkg.Name)
	if err != nil {
		return false, err
	}
	ref, err := name.ParseReference(image+":"+r.pkg.Version, name.WeakValidation)
	if err != nil {
		return false, err
	}
	keyChain, err := lib.CreateCraneKeychain(r.srcAdapter, r.destAdapter, r.sourcePackageHostname)
	if err != nil {
		return false, err
	}
	_, err = remote.Head(ref,
		remote.WithContext(ctx),
		remote.WithAuthFromKeychain(keyChain),
		remote.WithUserAgent(util.UserAgentString()),
	)
	if err == nil {
		return true, nil
	}
	var terr *transport.Error
	if errors.As(err, &terr) && terr.StatusCode == http.StatusNotFound {
		return false, nil
	}
	return false, err
}

func (r *Package) migrateLegacyHelm(ctx context.Context) error {
	if r.config.DryRun {
		log.Info().Ctx(ctx).Msgf("Dry-run: would migrate legacy helm chart %s", r.pkg.URL)
		return nil
	}
	file, _, err := r.srcAdapter.DownloadFile(r.srcRegistry, r.pkg.URL)
	if err != nil {
		log.Error().Ctx(ctx).Err(err).Msgf("Failed to download helm chart %s", r.pkg.URL)
		pterm.Error.Println(fmt.Sprintf("Failed to download helm chart %s", r.pkg.URL))
		return err
	}
	defer file.Close()

	tmp, err := os.CreateTemp("", "*.tgz")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())

	_, err = io.Copy(tmp, file)
	if err != nil {
		return err
	}

	if err := tmp.Close(); err != nil {
		return err
	}

	refStr, err := r.destAdapter.GetOCIImagePath(r.destRegistry, r.sourcePackageHostname, r.pkg.Name)
	if err != nil {
		return err
	}
	refStr += ":" + r.pkg.Version
	pterm.Info.Println(fmt.Sprintf("Pushing helm chart %s to %s", r.pkg.Name, refStr))
	err = r.pushChart(ctx, tmp.Name(), refStr)

	stat := types.FileStat{
		Name:     r.pkg.Name,
		Registry: r.srcRegistry,
		Uri:      r.pkg.URL,
		Size:     0,
		Status:   types.StatusSuccess,
	}

	if err != nil {
		log.Error().Ctx(ctx).Err(err).Msgf("Failed to push helm chart %s to %s", r.pkg.Name, refStr)
		pterm.Error.Println(fmt.Sprintf("Failed to push helm chart %s to %s", r.pkg.Name, refStr))
		stat.Error = err.Error()
		stat.Status = types.StatusFail
		r.stats.Add(stat)
		return err
	}

	pterm.Success.Println(fmt.Sprintf("Successfully pushed helm chart %s to %s", r.pkg.Name, refStr))
	r.stats.Add(stat)
	expectPresent(r.stats, r.artifactType, stat, r.helmVersionExists)
	return nil
}

// checkUploaded runs the destination check for an upload made with the same arguments.
// On a hit or a failed check it records stat as Skipped or Failed and returns that
// status; it returns "" when the caller should upload.
func (r *Package) checkUploaded(
	ctx context.Context,
	stat types.FileStat,
	f *types.File,
	artifactName, version string,
	metadata map[string]interface{},
) types.Status {
	if r.config.Overwrite {
		return ""
	}
	exists, err := checkExistsWithRetry(ctx, r.logger, func() (bool, error) {
		return r.destAdapter.UploadExists(ctx, r.destRegistry, f, artifactName, version, r.artifactType, metadata)
	})
	if err != nil {
		r.logger.Error().Err(err).Msgf("Failed to check if %s exists", stat.Name)
		stat.Status = types.StatusFail
		stat.Error = existenceCheckError(err).Error()
		r.stats.Add(stat)
		return stat.Status
	}
	if !exists {
		return ""
	}
	r.logger.Info().Msgf("Skipping %s as it already exists in destination", stat.Name)
	util.GetSkipPrinter().Println(fmt.Sprintf("%s already exists, skipping", stat.Name))
	stat.Status = types.StatusSkip
	stat.Reason = types.SkipReasonAlreadyExists
	r.recordUpload(stat, f, artifactName, version, metadata)
	return stat.Status
}

// recordUpload adds stat and, when it reports the upload at the destination, queues
// it for validation with the check checkUploaded runs.
func (r *Package) recordUpload(
	stat types.FileStat,
	f *types.File,
	artifactName, version string,
	metadata map[string]interface{},
) {
	r.stats.Add(stat)
	expectPresent(r.stats, r.artifactType, stat, func(ctx context.Context) (bool, error) {
		return r.destAdapter.UploadExists(ctx, r.destRegistry, f, artifactName, version, r.artifactType, metadata)
	})
}

func (r *Package) migrateConda(ctx context.Context) error {
	if r.config.DryRun {
		log.Info().Ctx(ctx).Msgf("Dry-run: would migrate conda package %s", r.pkg.Path)
		return nil
	}
	metadata := make(map[string]interface{})
	metadata["X-File-Name"] = path.Base(r.pkg.Path)
	metadata["X-Subdir"] = strings.Split(r.pkg.Version, "/")[0]
	uploadFile := &types.File{Uri: r.pkg.Path}
	checkStat := types.FileStat{Name: r.pkg.Name, Registry: r.srcRegistry, Uri: r.pkg.URL, Size: int64(r.pkg.Size)}
	if r.checkUploaded(ctx, checkStat, uploadFile, r.pkg.Name, r.pkg.Version, metadata) != "" {
		return nil
	}

	file, header, err := r.srcAdapter.DownloadFile(r.srcRegistry, r.pkg.Path)
	if err != nil {
		log.Error().Ctx(ctx).Err(err).Msgf("Failed to download conda package %s", r.pkg.Path)
		pterm.Error.Println(fmt.Sprintf("Failed to download conda package %s", r.pkg.Path))
		return err
	}
	defer file.Close()

	title := fmt.Sprintf("%s (%s)", r.pkg.Name, sizeutil.GetSize(int64(r.pkg.Size)))
	pterm.Info.Println(fmt.Sprintf("Copying file %s from %s to %s", r.pkg.Name, r.srcRegistry, r.destRegistry))
	err = r.destAdapter.UploadFile(
		r.destRegistry,
		file,
		uploadFile,
		header,
		r.pkg.Name,
		r.pkg.Version,
		r.artifactType,
		metadata,
	)
	stat := types.FileStat{
		Name:     r.pkg.Name,
		Registry: r.srcRegistry,
		Uri:      r.pkg.URL,
		Size:     int64(r.pkg.Size),
		Status:   types.StatusSuccess,
	}
	if err != nil {
		r.logger.Error().Err(err).Msg("Failed to upload file")
		stat.Status = types.StatusFail
		stat.Error = err.Error()
		pterm.Error.Println(title)
	} else {
		pterm.Success.Println(title)
	}
	r.recordUpload(stat, uploadFile, r.pkg.Name, r.pkg.Version, metadata)
	return nil
}

func (r *Package) migrateRPM(ctx context.Context) error {
	if r.config.DryRun {
		log.Info().Ctx(ctx).Msgf("Dry-run: would migrate RPM package %s", r.pkg.URL)
		return nil
	}
	uploadFile := &types.File{Uri: r.pkg.URL}
	checkStat := types.FileStat{Name: r.pkg.Name, Registry: r.srcRegistry, Uri: r.pkg.URL, Size: int64(r.pkg.Size)}
	if r.checkUploaded(ctx, checkStat, uploadFile, r.pkg.Name, r.pkg.Name, nil) != "" {
		return nil
	}
	file, header, err := r.srcAdapter.DownloadFile(r.srcRegistry, r.pkg.URL)
	if err != nil {
		log.Error().Ctx(ctx).Err(err).Msgf("Failed to download RPM package %s", r.pkg.URL)
		pterm.Error.Println(fmt.Sprintf("Failed to download RPM package %s", r.pkg.URL))
		return err
	}
	defer file.Close()

	title := fmt.Sprintf("%s (%s)", r.pkg.Name, sizeutil.GetSize(int64(r.pkg.Size)))
	pterm.Info.Println(fmt.Sprintf("Copying file %s from %s to %s", r.pkg.Name, r.srcRegistry, r.destRegistry))
	err = r.destAdapter.UploadFile(r.destRegistry, file, uploadFile, header, r.pkg.Name, r.pkg.Name,
		r.artifactType, nil)
	stat := types.FileStat{
		Name:     r.pkg.Name,
		Registry: r.srcRegistry,
		Uri:      r.pkg.URL,
		Size:     int64(r.pkg.Size),
		Status:   types.StatusSuccess,
	}
	if err != nil {
		r.logger.Error().Err(err).Msg("Failed to upload file")
		stat.Status = types.StatusFail
		stat.Error = err.Error()
		pterm.Error.Println(title)
	} else {
		pterm.Success.Println(title)
	}
	r.recordUpload(stat, uploadFile, r.pkg.Name, r.pkg.Name, nil)
	return nil
}

func (r *Package) migrateComposer(ctx context.Context) error {
	versions, err := r.srcAdapter.GetVersions(r.pkg, r.node, r.srcRegistry, r.pkg.Name, types.COMPOSER)
	if err != nil {
		log.Error().Ctx(ctx).Err(err).Msgf("Failed to get Composer versions for %s", r.pkg.Name)
		util.AddPackageErrorToStat(r.stats, r.pkg, r.srcRegistry, err)
		return err
	}
	if len(versions) == 0 {
		err := fmt.Errorf("no Composer versions found for package %s", r.pkg.Name)
		log.Error().Ctx(ctx).Err(err).Msgf("No Composer versions for %s", r.pkg.Name)
		util.AddPackageErrorToStat(r.stats, r.pkg, r.srcRegistry, err)
		return nil
	}

	if r.config.DryRun {
		for _, v := range versions {
			log.Info().Ctx(ctx).Msgf("Dry-run: would migrate Composer package %s version %s at %s", r.pkg.Name, v.Name, v.Path)
		}
		return nil
	}

	for _, v := range versions {
		_ = r.migrateComposerVersion(ctx, v)
	}
	return nil
}

func (r *Package) migrateComposerVersion(ctx context.Context, v types.Version) error {
	zipName := util.ComposerZipBasename(v.Path)
	uploadFile := &types.File{Uri: v.Path, Name: zipName}
	checkStat := types.FileStat{Name: zipName, Registry: r.srcRegistry, Uri: v.Path, Size: int64(v.Size)}
	if r.checkUploaded(ctx, checkStat, uploadFile, r.pkg.Name, v.Name, nil) != "" {
		return nil
	}
	file, header, err := r.srcAdapter.DownloadFile(r.srcRegistry, v.Path)
	if err != nil {
		log.Error().Ctx(ctx).Err(err).Msgf("Failed to download Composer package %s at %s", r.pkg.Name, v.Path)
		pterm.Error.Println(fmt.Sprintf("Failed to download Composer package %s version %s", r.pkg.Name, v.Name))
		r.stats.Add(types.FileStat{
			Name:     zipName,
			Registry: r.srcRegistry,
			Uri:      v.Path,
			Size:     int64(v.Size),
			Status:   types.StatusFail,
			Error:    err.Error(),
		})
		return nil
	}
	defer file.Close()

	title := fmt.Sprintf("%s@%s (%s)", r.pkg.Name, v.Name, sizeutil.GetSize(int64(v.Size)))
	pterm.Info.Println(fmt.Sprintf("Copying file %s from %s to %s", zipName, r.srcRegistry, r.destRegistry))
	err = r.destAdapter.UploadFile(r.destRegistry, file, uploadFile, header, r.pkg.Name, v.Name,
		r.artifactType, nil)
	stat := types.FileStat{
		Name:     zipName,
		Registry: r.srcRegistry,
		Uri:      v.Path,
		Size:     int64(v.Size),
		Status:   types.StatusSuccess,
	}
	if err != nil {
		if errors.Is(err, types.ErrArtifactAlreadyExists) {
			stat.Status = types.StatusSkip
			stat.Reason = types.SkipReasonAlreadyExists
			pterm.Info.Println(fmt.Sprintf("%s already exists, skipping", title))
		} else {
			r.logger.Error().Err(err).Msg("Failed to upload file")
			stat.Status = types.StatusFail
			stat.Error = err.Error()
			pterm.Error.Println(title)
		}
	} else {
		pterm.Success.Println(title)
	}
	r.recordUpload(stat, uploadFile, r.pkg.Name, v.Name, nil)
	return nil
}

func (r *Package) migrateSwift(ctx context.Context) error {
	if r.config.DryRun {
		log.Info().Ctx(ctx).Msgf("Dry-run: would migrate Swift package %s", r.pkg.URL)
		return nil
	}
	uploadFile := &types.File{Uri: r.pkg.URL}
	checkStat := types.FileStat{Name: r.pkg.Name, Registry: r.srcRegistry, Uri: r.pkg.URL, Size: int64(r.pkg.Size)}
	if r.checkUploaded(ctx, checkStat, uploadFile, r.pkg.Name, r.pkg.Version, nil) != "" {
		return nil
	}
	file, header, err := r.srcAdapter.DownloadFile(r.srcRegistry, r.pkg.URL)
	if err != nil {
		log.Error().Ctx(ctx).Err(err).Msgf("Failed to download Swift package %s", r.pkg.URL)
		pterm.Error.Println(fmt.Sprintf("Failed to download Swift package %s", r.pkg.URL))
		return err
	}
	defer file.Close()

	title := fmt.Sprintf("%s (%s)", r.pkg.Name, sizeutil.GetSize(int64(r.pkg.Size)))
	pterm.Info.Println(fmt.Sprintf("Copying file %s from %s to %s", r.pkg.Name, r.srcRegistry, r.destRegistry))
	err = r.destAdapter.UploadFile(r.destRegistry, file, uploadFile, header, r.pkg.Name, r.pkg.Version,
		r.artifactType, nil)
	stat := types.FileStat{
		Name:     r.pkg.Name,
		Registry: r.srcRegistry,
		Uri:      r.pkg.URL,
		Size:     int64(r.pkg.Size),
		Status:   types.StatusSuccess,
	}
	if err != nil {
		r.logger.Error().Err(err).Msg("Failed to upload file")
		stat.Status = types.StatusFail
		stat.Error = err.Error()
		pterm.Error.Println(title)
	} else {
		pterm.Success.Println(title)
	}
	r.recordUpload(stat, uploadFile, r.pkg.Name, r.pkg.Version, nil)
	return nil
}

const labelMaxBytes = 1024

func readChartMeta(path string) (*chart.Metadata, error) {
	ch, err := loader.Load(path) // understands .tgz & directories
	if err != nil {
		log.Error().Msgf("Failed to load chart metadata from %s", path)
	}
	if ch == nil || ch.Metadata == nil {
		return &chart.Metadata{}, err
	}
	return ch.Metadata, nil
}

func truncate(s string) string {
	_max := labelMaxBytes
	if len(s) <= _max {
		return s
	}
	// walk backwards until we’re on a rune boundary
	for _max > 0 && !utf8.RuneStart(s[_max]) {
		_max--
	}
	return s[:_max-1] + "…"
}

func chartLabels(meta *chart.Metadata) map[string]string {
	lbl := map[string]string{
		"helm.sh/chart":     truncate(meta.Name + "-" + meta.Version),
		"chart.name":        truncate(meta.Name),
		"chart.home":        truncate(meta.Home),
		"chart.sources":     truncate(strings.Join(meta.Sources, ",")),
		"chart.version":     truncate(meta.Version),
		"chart.description": truncate(meta.Description),
		"chart.keywords":    truncate(strings.Join(meta.Keywords, ",")),
		"chart.icon":        truncate(meta.Icon),
		"chart.apiVersion":  truncate(meta.APIVersion),
		"chart.condition":   truncate(meta.Condition),
		"chart.tags":        truncate(meta.Tags),
		"chart.appVersion":  truncate(meta.AppVersion),
		"chart.kubeVersion": truncate(meta.KubeVersion),
		"chart.type":        truncate(meta.Type),
	}
	// objects & complex lists → JSON
	if meta.Maintainers != nil {
		if b, _ := json.Marshal(meta.Maintainers); len(b) > 0 {
			lbl["chart.maintainers"] = truncate(string(b))
		}
	}

	if meta.Dependencies != nil {
		if b, _ := json.Marshal(meta.Dependencies); len(b) > 0 {
			lbl["chart.dependencies"] = truncate(string(b))
		}
	}

	if meta.Annotations != nil {
		if b, _ := json.Marshal(meta.Annotations); len(b) > 0 {
			lbl["chart.annotations"] = truncate(string(b))
		}
	}
	return lbl
}

// pushChart uploads chart.tar.gz --> oci://<dstRef>
func (r *Package) pushChart(ctx context.Context, chartPath string, dstRef string) error {
	meta, err := readChartMeta(chartPath)
	if err != nil {
		log.Error().Msgf("Failed to read chart metadata from %s", chartPath)
		return errors.New("failed to read chart metadata from chartPath")
	}
	labels := chartLabels(meta)
	ref, err := name.ParseReference(dstRef, name.WeakValidation)
	//check(err, "parsing reference")

	chartData, err := os.ReadFile(chartPath)
	check(err, "reading chart file")

	layer := static.NewLayer(chartData, "application/vnd.cncf.helm.chart.content.v1.tar+gzip")

	img, err := mutate.AppendLayers(empty.Image, layer)
	check(err, "appending layer")

	cfg := v1.Config{
		Labels: labels,
	}
	cfg.Labels = map[string]string{}

	img, err = mutate.Config(img, cfg)

	check(err, "adding config JSON")

	img = mutate.ConfigMediaType(img, "application/vnd.cncf.helm.config.v1+json")
	img = mutate.MediaType(img, types2.OCIManifestSchema1)

	annotations := map[string]string{
		"org.opencontainers.image.title":       truncate(meta.Name),
		"org.opencontainers.image.description": truncate(meta.Description),
		"org.opencontainers.image.version":     truncate(meta.Version),
		"org.opencontainers.image.created":     time.Now().UTC().Format(time.RFC3339),
		"org.opencontainers.artifactType":      "application/vnd.cncf.helm.chart.layer.v1.tar+gzip",
	}

	if strings.Contains(meta.Version, "+") {
		return errors.New("chart version cannot contain +")
	}

	for k, v := range meta.Annotations {
		annotations[k] = truncate(v)
	}

	img = mutate.Annotations(img, annotations).(v1.Image)
	keyChain, err := lib.CreateCraneKeychain(r.srcAdapter, r.destAdapter, r.sourcePackageHostname)
	if err != nil {
		log.Error().Ctx(ctx).Err(err).Msgf("Failed to create keyChain: %v", err)
		pterm.Error.Println(fmt.Sprintf("Failed to create keyChain: %v", err))
		return err
	}

	craneOpts := []remote.Option{
		remote.WithContext(ctx),
		remote.WithUserAgent(util.UserAgentString()),
		remote.WithAuthFromKeychain(keyChain),
	}

	err = remote.Write(ref, img,
		craneOpts...,
	)
	return err
}

func check(err error, context string) {
	if err != nil {
		log.Error().Msgf("❌  %s: %v", context, err)
	}
}

// addPackageToDryRunDirectory adds package to the directory structure (thread-safe).
func (r *Package) addPackageToDryRunDirectory() {
	if r.dryRunStats == nil {
		return
	}
	r.dryRunStats.EnsurePackage(r.srcRegistry, r.pkg.Name)
}

// Post Any post processing work
func (r *Package) Post(ctx context.Context) error {
	traceID, _ := ctx.Value("trace_id").(string)
	logger := r.logger.With().
		Str("step", "post").
		Str("trace_id", traceID).
		Logger()

	logger.Info().Msg("Starting package post-migration step")

	startTime := time.Now()
	// Your post-migration code here

	logger.Info().
		Dur("duration", time.Since(startTime)).
		Msg("Completed registry post-migration step")
	return nil
}

func (r *Package) migrateHelmHTTP(ctx context.Context) error {
	if r.config.DryRun {
		return nil
	}
	file, header, err := r.srcAdapter.DownloadFile(r.srcRegistry, r.pkg.URL)
	if err != nil {
		log.Error().Ctx(ctx).Err(err).Msgf("Failed to download helm chart %s", r.pkg.URL)
		pterm.Error.Println(fmt.Sprintf("Failed to download helm chart %s", r.pkg.URL))
		r.stats.Add(types.FileStat{
			Name:     r.pkg.Name,
			Registry: r.srcRegistry,
			Uri:      r.pkg.URL,
			Size:     int64(r.pkg.Size),
			Status:   types.StatusFail,
			Error:    err.Error(),
		})
		return err
	}
	chartFile := util.GetChartFileName(r.pkg.Name, r.pkg.Version)
	title := fmt.Sprintf("%s (%s)", r.pkg.Name, sizeutil.GetSize(int64(r.pkg.Size)))
	pterm.Info.Println(fmt.Sprintf("Copying helm chart %s from %s to %s", chartFile, r.srcRegistry, r.destRegistry))
	err = r.destAdapter.UploadFile(
		r.destRegistry, file,
		&types.File{Name: chartFile, Uri: chartFile},
		header, r.pkg.Name, r.pkg.Version, types.RAW, nil,
	)
	stat := types.FileStat{
		Name:     r.pkg.Name,
		Registry: r.srcRegistry,
		Uri:      r.pkg.URL,
		Size:     int64(r.pkg.Size),
		Status:   types.StatusSuccess,
	}
	if err != nil {
		if errors.Is(err, types.ErrArtifactAlreadyExists) {
			stat.Status = types.StatusSkip
			stat.Reason = types.SkipReasonAlreadyExists
			pterm.Info.Println(fmt.Sprintf("%s already exists, skipping", title))
			r.stats.Add(stat)
			expectPresent(r.stats, r.artifactType, stat, r.helmVersionExists)
			return nil
		}
		r.logger.Error().Err(err).Msg("Failed to upload helm chart")
		stat.Status = types.StatusFail
		stat.Error = err.Error()
		pterm.Error.Println(title)
		r.stats.Add(stat)
		return err
	}
	pterm.Success.Println(title)
	r.stats.Add(stat)
	expectPresent(r.stats, r.artifactType, stat, r.helmVersionExists)
	r.migrateHelmHTTPProv(ctx)
	return nil
}

func (r *Package) migrateHelmHTTPProv(ctx context.Context) {
	provURL := r.pkg.URL + ".prov"
	provFile, header, err := r.srcAdapter.DownloadFile(r.srcRegistry, provURL)
	if err != nil {
		r.logger.Debug().Err(err).Msgf("No provenance file for chart %s (skipping)", r.pkg.URL)
		return
	}
	provBytes, err := io.ReadAll(provFile)
	_ = provFile.Close()
	if err != nil {
		r.logger.Debug().Err(err).Msgf("Could not read provenance file for chart %s (skipping)", r.pkg.URL)
		return
	}
	provName := util.GetChartProvFileName(r.pkg.Name, r.pkg.Version)
	pterm.Info.Println(fmt.Sprintf("Copying provenance %s from %s to %s", provName, r.srcRegistry, r.destRegistry))
	err = r.destAdapter.UploadFile(
		r.destRegistry,
		io.NopCloser(bytes.NewReader(provBytes)),
		&types.File{Name: provName, Uri: provName},
		header, r.pkg.Name, r.pkg.Version, types.RAW, nil,
	)
	stat := types.FileStat{
		Name:     r.pkg.Name,
		Registry: r.srcRegistry,
		Uri:      provURL,
		Size:     int64(len(provBytes)),
		Status:   types.StatusSuccess,
	}
	if err != nil {
		if errors.Is(err, types.ErrArtifactAlreadyExists) {
			stat.Status = types.StatusSkip
			stat.Reason = types.SkipReasonAlreadyExists
			pterm.Info.Println(fmt.Sprintf("Provenance %s already exists, skipping", provName))
		} else {
			r.logger.Error().Err(err).Msgf("Failed to upload provenance %s", provName)
			stat.Status = types.StatusFail
			stat.Error = err.Error()
			pterm.Error.Println(fmt.Sprintf("Failed to upload provenance %s", provName))
		}
	} else {
		pterm.Success.Println(fmt.Sprintf("Successfully uploaded provenance %s", provName))
	}
	r.stats.Add(stat)
	_ = ctx
}

func (r *Package) migrateDebian(ctx context.Context) error {
	if r.config.DryRun {
		log.Info().Ctx(ctx).Msgf("Dry-run: would migrate Debian package %s", r.pkg.URL)
		return nil
	}
	metadata := map[string]interface{}{
		"distribution": r.pkg.Metadata["distribution"],
		"component":    r.pkg.Metadata["component"],
	}
	isDscFile := strings.HasSuffix(r.pkg.Name, ".dsc")
	if isDscFile {
		metadata["fileType"] = "dsc"
		if sf, ok := r.pkg.Metadata["sourceFiles"]; ok && sf != "" {
			metadata["sourceFiles"] = sf
		}
	} else {
		metadata["fileType"] = "deb"
	}
	uploadFile := &types.File{Uri: r.pkg.URL}
	stat := types.FileStat{
		Name:     r.pkg.Name,
		Registry: r.srcRegistry,
		Uri:      r.pkg.URL,
		Size:     int64(r.pkg.Size),
	}

	switch r.checkUploaded(ctx, stat, uploadFile, r.pkg.Name, r.pkg.Name, metadata) {
	case types.StatusFail:
		return nil
	case types.StatusSkip:
		if isDscFile {
			r.migrateDebianSourceFiles(ctx)
		}
		return nil
	}

	file, header, err := r.srcAdapter.DownloadFile(r.srcRegistry, r.pkg.URL)
	if err != nil {
		log.Error().Ctx(ctx).Err(err).Msgf("Failed to download Debian package %s", r.pkg.URL)
		pterm.Error.Println(fmt.Sprintf("Failed to download Debian package %s", r.pkg.URL))
		stat.Status = types.StatusFail
		stat.Error = err.Error()
		r.stats.Add(stat)
		return err
	}
	defer file.Close()

	title := fmt.Sprintf("%s (%s)", r.pkg.Name, sizeutil.GetSize(int64(r.pkg.Size)))
	pterm.Info.Println(fmt.Sprintf("Copying file %s from %s to %s", r.pkg.Name, r.srcRegistry, r.destRegistry))
	err = r.destAdapter.UploadFile(r.destRegistry, file, uploadFile, header,
		r.pkg.Name, r.pkg.Name, r.artifactType, metadata)
	stat.Status = types.StatusSuccess
	if err != nil {
		r.logger.Error().Err(err).Msg("Failed to upload debian file")
		stat.Status = types.StatusFail
		stat.Error = err.Error()
		pterm.Error.Println(title)
	} else {
		pterm.Success.Println(title)
	}
	r.recordUpload(stat, uploadFile, r.pkg.Name, r.pkg.Name, metadata)

	if isDscFile && err == nil {
		r.migrateDebianSourceFiles(ctx)
	}
	return nil
}

// migrateDebianSourceFiles uploads the files a .dsc lists. HAR attaches them to the
// already uploaded .dsc, so this must run only once the .dsc is at the destination.
func (r *Package) migrateDebianSourceFiles(ctx context.Context) {
	sourceFilesStr := r.pkg.Metadata["sourceFiles"]
	if sourceFilesStr == "" {
		return
	}
	directory := r.pkg.Metadata["directory"]
	for _, srcFileName := range strings.Split(sourceFilesStr, ",") {
		srcFileName = strings.TrimSpace(srcFileName)
		if srcFileName == "" {
			continue
		}
		srcFilePath := srcFileName
		if directory != "" {
			srcFilePath = directory + "/" + srcFileName
		}
		srcMeta := map[string]interface{}{
			"distribution": r.pkg.Metadata["distribution"],
			"component":    r.pkg.Metadata["component"],
			"fileType":     "src",
			"packageName":  r.pkg.Metadata["packageName"],
		}
		fullVersion := r.pkg.Metadata["fullVersion"]
		srcMeta["sourceVersion"] = fullVersion
		if strings.Contains(srcFileName, ".orig.tar.") {
			srcMeta["version"] = extractUpstreamVersion(fullVersion)
		} else {
			srcMeta["version"] = fullVersion
		}
		uploadFile := &types.File{Name: srcFileName, Uri: srcFilePath}
		srcStat := types.FileStat{
			Name:     srcFileName,
			Registry: r.srcRegistry,
			Uri:      srcFilePath,
		}
		if r.checkUploaded(ctx, srcStat, uploadFile, srcFileName, srcFileName, srcMeta) != "" {
			continue
		}

		srcFile, srcHeader, dlErr := r.srcAdapter.DownloadFile(r.srcRegistry, srcFilePath)
		if dlErr != nil {
			log.Error().Ctx(ctx).Err(dlErr).Msgf("Failed to download source file %s", srcFilePath)
			pterm.Error.Println(fmt.Sprintf("Failed to download source file %s", srcFilePath))
			srcStat.Status = types.StatusFail
			srcStat.Error = dlErr.Error()
			r.stats.Add(srcStat)
			continue
		}
		ulErr := r.destAdapter.UploadFile(r.destRegistry, srcFile, uploadFile, srcHeader,
			srcFileName, srcFileName, r.artifactType, srcMeta)
		srcFile.Close()
		srcStat.Status = types.StatusSuccess
		if ulErr != nil {
			r.logger.Error().Err(ulErr).Msgf("Failed to upload source file %s", srcFileName)
			srcStat.Status = types.StatusFail
			srcStat.Error = ulErr.Error()
			pterm.Error.Println(fmt.Sprintf("source file %s", srcFileName))
		} else {
			pterm.Success.Println(fmt.Sprintf("source file %s", srcFileName))
		}
		r.recordUpload(srcStat, uploadFile, srcFileName, srcFileName, srcMeta)
	}
}

func (r *Package) migrateConan(ctx context.Context) error {
	if r.config.DryRun {
		r.logger.Info().Msgf("Dry-run: skipping Conan migration for reference %s", r.pkg.Name)
		return nil
	}
	files, err := tree.GetAllFiles(r.node)
	if err != nil {
		log.Error().Ctx(ctx).Err(err).Msgf("Failed to list files for Conan reference %s", r.pkg.Name)
		return fmt.Errorf("get files for conan reference %s: %w", r.pkg.Name, err)
	}
	entries := util.ParseConanEntries(files)
	if len(entries) == 0 {
		r.logger.Warn().Msgf("No Conan files found for reference %s", r.pkg.Name)
		return nil
	}
	for _, entry := range entries {
		metadata := map[string]interface{}{
			"layer":    string(entry.Layer),
			"name":     entry.Reference.Name,
			"version":  entry.Reference.Version,
			"user":     entry.Reference.User,
			"channel":  entry.Reference.Channel,
			"rrev":     entry.RRev,
			"pkgid":    entry.PkgID,
			"prev":     entry.PRev,
			"filename": entry.FileName,
			"sha1":     entry.SHA1,
		}
		uploadFile := &types.File{Name: entry.FileName, Uri: entry.Uri}
		checkStat := types.FileStat{Name: entry.FileName, Registry: r.srcRegistry, Uri: entry.Uri, Size: int64(entry.Size)}
		if r.checkUploaded(ctx, checkStat, uploadFile, entry.Reference.Name, entry.Reference.Version, metadata) != "" {
			continue
		}
		file, header, dlErr := r.srcAdapter.DownloadFile(r.srcRegistry, entry.Uri)
		if dlErr != nil {
			log.Error().Ctx(ctx).Err(dlErr).Msgf("Failed to download Conan file %s", entry.Uri)
			pterm.Error.Println(fmt.Sprintf("Failed to download Conan file %s", entry.Uri))
			r.stats.Add(types.FileStat{
				Name:     entry.FileName,
				Registry: r.srcRegistry,
				Uri:      entry.Uri,
				Size:     int64(entry.Size),
				Status:   types.StatusFail,
				Error:    dlErr.Error(),
			})
			continue
		}
		title := fmt.Sprintf("%s (%s)", entry.FileName, sizeutil.GetSize(int64(entry.Size)))
		pterm.Info.Println(fmt.Sprintf("Copying Conan file %s from %s to %s", entry.FileName, r.srcRegistry, r.destRegistry))
		ulErr := r.destAdapter.UploadFile(r.destRegistry, file, uploadFile, header,
			entry.Reference.Name, entry.Reference.Version, types.CONAN, metadata)
		stat := types.FileStat{
			Name:     entry.FileName,
			Registry: r.srcRegistry,
			Uri:      entry.Uri,
			Size:     int64(entry.Size),
			Status:   types.StatusSuccess,
		}
		if ulErr != nil {
			if errors.Is(ulErr, types.ErrArtifactAlreadyExists) {
				stat.Status = types.StatusSkip
				stat.Reason = types.SkipReasonAlreadyExists
				pterm.Info.Println(fmt.Sprintf("%s already exists, skipping", title))
			} else {
				r.logger.Error().Err(ulErr).Msgf("Failed to upload Conan file %s", entry.FileName)
				stat.Status = types.StatusFail
				stat.Error = ulErr.Error()
				pterm.Error.Println(title)
			}
		} else {
			pterm.Success.Println(title)
		}
		r.recordUpload(stat, uploadFile, entry.Reference.Name, entry.Reference.Version, metadata)
	}
	return nil
}

// migrateCran uploads every archive for a single R package (source and platform
// binaries). One version string can map to multiple paths, so migration stays at
// package scope rather than spawning per-version jobs.
func (r *Package) migrateCran(ctx context.Context) error {
	if r.config.DryRun {
		r.logger.Info().Msgf("Dry-run: skipping CRAN migration for package %s", r.pkg.Name)
		return nil
	}

	for _, file := range r.files {
		if file.Folder || util.IsCranIndexFile(file.Uri) {
			continue
		}
		_, version, ok := util.ParseCranFileNameWithPath(file.Uri)
		if !ok {
			continue
		}

		destPath, ok := util.CranHarUploadPath(file.Uri)
		if !ok {
			r.logger.Error().Msgf("Failed to remap CRAN path %s for package %s", file.Uri, r.pkg.Name)
			r.stats.Add(types.FileStat{
				Name:     file.Name,
				Registry: r.srcRegistry,
				Uri:      file.Uri,
				Size:     int64(file.Size),
				Status:   types.StatusFail,
				Error:    fmt.Sprintf("remap CRAN path %s for upload", file.Uri),
			})
			continue
		}

		if !r.config.Overwrite {
			checkFile := &types.File{Uri: destPath}
			exists, checkErr := checkExistsWithRetry(ctx, r.logger, func() (bool, error) {
				return r.destAdapter.FileExists(ctx, r.registry.Path, r.pkg.Name, version, checkFile, types.CRAN)
			})
			if checkErr != nil {
				r.logger.Error().Err(checkErr).Msgf("Failed to check if CRAN file %s exists", destPath)
				util.AddFileErrorToStat(r.stats, &file, r.srcRegistry, existenceCheckError(checkErr))
				continue
			}
			if exists {
				r.logger.Info().Msgf("Skipping file %s as it already exists in destination", destPath)
				r.recordCran(types.FileStat{
					Name:     file.Name,
					Registry: r.srcRegistry,
					Uri:      file.Uri,
					Size:     int64(file.Size),
					Status:   types.StatusSkip,
					Reason:   types.SkipReasonAlreadyExists,
				}, version, destPath)
				continue
			}
		}

		downloadFile, header, err := r.srcAdapter.DownloadFile(r.srcRegistry, file.Uri)
		if err != nil {
			r.logger.Error().Err(err).Msgf("Failed to download CRAN file %s", file.Uri)
			r.stats.Add(types.FileStat{
				Name:     file.Name,
				Registry: r.srcRegistry,
				Uri:      file.Uri,
				Size:     int64(file.Size),
				Status:   types.StatusFail,
				Error:    err.Error(),
			})
			continue
		}

		uploadFile := &types.File{Name: file.Name, Uri: destPath, Size: file.Size}
		title := fmt.Sprintf("%s (%s)", file.Name, sizeutil.GetSize(int64(file.Size)))
		pterm.Info.Println(fmt.Sprintf("Copying file %s from %s to %s", file.Name, r.srcRegistry, r.destRegistry))
		err = r.destAdapter.UploadFile(r.destRegistry, downloadFile, uploadFile, header, r.pkg.Name, version, types.CRAN, nil)
		_ = downloadFile.Close()

		stat := types.FileStat{
			Name:     file.Name,
			Registry: r.srcRegistry,
			Uri:      file.Uri,
			Size:     int64(file.Size),
			Status:   types.StatusSuccess,
		}
		if err != nil {
			if errors.Is(err, types.ErrArtifactAlreadyExists) {
				stat.Status = types.StatusSkip
				stat.Reason = types.SkipReasonAlreadyExists
				pterm.Info.Println(fmt.Sprintf("%s already exists, skipping", title))
			} else {
				r.logger.Error().Err(err).Msgf("Failed to upload CRAN file %s", file.Name)
				stat.Status = types.StatusFail
				stat.Error = err.Error()
				pterm.Error.Println(fmt.Sprintf("%s — %v", title, err))
			}
		} else {
			pterm.Success.Println(title)
		}
		r.recordCran(stat, version, destPath)
	}

	return nil
}

// recordCran adds stat and queues the archive at destPath for validation.
func (r *Package) recordCran(stat types.FileStat, version, destPath string) {
	r.stats.Add(stat)
	expectPresent(r.stats, r.artifactType, stat, func(ctx context.Context) (bool, error) {
		return r.destAdapter.FileExists(ctx, r.registry.Path, r.pkg.Name, version, &types.File{Uri: destPath}, types.CRAN)
	})
}

// extractUpstreamVersion strips the Debian revision and epoch from a version string.
// e.g. "2:1.5.0-1ubuntu2" -> "1.5.0"
func extractUpstreamVersion(version string) string {
	if idx := strings.Index(version, ":"); idx != -1 {
		version = version[idx+1:]
	}
	if idx := strings.LastIndex(version, "-"); idx != -1 {
		version = version[:idx]
	}
	return version
}
