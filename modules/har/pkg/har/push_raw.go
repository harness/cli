// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"path"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

// rawPusher pushes to RAW registries, which store files at a flat path:
// {registryURL}/pkg/{accountID}/{registry}/files/{destPrefix}/{relPath}
type rawPusher struct {
	opts pusherOptions
}

func (p *rawPusher) plan(files []sourceFile) ([]pushJob, error) {
	jobs := make([]pushJob, len(files))
	for i, f := range files {
		rel := f.relPath
		if p.opts.flatten {
			rel = path.Base(rel)
		}
		jobs[i] = pushJob{sourceFile: f, destPath: path.Join(p.opts.destPrefix, rel)}
	}
	return jobs, nil
}

func (p *rawPusher) push(ctx *cmdctx.Ctx, jobs []pushJob) error {
	uploads := make([]filesUpload, len(jobs))
	for i, j := range jobs {
		uploads[i] = filesUpload{label: j.destPath, localPath: j.localPath, filesPath: j.destPath, size: j.size}
	}
	return uploadFiles(ctx, p.opts.registry, uploads, filesUploadOptions{
		maxConcurrentFiles: p.opts.maxConcurrentFiles,
		maxConcurrentParts: p.opts.maxConcurrentParts,
		noMultipart:        p.opts.noMultipart,
	})
}
