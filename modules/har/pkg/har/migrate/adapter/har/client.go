package har

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"mime/multipart"
	http2 "net/http"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/harness/cli/modules/har/pkg/har/genapi/ar"
	"github.com/harness/cli/modules/har/pkg/har/genapi/ar_pkg"
	"github.com/harness/cli/modules/har/pkg/har/genapi/ar_v3"
	"github.com/harness/cli/modules/har/pkg/har/migrate/types"
	"github.com/harness/cli/modules/har/pkg/har/migrate/util"
	"github.com/harness/cli/v3/pkg/auth"

	"github.com/google/uuid"
	retryablehttp "github.com/hashicorp/go-retryablehttp"
	"github.com/rs/zerolog/log"
)

type xAPIKeyTransport struct {
	base      http2.RoundTripper
	token     string
	accountID string
}

func (t *xAPIKeyTransport) RoundTrip(req *http2.Request) (*http2.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("x-api-key", t.token)
	auth.SetAccountHeader(req, t.accountID)
	req.Header.Set("User-Agent", util.UserAgentString())
	return t.base.RoundTrip(req)
}

const (
	// v1RequestTimeout bounds one attempt of a v1 call. A lookup that searches the whole account can
	// take more than 20s on a large one.
	v1RequestTimeout = 60 * time.Second
	// A files listing page of a large registry can outlast a v1 call.
	v3RequestTimeout = 60 * time.Second
)

// Bounds of the wait between attempts. Variables so tests can shorten them.
var (
	retryWaitMin = 500 * time.Millisecond
	retryWaitMax = 10 * time.Second
)

// retryBackoff waits retryWaitMin, doubling per attempt up to retryWaitMax, with jitter so parallel
// callers do not retry in step. A Retry-After the server sent (429, 503) is followed as given.
func retryBackoff(minWait, maxWait time.Duration, attempt int, resp *http2.Response) time.Duration {
	d := retryablehttp.DefaultBackoff(minWait, maxWait, attempt, resp)
	if resp != nil && resp.Header.Get("Retry-After") != "" {
		return d
	}
	return min(d+rand.N(d/2+1), maxWait)
}

// retryingHTTPClient retries transient failures with exponential backoff. The timeout applies to
// each attempt: set on the outer client it would cover every retry together, so one slow response
// used up the whole budget and was never retried. Only read calls (the registry, artifact, version
// and file listings) use it.
func retryingHTTPClient(timeout time.Duration) *http2.Client {
	rc := retryablehttp.NewClient()
	rc.RetryMax = 5
	rc.RetryWaitMin = retryWaitMin
	rc.RetryWaitMax = retryWaitMax
	rc.Backoff = retryBackoff
	rc.Logger = nil
	rc.HTTPClient.Timeout = timeout
	return rc.StandardClient() // returns *http.Client using a retrying RoundTripper
}

// newClient constructs a har client
func newClient(reg *types.RegistryConfig) *client {
	username := reg.Credentials.Username
	token := reg.Credentials.Password

	withXApiKey := func(c *ar.Client) error {
		c.RequestEditors = append(c.RequestEditors, func(ctx context.Context, req *http2.Request) error {
			req.Header.Set("x-api-key", token)
			auth.SetAccountHeader(req, reg.AccountID)
			req.Header.Set("User-Agent", util.UserAgentString())
			return nil
		})
		return nil
	}
	withXApiKeyPkg := func(c *ar_pkg.Client) error {
		c.RequestEditors = append(c.RequestEditors, func(ctx context.Context, req *http2.Request) error {
			req.Header.Set("x-api-key", token)
			auth.SetAccountHeader(req, reg.AccountID)
			req.Header.Set("User-Agent", util.UserAgentString())
			return nil
		})
		return nil
	}

	arClient, _ := ar.NewClientWithResponses(reg.APIBaseURL+"/gateway/har/api/v1",
		ar.WithHTTPClient(retryingHTTPClient(v1RequestTimeout)),
		withXApiKey)

	pkgClient, _ := ar_pkg.NewClientWithResponses(reg.Endpoint, withXApiKeyPkg)

	v3Client, _ := ar_v3.NewClientWithResponses(reg.APIBaseURL+"/gateway/har/api/v3",
		ar_v3.WithHTTPClient(retryingHTTPClient(v3RequestTimeout)),
		ar_v3.WithRequestEditorFn(func(_ context.Context, req *http2.Request) error {
			req.Header.Set("x-api-key", token)
			auth.SetAccountHeader(req, reg.AccountID)
			req.Header.Set("User-Agent", util.UserAgentString())
			return nil
		}))

	return &client{
		client: &http2.Client{
			Transport: &xAPIKeyTransport{
				base:      &retryTransport{base: &http2.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}},
				token:     token,
				accountID: reg.AccountID,
			},
		},
		pkgClient: pkgClient,
		url:       reg.Endpoint,
		insecure:  true,
		username:  username,
		password:  token,
		apiClient: arClient,
		v3Client:  v3Client,
		accountID: reg.AccountID,
	}
}

type client struct {
	apiClient *ar.ClientWithResponses
	v3Client  *ar_v3.ClientWithResponses
	client    *http2.Client
	url       string
	insecure  bool
	username  string
	password  string
	pkgClient *ar_pkg.ClientWithResponses
	accountID string

	indexesMu sync.Mutex
	indexes   map[string]*packageIndex
}

