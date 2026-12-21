// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

// --- Test helpers ---

func multipartTestCtx(registryURL string) *cmdctx.Ctx {
	return &cmdctx.Ctx{
		Context: context.Background(),
		Auth: &auth.ResolvedAuth{
			AuthType:    auth.AuthTypePAT,
			APIUrl:      registryURL,
			RegistryURL: registryURL,
			AccountID:   "acct",
			PATToken:    "test-token",
		},
	}
}

// fakeRegistry is an httptest-backed stand-in for the registry's multipart endpoints plus the
// object store the presigned part URLs point at. Everything it records is guarded by mu because
// parts are uploaded concurrently.
type fakeRegistry struct {
	t   *testing.T
	srv *httptest.Server

	mu    sync.Mutex
	parts map[int][]byte
	// startBodies records every decoded Start request body, for contract assertions.
	startBodies []map[string]any
	// partFetches records each (from,to) range requested from the parts endpoint.
	partFetches [][2]int
	aborted     bool
	completes   int

	// Knobs the tests set before calling upload.
	partSize       int64
	partCount      int
	presignInStart int    // how many part URLs the Start response carries
	startStatus    int    // HTTP status Start replies with
	startCode      string // values.code Start replies with on a non-2xx
	dedup          bool   // Start replies 200 {"status":"completed"}
	expiredURLs    bool   // Start's part URLs are already expired
	failPartsOnce  map[int]bool
	partFailStatus int
	partFailBody   string // body sent with partFailStatus, e.g. an S3 XML error
	missingOnce    []int  // parts the first Complete reports as missing
	finalStatus    string // status the poll endpoint reports once complete has been accepted
	finalError     string
	statusFailures []int // HTTP statuses the poll endpoint returns, in order, before reporting finalStatus
}

func newFakeRegistry(t *testing.T) *fakeRegistry {
	f := &fakeRegistry{
		t:              t,
		parts:          map[int][]byte{},
		startStatus:    http.StatusCreated,
		partFailStatus: http.StatusInternalServerError,
		failPartsOnce:  map[int]bool{},
		finalStatus:    uploadStatusCompleted,
	}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasPrefix(r.URL.Path, "/object/"):
		f.servePart(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/pkg/acct/reg/uploads":
		f.serveStart(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/pkg/acct/reg/uploads/up-1/parts":
		f.serveParts(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/pkg/acct/reg/uploads/up-1/complete":
		f.serveComplete(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/pkg/acct/reg/uploads/up-1":
		f.serveStatus(w, r)
	case r.Method == http.MethodDelete && r.URL.Path == "/pkg/acct/reg/uploads/up-1":
		f.mu.Lock()
		f.aborted = true
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

// writeAPIError mirrors the registry's error envelope: {"message":..,"values":{"code":..}}.
func writeAPIError(w http.ResponseWriter, status int, values map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"message": "boom", "values": values})
}

func (f *fakeRegistry) serveStart(w http.ResponseWriter, r *http.Request) {
	// Control calls must be authenticated.
	if r.Header.Get("x-api-key") == "" && r.Header.Get("Authorization") == "" {
		f.t.Error("Start request carried no auth header")
	}

	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		f.t.Fatalf("decoding start body: %v", err)
	}
	f.mu.Lock()
	f.startBodies = append(f.startBodies, body)
	f.mu.Unlock()

	if f.startStatus != http.StatusCreated {
		writeAPIError(w, f.startStatus, map[string]any{"code": f.startCode})
		return
	}
	if f.dedup {
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(startUploadResponse{Status: uploadStatusCompleted})
		return
	}

	presign := f.presignInStart
	if presign == 0 || presign > f.partCount {
		presign = f.partCount
	}
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(startUploadResponse{
		UploadID:  "up-1",
		Status:    uploadStatusOpen,
		PartSize:  f.partSize,
		PartCount: f.partCount,
		Parts:     f.presign(1, presign),
	})
}

// presign builds part URLs for from..to inclusive, pointing at this server's object-store route.
func (f *fakeRegistry) presign(from, to int) []partURL {
	expiry := time.Now().Add(time.Hour)
	if f.expiredURLs {
		expiry = time.Now().Add(10 * time.Second) // inside presignRefreshWindow
	}
	var urls []partURL
	for n := from; n <= to; n++ {
		urls = append(urls, partURL{
			PartNumber: n,
			URL:        fmt.Sprintf("%s/object/%d", f.srv.URL, n),
			ExpiresAt:  expiry.Format(presignExpiryLayout),
		})
	}
	return urls
}

func (f *fakeRegistry) serveParts(w http.ResponseWriter, r *http.Request) {
	var from, to int
	fmt.Sscanf(r.URL.Query().Get("from"), "%d", &from)
	fmt.Sscanf(r.URL.Query().Get("to"), "%d", &to)

	f.mu.Lock()
	f.partFetches = append(f.partFetches, [2]int{from, to})
	// Refreshed URLs are always long-lived, so a refresh terminates rather than looping.
	f.expiredURLs = false
	f.mu.Unlock()

	_ = json.NewEncoder(w).Encode(partsResponse{Parts: f.presign(from, to)})
}

func (f *fakeRegistry) servePart(w http.ResponseWriter, r *http.Request) {
	// A presigned URL is self-authenticating; an auth header alongside it makes real object
	// stores reject the request, so assert the client does not send one.
	if r.Header.Get("Authorization") != "" || r.Header.Get("x-api-key") != "" {
		f.t.Error("part upload carried an auth header")
	}
	if r.ContentLength <= 0 {
		f.t.Errorf("part upload had ContentLength %d, want > 0", r.ContentLength)
	}

	var partNumber int
	fmt.Sscanf(strings.TrimPrefix(r.URL.Path, "/object/"), "%d", &partNumber)

	f.mu.Lock()
	if f.failPartsOnce[partNumber] {
		delete(f.failPartsOnce, partNumber)
		f.mu.Unlock()
		w.WriteHeader(f.partFailStatus)
		_, _ = io.WriteString(w, f.partFailBody)
		return
	}
	f.mu.Unlock()

	var buf bytes.Buffer
	if _, err := buf.ReadFrom(r.Body); err != nil {
		f.t.Errorf("reading part %d: %v", partNumber, err)
	}

	f.mu.Lock()
	f.parts[partNumber] = buf.Bytes()
	f.mu.Unlock()

	w.Header().Set("ETag", fmt.Sprintf("%q", fmt.Sprintf("etag-%d", partNumber)))
	w.WriteHeader(http.StatusOK)
}

func (f *fakeRegistry) serveComplete(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if len(body) != 0 {
		f.t.Errorf("Complete carried a body %q, want empty", body)
	}

	f.mu.Lock()
	f.completes++
	missing := f.missingOnce
	if len(missing) > 0 {
		f.missingOnce = nil
		for _, n := range missing {
			delete(f.parts, n)
		}
	}
	f.mu.Unlock()

	if len(missing) > 0 {
		asAny := make([]any, len(missing))
		for i, n := range missing {
			asAny[i] = float64(n)
		}
		writeAPIError(w, http.StatusConflict, map[string]any{
			"code": codeIncompleteUpload, "missingParts": asAny,
		})
		return
	}

	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(completeUploadResponse{UploadID: "up-1", Status: uploadStatusFinalizing})
}

func (f *fakeRegistry) serveStatus(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	if len(f.statusFailures) > 0 {
		status := f.statusFailures[0]
		f.statusFailures = f.statusFailures[1:]
		f.mu.Unlock()
		writeAPIError(w, status, map[string]any{})
		return
	}
	f.mu.Unlock()

	resp := uploadStatusResponse{UploadID: "up-1", Status: f.finalStatus}
	if f.finalError != "" {
		resp.Error = &f.finalError
	}
	_ = json.NewEncoder(w).Encode(resp)
}

// assembled returns the parts concatenated in part-number order.
func (f *fakeRegistry) assembled() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()

	nums := make([]int, 0, len(f.parts))
	for n := range f.parts {
		nums = append(nums, n)
	}
	sort.Ints(nums)

	var out []byte
	for _, n := range nums {
		out = append(out, f.parts[n]...)
	}
	return out
}

// writeTempFile writes size bytes of deterministic, non-repeating-per-part content.
func writeTempFile(t *testing.T, size int) string {
	t.Helper()
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i % 251)
	}
	path := filepath.Join(t.TempDir(), "big.bin")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("writing temp file: %v", err)
	}
	return path
}

