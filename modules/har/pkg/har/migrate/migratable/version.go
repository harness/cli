package migratable

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/harness/cli/modules/har/pkg/har/migrate/adapter"
	"github.com/harness/cli/modules/har/pkg/har/migrate/engine"
	"github.com/harness/cli/modules/har/pkg/har/migrate/tree"
	"github.com/harness/cli/modules/har/pkg/har/migrate/types"
	"github.com/harness/cli/modules/har/pkg/har/migrate/util"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

type Version struct {
	srcRegistry     string
	destRegistry    string
	srcAdapter      adapter.Adapter
	destAdapter     adapter.Adapter
	artifactType    types.ArtifactType
	logger          zerolog.Logger
	pkg             types.Package
	version         types.Version
	node            *types.TreeNode
	stats           *types.TransferStats
	mapping         *types.RegistryMapping
	config          *types.Config
	registry        types.RegistryInfo
	existingFileMap map[string]bool
	dryRunStats     *types.DryRunStats
	unfilteredRoot  *types.TreeNode
	existingIndex   *types.ExistingIndex
	// existenceErr is set when the per-version destination lookup failed; files of
	// this version are then recorded as failed instead of uploaded.
	existenceErr       error
	destVersionPresent bool
}

func NewVersionJob(
	src adapter.Adapter,
	dest adapter.Adapter,
	srcRegistry string,
	destRegistry string,
	artifactType types.ArtifactType,
	pkg types.Package,
	version types.Version,
	node *types.TreeNode,
	stats *types.TransferStats,
	mapping *types.RegistryMapping,
	config *types.Config,
	registry types.RegistryInfo,
	dryRunStats *types.DryRunStats,
	unfilteredRoot *types.TreeNode,
	existingIndex *types.ExistingIndex,
) engine.Job {
	jobID := uuid.New().String()

	jobLogger := log.With().
		Str("job_type", "version").
		Str("job_id", jobID).
		Str("source_registry", srcRegistry).
		Str("dest_registry", destRegistry).
		Str("package", pkg.Name).
		Str("version", version.Name).
		Logger()

	return &Version{
		srcRegistry:     srcRegistry,
		destRegistry:    destRegistry,
		srcAdapter:      src,
		destAdapter:     dest,
		artifactType:    artifactType,
		logger:          jobLogger,
		pkg:             pkg,
		version:         version,
		node:            node,
		stats:           stats,
		mapping:         mapping,
		config:          config,
		registry:        registry,
		existingFileMap: make(map[string]bool),
		dryRunStats:     dryRunStats,
		unfilteredRoot:  unfilteredRoot,
		existingIndex:   existingIndex,
	}
}

func (r *Version) Info() string {
	return r.srcRegistry + " " + r.pkg.Name + " " + r.version.Name
}

func (r *Version) Pre(ctx context.Context) error {
	// Extract trace ID from context if available
	traceID, _ := ctx.Value("trace_id").(string)
	logger := r.logger.With().
		Str("step", "pre").
		Str("trace_id", traceID).
		Logger()
	logger.Info().Msg("Starting version pre-migration step")
	startTime := time.Now()

	// Skip destination checks in dry-run mode
	if r.config.DryRun {
		logger.Info().Msg("Dry-run mode: skipping destination version checks")
		logger.Info().
			Dur("duration", time.Since(startTime)).
			Msg("Completed version pre-migration step (dry-run)")
		return nil
	}

	// If an upfront index was built by registry.go, skip the per-version API
	// call entirely — the index already has everything. Fall back to the
	// per-version lookup only when no index is available.
	// TERRAFORM and RUBY are checked per file in Migrate: HAR's version APIs cannot
	// address Terraform's "ns/name/provider" names and list no files for gems.
	if !r.config.Overwrite && (r.artifactType != types.MAVEN && r.artifactType != types.NPM &&
		r.artifactType != types.TERRAFORM && r.artifactType != types.RUBY &&
		r.pkg.Name != "" && r.version.Name != "") {
		if r.existingIndex == nil {
			existingFiles, err := checkExistsWithRetry(ctx, logger, func() ([]string, error) {
				return r.getAllExistingFilesForThisVersion(ctx)
			})
			if err != nil {
				logger.Error().Err(err).Msg("Failed to get existing files, files of this version will not be uploaded")
				r.existenceErr = err
			} else {
				for _, fileName := range existingFiles {
					r.existingFileMap[strings.TrimPrefix(strings.ToLower(fileName), "/")] = true
					if strings.HasSuffix(strings.ToLower(fileName), ".tar.gz") {
						r.destVersionPresent = true
					}
				}
				logger.Info().Msgf("Found %d existing files for version %s", len(r.existingFileMap), r.version.Name)
			}
		}
	}
	logger.Info().
		Dur("duration", time.Since(startTime)).
		Msg("Completed version pre-migration step")
	return nil
}