// uploadGenericFile, headRawFile, and uploadRawFile build the request URL manually
// and issue it directly (instead of going through the generated pkgClient) because
// the generated client percent-encodes "/" in path params (%2F), which the server
// answers with a 307 redirect for nested file paths.
func (c *client) uploadGenericFile(registry, artifactName, version string, f *types.File, file io.ReadCloser) error {
	// For generic, include package/version as path segments: {package}/{version}/{filepath}
	fileUri := strings.TrimPrefix(f.Uri, "/")
	fullPath := fmt.Sprintf("%s/%s/%s", artifactName, version, fileUri)
	defer file.Close()

	base := strings.TrimRight(c.url, "/")
	url := fmt.Sprintf("%s/pkg/%s/%s/files/%s", base, c.accountID, registry, fullPath)
	req, err := http2.NewRequest(http2.MethodPut, url, file)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload file '%s/%s': %w", artifactName, version, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload file '%s/%s', status code: %d, response: %s",
			artifactName, version, resp.StatusCode, string(body))
	}

	return nil
}

func (c *client) headRawFile(registryRef string, fileUri string) (bool, error) {
	fileUri = strings.TrimPrefix(fileUri, "/")
	parts := strings.Split(registryRef, "/")
	registry := parts[len(parts)-1]

	base := strings.TrimRight(c.url, "/")
	url := fmt.Sprintf("%s/pkg/%s/%s/files/%s", base, c.accountID, registry, fileUri)
	req, err := http2.NewRequest(http2.MethodHead, url, nil)
	if err != nil {
		return false, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return false, fmt.Errorf("failed to HEAD raw file '%s': %w", fileUri, err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http2.StatusOK:
		return true, nil
	case http2.StatusNotFound:
		return false, nil
	default:
		return false, types.NewStatusError(resp.StatusCode, "unexpected status code %d for HEAD on raw file '%s'",
			resp.StatusCode, fileUri)
	}
}

// cranFileExists GETs the CRAN download path; HEAD is not allowed there and the
// generic /files/ HEAD returns 400 for CRAN registries. HAR serves superseded source
// tarballs only under src/contrib/Archive/<pkg>/, so that location is checked too.
func (c *client) cranFileExists(ctx context.Context, registryRef, fileUri string) (bool, error) {
	base := fmt.Sprintf("%s/pkg/%s/%s/cran/", strings.TrimRight(c.url, "/"), c.accountID, path.Base(registryRef))
	fileUri = strings.TrimPrefix(fileUri, "/")
	exists, err := c.downloadExists(ctx, base, fileUri)
	if err != nil || exists {
		return exists, err
	}
	dir, file := path.Split(fileUri)
	pkg, _, ok := strings.Cut(file, "_")
	if dir != "src/contrib/" || !ok {
		return false, nil
	}
	return c.downloadExists(ctx, base, "src/contrib/Archive/"+pkg+"/"+file)
}

// terraformFileExists uses the Terraform registry protocol download endpoints, since
// HAR's version APIs cannot address "ns/name/provider" package names.
func (c *client) terraformFileExists(ctx context.Context, registryRef, pkg, version string, f *types.File) (bool, error) {
	base := fmt.Sprintf("%s/pkg/%s/%s/terraform/v1/", strings.TrimRight(c.url, "/"), c.accountID,
		path.Base(registryRef))
	parts := strings.Split(pkg, "/")
	var rel string
	switch len(parts) {
	case 3:
		rel = fmt.Sprintf("modules/%s/%s/%s/%s/download", parts[0], parts[1], parts[2], version)
	case 2:
		rel = fmt.Sprintf("providers/%s/%s/%s/%s", parts[0], parts[1], version, path.Base(f.Uri))
	default:
		return false, fmt.Errorf("unexpected terraform package name %q", pkg)
	}
	return c.downloadExists(ctx, base, rel)
}

func (c *client) downloadExists(ctx context.Context, base, rel string) (bool, error) {
	return c.existsAt(ctx, http2.MethodGet, base, rel, nil)
}

// existsAt reports whether base+rel resolves. Redirects (to blob storage) are not
// followed: a 3xx already means the file exists. Errors name only rel, so host and
// account do not end up in logs and result files.
func (c *client) existsAt(ctx context.Context, method, base, rel string, header http2.Header) (bool, error) {
	resp, err := c.doWithoutRedirect(ctx, method, base, rel, header)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http2.StatusNotFound:
		return false, nil
	case resp.StatusCode >= 200 && resp.StatusCode < 400:
		return true, nil
	default:
		return false, types.NewStatusError(resp.StatusCode, "unexpected status code %d checking '%s'", resp.StatusCode, rel)
	}
}

func (c *client) doWithoutRedirect(
	ctx context.Context,
	method, base, rel string,
	header http2.Header,
) (*http2.Response, error) {
	req, err := http2.NewRequestWithContext(ctx, method, base+rel, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request for '%s': %w", rel, err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	noRedirect := *c.client
	noRedirect.CheckRedirect = func(*http2.Request, []*http2.Request) error { return http2.ErrUseLastResponse }
	resp, err := noRedirect.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to check '%s': %w", rel, unwrapURLError(err))
	}
	return resp, nil
}

// unwrapURLError drops the *url.Error wrapper, whose message repeats the full URL.
func unwrapURLError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