// testSums hashes path the way the push command does before choosing an upload path.
func testSums(t *testing.T, path string) fileChecksums {
	t.Helper()
	sums, err := computeFileChecksums(path)
	if err != nil {
		t.Fatalf("computing checksums for %s: %v", path, err)
	}
	return sums
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return data
}

// --- Tests ---

func TestMultipartUploadRoundTrip(t *testing.T) {
	const size = 1000
	f := newFakeRegistry(t)
	f.partSize = 300 // 4 parts: 300, 300, 300, 100
	f.partCount = 4

	path := writeTempFile(t, size)
	u := newMultipartUploader(multipartTestCtx(f.srv.URL), newHTTPClient(), "reg", 3)

	if err := u.upload("mypkg", "1.0.0", "sub/dir/big.bin", path, size, testSums(t, path)); err != nil {
		t.Fatalf("upload: %v", err)
	}

	if got := f.assembled(); !bytes.Equal(got, readFile(t, path)) {
		t.Errorf("assembled object differs from source: got %d bytes, want %d", len(got), size)
	}
	if len(f.parts) != 4 {
		t.Errorf("uploaded %d parts, want 4", len(f.parts))
	}
	// The final part must be the remainder, not a full partSize.
	if got := len(f.parts[4]); got != 100 {
		t.Errorf("final part was %d bytes, want 100", got)
	}

	// The Start body must carry exactly the documented fields; the server rejects unknown ones.
	body := f.startBodies[0]
	wantKeys := map[string]bool{"path": true, "size": true, "sha256": true, "sha1": true, "md5": true, "sha512": true}
	for k := range body {
		if !wantKeys[k] {
			t.Errorf("Start body carried unexpected field %q", k)
		}
	}
	if got, want := body["path"], "mypkg/1.0.0/sub/dir/big.bin"; got != want {
		t.Errorf("Start path = %q, want %q", got, want)
	}
	if got, want := body["size"], float64(size); got != want {
		t.Errorf("Start size = %v, want %v", got, want)
	}
	if body["sha256"] == "" {
		t.Error("Start body had an empty sha256")
	}
}