func (r *Version) Migrate(ctx context.Context) error {
	traceID, _ := ctx.Value("trace_id").(string)
	logger := r.logger.With().
		Str("step", "migrate").
		Str("trace_id", traceID).
		Logger()
	logger.Info().Msg("Starting version migration step")
	startTime := time.Now()

	// In dry-run mode, add version to directory structure
	if r.config.DryRun && r.dryRunStats != nil {
		r.addVersionToDryRunDirectory()
		logger.Info().Msgf("Dry-run: processing version %s for package %s", r.version.Name, r.pkg.Name)
	}

	var jobs []engine.Job

	if r.artifactType == types.GENERIC || r.artifactType == types.RAW || r.artifactType == types.MAVEN || r.artifactType == types.PYTHON ||
		r.artifactType == types.NUGET || r.artifactType == types.NPM || r.artifactType == types.DART || r.artifactType == types.PUPPET ||
		r.artifactType == types.RUBY || r.artifactType == types.TERRAFORM {
		// For PYTHON, use unfilteredRoot so distribution files pruned by the date filter
		// are still enumerated — prevents partial versions from being published.
		// TERRAFORM versions are atomic multi-file versions (a provider version spans
		// one zip per os/arch and a network mirror is only complete when ALL platform
		// files are present), so it also swaps to the unfiltered tree when available.
		fileNode := r.node
		if r.artifactType == types.PYTHON && r.unfilteredRoot != nil {
			if unfilteredPkgNode, e := tree.GetNodeForPath(r.unfilteredRoot, r.pkg.Path); e == nil {
				if unfilteredVersionNode, e2 := tree.GetNodeForPath(unfilteredPkgNode, r.version.Path); e2 == nil {
					fileNode = unfilteredVersionNode
					logger.Debug().Str("version", r.version.Name).Msg("recovered distribution files from unfiltered tree")
				}
			}
		} else if r.artifactType == types.TERRAFORM && r.unfilteredRoot != nil {
			fileNode = r.unfilteredRoot
			logger.Debug().Str("version", r.version.Name).Msg("recovered distribution files from unfiltered tree")
		}
		files, err := tree.GetAllFiles(fileNode)
		if err != nil {
			logger.Error().Err(err).Msg("Failed to get files from tree")
			return fmt.Errorf("get files from tree failed: %w", err)
		}
		// Resolve the opt-in file selector (packageFilters[].files) for this package once.
		fileSel, fileHasFilters, fileMatched := util.SelectorForPackage(r.mapping, r.pkg.Name)
		for _, file := range files {
			// Skip files not named by the package file selector. No-op when there is
			// no matching selector or the selector's files list is empty (all files).
			if fileHasFilters && fileMatched && !util.FileSelectedBySelector(fileSel, file.Name) {
				logger.Debug().Msgf("Skipping file %s: not selected by package filter", file.Name)
				continue
			}
			// For NPM, skip files that don't have .tgz extension
			if r.artifactType == types.NPM && !strings.HasSuffix(file.Name, ".tgz") {
				logger.Debug().Msgf("Skipping non-tgz file %s for NPM migration", file.Name)
				continue
			}
			if r.artifactType == types.NPM && r.config.Source.Type == types.GITHUB &&
				!npmTarballBelongsToVersion(r.pkg.Name, r.version.Name, file.Name) {
				logger.Debug().Msgf("Skipping file %s: not the tarball of version %s", file.Name, r.version.Name)
				continue
			}
			// For NUGET, skip files that don't match current package and version
			if r.artifactType == types.NUGET {
				//pkgName, version, ok := parseNugetFilePathFromName(file.Name)
				pkgName, version, ok := util.ParseNugetFileNameWithPath(file.Name)
				if !ok || pkgName != r.pkg.Name || version != r.version.Name {
					logger.Debug().Msgf("Skipping file %s (pkg=%s, ver=%s) - doesn't match current package %s version %s",
						file.Name, pkgName, version, r.pkg.Name, r.version.Name)
					continue
				}
			}
			// For PUPPET, skip files that don't match current module name and version
			if r.artifactType == types.PUPPET {
				pkgName, version, ok := util.ParsePuppetFileNameWithPath(file.Uri)
				if !ok || pkgName != r.pkg.Name || version != r.version.Name {
					logger.Debug().Msgf("Skipping file %s for PUPPET (pkg=%s ver=%s)", file.Uri, r.pkg.Name, r.version.Name)
					continue
				}
			}
			// For RUBY, skip files that don't match current gem and version.
			if r.artifactType == types.RUBY {
				if !strings.HasSuffix(file.Name, ".gem") {
					logger.Debug().Msgf("Skipping non-gem file %s for RUBY migration", file.Name)
					continue
				}
				meta, ok := util.ParseRubyGemFileNameWithPath(file.Uri)
				if !ok || meta.Name != r.pkg.Name || meta.Version != r.version.Name {
					logger.Debug().Msgf("Skipping file %s (gem=%s, ver=%s) - doesn't match current package %s version %s",
						file.Name, meta.Name, meta.Version, r.pkg.Name, r.version.Name)
					continue
				}
			}
			// For TERRAFORM, skip files that don't belong to this package+version.
			if r.artifactType == types.TERRAFORM {
				if util.IsTerraformModule(file.Uri) {
					ns, name, provider, version, ok := util.ParseTerraformModulePath(file.Uri)
					if !ok || ns+"/"+name+"/"+provider != r.pkg.Name || version != r.version.Name {
						logger.Debug().Msgf("Skipping terraform module file %s - doesn't match package %s version %s",
							file.Uri, r.pkg.Name, r.version.Name)
						continue
					}
				} else if util.IsTerraformProvider(file.Uri) {
					ns, typeName, version, _, _, _, ok := util.ParseTerraformProviderPath(file.Uri)
					if !ok || ns+"/"+typeName != r.pkg.Name || version != r.version.Name {
						logger.Debug().Msgf("Skipping terraform provider file %s - doesn't match package %s version %s",
							file.Uri, r.pkg.Name, r.version.Name)
						continue
					}
				} else {
					logger.Debug().Msgf("Skipping terraform file %s - unrecognised path shape", file.Uri)
					continue
				}
			}
			// Check if file already exists in destination (index takes priority).
			// The index is keyed on source-relative paths (types.File.Uri); HasFile
			// owns the HAR-path-to-source-path conversion, so query it with the
			// full Uri rather than the basename — a basename-only query collides
			// or misses whenever the same filename appears under different
			// nested JFrog folders (e.g. NuGet's ambiguous package layouts).
			alreadyExists := false
			switch {
			case (r.artifactType == types.TERRAFORM || r.artifactType == types.RUBY) &&
				!r.config.Overwrite && !r.config.DryRun:
				exists, err := checkExistsWithRetry(ctx, logger, func() (bool, error) {
					return r.destAdapter.FileExists(ctx, r.registry.Path, r.pkg.Name, r.version.Name, file, r.artifactType)
				})
				if err != nil {
					logger.Error().Err(err).Msgf("Failed to check if file %s exists", file.Uri)
					util.AddFileErrorToStat(r.stats, file, r.srcRegistry, existenceCheckError(err))
					continue
				}
				alreadyExists = exists
			case r.existingIndex != nil:
				alreadyExists = r.existingIndex.HasFile(r.pkg.Name, r.version.Name, file.Uri, r.artifactType)
			case r.existenceErr != nil:
				util.AddFileErrorToStat(r.stats, file, r.srcRegistry, existenceCheckError(r.existenceErr))
				continue
			case r.artifactType == types.DART:
				// JFrog names Dart archives differently from HAR; a version holds one archive.
				alreadyExists = r.destVersionPresent
			default:
				// The listing holds bare names for some types and source-relative paths
				// (GENERIC, NUGET) for others.
				alreadyExists = r.existingFileMap[strings.ToLower(file.Name)] ||
					r.existingFileMap[strings.TrimPrefix(strings.ToLower(file.Uri), "/")]
			}
			if alreadyExists {
				util.GetSkipPrinter().Println(fmt.Sprintf("Registry [%s], Package [%s/%s], File [%s] already exists",
					r.destRegistry,
					r.pkg.Name, r.version.Name, file.Name))
				logger.Info().Msgf("Skipping file %s as it already exists in destination", file.Uri)

				stat := types.FileStat{
					Name:     file.Name,
					Registry: r.srcRegistry,
					Uri:      file.Uri,
					Size:     int64(file.Size),
					Status:   types.StatusSkip,
					Reason:   types.SkipReasonAlreadyExists,
				}
				r.stats.Add(stat)
				expectFile(r.stats, r.destAdapter, r.registry.Path, r.artifactType, r.pkg.Name, r.version, file, stat)
				continue
			}

			job := NewFileJob(r.srcAdapter, r.destAdapter, r.srcRegistry, r.destRegistry, r.artifactType, r.pkg,
				r.version, r.node, file, r.stats, r.mapping, r.config, r.registry, r.dryRunStats)
			jobs = append(jobs, job)
		}
	}
	if r.artifactType == types.GO {
		// 1. get all files .mod, .zip, .info
		// 2. download all files
		// 3. pass it to create version
		files, err := tree.GetAllFiles(r.node)
		if err != nil {
			logger.Error().Err(err).Msg("Failed to get files from tree")
			return fmt.Errorf("get files from tree failed: %w", err)
		}
		versionFiles := []*types.File{}
		for _, file := range files {
			if file.Folder {
				continue
			}
			extension := filepath.Ext(file.Name)
			if extension != ".zip" && extension != ".mod" && extension != ".info" {
				continue
			}
			fileVersion := strings.TrimSuffix(file.Name, extension)
			if fileVersion == r.version.Name {
				versionFiles = append(versionFiles, file)
			}
		}
		if !r.config.Overwrite && !r.config.DryRun {
			if r.existenceErr != nil {
				for _, file := range versionFiles {
					util.AddFileErrorToStat(r.stats, file, r.srcRegistry, existenceCheckError(r.existenceErr))
				}
				return nil
			}
			if goVersionPresent(versionFiles, r.existingFileMap) {
				logger.Info().Msgf("Skipping go version %s as it already exists in destination", r.version.Name)
				for _, file := range versionFiles {
					r.stats.Add(types.FileStat{
						Name:     file.Name,
						Registry: r.srcRegistry,
						Uri:      file.Uri,
						Size:     int64(file.Size),
						Status:   types.StatusSkip,
						Reason:   types.SkipReasonAlreadyExists,
					})
				}
				r.expectGoVersion(versionFiles)
				return nil
			}
		}
		downloadedFiles := []*types.PackageFiles{}
		for _, file := range versionFiles {
			downloadFile, header, err := r.srcAdapter.DownloadFile(r.srcRegistry, file.Uri)
			if err != nil {
				logger.Error().Err(err).Msgf("Failed to download file %s", file.Name)
				util.AddFileErrorToStat(r.stats, file, r.srcRegistry, err)
				return fmt.Errorf("download file %s failed: %w", file.Name, err)
			}
			downloadedFiles = append(downloadedFiles, &types.PackageFiles{
				File:         file,
				DownloadFile: downloadFile,
				Header:       &header,
			})
		}

		err = r.destAdapter.CreateVersion(r.destRegistry, r.pkg.Name, r.version.Name, r.artifactType, downloadedFiles,
			nil)

		if err != nil {
			return err
		}
		r.expectGoVersion(versionFiles)
	}

	if r.artifactType == types.DOCKER || r.artifactType == types.HELM || r.artifactType == types.HELM_LEGACY {
		log.Error().Ctx(ctx).Msgf("OCI migrate version is not supported")
		return fmt.Errorf("OCI migrate version is not supported")
	}

	log.Info().Msgf("Jobs length: %d", len(jobs))

	eng := engine.NewEngine(r.config.Concurrency, jobs)
	err := eng.Execute(ctx)
	if err != nil {
		logger.Error().Err(err).Msg("Engine execution saw following errors")
		return fmt.Errorf("version %s/%s: file migration errors: %w", r.pkg.Name, r.version.Name, err)
	}

	logger.Info().
		Dur("duration", time.Since(startTime)).
		Msg("Completed version migration step")
	return nil
}