func (c *client) uploadRawFile(registry string, f *types.File, file io.ReadCloser) error {
	fileUri := strings.TrimPrefix(f.Uri, "/")
	defer file.Close()

	base := strings.TrimRight(c.url, "/")
	url := fmt.Sprintf("%s/pkg/%s/%s/files/%s", base, c.accountID, registry, fileUri)
	req, err := http2.NewRequest(http2.MethodPut, url, file)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload raw file '%s': %w", fileUri, err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http2.StatusConflict:
		return types.ErrArtifactAlreadyExists
	case resp.StatusCode >= 200 && resp.StatusCode <= 299:
		return nil
	default:
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload raw file '%s', status code: %d, response: %s",
			fileUri, resp.StatusCode, string(body))
	}
}

func (c *client) uploadMavenFile(
	registry string,
	name string,
	version string,
	f *types.File,
	file io.ReadCloser,
) error {
	fileUri := strings.TrimPrefix(f.Uri, "/")
	url := fmt.Sprintf("%s/pkg/%s/%s/maven/%s", c.url, c.accountID, registry, fileUri)
	// Create request
	req, err := http2.NewRequest(http2.MethodPut, url, file)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload file '%s': %w", fileUri, err)
	}
	defer resp.Body.Close()

	// Check for successful response
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload file '%s', status code: %d, response: %s",
			fileUri, resp.StatusCode, string(body))
	}

	return nil
}

func (c *client) uploadNugetFile(
	registry string,
	name string,
	version string,
	f *types.File,
	file io.ReadCloser,
) error {
	fileUri := strings.TrimPrefix(f.Uri, "/")

	subDir := nugetSubDir(fileUri)

	url := fmt.Sprintf("%s/pkg/%s/%s/nuget/%s", c.url, c.accountID, registry, subDir)
	if strings.HasSuffix(f.Name, ".snupkg") {
		url = fmt.Sprintf("%s/pkg/%s/%s/nuget/symbolpackage/%s", c.url, c.accountID, registry, subDir)
	}

	// Create a pipe to write the multipart form data
	pr, pw := io.Pipe()
	writer := multipart.NewWriter(pw)

	// Process multipart form asynchronously
	go func() {
		defer pw.Close()
		defer writer.Close()

		// Add the file as "content" field
		part, err := writer.CreateFormFile("package", f.Name)
		if err != nil {
			pw.CloseWithError(err)
			return
		}

		// Copy the file content
		if _, err := io.Copy(part, file); err != nil {
			pw.CloseWithError(err)
			return
		}
	}()

	// Create request
	req, err := http2.NewRequest(http2.MethodPut, url, pr)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	// Set headers
	req.Header.Set("Content-Type", writer.FormDataContentType())

	// Execute request with our client (which handles authentication)
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload file '%s': %w", fileUri, err)
	}
	defer resp.Body.Close()

	// Check for successful response
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload file '%s', status code: %d, response: %s",
			fileUri, resp.StatusCode, string(body))
	}

	return nil
}

// nugetSubDir extracts the directory prefix from a NuGet file URI.
// Returns everything except the filename (last segment), with a trailing slash,
// or empty string if the file is at the root.
//
// Examples:
//
//	"a/b/c/d/proto-bindings.0.8.662.nupkg" → "a/b/c/d/"
//	"foo/company.grpc.pkg.1.0.0.nupkg"     → "foo/"
//	"company.grpc.pkg.1.0.0.nupkg"         → ""
func nugetSubDir(fileUri string) string {
	parts := strings.Split(strings.TrimPrefix(fileUri, "/"), "/")
	if len(parts) <= 1 {
		return ""
	}
	return strings.Join(parts[:len(parts)-1], "/") + "/"
}

func (c *client) uploadNPMFile(
	registry string,
	name string,
	version string,
	f *types.File,
	file io.ReadCloser,
) error {
	url := fmt.Sprintf("%s/pkg/%s/%s/npm/%s", c.url, c.accountID, registry, name)

	// Create request
	req, err := http2.NewRequest(http2.MethodPut, url, file)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload file '%s': %w", url, err)
	}
	defer resp.Body.Close()

	// Check for successful response
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload file '%s', status code: %d, response: %s",
			url, resp.StatusCode, string(body))
	}

	return nil
}

func (c *client) uploadRPMFile(
	registry string,
	filename string,
	file io.ReadCloser,
) error {
	fileUri := strings.TrimPrefix(filename, "/")
	url := fmt.Sprintf("%s/pkg/%s/%s/rpm/%s", c.url, c.accountID, registry, fileUri)

	pr, pw := io.Pipe()
	writer := multipart.NewWriter(pw)

	// Process multipart form asynchronously
	go func() {
		defer pw.Close()
		defer writer.Close()

		part, err := writer.CreateFormFile("file", filename)
		if err != nil {
			pw.CloseWithError(err)
			return
		}

		if _, err := io.Copy(part, file); err != nil {
			pw.CloseWithError(err)
			return
		}
	}()

	req, err := http2.NewRequest(http2.MethodPut, url, pr)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload file '%s': %w", fileUri, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload file '%s', status code: %d, response: %s",
			fileUri, resp.StatusCode, string(body))
	}

	return nil
}

func (c *client) uploadCondaFile(
	registry string,
	filename string,
	file io.ReadCloser,
	metadata map[string]interface{},
) error {
	fileUri := strings.TrimPrefix(filename, "/")
	url := fmt.Sprintf("%s/pkg/%s/%s/conda/upload", c.url, c.accountID, registry)
	// Create request
	req, err := http2.NewRequest(http2.MethodPut, url, file)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/octet-stream")
	// Add headers from metadata
	for key, val := range metadata {
		switch v := val.(type) {
		case string:
			if v != "" {
				req.Header.Set(key, v)
			}
		}
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload file '%s': %w", fileUri, err)
	}
	defer resp.Body.Close()

	// Check for successful response
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload file '%s', status code: %d, response: %s",
			fileUri, resp.StatusCode, string(body))
	}
	return nil
}

