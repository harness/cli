// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package adapter

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/harness/cli/modules/har/pkg/har/migrate/types"
)

type fakeSource struct {
	Adapter
	downloads int
	failAfter int // downloads that succeed before one fails; 0 means never fail
}

func (f *fakeSource) DownloadFile(_, uri string) (io.ReadCloser, http.Header, error) {
	f.downloads++
	if f.failAfter > 0 && f.downloads > f.failAfter {
		return nil, nil, errors.New("source down")
	}
	return io.NopCloser(strings.NewReader("content of " + uri)), http.Header{"X-Test": {"1"}}, nil
}

type fakePagedSource struct {
	fakeSource
	batch Adapter
}

func (f *fakePagedSource) GetFilesWithProgress(string, ListOptions) ([]types.File, error) {
	return nil, nil
}

func (f *fakePagedSource) ListBatches(_ context.Context, _ string, _ int, _ ListOptions,
	fn func(batch Adapter, files []types.File) error) error {
	return fn(f.batch, nil)
}

func TestRewindableDownloadReopensAnIndependentBody(t *testing.T) {
	src := &fakeSource{}
	body, header, err := WithRewindableDownloads(src).DownloadFile("reg", "a.jar")
	if err != nil || header.Get("X-Test") != "1" {
		t.Fatalf("err = %v, header = %v", err, header)
	}
	again, err := body.(Rewinder).Reopen()
	if err != nil {
		t.Fatal(err)
	}
	// A stale reader of the first body must not take bytes from the second one.
	first, _ := io.ReadAll(body)
	second, _ := io.ReadAll(again)
	if string(first) != "content of a.jar" || string(second) != string(first) {
		t.Errorf("first = %q, second = %q", first, second)
	}
	if src.downloads != 2 {
		t.Errorf("downloads = %d, want 2", src.downloads)
	}
	if err := body.Close(); err != nil {
		t.Error(err)
	}
	if _, err := io.ReadAll(again); err != nil {
		t.Errorf("closing the first body must not affect the reopened one: %v", err)
	}
	if err := again.Close(); err != nil {
		t.Error(err)
	}
	if next, ok := again.(Rewinder); !ok {
		t.Error("a reopened body must be reopenable again")
	} else if _, err := next.Reopen(); err != nil {
		t.Error(err)
	}
}

func TestReopenFailureIsReported(t *testing.T) {
	src := &fakeSource{failAfter: 1}
	body, _, err := WithRewindableDownloads(src).DownloadFile("reg", "a.jar")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := body.(Rewinder).Reopen(); err == nil {
		t.Error("want the source error")
	}
}

func TestDownloadErrorIsPassedThrough(t *testing.T) {
	// One download already happened, so the next one fails.
	src := &fakeSource{failAfter: 1, downloads: 1}
	if _, _, err := WithRewindableDownloads(src).DownloadFile("reg", "a.jar"); err == nil {
		t.Error("want the source error")
	}
}

func TestPagedListerIsKeptAndBatchesAreRewindable(t *testing.T) {
	batch := &fakeSource{}
	wrapped := WithRewindableDownloads(&fakePagedSource{batch: batch})
	lister, ok := wrapped.(PagedLister)
	if !ok {
		t.Fatal("the PagedLister interface was lost")
	}
	var got io.ReadCloser
	err := lister.ListBatches(t.Context(), "reg", 10, ListOptions{}, func(b Adapter, _ []types.File) error {
		var err error
		got, _, err = b.DownloadFile("reg", "b.jar")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.(Rewinder); !ok {
		t.Error("a batch download is not rewindable")
	}

	if _, ok := WithRewindableDownloads(&fakeSource{}).(PagedLister); ok {
		t.Error("an adapter without PagedLister must not gain it")
	}
}