// addVersionToDryRunDirectory adds version to the directory structure (thread-safe).
func (r *Version) addVersionToDryRunDirectory() {
	if r.dryRunStats == nil {
		return
	}
	r.dryRunStats.EnsureVersion(r.srcRegistry, r.pkg.Name, r.version.Name)
}

// Post Any post processing work
func (r *Version) Post(ctx context.Context) error {
	traceID, _ := ctx.Value("trace_id").(string)
	logger := r.logger.With().
		Str("step", "post").
		Str("trace_id", traceID).
		Logger()

	logger.Info().Msg("Starting version post-migration step")

	startTime := time.Now()
	// Your post-migration code here

	logger.Info().
		Dur("duration", time.Since(startTime)).
		Msg("Completed version post-migration step")
	return nil
}

// getAllExistingFilesForThisVersion fetches existing files for this version from the destination API
// Returns a slice of file paths that already exist
func (r *Version) getAllExistingFilesForThisVersion(ctx context.Context) ([]string, error) {
	pkgName, versionName := r.destCoordinates()
	allFileNames, err := r.destAdapter.GetAllFilesForVersion(
		ctx,
		r.registry.Path,
		pkgName,
		versionName,
	)

	if err != nil {
		return nil, fmt.Errorf("failed to get existing files from destination: %w", err)
	}

	r.logger.Info().Msgf("Retrieved %d existing files from destination API for version %s", len(allFileNames), r.version.Name)
	return allFileNames, nil
}