func (c *client) uploadComposerFile(
	registry string,
	filename string,
	file io.ReadCloser,
) error {
	url := fmt.Sprintf("%s/pkg/%s/%s/composer/upload", c.url, c.accountID, registry)

	// Create request
	req, err := http2.NewRequest(http2.MethodPost, url, file)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload file '%s': %w", filename, err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http2.StatusConflict:
		return types.ErrArtifactAlreadyExists
	case resp.StatusCode >= 200 && resp.StatusCode <= 299:
		return nil
	default:
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload file '%s', status code: %d, response: %s",
			filename, resp.StatusCode, string(body))
	}
}

func (c *client) uploadSwiftFile(
	registry string,
	filename string,
	file io.ReadCloser,
	packageName string,
	version string,
) error {

	// Parse package name to extract scope, name
	// packageName is in scope.name format (e.g., "myscope.harness")
	parts := strings.SplitN(packageName, ".", 2)
	if len(parts) < 2 {
		return fmt.Errorf("invalid Swift package name format: %s, expected format: scope.name", packageName)
	}

	scope := parts[0]
	name := parts[1]

	url := fmt.Sprintf("%s/pkg/%s/%s/swift/%s/%s/%s",
		c.url, c.accountID, registry, scope, name, version)

	pr, pw := io.Pipe()
	writer := multipart.NewWriter(pw)

	go func() {
		defer pw.Close()
		defer writer.Close()

		// Create the form field "source-archive" to match Swift upload API
		part, err := writer.CreateFormFile("source-archive", filename)
		if err != nil {
			pw.CloseWithError(err)
			return
		}

		// Copy the file into the multipart field
		if _, err := io.Copy(part, file); err != nil {
			pw.CloseWithError(err)
			return
		}
	}()

	req, err := http2.NewRequest(http2.MethodPut, url, pr)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Accept", "application/vnd.swift.registry.v1+json")

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload Swift file '%s': %w", filename, err)
	}
	defer resp.Body.Close()

	// Check for successful response
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload Swift file '%s', status code: %d, response: %s",
			filename, resp.StatusCode, string(body))
	}
	return nil
}

func (c *client) AddNPMTag(registry string, name string, version string, tagUri string) error {
	url := fmt.Sprintf("%s/pkg/%s/%s/npm", c.url, c.accountID, registry)
	url = url + tagUri
	versionJSON, err := json.Marshal(version)
	if err != nil {
		return fmt.Errorf("failed to marshal version to json: %w", err)
	}

	req, err := http2.NewRequest(http2.MethodPut, url, bytes.NewReader(versionJSON))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload file '%s': %w", url, err)
	}
	defer resp.Body.Close()

	// Check for successful response
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload file '%s', status code: %d, response: %s",
			url, resp.StatusCode, string(body))
	}

	return nil
}

func (c *client) uploadDartFile(
	registry string,
	name string,
	version string,
	f *types.File,
	file io.ReadCloser,
) error {
	// POST {endpoint}/pkg/{account_id}/{registry}/pub/api/packages/versions/new/upload/{upload_id}
	// with multipart form: -F "file=@file.tar.gz"
	uploadID := uuid.New().String()

	base := strings.TrimRight(c.url, "/")
	url := fmt.Sprintf("%s/pkg/%s/%s/pub/api/packages/versions/new/upload/%s", base, c.accountID, registry,
		uploadID)

	// Create a pipe for streaming multipart form data
	pr, pw := io.Pipe()
	writer := multipart.NewWriter(pw)

	// Write multipart form in a goroutine
	go func() {
		defer pw.Close()
		defer writer.Close()

		// Create form file field "file"
		part, err := writer.CreateFormFile("file", f.Name)
		if err != nil {
			pw.CloseWithError(fmt.Errorf("failed to create form file: %w", err))
			return
		}

		// Copy file content to the form field
		if _, err := io.Copy(part, file); err != nil {
			pw.CloseWithError(fmt.Errorf("failed to write file to form: %w", err))
			return
		}
	}()

	req, err := http2.NewRequest(http2.MethodPost, url, pr)
	if err != nil {
		return fmt.Errorf("failed to create Dart upload request: %w", err)
	}

	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload Dart package to '%s': %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload Dart package '%s', status code: %d, response: %s",
			url, resp.StatusCode, string(body))
	}

	return nil
}

func (c *client) uploadPythonFile(
	registry string,
	name string,
	version string,
	f *types.File,
	file io.ReadCloser,
	metadata map[string]interface{},
) error {
	fileUri := strings.TrimPrefix(f.Uri, "/")
	url := fmt.Sprintf("%s/pkg/%s/%s/python/%s", c.url, c.accountID, registry, fileUri)

	// Create a pipe to write the multipart form data
	pr, pw := io.Pipe()
	writer := multipart.NewWriter(pw)

	// Process multipart form asynchronously
	go func() {
		defer pw.Close()
		defer writer.Close()

		// Add the file as "content" field
		part, err := writer.CreateFormFile("content", f.Name)
		if err != nil {
			pw.CloseWithError(err)
			return
		}

		// Copy the file content
		if _, err := io.Copy(part, file); err != nil {
			pw.CloseWithError(err)
			return
		}

		// Add metadata fields
		if metadata != nil {
			// Iterate through all metadata and add as form fields
			for key, val := range metadata {
				switch v := val.(type) {
				case []string:
					// Handle array values
					for _, item := range v {
						if err := writer.WriteField(key, item); err != nil {
							pw.CloseWithError(err)
							return
						}
					}
				default:
					// Handle simple values
					if val != nil && fmt.Sprintf("%v", val) != "" {
						if err := writer.WriteField(key, fmt.Sprintf("%v", val)); err != nil {
							pw.CloseWithError(err)
							return
						}
					}
				}
			}
		}
	}()

	// Create request
	req, err := http2.NewRequest(http2.MethodPost, url, pr)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	// Set headers
	req.Header.Set("Content-Type", writer.FormDataContentType())

	// Execute request with our client (which handles authentication)
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload file '%s': %w", fileUri, err)
	}
	defer resp.Body.Close()

	// Check for successful response
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload file '%s', status code: %d, response: %s",
			fileUri, resp.StatusCode, string(body))
	}

	return nil
}

