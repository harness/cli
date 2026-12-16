package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/harness/cli/modules/har/pkg/har/migrate/adapter"
	"github.com/harness/cli/modules/har/pkg/har/migrate/engine"
	"github.com/harness/cli/modules/har/pkg/har/migrate/migratable"
	"github.com/harness/cli/modules/har/pkg/har/migrate/types"

	"github.com/harness/cli/v3/pkg/console"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	_ "github.com/harness/cli/modules/har/pkg/har/migrate/adapter/github"
	_ "github.com/harness/cli/modules/har/pkg/har/migrate/adapter/har"
	_ "github.com/harness/cli/modules/har/pkg/har/migrate/adapter/harbor"
	_ "github.com/harness/cli/modules/har/pkg/har/migrate/adapter/jfrog"
	_ "github.com/harness/cli/modules/har/pkg/har/migrate/adapter/mock_jfrog"
	_ "github.com/harness/cli/modules/har/pkg/har/migrate/adapter/nexus"
)

// MigrationService handles the migration process
type MigrationService struct {
	config      *types.Config
	source      adapter.Adapter
	destination adapter.Adapter
	dryRunStats *types.DryRunStats
}

// NewMigrationService creates a new migration service
func NewMigrationService(ctx context.Context, cfg *types.Config) (*MigrationService, error) {
	sourceAdapter, err := adapter.GetAdapter(ctx, cfg.Source)
	if err != nil {
		return nil, fmt.Errorf("failed to get source adapter: %v", err)
	}
	// Lets the destination retry an upload by starting the source download again.
	sourceAdapter = adapter.WithRewindableDownloads(sourceAdapter)
	destAdapter, err := adapter.GetAdapter(ctx, cfg.Dest)
	if err != nil {
		return nil, fmt.Errorf("failed to get destination adapter: %v", err)
	}

	svc := &MigrationService{
		config:      cfg,
		source:      sourceAdapter,
		destination: destAdapter,
	}

	if cfg.DryRun {
		svc.dryRunStats = &types.DryRunStats{
			Files:       make([]types.DryRunFileEntry, 0),
			Directories: make(map[string]*types.DryRunDirectoryEntry),
		}
	}

	return svc, nil
}

// Run executes the migration process
func (m *MigrationService) Run(ctx context.Context) error {
	logger := log.With().
		Str("source_type", string(m.config.Source.Type)).
		Str("destination_type", string(m.config.Dest.Type)).
		Logger()

	logger.Info().Msg("Starting migration process")

	var jobs []engine.Job
	var transferStats types.TransferStats
	transferStats.FileStats = make([]types.FileStat, 0)
	if m.config.Validate && !m.config.DryRun {
		transferStats.RecordExpected()
	}

	for _, mapping := range m.config.Mappings {
		job := migratable.NewRegistryJob(m.source, m.destination, mapping.SourceRegistry, mapping.SourcePackageHostname,
			mapping.DestinationRegistry, mapping.ArtifactType, &transferStats, &mapping, m.config, m.dryRunStats)
		jobs = append(jobs, job)
	}

	eng := engine.NewEngine(m.config.Concurrency, jobs)
	engineErr := eng.Execute(ctx)
	if engineErr != nil {
		logger.Error().Err(engineErr).Msgf("Engine execution saw following errors: %v", engineErr)
	}
	logger.Info().Msg("Migration process completed")

	// Handle dry-run output. Dry-run behavior is intentionally unchanged by the
	// exit-code contract below: a dry-run never mutates anything, so engine
	// errors there do not fail the process.
	if m.config.DryRun {
		return m.writeDryRunOutput(logger, engineErr)
	}

	fileStats := transferStats.Snapshot()
	if m.config.Summary {
		printSummary(fileStats)
	} else {
		printFileStats(fileStats)
	}

	if jsonData, err := json.MarshalIndent(fileStats, "", "  "); err == nil {
		logger.Info().RawJSON("file_stats", jsonData).Int("total_files", len(fileStats)).Msg("Migration file statistics")
	}

	// Machine-readable per-coordinate result file (opt-in) — written BEFORE the
	// exit-code decision so automation gets the full picture even on failure.
	if m.config.ResultFile != "" {
		if err := writeResultFile(m.config.ResultFile, fileStats); err != nil {
			logger.Error().Err(err).Str("path", m.config.ResultFile).Msg("Failed to write result file")
			engineErr = errors.Join(engineErr, fmt.Errorf("write result file: %w", err))
		} else {
			logger.Info().Str("path", m.config.ResultFile).Int("records", len(fileStats)).
				Msg("Wrote per-coordinate result file")
		}
	}

	// Exit-code contract: a migration with ANY failure fails the process — no
	// opt-out. Failures are (a) engine-level errors (enumeration aborts, job
	// panics) or (b) any per-coordinate StatusFail stat.
	failed := 0
	for _, fs := range fileStats {
		if fs.Status == types.StatusFail {
			failed++
		}
	}
	if failed > 0 {
		engineErr = errors.Join(engineErr, fmt.Errorf("%d of %d artifact(s) failed to migrate", failed, len(fileStats)))
	}

	if m.config.Validate {
		if err := m.validate(ctx, logger, transferStats.ExpectedArtifacts()); err != nil {
			engineErr = errors.Join(engineErr, err)
		}
	}

	return engineErr
}

