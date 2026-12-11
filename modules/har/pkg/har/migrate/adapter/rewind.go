// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package adapter

import (
	"context"
	"io"
	"net/http"

	"github.com/harness/cli/modules/har/pkg/har/migrate/types"
)

// Rewinder is a source download that can be started again from the first byte. A destination
// that sends it as a request body uses this to retry a failed upload: the body is a stream
// and cannot be replayed by itself.
type Rewinder interface {
	io.ReadCloser
	// Reopen opens the download again and returns a new, independent body that starts at the first
	// byte. The receiver is left untouched: an HTTP transport may still be reading or closing the
	// body of the failed attempt, so a retry must never reuse it (like http.Request.GetBody).
	Reopen() (io.ReadCloser, error)
}

// WithRewindableDownloads makes every download of a return a Rewinder. The optional PagedLister
// interface of a is kept, because callers look for it with a type assertion.
func WithRewindableDownloads(a Adapter) Adapter {
	base := &rewindableSource{Adapter: a}
	if lister, ok := a.(PagedLister); ok {
		return &rewindablePagedSource{rewindableSource: base, PagedLister: lister}
	}
	return base
}

type rewindableSource struct {
	Adapter
}

type rewindablePagedSource struct {
	*rewindableSource
	PagedLister
}

// ListBatches wraps each batch's adapter too: the files of a batch are downloaded through it.
func (s *rewindablePagedSource) ListBatches(
	ctx context.Context,
	registry string,
	batchSize int,
	opts ListOptions,
	fn func(batch Adapter, files []types.File) error,
) error {
	return s.PagedLister.ListBatches(ctx, registry, batchSize, opts, func(batch Adapter, files []types.File) error {
		return fn(WithRewindableDownloads(batch), files)
	})
}

// DownloadFile opens the download now, so errors and headers are reported as before, and keeps
// what is needed to open it again.
func (s *rewindableSource) DownloadFile(registry, uri string) (io.ReadCloser, http.Header, error) {
	body, header, err := s.Adapter.DownloadFile(registry, uri)
	if err != nil {
		return nil, header, err
	}
	return &rewindableBody{
		ReadCloser: body,
		reopen: func() (io.ReadCloser, error) {
			again, _, err := s.Adapter.DownloadFile(registry, uri)
			return again, err
		},
	}, header, nil
}

type rewindableBody struct {
	io.ReadCloser
	reopen func() (io.ReadCloser, error)
}

func (b *rewindableBody) Reopen() (io.ReadCloser, error) {
	again, err := b.reopen()
	if err != nil {
		return nil, err
	}
	return &rewindableBody{ReadCloser: again, reopen: b.reopen}, nil
}