func (c *client) artifactFileExists(
	ctx context.Context,
	registryRef, pkg, version string,
	file *types.File,
	artifactType types.ArtifactType,
) (bool, error) {
	page := int64(0)
	size := int64(100)
	fileURI := file.Name
	if artifactType == types.GENERIC || artifactType == types.RAW {
		fileURI = strings.TrimPrefix(file.Uri, "/")
	} else {
		fileURI = strings.TrimPrefix(fileURI, "/")
	}

	for {
		response, err := c.apiClient.GetArtifactFilesWithResponse(ctx, registryRef, pkg, version,
			&ar.GetArtifactFilesParams{
				Page:      &page,
				Size:      &size,
				SortOrder: nil,
				SortField: nil,
			})
		if err != nil {
			return false, fmt.Errorf("failed to get artifact files: %w", err)
		}
		if response.StatusCode() == http2.StatusNotFound {
			return false, nil
		}
		if response.StatusCode() != http2.StatusOK {
			return false, types.NewStatusError(response.StatusCode(), "failed to get artifact files: %s", response.Status())
		}
		data := response.JSON200
		for _, v := range data.Data.Files {
			if v.Name == fileURI {
				return true, nil
			}
		}
		if len(data.Data.Files) < int(size) || (nil != data.Data.PageCount && nil != data.Data.PageIndex && (*data.Data.PageIndex+1 >= *data.Data.PageCount)) {
			break
		}
		page++
	}
	return false, nil
}

func (c *client) artifactGetFilesForVersion(
	ctx context.Context,
	registryRef, pkg, version string,
) ([]string, error) {
	files, err := c.listArtifactFiles(ctx, registryRef, pkg, version)
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, f.Name)
	}
	return names, err
}

type indexedFile struct {
	path   string
	digest types.FileDigest
}

// artifactFilePathsForVersion returns each file's HAR path, which is what
// ExistingIndex expects, with its checksums; it falls back to the name if the
// server omits the path.
func (c *client) artifactFilePathsForVersion(
	ctx context.Context,
	registryRef, pkg, version string,
) ([]indexedFile, error) {
	files, err := c.listArtifactFiles(ctx, registryRef, pkg, version)
	out := make([]indexedFile, 0, len(files))
	for _, f := range files {
		p := f.Name
		if f.Path != nil && *f.Path != "" {
			p = *f.Path
		}
		out = append(out, indexedFile{path: p, digest: parseFileChecksums(f.Checksums)})
	}
	return out, err
}

// parseFileChecksums reads the "<ALGORITHM>: <hex>" entries of a v1 file listing.
func parseFileChecksums(checksums []string) types.FileDigest {
	var d types.FileDigest
	for _, c := range checksums {
		alg, value, ok := strings.Cut(c, ":")
		if !ok {
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(alg)) {
		case "SHA-1":
			d.SHA1 = strings.TrimSpace(value)
		case "SHA-256":
			d.SHA256 = strings.TrimSpace(value)
		}
	}
	return d
}

func (c *client) listArtifactFiles(
	ctx context.Context,
	registryRef, pkg, version string,
) ([]ar.FileDetail, error) {
	page := int64(0)
	size := int64(100)

	var allFiles []ar.FileDetail
	for {
		response, err := c.apiClient.GetArtifactFilesWithResponse(ctx, registryRef, pkg, version,
			&ar.GetArtifactFilesParams{
				Page:      &page,
				Size:      &size,
				SortOrder: nil,
				SortField: nil,
			})
		if err != nil {
			return allFiles, fmt.Errorf("failed to get artifact files: %w", err)
		}
		if response.StatusCode() == http2.StatusNotFound {
			return allFiles, nil
		}
		if response.StatusCode() != http2.StatusOK {
			return allFiles, types.NewStatusError(response.StatusCode(), "failed to get artifact files: %s",
				response.Status())
		}
		data := response.JSON200

		allFiles = append(allFiles, data.Data.Files...)
		if len(data.Data.Files) < int(size) || (nil != data.Data.PageCount && nil != data.Data.PageIndex && (*data.Data.PageIndex+1 >= *data.Data.PageCount)) {
			break
		}
		page++
	}
	return allFiles, nil
}