var validationOutputDir = "validation-output"

// validationReport is the JSON document written by a migration run with validation on.
type validationReport struct {
	Summary validationCounts         `json:"summary"`
	Results []types.ValidationResult `json:"results"`
}

type validationCounts struct {
	Total            int `json:"total"`
	Verified         int `json:"verified"`
	Missing          int `json:"missing"`
	ChecksumMismatch int `json:"checksumMismatch"`
	Errors           int `json:"errors"`
}

func countValidation(results []types.ValidationResult) validationCounts {
	c := validationCounts{Total: len(results)}
	for _, r := range results {
		switch r.Status {
		case types.ValidationVerified:
			c.Verified++
		case types.ValidationMissing:
			c.Missing++
		case types.ValidationChecksumMismatch:
			c.ChecksumMismatch++
		default:
			c.Errors++
		}
	}
	return c
}

// validate checks every coordinate the migration reported at the destination, prints
// a summary, writes the report and returns an error when any coordinate failed.
func (m *MigrationService) validate(ctx context.Context, logger zerolog.Logger, expected []types.ExpectedArtifact) error {
	if len(expected) == 0 {
		return nil
	}
	progress := console.StartStage(fmt.Sprintf("Validating %d migrated artifact(s) at the destination", len(expected)))
	results := migratable.Validate(ctx, m.destination, expected, m.config.Concurrency)
	counts := countValidation(results)
	failed := counts.Total - counts.Verified
	if failed > 0 {
		progress.Fail(fmt.Sprintf("Validation failed for %d of %d artifact(s)", failed, counts.Total))
	} else {
		progress.Success(fmt.Sprintf("Validated %d artifact(s) at the destination", counts.Total))
	}

	printValidation(results, counts)

	var errs []error
	reportPath, err := writeValidationReport(validationReport{Summary: counts, Results: results})
	if err != nil {
		logger.Error().Err(err).Msg("Failed to write validation report")
		errs = append(errs, fmt.Errorf("write validation report: %w", err))
	} else {
		fmt.Printf("  %-17s %s\n", "Report          :", reportPath)
		logger.Info().Str("path", reportPath).Int("records", len(results)).Msg("Wrote validation report")
	}
	if failed > 0 {
		errs = append(errs, fmt.Errorf("%d of %d migrated artifact(s) failed post-migration validation", failed, counts.Total))
	}
	return errors.Join(errs...)
}

func printValidation(results []types.ValidationResult, c validationCounts) {
	fmt.Println("\nPost-migration Validation Summary :")
	fmt.Printf("  %-17s %d\n", "Verified        :", c.Verified)
	fmt.Printf("  %-17s %d\n", "Missing         :", c.Missing)
	fmt.Printf("  %-17s %d\n", "Checksum differs:", c.ChecksumMismatch)
	fmt.Printf("  %-17s %d\n", "Not checked     :", c.Errors)
	fmt.Printf("  %-17s %d\n", "Total           :", c.Total)
	if c.Total == c.Verified {
		return
	}
	tw := table.NewWriter()
	tw.SetOutputMirror(os.Stdout)
	tw.AppendHeader(table.Row{"Name", "Registry", "Uri", "Status", "Error"})
	for _, r := range results {
		if r.Failed() {
			tw.AppendRow(table.Row{r.Name, r.Registry, r.Uri, string(r.Status), r.Error})
		}
	}
	tw.Render()
}

func writeValidationReport(report validationReport) (string, error) {
	if err := os.MkdirAll(validationOutputDir, 0755); err != nil {
		return "", fmt.Errorf("create validation output directory: %w", err)
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal validation report: %w", err)
	}
	path := filepath.Join(validationOutputDir, fmt.Sprintf("validation_report_%s.json", time.Now().Format("20060102_150405")))
	if err := os.WriteFile(path, data, 0644); err != nil {
		return "", fmt.Errorf("write validation report: %w", err)
	}
	return path, nil
}

func printFileStats(stats []types.FileStat) {
	tw := table.NewWriter()
	tw.SetOutputMirror(os.Stdout)
	tw.AppendHeader(table.Row{"Name", "Registry", "Size", "Status", "Uri", "Error", "Reason"})
	for _, s := range stats {
		tw.AppendRow(table.Row{s.Name, s.Registry, s.Size, string(s.Status), s.Uri, s.Error, s.Reason})
	}
	tw.Render()
}