func TestMultipartUploadDedupSkipsUpload(t *testing.T) {
	f := newFakeRegistry(t)
	f.dedup = true

	path := writeTempFile(t, 100)
	u := newMultipartUploader(multipartTestCtx(f.srv.URL), newHTTPClient(), "reg", 2)

	if err := u.upload("mypkg", "1.0.0", "big.bin", path, 100, testSums(t, path)); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if len(f.parts) != 0 {
		t.Errorf("dedup path uploaded %d parts, want 0", len(f.parts))
	}
	if f.completes != 0 {
		t.Errorf("dedup path called Complete %d times, want 0", f.completes)
	}
}

// noRetryHTTPClient returns a client that does not retry, unlike newHTTPClient. Tests that make
// Start fail on a retryable condition (a 5xx, or nothing listening at all) use it so they assert
// the fallback decision without also sitting through five backoff waits.
func noRetryHTTPClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Second}
}

// TestMultipartUploadStartFailures pins down which Start failures hand the push back to the
// single-PUT fallback and which ones must surface. Falling back on an auth or server error would
// mask the real cause behind a second attempt that hits the same wall.
func TestMultipartUploadStartFailures(t *testing.T) {
	tests := []struct {
		name         string
		status       int
		code         string
		wantFallback bool
	}{
		{"feature disabled", http.StatusNotImplemented, codeMultipartUnsupported, true},
		{"endpoint absent", http.StatusNotFound, "", true},
		{"unauthenticated", http.StatusUnauthorized, "", false},
		{"forbidden", http.StatusForbidden, "", false},
		{"server error", http.StatusInternalServerError, "", false},
		{"path conflict", http.StatusConflict, codePathConflict, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeRegistry(t)
			f.startStatus = tc.status
			f.startCode = tc.code

			path := writeTempFile(t, 100)
			u := newMultipartUploader(multipartTestCtx(f.srv.URL), noRetryHTTPClient(), "reg", 2)

			err := u.upload("mypkg", "1.0.0", "big.bin", path, 100, testSums(t, path))
			if err == nil {
				t.Fatal("upload succeeded, want an error")
			}
			if got := errors.Is(err, errMultipartUnsupported); got != tc.wantFallback {
				t.Fatalf("errors.Is(err, errMultipartUnsupported) = %t, want %t (err = %v)",
					got, tc.wantFallback, err)
			}
			if len(f.parts) != 0 {
				t.Errorf("uploaded %d parts before giving up, want 0", len(f.parts))
			}
		})
	}
}

// TestMultipartUploadStartUnreachableFallsBack covers a Start that never gets a reply: no response
// means multipart availability is unknown, and a single PUT is a strictly simpler request that
// deserves the attempt rather than failing the push outright.
func TestMultipartUploadStartUnreachableFallsBack(t *testing.T) {
	// A server that is closed before the call: its address is real but nothing is listening, so
	// Start fails in transport and produces no apiError to inspect.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := dead.URL
	dead.Close()

	path := writeTempFile(t, 100)
	u := newMultipartUploader(multipartTestCtx(url), noRetryHTTPClient(), "reg", 2)

	err := u.upload("mypkg", "1.0.0", "big.bin", path, 100, testSums(t, path))
	if !errors.Is(err, errMultipartUnsupported) {
		t.Fatalf("upload error = %v, want errMultipartUnsupported", err)
	}
}

// TestStartFailureMeansUnsupportedIgnoresCancellation checks that a cancelled or expired command is
// not reported as a registry lacking multipart: the fallback would just repeat the failure.
func TestStartFailureMeansUnsupportedIgnoresCancellation(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()

	for name, ctx := range map[string]context.Context{"cancelled": cancelled, "expired": expired} {
		t.Run(name, func(t *testing.T) {
			err := fmt.Errorf("starting multipart upload: %w", ctx.Err())
			if startFailureMeansUnsupported(ctx, err) {
				t.Error("startFailureMeansUnsupported = true, want false for an ended command context")
			}
		})
	}
}

// TestStartFailureMeansUnsupportedFallsBackOnClientTimeout guards a regression found on QA: an
// unreachable registry exhausts the HTTP client's retries and then trips http.Client.Timeout, which
// reports context.DeadlineExceeded even though the command's own context is still live. Deciding
// from the error rather than the context made this refuse to fall back - the exact opposite of what
// an unreachable Start should do.
func TestStartFailureMeansUnsupportedFallsBackOnClientTimeout(t *testing.T) {
	err := fmt.Errorf(`starting multipart upload: Post "http://127.0.0.1:9/pkg/a/r/uploads": %w`+
		" (Client.Timeout exceeded while awaiting headers)", context.DeadlineExceeded)
	if !startFailureMeansUnsupported(context.Background(), err) {
		t.Error("startFailureMeansUnsupported = false, want true: the command context is still live, " +
			"so a client-side timeout means multipart availability is unknown")
	}
}