// destCoordinates returns the package and version names HAR stores this version
// under, which differ from the source names for NUGET (lowercased) and DART.
func (r *Version) destCoordinates() (string, string) {
	return destCoordinates(r.artifactType, r.pkg.Name, r.version)
}

func destCoordinates(artifactType types.ArtifactType, pkg string, version types.Version) (string, string) {
	switch artifactType {
	case types.NUGET:
		return strings.ToLower(pkg), strings.ToLower(version.Name)
	case types.DART:
		if name, v, ok := types.DartCoordinates(version.Name, version.Path); ok {
			return name, v
		}
	}
	return pkg, version.Name
}

// expectGoVersion queues a Go version for validation: every one of its .mod, .zip and
// .info files must be at the destination.
func (r *Version) expectGoVersion(versionFiles []*types.File) {
	if len(versionFiles) == 0 {
		return
	}
	stat := types.FileStat{Name: r.pkg.Name, Registry: r.srcRegistry, Uri: r.version.Name, Status: types.StatusSuccess}
	expectPresent(r.stats, r.artifactType, stat, func(ctx context.Context) (bool, error) {
		names, err := r.getAllExistingFilesForThisVersion(ctx)
		if err != nil {
			return false, err
		}
		existing := make(map[string]bool, len(names))
		for _, n := range names {
			existing[strings.TrimPrefix(strings.ToLower(n), "/")] = true
		}
		return goVersionPresent(versionFiles, existing), nil
	})
}

// goVersionPresent reports whether every .mod/.zip/.info file of a Go version is
// already at the destination; a partial version is re-created.
func goVersionPresent(versionFiles []*types.File, existing map[string]bool) bool {
	if len(versionFiles) == 0 {
		return false
	}
	for _, file := range versionFiles {
		if !existing[strings.ToLower(file.Name)] {
			return false
		}
	}
	return true
}

// npmTarballBelongsToVersion reports whether fileName is the <name>-<version>.tgz
// tarball of pkgName@version. Sources that return placeholder (empty) package or
// version names group every tarball under one version node, so all files match.
func npmTarballBelongsToVersion(pkgName, version, fileName string) bool {
	if pkgName == "" || version == "" {
		return true
	}
	shortName := pkgName[strings.LastIndex(pkgName, "/")+1:]
	return fileName == shortName+"-"+version+".tgz"
}