type summaryCounts struct {
	uploaded, alreadyPresent, skippedOther, failed int
}

func countSummary(stats []types.FileStat) summaryCounts {
	var c summaryCounts
	for _, s := range stats {
		switch {
		case s.Status == types.StatusSuccess:
			c.uploaded++
		case s.Status == types.StatusSkip && s.Reason == types.SkipReasonAlreadyExists:
			c.alreadyPresent++
		case s.Status == types.StatusSkip:
			c.skippedOther++
		case s.Status == types.StatusFail:
			c.failed++
		}
	}
	return c
}

func printSummary(stats []types.FileStat) {
	c := countSummary(stats)
	fmt.Println("\nMigration Summary of total files finalized for upload :")
	fmt.Printf("  %-17s %d\n", "Uploaded        :", c.uploaded)
	fmt.Printf("  %-17s %d\n", "Already present :", c.alreadyPresent)
	fmt.Printf("  %-17s %d\n", "Skipped (other) :", c.skippedOther)
	fmt.Printf("  %-17s %d\n", "Failed          :", c.failed)
	fmt.Printf("  %-17s %d\n", "Total           :", len(stats))
}

// writeResultFile writes one JSON object per FileStat (JSON-lines) to path,
// creating parent directories as needed.
func writeResultFile(path string, fileStats []types.FileStat) error {
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("create result file directory: %w", err)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create result file: %w", err)
	}
	defer f.Close()

	enc := json.NewEncoder(f)
	for _, fs := range fileStats {
		if err := enc.Encode(fs); err != nil {
			return fmt.Errorf("encode result record: %w", err)
		}
	}
	return nil
}

func (m *MigrationService) writeDryRunOutput(logger zerolog.Logger, engineErr error) error {
	timestamp := time.Now().Format("20060102_150405")
	outputDir := "dry-run-output"
	if err := os.MkdirAll(outputDir, 0755); err != nil {
		return fmt.Errorf("failed to create output directory: %w", err)
	}

	files := m.dryRunStats.Files
	dirs := m.dryRunStats.Directories

	fileListPath := filepath.Join(outputDir, fmt.Sprintf("file_list_%s.json", timestamp))
	fileListData, err := json.MarshalIndent(files, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal file list: %w", err)
	}
	if err := os.WriteFile(fileListPath, fileListData, 0644); err != nil {
		return fmt.Errorf("failed to write file list: %w", err)
	}
	logger.Info().Str("path", fileListPath).Int("total_files", len(files)).Msg("File list written")

	dirStructPath := filepath.Join(outputDir, fmt.Sprintf("directory_structure_%s.json", timestamp))
	dirStructData, err := json.MarshalIndent(dirs, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal directory structure: %w", err)
	}
	if err := os.WriteFile(dirStructPath, dirStructData, 0644); err != nil {
		return fmt.Errorf("failed to write directory structure: %w", err)
	}
	logger.Info().Str("path", dirStructPath).Int("total_registries", len(dirs)).Msg("Directory structure written")

	// Tally totals from the directory tree.
	totalRegistries := len(dirs)
	var totalPackages, totalVersions, totalVersionFiles int
	for _, reg := range dirs {
		if reg == nil {
			continue
		}
		totalPackages += len(reg.Packages)
		for _, pkg := range reg.Packages {
			if pkg == nil {
				continue
			}
			totalVersions += len(pkg.Versions)
			for _, ver := range pkg.Versions {
				if ver == nil {
					continue
				}
				totalVersionFiles += len(ver.Files)
			}
		}
	}

	migratedCount := totalVersionFiles
	migratedCountLabel := "Total files (filtered):"
	if migratedCount == 0 && totalPackages > 0 {
		migratedCount = totalPackages
		migratedCountLabel = "Total packages (filtered):"
	}

	fmt.Printf("\n==== Dry Run Summary ====\n")
	fmt.Printf("%-30s %d\n", "Total registries:", totalRegistries)
	fmt.Printf("%-30s %d\n", "Total packages:", totalPackages)
	fmt.Printf("%-30s %d\n", "Total versions:", totalVersions)
	fmt.Printf("%-30s %d\n", migratedCountLabel, migratedCount)
	fmt.Printf("%-30s %s\n", "File list:", fileListPath)
	fmt.Printf("%-30s %s\n", "Directory structure:", dirStructPath)
	if engineErr != nil {
		fmt.Printf("\nWARNING: %d error(s) occurred during the dry run, so the totals above may be incomplete.\n"+
			"Check the log for details.\n", joinedErrorCount(engineErr))
	}

	return nil
}

func joinedErrorCount(err error) int {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return len(joined.Unwrap())
	}
	return 1
}