func TestMultipartUploadFetchesPartsBeyondStartBatch(t *testing.T) {
	const size = 500
	f := newFakeRegistry(t)
	f.partSize = 100
	f.partCount = 5
	f.presignInStart = 2 // parts 3..5 must be fetched separately

	path := writeTempFile(t, size)
	u := newMultipartUploader(multipartTestCtx(f.srv.URL), newHTTPClient(), "reg", 1)

	if err := u.upload("mypkg", "1.0.0", "big.bin", path, size, testSums(t, path)); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if got := f.assembled(); !bytes.Equal(got, readFile(t, path)) {
		t.Error("assembled object differs from source")
	}
	if len(f.partFetches) == 0 {
		t.Fatal("expected at least one parts fetch for the un-presigned parts")
	}
	// The fetch window must be clamped to the real part count, not extended past it.
	for _, fetch := range f.partFetches {
		if fetch[1] > f.partCount {
			t.Errorf("parts fetch range %v exceeds partCount %d", fetch, f.partCount)
		}
	}
}

func TestMultipartUploadRefreshesNearlyExpiredURLs(t *testing.T) {
	const size = 200
	f := newFakeRegistry(t)
	f.partSize = 100
	f.partCount = 2
	f.expiredURLs = true // Start's URLs are inside presignRefreshWindow

	path := writeTempFile(t, size)
	u := newMultipartUploader(multipartTestCtx(f.srv.URL), newHTTPClient(), "reg", 1)

	if err := u.upload("mypkg", "1.0.0", "big.bin", path, size, testSums(t, path)); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if len(f.partFetches) == 0 {
		t.Error("expected the near-expiry URLs to be refreshed before use")
	}
	if got := f.assembled(); !bytes.Equal(got, readFile(t, path)) {
		t.Error("assembled object differs from source")
	}
}

func TestMultipartUploadRetriesMissingParts(t *testing.T) {
	const size = 300
	f := newFakeRegistry(t)
	f.partSize = 100
	f.partCount = 3
	f.missingOnce = []int{2}

	path := writeTempFile(t, size)
	u := newMultipartUploader(multipartTestCtx(f.srv.URL), newHTTPClient(), "reg", 2)

	if err := u.upload("mypkg", "1.0.0", "big.bin", path, size, testSums(t, path)); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if f.completes != 2 {
		t.Errorf("Complete called %d times, want 2 (one rejection then success)", f.completes)
	}
	if got := f.assembled(); !bytes.Equal(got, readFile(t, path)) {
		t.Error("assembled object differs from source after re-uploading the missing part")
	}
}

func TestMultipartUploadRetriesTransientPartFailure(t *testing.T) {
	const size = 200
	f := newFakeRegistry(t)
	f.partSize = 100
	f.partCount = 2
	f.failPartsOnce = map[int]bool{2: true}
	f.partFailStatus = http.StatusServiceUnavailable

	path := writeTempFile(t, size)
	u := newMultipartUploader(multipartTestCtx(f.srv.URL), newHTTPClient(), "reg", 2)

	if err := u.upload("mypkg", "1.0.0", "big.bin", path, size, testSums(t, path)); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if got := f.assembled(); !bytes.Equal(got, readFile(t, path)) {
		t.Error("assembled object differs from source after retrying a part")
	}
}

func TestMultipartUploadAbortsSessionOnFatalPartFailure(t *testing.T) {
	const size = 200
	f := newFakeRegistry(t)
	f.partSize = 100
	f.partCount = 2
	// 400 is not retryable, so the part fails on its first attempt and the upload gives up fast.
	f.failPartsOnce = map[int]bool{1: true, 2: true}
	f.partFailStatus = http.StatusBadRequest

	path := writeTempFile(t, size)
	u := newMultipartUploader(multipartTestCtx(f.srv.URL), newHTTPClient(), "reg", 2)

	if err := u.upload("mypkg", "1.0.0", "big.bin", path, size, testSums(t, path)); err == nil {
		t.Fatal("upload succeeded, want an error")
	}
	if !f.aborted {
		t.Error("session was not aborted after a fatal part failure")
	}
	if f.completes != 0 {
		t.Errorf("Complete called %d times after a part failure, want 0", f.completes)
	}
}

func TestMultipartUploadSurfacesFinalizeFailure(t *testing.T) {
	const size = 100
	f := newFakeRegistry(t)
	f.partSize = 100
	f.partCount = 1
	f.finalStatus = uploadStatusFailed
	f.finalError = "sha256 mismatch"

	path := writeTempFile(t, size)
	u := newMultipartUploader(multipartTestCtx(f.srv.URL), newHTTPClient(), "reg", 2)

	err := u.upload("mypkg", "1.0.0", "big.bin", path, size, testSums(t, path))
	if err == nil {
		t.Fatal("upload succeeded, want a finalize failure")
	}
	if !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Errorf("error = %v, want it to mention the server's reason", err)
	}
	if f.aborted {
		t.Error("aborted a session whose completion was already accepted")
	}
}