// getRegistry finds the destination registry by its identifier through the v3 registries API,
// searching the whole account like the v1 lookup it replaces.
func (c *client) getRegistry(
	ctx context.Context,
	registry string,
) (types.RegistryInfo, error) {
	page := int64(0)
	size := int64(100)
	scope := ar_v3.ListRegistriesV3ParamsScopeDescendants
	for {
		response, err := c.v3Client.ListRegistriesV3WithResponse(ctx, &ar_v3.ListRegistriesV3Params{
			AccountIdentifier: c.accountID,
			SearchTerm:        &registry,
			Scope:             &scope,
			Page:              &page,
			Size:              &size,
		})
		if err != nil {
			return types.RegistryInfo{}, fmt.Errorf("failed to get registry: %w", err)
		}
		if response.StatusCode() != http2.StatusOK {
			return types.RegistryInfo{}, types.NewStatusError(response.StatusCode(), "failed to get registry: %s",
				response.Status())
		}
		data := response.JSON200
		if data == nil {
			return types.RegistryInfo{}, fmt.Errorf("failed to get data for registry: %s", response.Status())
		}

		for _, v := range data.Items {
			if v.Name != registry {
				continue
			}
			info := types.RegistryInfo{Type: string(v.Type), URL: v.Url}
			if v.Path != nil {
				info.Path = *v.Path
			}
			return info, nil
		}
		if !data.HasMore {
			break
		}
		page++
	}
	return types.RegistryInfo{}, fmt.Errorf("failed to find registry '%s'", registry)
}

func (c *client) artifactVersionExists(
	ctx context.Context,
	registryRef, pkg, version string,
	artifactType types.ArtifactType,
) (bool, error) {
	page := int64(0)
	size := int64(100)

	for {
		response, err := c.apiClient.GetAllArtifactVersionsWithResponse(ctx, registryRef, pkg,
			&ar.GetAllArtifactVersionsParams{
				Page:       &page,
				Size:       &size,
				SortOrder:  nil,
				SortField:  nil,
				SearchTerm: &version,
			})
		if err != nil {
			return false, fmt.Errorf("failed to get artifact versions: %w", err)
		}
		if response.StatusCode() == http2.StatusNotFound {
			return false, nil
		}
		if response.StatusCode() != http2.StatusOK {
			return false, types.NewStatusError(response.StatusCode(), "failed to get artifact versions: %s",
				response.Status())
		}
		var data ar.ListArtifactVersion

		if response.JSON200 == nil {
			return false, fmt.Errorf("failed to get artifact 200 response: %s", response.Status())
		}
		data = response.JSON200.Data
		if data.ArtifactVersions == nil {
			return false, nil
		}

		for _, v := range *data.ArtifactVersions {
			if v.Name == version {
				return true, nil
			}
		}
		if len(*data.ArtifactVersions) < int(size) || (nil != data.PageCount && nil != data.PageIndex && (*data.PageIndex+1 >= *data.PageCount)) {
			break
		}
		page++
	}
	return false, nil
}

func (c *client) createGoVersion(
	registry string,
	artifactName string,
	version string,
	files []*types.PackageFiles,
) error {
	// Create a pipe to write the file contents
	pr, pw := io.Pipe()
	writer := multipart.NewWriter(pw)

	// Process multipart form asynchronously
	go func() {
		defer pw.Close()
		for _, file := range files {
			// Add the file
			extension := filepath.Ext(file.File.Name)
			formFieldName := strings.TrimPrefix(extension, ".")
			part, err := writer.CreateFormFile(formFieldName, file.File.Name)
			if err != nil {
				pw.CloseWithError(err)
				return
			}

			// Copy the file content
			if _, err := io.Copy(part, file.DownloadFile); err != nil {
				pw.CloseWithError(err)
				return
			}
		}
		// Close the writer
		if err := writer.Close(); err != nil {
			pw.CloseWithError(err)
			return
		}
	}()

	url := fmt.Sprintf("%s/pkg/%s/%s/go/upload", c.url, c.accountID, registry)
	// Create request
	req, err := http2.NewRequest(http2.MethodPut, url, pr)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	// Set headers
	req.Header.Set("Content-Type", writer.FormDataContentType())

	// Execute request with our client (which handles authentication)
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload file '%s/%s': %w", artifactName, version, err)
	}
	defer resp.Body.Close()

	// Check for successful response
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload file '%s/%s', status code: %d, response: %s",
			artifactName, version, resp.StatusCode, string(body))
	}

	return nil
}

func (c *client) uploadDebianFile(
	registry string,
	f *types.File,
	file io.ReadCloser,
	metadata map[string]interface{},
) error {
	distribution, _ := metadata["distribution"].(string)
	component, _ := metadata["component"].(string)
	fileType, _ := metadata["fileType"].(string)
	packageName, _ := metadata["packageName"].(string)
	version, _ := metadata["version"].(string)

	if distribution == "" {
		return fmt.Errorf("distribution is required in metadata for debian upload")
	}
	if component == "" {
		return fmt.Errorf("component is required in metadata for debian upload")
	}
	if fileType == "" {
		fileType = "deb"
	}
	if fileType == "src" {
		if packageName == "" {
			return fmt.Errorf("packageName is required in metadata for debian src upload")
		}
		if version == "" {
			return fmt.Errorf("version is required in metadata for debian src upload")
		}
	}

	endpoint := fileType // "deb", "dsc", or "src"
	baseURL := fmt.Sprintf("%s/pkg/%s/%s/debian/%s?distribution=%s&component=%s",
		c.url, c.accountID, registry, endpoint,
		strings.ReplaceAll(distribution, " ", "%20"),
		strings.ReplaceAll(component, " ", "%20"),
	)
	if fileType == "src" {
		baseURL += "&package=" + packageName + "&version=" + version
	}

	pr, pw := io.Pipe()
	writer := multipart.NewWriter(pw)
	go func() {
		defer pw.Close()
		defer writer.Close()
		part, err := writer.CreateFormFile("file", f.Name)
		if err != nil {
			pw.CloseWithError(err)
			return
		}
		if _, err := io.Copy(part, file); err != nil {
			pw.CloseWithError(err)
		}
	}()

	req, err := http2.NewRequest(http2.MethodPut, baseURL, pr)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload debian file '%s': %w", f.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload debian file '%s', status %d: %s", f.Name, resp.StatusCode, string(body))
	}
	return nil
}

