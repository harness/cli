// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

// pushGenericArtifact implements "push artifact:generic".
//
// Usage:
//
//	harness push artifact:generic <registry/name> <path> [<path>...] --name <pkg> [--version v]
//
// Each <path> may be a file or a directory. Directories are walked recursively.
// Files are uploaded to: {registryURL}/pkg/{accountID}/{registry}/files/{name}/{version}/{relPath}
// Files at or above multipartThreshold are uploaded in parallel parts instead, falling back to the
// single-request upload when the registry does not support multipart.
func pushGenericArtifact(ctx *cmdctx.Ctx) error {
	if len(ctx.Args) == 0 {
		return fmt.Errorf("push generic artifact requires at least one file or directory path")
	}

	registry, name, err := parseRegistryAndName(ctx.Id)
	if err != nil {
		return err
	}

	version := cmdctx.GetString(ctx.FlagValues, "version")
	if version == "" {
		version = "1.0.0"
	}

	includeHidden := cmdctx.GetBool(ctx.FlagValues, "include-hidden")

	maxConcurrentFiles, err := maxConcurrentUploadsFlag(ctx)
	if err != nil {
		return err
	}
	maxConcurrentParts := cmdctx.GetInt(ctx.FlagValues, "max-concurrent-parts")
	if maxConcurrentParts <= 0 {
		maxConcurrentParts = defaultMaxConcurrentParts
	}
	noMultipart := cmdctx.GetBool(ctx.FlagValues, "no-multipart")

	fmt.Fprintf(os.Stderr, "Scanning %d input(s) ...\n", len(ctx.Args))

	jobs, totalFiles, totalBytes, err := collectGenericJobs(ctx.Args, includeHidden)
	if err != nil {
		return err
	}
	if len(jobs) == 0 {
		return fmt.Errorf("no files to upload (use --include-hidden to include dotfiles inside directory inputs)")
	}

	fmt.Fprintf(os.Stderr, "Found %d file(s) (%s) to upload to %s/%s in registry %q\n",
		totalFiles, formatBytes(totalBytes), name, version, registry)

	uploads := make([]filesUpload, len(jobs))
	for i, job := range jobs {
		uploads[i] = filesUpload{
			label:     job.relPath,
			localPath: job.localPath,
			filesPath: name + "/" + version + "/" + job.relPath,
			size:      job.size,
		}
	}
	if err := uploadFiles(ctx, registry, uploads, filesUploadOptions{
		maxConcurrentFiles: maxConcurrentFiles,
		maxConcurrentParts: maxConcurrentParts,
		noMultipart:        noMultipart,
	}); err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "Successfully pushed %d file(s) to %s/%s in registry %q\n", totalFiles, name, version, registry)
	applyPostPushMetadata(ctx, cmdctx.GetString(ctx.FlagValues, "metadata"), registry, name, version)
	return nil
}

// filesUpload is one local file bound for the /files/ upload route. filesPath is everything after
// /files/ in the URL; how the server interprets it depends on the registry's package type.
type filesUpload struct {
	label     string
	localPath string
	filesPath string
	size      int64
}

type filesUploadOptions struct {
	maxConcurrentFiles int
	maxConcurrentParts int
	noMultipart        bool
}

// uploadFiles uploads every file concurrently, printing each failure and returning a summary error.
func uploadFiles(ctx *cmdctx.Ctx, registry string, uploads []filesUpload, opts filesUploadOptions) error {
	stopSignalWatch := cancelOnSignal(ctx)
	defer stopSignalWatch()

	client := newHTTPClient()

	// The part semaphore is created once here, not per file: file-level concurrency multiplied by
	// per-file part fan-out would otherwise open (files x parts) connections at the same time.
	uploader := newMultipartUploader(ctx, client, registry, opts.maxConcurrentParts)

	sem := make(chan struct{}, max(opts.maxConcurrentFiles, 1))
	var wg sync.WaitGroup
	errs := make([]error, len(uploads))

	for i, up := range uploads {
		wg.Add(1)
		go func(i int, up filesUpload) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			fmt.Fprintf(os.Stderr, "Uploading %s (%s) ...\n", up.label, formatBytes(up.size))
			if uploadErr := uploadFilesPath(ctx, uploader, client, registry, up, opts.noMultipart); uploadErr != nil {
				// After a cancellation every in-flight part fails with the same error; report the
				// reason once instead. An upload the registry already accepted keeps its own message,
				// which says the file will still be published.
				if ctx.Context.Err() != nil && !errors.Is(uploadErr, errStillFinalizing) {
					uploadErr = context.Cause(ctx.Context)
				}
				errs[i] = fmt.Errorf("failed to upload %s: %w", up.label, uploadErr)
			}
		}(i, up)
	}
	wg.Wait()

	failed := 0
	for _, e := range errs {
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
			failed++
		}
	}
	if failed > 0 {
		// A --timeout expiry must surface as the timeout error itself so the CLI exits with the
		// documented timeout code instead of a generic failure.
		if cause := context.Cause(ctx.Context); cmdctx.IsTimeout(cause) {
			return cause
		}
		return fmt.Errorf("%d of %d file(s) failed to upload", failed, len(uploads))
	}
	return nil
}

// cancelOnSignal turns the first Ctrl-C or SIGTERM into a cancellation of the command context, so
// uploads stop through their normal error path and open multipart sessions are aborted. Dying on the
// signal instead leaves the session holding the path, and a retry fails with a path conflict until
// the session expires. A second signal gets the default behaviour and exits at once.
func cancelOnSignal(ctx *cmdctx.Ctx) (stop func()) {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case sig := <-sigs:
			signal.Stop(sigs)
			fmt.Fprintf(os.Stderr, "\nReceived %s, cancelling uploads ...\n", sig)
			ctx.CancelFn(fmt.Errorf("push interrupted by %s", sig))
		case <-done:
		}
	}()
	return func() {
		signal.Stop(sigs)
		close(done)
	}
}