func TestMultipartUploadInterruptedWhileFinalizing(t *testing.T) {
	const size = 100
	f := newFakeRegistry(t)
	f.partSize = 100
	f.partCount = 1
	f.finalStatus = uploadStatusFinalizing

	path := writeTempFile(t, size)
	cctx := multipartTestCtx(f.srv.URL)
	ctx, cancel := context.WithCancelCause(context.Background())
	cctx.Context = ctx
	u := newMultipartUploader(cctx, newHTTPClient(), "reg", 2)
	time.AfterFunc(300*time.Millisecond, func() { cancel(errors.New("interrupted")) })

	err := u.upload("mypkg", "1.0.0", "big.bin", path, size, testSums(t, path))
	if !errors.Is(err, errStillFinalizing) {
		t.Fatalf("error = %v, want errStillFinalizing", err)
	}
	if !strings.Contains(err.Error(), "interrupted") || !strings.Contains(err.Error(), "up-1") {
		t.Errorf("error = %v, want it to name the cause and the upload id", err)
	}
	if f.aborted {
		t.Error("aborted a session the registry is still finalizing")
	}
}

func TestPollUntilTerminalTimesOut(t *testing.T) {
	f := newFakeRegistry(t)
	f.finalStatus = uploadStatusFinalizing
	u := newMultipartUploader(multipartTestCtx(f.srv.URL), newHTTPClient(), "reg", 1)

	err := u.pollUntilTerminal("big.bin", "up-1", 200*time.Millisecond)
	if err == nil {
		t.Fatal("expected a timeout error while the session stays finalizing")
	}
	if !strings.Contains(err.Error(), "did not finish finalizing within 200ms") {
		t.Errorf("error = %v, want it to name the deadline", err)
	}
}

func TestPollUntilTerminalSurvivesTransientErrors(t *testing.T) {
	f := newFakeRegistry(t)
	f.statusFailures = []int{http.StatusServiceUnavailable, http.StatusTooManyRequests}
	// A plain client so each blip reaches the poll loop instead of being absorbed by HTTP retries.
	u := newMultipartUploader(multipartTestCtx(f.srv.URL), &http.Client{}, "reg", 1)

	if err := u.pollUntilTerminal("big.bin", "up-1", time.Minute); err != nil {
		t.Fatalf("pollUntilTerminal: %v, want success after the blips clear", err)
	}
}

func TestPollUntilTerminalFailsOnNonTransientError(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusNotFound, http.StatusNotImplemented} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f := newFakeRegistry(t)
			f.statusFailures = []int{status}
			u := newMultipartUploader(multipartTestCtx(f.srv.URL), &http.Client{}, "reg", 1)

			err := u.pollUntilTerminal("big.bin", "up-1", time.Minute)
			if apiErrorStatus(err) != status {
				t.Errorf("error = %v, want HTTP %d surfaced immediately", err, status)
			}
		})
	}
}

func TestTransientStatusError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"transport failure", &url.Error{Op: "Get", URL: "http://x", Err: errors.New("connection refused")}, true},
		{"503", &apiError{StatusCode: http.StatusServiceUnavailable}, true},
		{"429", &apiError{StatusCode: http.StatusTooManyRequests}, true},
		{"501", &apiError{StatusCode: http.StatusNotImplemented}, false},
		{"401", &apiError{StatusCode: http.StatusUnauthorized}, false},
		{"404", &apiError{StatusCode: http.StatusNotFound}, false},
		{"malformed body", errors.New("decoding upload status response: bad json"), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := transientStatusError(fmt.Errorf("checking upload status: %w", tc.err)); got != tc.want {
				t.Errorf("transientStatusError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestFinalizeTimeout(t *testing.T) {
	tests := []struct {
		name string
		size int64
		want time.Duration
	}{
		{"empty file gets the floor", 0, minFinalizeTimeout},
		{"small file gets the floor", 64 << 20, minFinalizeTimeout},
		{"at the floor boundary", 30 * gibibyte, 30 * time.Minute},
		{"partial GiB rounds up", 30*gibibyte + 1, 31 * time.Minute},
		{"100 GiB", 100 * gibibyte, 100 * time.Minute},
		{"1 TiB", 1024 * gibibyte, 1024 * time.Minute},
		{"5 TiB", 5 * 1024 * gibibyte, 5 * 1024 * time.Minute},
		{"overflow saturates", math.MaxInt64, time.Duration(math.MaxInt64)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := finalizeTimeout(tc.size); got != tc.want {
				t.Errorf("finalizeTimeout(%d) = %s, want %s", tc.size, got, tc.want)
			}
		})
	}
}

func TestValidateSession(t *testing.T) {
	u := &multipartUploader{}
	tests := []struct {
		name    string
		session startUploadResponse
		size    int64
		wantErr bool
	}{
		{"exact multiple", startUploadResponse{UploadID: "x", PartSize: 100, PartCount: 2}, 200, false},
		{"partial final part", startUploadResponse{UploadID: "x", PartSize: 100, PartCount: 3}, 250, false},
		{"missing upload id", startUploadResponse{PartSize: 100, PartCount: 2}, 200, true},
		{"zero part size", startUploadResponse{UploadID: "x", PartSize: 0, PartCount: 2}, 200, true},
		{"zero part count", startUploadResponse{UploadID: "x", PartSize: 100, PartCount: 0}, 200, true},
		{"too few parts", startUploadResponse{UploadID: "x", PartSize: 100, PartCount: 1}, 250, true},
		{"one part too many", startUploadResponse{UploadID: "x", PartSize: 100, PartCount: 4}, 250, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := u.validateSession(&tc.session, tc.size)
			if (err != nil) != tc.wantErr {
				t.Errorf("validateSession(%d bytes) error = %v, wantErr %v", tc.size, err, tc.wantErr)
			}
		})
	}
}