func (c *client) uploadPuppetFile(
	registry string,
	f *types.File,
	file io.ReadCloser,
) error {
	uploadURL := fmt.Sprintf("%s/pkg/%s/%s/puppet/upload", c.url, c.accountID, registry)

	pr, pw := io.Pipe()
	writer := multipart.NewWriter(pw)
	go func() {
		defer pw.Close()
		defer writer.Close()
		part, err := writer.CreateFormFile("file", f.Name)
		if err != nil {
			pw.CloseWithError(err)
			return
		}
		if _, err := io.Copy(part, file); err != nil {
			pw.CloseWithError(err)
		}
	}()

	req, err := http2.NewRequest(http2.MethodPut, uploadURL, pr)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload puppet file '%s': %w", f.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload puppet file '%s', status %d: %s", f.Name, resp.StatusCode, string(body))
	}
	return nil
}

// uploadRubyFile streams a Ruby gem (.gem) to HAR via the Ruby push API.
// Do not send checksum headers; the server generates sidecar metadata on push.
func (c *client) uploadRubyFile(
	registry string,
	f *types.File,
	file io.ReadCloser,
) error {
	if c.pkgClient == nil {
		return fmt.Errorf("ruby upload: pkg client is not configured")
	}

	resp, err := c.pkgClient.UploadRubyPackageWithBodyWithResponse(
		context.Background(),
		c.accountID,
		registry,
		"application/octet-stream",
		file,
	)
	if err != nil {
		return fmt.Errorf("failed to upload Ruby gem '%s': %w", f.Name, err)
	}

	switch resp.StatusCode() {
	case http2.StatusOK, http2.StatusCreated:
		return nil
	case http2.StatusConflict:
		return types.ErrArtifactAlreadyExists
	default:
		return fmt.Errorf("failed to upload Ruby gem '%s', status code: %d, response: %s",
			f.Name, resp.StatusCode(), string(resp.Body))
	}
}

// uploadTerraformFile routes a Terraform file to the correct HAR endpoint.
// Modules (.tar.gz/.tgz) go to PUT /terraform/v1/modules/{ns}/{name}/{provider}/{ver}.
// Providers (.zip) go to PUT /terraform/v1/providers/{ns}/{type}/{ver}/{filename}.
// The pkg argument is "ns/name/provider" for modules or "ns/type" for providers.
func (c *client) uploadTerraformFile(
	registry string,
	f *types.File,
	pkg string,
	version string,
	file io.ReadCloser,
) error {
	ctx := context.Background()
	lower := strings.ToLower(f.Name)

	// Route by pkg segment count: modules have "ns/name/provider" (3 parts),
	// providers have "ns/type" (2 parts). This handles both Layout A (.tar.gz/.tgz)
	// and Layout B (.zip) modules unambiguously.
	pkgParts := strings.SplitN(pkg, "/", 3)
	isModule := len(pkgParts) == 3

	if isModule && (strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") || strings.HasSuffix(lower, ".zip")) {
		// Module upload: pkg = "ns/name/provider"
		ns, name, provider := pkgParts[0], pkgParts[1], pkgParts[2]
		resp, err := c.pkgClient.UploadTerraformModuleWithBodyWithResponse(
			ctx,
			c.accountID,
			registry,
			ns, name, provider, version,
			"application/octet-stream",
			file,
		)
		if err != nil {
			return fmt.Errorf("failed to upload Terraform module '%s': %w", f.Name, err)
		}
		if resp.StatusCode() == http2.StatusConflict {
			return types.ErrArtifactAlreadyExists
		}
		if resp.StatusCode() < 200 || resp.StatusCode() > 299 {
			return fmt.Errorf("failed to upload Terraform module '%s', status: %d, response: %s",
				f.Name, resp.StatusCode(), string(resp.Body))
		}
		return nil
	}

	if !isModule && strings.HasSuffix(lower, ".zip") {
		// Provider upload: pkg = "ns/type"
		parts := strings.SplitN(pkg, "/", 2)
		if len(parts) != 2 {
			return fmt.Errorf("terraform provider package name must be ns/type, got: %s", pkg)
		}
		ns, typeName := parts[0], parts[1]
		resp, err := c.pkgClient.UploadTerraformProviderWithBodyWithResponse(
			ctx,
			c.accountID,
			registry,
			ns, typeName, version, f.Name,
			"application/octet-stream",
			file,
		)
		if err != nil {
			return fmt.Errorf("failed to upload Terraform provider '%s': %w", f.Name, err)
		}
		if resp.StatusCode() == http2.StatusConflict {
			return types.ErrArtifactAlreadyExists
		}
		if resp.StatusCode() < 200 || resp.StatusCode() > 299 {
			return fmt.Errorf("failed to upload Terraform provider '%s', status: %d, response: %s",
				f.Name, resp.StatusCode(), string(resp.Body))
		}
		return nil
	}

	return fmt.Errorf("unsupported Terraform file extension for '%s': must be .tar.gz, .tgz, or .zip", f.Name)
}