type genericUploadJob struct {
	relPath   string
	localPath string
	size      int64
}

// collectGenericJobs walks all input paths and returns a flat job list.
func collectGenericJobs(paths []string, includeHidden bool) ([]genericUploadJob, int, int64, error) {
	var jobs []genericUploadJob
	var totalBytes int64

	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, 0, 0, fmt.Errorf("cannot resolve %q: %w", p, err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			return nil, 0, 0, fmt.Errorf("cannot access %q: %w", p, err)
		}

		if info.IsDir() {
			dirJobs, dirBytes, err := walkDir(abs, includeHidden)
			if err != nil {
				return nil, 0, 0, err
			}
			jobs = append(jobs, dirJobs...)
			totalBytes += dirBytes
		} else if info.Mode().IsRegular() {
			jobs = append(jobs, genericUploadJob{
				relPath:   filepath.Base(abs),
				localPath: abs,
				size:      info.Size(),
			})
			totalBytes += info.Size()
		} else {
			return nil, 0, 0, fmt.Errorf("%s is not a regular file or directory", abs)
		}
	}

	return jobs, len(jobs), totalBytes, nil
}

// walkDir recursively walks srcDir and returns a job per regular file.
// The directory's basename is used as a path prefix so the internal layout is preserved.
func walkDir(srcDir string, includeHidden bool) ([]genericUploadJob, int64, error) {
	var jobs []genericUploadJob
	var totalBytes int64

	sourceBase := filepath.ToSlash(filepath.Base(srcDir))
	if sourceBase == "." || sourceBase == "/" {
		sourceBase = ""
	}

	err := filepath.WalkDir(srcDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == srcDir {
			return nil
		}

		base := filepath.Base(path)
		if !includeHidden && strings.HasPrefix(base, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		if d.IsDir() {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("stat %s: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return nil
		}

		relPath, err := filepath.Rel(srcDir, path)
		if err != nil {
			return fmt.Errorf("compute relative path for %s: %w", path, err)
		}
		relPath = filepath.ToSlash(relPath)
		if strings.HasPrefix(relPath, "../") || relPath == ".." {
			return fmt.Errorf("refusing to upload %s: path escapes source directory", path)
		}

		jobRelPath := relPath
		if sourceBase != "" {
			jobRelPath = sourceBase + "/" + relPath
		}

		jobs = append(jobs, genericUploadJob{
			relPath:   jobRelPath,
			localPath: path,
			size:      info.Size(),
		})
		totalBytes += info.Size()
		return nil
	})
	if err != nil {
		return nil, 0, fmt.Errorf("failed to walk %s: %w", srcDir, err)
	}
	return jobs, totalBytes, nil
}

// uploadFilesPath uploads one file, choosing multipart for large files and a single PUT
// otherwise. If the registry does not support multipart (feature disabled or endpoint absent) the
// multipart attempt reports that before sending any bytes, so falling back here costs nothing.
func uploadFilesPath(
	ctx *cmdctx.Ctx,
	uploader *multipartUploader,
	client *http.Client,
	registry string,
	up filesUpload,
	noMultipart bool,
) error {
	// Hashed once here and handed to whichever path runs. Both need the same digests, and the
	// multipart-then-fallback route would otherwise read a large file twice just to hash it.
	sums, err := computeFileChecksums(up.localPath)
	if err != nil {
		return fmt.Errorf("computing checksums for %q: %w", up.localPath, err)
	}
	// Hashing does not watch the context, so a cancel that arrived meanwhile is honoured here.
	if ctx.Context.Err() != nil {
		return context.Cause(ctx.Context)
	}

	if !noMultipart && up.size >= multipartThreshold {
		mpErr := uploader.uploadPath(up.filesPath, up.label, up.localPath, up.size, sums)
		if mpErr == nil {
			return nil
		}
		if !errors.Is(mpErr, errMultipartUnsupported) {
			return mpErr
		}
		fmt.Fprintf(os.Stderr,
			"Multipart upload unavailable for %s, falling back to a single upload ...\n", up.label)
	}
	return putFilesPath(ctx, client, registry, up.filesPath, up.localPath, sums)
}

// putFilesPath uploads a single file via PUT. sums are the file's digests, already computed by the
// caller so that a multipart attempt and this fallback do not each hash the same file.
//
// URL: {registryURL}/pkg/{accountID}/{registry}/files/{filesPath}
func putFilesPath(
	ctx *cmdctx.Ctx, client *http.Client, registry, filesPath, localPath string, sums fileChecksums,
) error {
	f, err := os.Open(localPath)
	if err != nil {
		return fmt.Errorf("opening %q: %w", localPath, err)
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat %q: %w", localPath, err)
	}

	uploadURL, err := buildPkgURL(ctx.Auth.RegistryURL, ctx.Auth.AccountID, registry+"/files/"+filesPath)
	if err != nil {
		return err
	}

	// The command context lets Ctrl-C or SIGTERM stop an in-flight single upload.
	req, err := http.NewRequestWithContext(ctx.Context, http.MethodPut, uploadURL, f)
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	setAuthHeader(req, ctx.Auth)
	setChecksumHeaders(req.Header, sums)
	req.Header.Set("Content-Type", "application/octet-stream")
	req.ContentLength = fi.Size()

	if _, err := doRequest(client, req); err != nil {
		return err
	}
	return nil
}

// formatBytes returns a human-readable byte size string.
func formatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}