func TestPartURLExpired(t *testing.T) {
	tests := []struct {
		name      string
		expiresAt string
		want      bool
	}{
		{"absent expiry is treated as expired", "", true},
		{"unparseable expiry is treated as expired", "not-a-time", true},
		{"inside refresh window", time.Now().Add(10 * time.Second).Format(presignExpiryLayout), true},
		{"already past", time.Now().Add(-time.Minute).Format(presignExpiryLayout), true},
		{"plenty of validity left", time.Now().Add(time.Hour).Format(presignExpiryLayout), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := (partURL{ExpiresAt: tc.expiresAt}).expired(); got != tc.want {
				t.Errorf("expired() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMissingParts(t *testing.T) {
	err := &apiError{
		StatusCode: http.StatusConflict,
		Code:       codeIncompleteUpload,
		Values:     map[string]any{"code": codeIncompleteUpload, "missingParts": []any{float64(2), float64(5)}},
	}
	got := missingParts(err)
	if len(got) != 2 || got[0] != 2 || got[1] != 5 {
		t.Errorf("missingParts = %v, want [2 5]", got)
	}

	if got := missingParts(fmt.Errorf("plain error")); got != nil {
		t.Errorf("missingParts on a non-apiError = %v, want nil", got)
	}
	// SIZE_MISMATCH shares the 409 status but carries no part list.
	sizeErr := &apiError{StatusCode: http.StatusConflict, Code: codeSizeMismatch, Values: map[string]any{}}
	if got := missingParts(sizeErr); got != nil {
		t.Errorf("missingParts without the key = %v, want nil", got)
	}
}

func TestDoJSONRequestParsesErrorCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeAPIError(w, http.StatusConflict, map[string]any{"code": codePathConflict})
	}))
	defer srv.Close()

	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("building request: %v", err)
	}

	status, _, err := doJSONRequest(&http.Client{}, req)
	if status != http.StatusConflict {
		t.Errorf("status = %d, want 409", status)
	}
	if got := apiErrorCode(err); got != codePathConflict {
		t.Errorf("apiErrorCode = %q, want %q", got, codePathConflict)
	}
	if got := apiErrorStatus(err); got != http.StatusConflict {
		t.Errorf("apiErrorStatus = %d, want 409", got)
	}
	if got := apiErrorCode(fmt.Errorf("plain")); got != "" {
		t.Errorf("apiErrorCode on a plain error = %q, want empty", got)
	}
}

func TestDoJSONRequestReportsSuccessStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL, nil)
	status, body, err := doJSONRequest(&http.Client{}, req)
	if err != nil {
		t.Fatalf("doJSONRequest: %v", err)
	}
	// 202 must be distinguishable from 200: the two mean different things at Complete.
	if status != http.StatusAccepted {
		t.Errorf("status = %d, want 202", status)
	}
	if len(body) != 0 {
		t.Errorf("body = %q, want empty", body)
	}
}

// TestPartHTTPClientHasNoOverallTimeout guards against a whole-request timeout on part uploads,
// which aborted parts on slow links that were still transferring. A stalled response must still be
// bounded, and the default transport's proxy and handshake settings must be kept.
func TestPartHTTPClientHasNoOverallTimeout(t *testing.T) {
	c := newMultipartUploader(multipartTestCtx("http://unused"), newHTTPClient(), "reg", 1).part
	if c.Timeout != 0 {
		t.Fatalf("part client Timeout = %s, want 0 (no overall timeout)", c.Timeout)
	}
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("part client Transport = %T, want *http.Transport", c.Transport)
	}
	if tr.ResponseHeaderTimeout != partResponseHeaderTimeout {
		t.Errorf("ResponseHeaderTimeout = %s, want %s", tr.ResponseHeaderTimeout, partResponseHeaderTimeout)
	}
	def := http.DefaultTransport.(*http.Transport)
	if tr.Proxy == nil || tr.TLSHandshakeTimeout != def.TLSHandshakeTimeout {
		t.Errorf("part transport lost default settings: proxy set=%v, TLSHandshakeTimeout=%s",
			tr.Proxy != nil, tr.TLSHandshakeTimeout)
	}
}

// zeroReader is an endless source of zero bytes.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// newStalledListener accepts connections and never reads from them, so once the socket buffers
// fill, the client's writes block exactly as they do on a network path that has gone dead.
func newStalledListener(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	return "http://" + ln.Addr().String() + "/part"
}

// trickleReader hands out one byte every interval, like a slow link that keeps moving.
type trickleReader struct {
	remaining int
	interval  time.Duration
}

func (r *trickleReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	time.Sleep(r.interval)
	p[0] = 'x'
	r.remaining--
	return 1, nil
}

// stallTransport makes its first stalls requests behave like a connection that stops sending the
// body: it takes a few bytes, then waits for the request to be cancelled. Later requests go to next.
type stallTransport struct {
	next http.RoundTripper

	mu      sync.Mutex
	stalls  int
	stalled int
}