func (c *client) uploadConanFile(
	registry string,
	file io.ReadCloser,
	metadata map[string]interface{},
) error {
	defer file.Close()

	name, _ := metadata["name"].(string)
	version, _ := metadata["version"].(string)
	rrev, _ := metadata["rrev"].(string)
	filename, _ := metadata["filename"].(string)
	user, _ := metadata["user"].(string)
	channel, _ := metadata["channel"].(string)
	sha1, _ := metadata["sha1"].(string)
	layer, _ := metadata["layer"].(string)
	pkgid, _ := metadata["pkgid"].(string)
	prev, _ := metadata["prev"].(string)

	if name == "" || version == "" || rrev == "" || filename == "" {
		return fmt.Errorf("uploadConanFile: missing required metadata fields (name=%q, version=%q, rrev=%q, filename=%q)",
			name, version, rrev, filename)
	}
	if layer == "package" && (pkgid == "" || prev == "") {
		return fmt.Errorf("uploadConanFile: package layer requires pkgid and prev (pkgid=%q, prev=%q)", pkgid, prev)
	}

	if user == "" {
		user = "_"
	}
	if channel == "" {
		channel = "_"
	}

	var uploadURL string
	if layer == "package" {
		uploadURL = fmt.Sprintf("%s/pkg/%s/%s/conan/v2/conans/%s/%s/%s/%s/revisions/%s/packages/%s/revisions/%s/files/%s",
			c.url, c.accountID, registry, name, version, user, channel, rrev, pkgid, prev, filename)
	} else {
		uploadURL = fmt.Sprintf("%s/pkg/%s/%s/conan/v2/conans/%s/%s/%s/%s/revisions/%s/files/%s",
			c.url, c.accountID, registry, name, version, user, channel, rrev, filename)
	}

	req, err := http2.NewRequest(http2.MethodPut, uploadURL, file)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if sha1 != "" {
		req.Header.Set("X-Checksum-Sha1", sha1)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload conan file '%s': %w", filename, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http2.StatusConflict {
		return types.ErrArtifactAlreadyExists
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to upload conan file '%s', status %d: %s", filename, resp.StatusCode, string(body))
	}
	return nil
}

func (c *client) buildExistingIndex(ctx context.Context, registryRef string, concurrency int) (*types.ExistingIndex, error) {
	if idx, ok, err := c.buildMavenIndexV3(ctx, registryRef); ok || err != nil {
		return idx, err
	}
	// Step 1: collect all artifact (package) names for this registry.
	page := int64(0)
	size := int64(100)
	var artifactNames []string
	for {
		resp, err := c.apiClient.GetAllArtifactsByRegistryWithResponse(ctx, registryRef,
			&ar.GetAllArtifactsByRegistryParams{Page: &page, Size: &size})
		if err != nil {
			return nil, fmt.Errorf("failed to list artifacts for index: %w", err)
		}
		if resp.StatusCode() != http2.StatusOK || resp.JSON200 == nil {
			return nil, fmt.Errorf("failed to list artifacts for index: %s", resp.Status())
		}
		for _, a := range resp.JSON200.Data.Artifacts {
			artifactNames = append(artifactNames, a.Name)
		}
		data := resp.JSON200.Data
		if len(data.Artifacts) < int(size) ||
			(data.PageCount != nil && data.PageIndex != nil && *data.PageIndex+1 >= *data.PageCount) {
			break
		}
		page++
	}

	// Step 2: for each artifact, collect all (pkg, version) pairs.
	type pkgVersion struct{ pkg, version string }
	var pvPairs []pkgVersion
	for _, name := range artifactNames {
		p := int64(0)
		for {
			resp, err := c.apiClient.GetAllArtifactVersionsWithResponse(ctx, registryRef, name,
				&ar.GetAllArtifactVersionsParams{Page: &p, Size: &size})
			if err != nil {
				log.Warn().Err(err).Str("artifact", name).Msg("buildExistingIndex: failed to list versions, skipping artifact")
				break
			}
			if resp.StatusCode() != http2.StatusOK || resp.JSON200 == nil {
				log.Warn().Str("artifact", name).Str("status", resp.Status()).Msg("buildExistingIndex: unexpected status listing versions, skipping artifact")
				break
			}
			if resp.JSON200.Data.ArtifactVersions != nil {
				for _, v := range *resp.JSON200.Data.ArtifactVersions {
					if v.FileCount != nil && *v.FileCount == 0 {
						continue
					}
					pvPairs = append(pvPairs, pkgVersion{name, v.Name})
				}
			}
			data := resp.JSON200.Data
			if data.ArtifactVersions == nil || len(*data.ArtifactVersions) < int(size) ||
				(data.PageCount != nil && data.PageIndex != nil && *data.PageIndex+1 >= *data.PageCount) {
				break
			}
			p++
		}
	}

	// Step 3: fetch files per (pkg, version) concurrently, bounded by concurrency.
	idx := types.NewExistingIndex()
	if len(pvPairs) == 0 {
		return idx, nil
	}

	limit := concurrency
	if limit <= 0 {
		limit = 4
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for _, pv := range pvPairs {
		pv := pv
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			files, err := c.artifactFilePathsForVersion(ctx, registryRef, pv.pkg, pv.version)
			if err != nil {
				log.Warn().Err(err).Str("pkg", pv.pkg).Str("version", pv.version).Msg("buildExistingIndex: failed to list files for version, skipping")
				return
			}
			for _, f := range files {
				idx.AddFileDigest(pv.pkg, pv.version, f.path, f.digest)
			}
		}()
	}
	wg.Wait()

	return idx, nil
}