func (s *stallTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	stall := s.stalls > 0
	if stall {
		s.stalls--
		s.stalled++
	}
	s.mu.Unlock()
	if !stall {
		return s.next.RoundTrip(req)
	}
	defer req.Body.Close()
	_, _ = req.Body.Read(make([]byte, 8))
	<-req.Context().Done()
	return nil, req.Context().Err()
}

func newPartTestRequest(t *testing.T, url string, body *progressReader, length int64) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPut, url, body)
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	req.ContentLength = length
	return req
}

func TestSendPartCancelsStalledAttempt(t *testing.T) {
	url := newStalledListener(t)
	u := newMultipartUploader(multipartTestCtx(url), newHTTPClient(), "reg", 1)
	if u.partIdleTimeout != partIdleTimeout {
		t.Fatalf("partIdleTimeout = %s, want %s", u.partIdleTimeout, partIdleTimeout)
	}
	u.partIdleTimeout = 200 * time.Millisecond

	// Far larger than any loopback socket buffer, so the writes are guaranteed to block.
	const length = 256 << 20
	body := &progressReader{r: io.LimitReader(zeroReader{}, length)}
	start := time.Now()
	_, _, err := u.sendPart(newPartTestRequest(t, url, body, length), body)

	if !errors.Is(err, errPartStalled) || !strings.Contains(err.Error(), "no data sent") {
		t.Fatalf("sendPart error = %v, want errPartStalled for no data sent", err)
	}
	// joinPartErrors drops cancellations, so a stall must not read as one or it would be hidden.
	if errors.Is(err, context.Canceled) {
		t.Errorf("stall error %v matches context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("stalled attempt took %s to fail, want about the idle timeout", elapsed)
	}
}

func TestSendPartKeepsSlowProgressingUpload(t *testing.T) {
	var received int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received, _ = io.Copy(io.Discard, r.Body)
	}))
	defer srv.Close()

	u := newMultipartUploader(multipartTestCtx(srv.URL), newHTTPClient(), "reg", 1)
	u.partIdleTimeout = 200 * time.Millisecond

	// Ten bytes at 60ms each take about three idle timeouts in total, but never one without progress.
	body := &progressReader{r: &trickleReader{remaining: 10, interval: 60 * time.Millisecond}}
	status, code, err := u.sendPart(newPartTestRequest(t, srv.URL, body, 10), body)
	if err != nil {
		t.Fatalf("sendPart: %v", err)
	}
	if status != http.StatusOK || code != "" || received != 10 {
		t.Errorf("status=%d code=%q received=%d, want 200, no code, 10 bytes", status, code, received)
	}
}

// TestSendPartWaitsForResponseAfterBody covers a slow link whose last bytes are still draining from
// the OS send buffer after the transport has read the whole body: the idle limit must not apply.
func TestSendPartWaitsForResponseAfterBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(500 * time.Millisecond)
	}))
	defer srv.Close()

	u := newMultipartUploader(multipartTestCtx(srv.URL), newHTTPClient(), "reg", 1)
	if u.partResponseTimeout != partResponseHeaderTimeout {
		t.Fatalf("partResponseTimeout = %s, want %s", u.partResponseTimeout, partResponseHeaderTimeout)
	}
	u.partIdleTimeout = 100 * time.Millisecond

	body := &progressReader{r: strings.NewReader("abc")}
	status, _, err := u.sendPart(newPartTestRequest(t, srv.URL, body, 3), body)
	if err != nil || status != http.StatusOK {
		t.Fatalf("sendPart = %d, %v; want 200 once the response arrives", status, err)
	}
}

func TestSendPartBoundsResponseWait(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer srv.Close()

	u := newMultipartUploader(multipartTestCtx(srv.URL), newHTTPClient(), "reg", 1)
	u.partIdleTimeout = time.Minute
	u.partResponseTimeout = 200 * time.Millisecond

	body := &progressReader{r: strings.NewReader("abc")}
	start := time.Now()
	_, _, err := u.sendPart(newPartTestRequest(t, srv.URL, body, 3), body)
	if !errors.Is(err, errPartStalled) || !strings.Contains(err.Error(), "no response") {
		t.Fatalf("sendPart error = %v, want errPartStalled for no response", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("response wait took %s to fail, want about the response timeout", elapsed)
	}
}

func TestSendPartReturnsPlainErrorWhenNotStalled(t *testing.T) {
	u := newMultipartUploader(multipartTestCtx("http://unused"), newHTTPClient(), "reg", 1)
	body := &progressReader{r: strings.NewReader("abc")}
	// Nothing listens on port 1, so the attempt fails on dial, well before the idle timeout.
	_, _, err := u.sendPart(newPartTestRequest(t, "http://127.0.0.1:1/part", body, 3), body)
	if err == nil || errors.Is(err, errPartStalled) {
		t.Fatalf("sendPart error = %v, want a dial error that is not errPartStalled", err)
	}
}

func TestMultipartUploadRetriesStalledPart(t *testing.T) {
	const size = 200
	f := newFakeRegistry(t)
	f.partSize = 100
	f.partCount = 2

	path := writeTempFile(t, size)
	u := newMultipartUploader(multipartTestCtx(f.srv.URL), newHTTPClient(), "reg", 2)
	u.partIdleTimeout = 100 * time.Millisecond
	stalls := &stallTransport{next: u.part.Transport, stalls: 1}
	u.part = &http.Client{Transport: stalls}

	if err := u.upload("mypkg", "1.0.0", "big.bin", path, size, testSums(t, path)); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if stalls.stalled != 1 {
		t.Errorf("stalled attempts = %d, want 1", stalls.stalled)
	}
	if got := f.assembled(); !bytes.Equal(got, readFile(t, path)) {
		t.Error("assembled object differs from source after retrying a stalled part")
	}
}

func TestMultipartUploadFailsWhenPartKeepsStalling(t *testing.T) {
	const size = 100
	f := newFakeRegistry(t)
	f.partSize = 100
	f.partCount = 1

	path := writeTempFile(t, size)
	u := newMultipartUploader(multipartTestCtx(f.srv.URL), newHTTPClient(), "reg", 1)
	u.partIdleTimeout = 50 * time.Millisecond
	stalls := &stallTransport{next: u.part.Transport, stalls: partUploadMaxAttempts}
	u.part = &http.Client{Transport: stalls}

	err := u.upload("mypkg", "1.0.0", "big.bin", path, size, testSums(t, path))
	if !errors.Is(err, errPartStalled) {
		t.Fatalf("upload error = %v, want errPartStalled", err)
	}
	if stalls.stalled != partUploadMaxAttempts {
		t.Errorf("stalled attempts = %d, want %d", stalls.stalled, partUploadMaxAttempts)
	}
	if !f.aborted {
		t.Error("session was not aborted after the part kept stalling")
	}
}

const s3RequestTimeoutBody = `<?xml version="1.0" encoding="UTF-8"?>
<Error><Code>RequestTimeout</Code><Message>Your socket connection to the server was not read from or ` +
	`written to within the timeout period.</Message><RequestId>abc</RequestId></Error>`

func TestMultipartUploadRetriesObjectStoreRequestTimeout(t *testing.T) {
	const size = 200
	f := newFakeRegistry(t)
	f.partSize = 100
	f.partCount = 2
	f.failPartsOnce = map[int]bool{2: true}
	f.partFailStatus = http.StatusBadRequest
	f.partFailBody = s3RequestTimeoutBody

	path := writeTempFile(t, size)
	u := newMultipartUploader(multipartTestCtx(f.srv.URL), newHTTPClient(), "reg", 2)

	if err := u.upload("mypkg", "1.0.0", "big.bin", path, size, testSums(t, path)); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if got := f.assembled(); !bytes.Equal(got, readFile(t, path)) {
		t.Error("assembled object differs from source after retrying a RequestTimeout part")
	}
}

func TestMultipartUploadFailsOnOtherObjectStoreBadRequest(t *testing.T) {
	const size = 100
	f := newFakeRegistry(t)
	f.partSize = 100
	f.partCount = 1
	// Fails only once, so the upload erroring proves the 400 was not retried.
	f.failPartsOnce = map[int]bool{1: true}
	f.partFailStatus = http.StatusBadRequest
	f.partFailBody = `<Error><Code>InvalidArgument</Code></Error>`

	path := writeTempFile(t, size)
	u := newMultipartUploader(multipartTestCtx(f.srv.URL), newHTTPClient(), "reg", 1)

	err := u.upload("mypkg", "1.0.0", "big.bin", path, size, testSums(t, path))
	if err == nil {
		t.Fatal("upload succeeded, want the 400 to fail it")
	}
	if !strings.Contains(err.Error(), "HTTP 400 (InvalidArgument)") {
		t.Errorf("upload error = %v, want it to name the object store code", err)
	}
	if !f.aborted {
		t.Error("session was not aborted after a fatal 400")
	}
}

func TestObjectStoreErrorCode(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "s3 request timeout", body: s3RequestTimeoutBody, want: objectStoreCodeRequestTimeout},
		{name: "other code", body: `<Error><Code>InvalidArgument</Code></Error>`, want: "InvalidArgument"},
		{name: "no code element", body: `<Error><Message>boom</Message></Error>`, want: ""},
		{name: "empty body", body: "", want: ""},
		{name: "json body", body: `{"code":"RequestTimeout"}`, want: ""},
		{name: "malformed xml", body: `<Error><Code>RequestTimeout`, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := objectStoreErrorCode(strings.NewReader(tt.body)); got != tt.want {
				t.Errorf("objectStoreErrorCode = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRetryablePartStatus(t *testing.T) {
	tests := []struct {
		status int
		code   string
		want   bool
	}{
		{status: http.StatusRequestTimeout, want: true},
		{status: http.StatusTooManyRequests, want: true},
		{status: http.StatusForbidden, want: true},
		{status: http.StatusInternalServerError, want: true},
		{status: http.StatusServiceUnavailable, want: true},
		{status: http.StatusBadRequest, code: objectStoreCodeRequestTimeout, want: true},
		{status: http.StatusBadRequest, code: "InvalidArgument", want: false},
		{status: http.StatusBadRequest, want: false},
		{status: http.StatusNotFound, code: objectStoreCodeRequestTimeout, want: false},
		{status: http.StatusConflict, want: false},
	}
	for _, tt := range tests {
		if got := retryablePartStatus(tt.status, tt.code); got != tt.want {
			t.Errorf("retryablePartStatus(%d, %q) = %v, want %v", tt.status, tt.code, got, tt.want)
		}
	}
}
