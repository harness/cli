// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hlog"
)

type vibeUpload struct {
	Method      string            `json:"method"`
	URL         string            `json:"url"`
	ContentType string            `json:"contentType"`
	Headers     map[string]string `json:"headers"`
}

type vibeSourceVersion struct {
	ID             string     `json:"id"`
	VersionNumber  int        `json:"versionNumber"`
	Status         string     `json:"status"`
	FailureCode    string     `json:"failureCode"`
	FailureMessage string     `json:"failureMessage"`
	Upload         vibeUpload `json:"upload"`
}

type vibeSource struct {
	ID            string              `json:"id"`
	Type          string              `json:"type"`
	SourceType    string              `json:"sourceType"`
	Origin        string              `json:"origin"`
	RepositoryURL string              `json:"repositoryUrl"`
	Versions      []vibeSourceVersion `json:"versions"`
}

func newVibeSourceVersion(ctx *cmdctx.Ctx, spaceID, appID, sourceID string) (*vibeSourceVersion, error) {
	base := spacePath(spaceID) + "/apps/" + appID + "/sources/" + sourceID
	raw, err := postVibeJSON(ctx, base+"/versions", nil)
	if isVibeErrorCode(err, "version_in_progress") {
		return resumeVibeSourceVersion(ctx, base)
	}
	if err != nil {
		return nil, fmt.Errorf("creating source version: %w", err)
	}
	var version vibeSourceVersion
	if err := decodeInto(raw, &version); err != nil {
		return nil, fmt.Errorf("parsing source version response: %w", err)
	}
	if version.ID == "" || version.Upload.URL == "" {
		return nil, fmt.Errorf("source version response did not include a version and upload URL")
	}
	return &version, nil
}

func resumeVibeSourceVersion(ctx *cmdctx.Ctx, sourcePath string) (*vibeSourceVersion, error) {
	raw, err := getVibeJSON(ctx, sourcePath)
	if err != nil {
		return nil, fmt.Errorf("fetching interrupted source version: %w", err)
	}
	var source vibeSource
	if err := decodeInto(raw, &source); err != nil {
		return nil, fmt.Errorf("parsing source response: %w", err)
	}
	for i := len(source.Versions) - 1; i >= 0; i-- {
		version := source.Versions[i]
		if version.Status != "RECEIVING" {
			continue
		}
		raw, err := postVibeJSON(ctx, sourcePath+"/versions/"+version.ID+"/upload-url", nil)
		if err != nil {
			return nil, fmt.Errorf("requesting a new upload URL for source version %s: %w", version.ID, err)
		}
		if err := decodeInto(raw, &version.Upload); err != nil {
			return nil, fmt.Errorf("parsing upload URL response: %w", err)
		}
		if version.ID == "" || version.Upload.URL == "" {
			return nil, fmt.Errorf("upload URL response was incomplete")
		}
		return &version, nil
	}
	return nil, fmt.Errorf("version_in_progress was reported, but the source has no RECEIVING version to resume")
}

func completeVibeSourceVersion(ctx *cmdctx.Ctx, spaceID, appID, sourceID, versionID string) (*vibeSourceVersion, error) {
	path := spacePath(spaceID) + "/apps/" + appID + "/sources/" + sourceID + "/versions/" + versionID + "/upload-complete"
	raw, err := postVibeJSON(ctx, path, nil)
	if err != nil {
		return nil, fmt.Errorf("completing source upload: %w", err)
	}
	var version vibeSourceVersion
	if err := decodeInto(raw, &version); err != nil {
		return nil, fmt.Errorf("parsing upload-complete response: %w", err)
	}
	switch version.Status {
	case "READY":
		return &version, nil
	case "FAILED":
		message := version.FailureMessage
		if message == "" {
			message = version.FailureCode
		}
		if message == "" {
			message = "the uploaded zip was rejected"
		}
		return nil, fmt.Errorf("source version %s is not ready: %s", versionID, message)
	default:
		return nil, fmt.Errorf("source version %s has status %s after upload-complete; expected READY or FAILED", versionID, version.Status)
	}
}

func putUploadFile(ctx *cmdctx.Ctx, target vibeUpload, localFile string) error {
	f, err := os.Open(localFile)
	if err != nil {
		return fmt.Errorf("opening %q: %w", localFile, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat %q: %w", localFile, err)
	}

	method := target.Method
	if method == "" {
		method = http.MethodPut
	}
	hlog.Debug("upload target", "method", method)
	req, err := http.NewRequestWithContext(ctx.Context, method, target.URL, f)
	if err != nil {
		return fmt.Errorf("building upload request: %w", err)
	}
	req.ContentLength = fi.Size()
	// Without GetBody, net/http does not follow a 307/308 for a file body and the
	// upload would end on the redirect response.
	req.GetBody = func() (io.ReadCloser, error) { return os.Open(localFile) }
	for k, v := range target.Headers {
		req.Header.Set(k, v)
	}
	if target.ContentType != "" {
		req.Header.Set("Content-Type", target.ContentType)
	} else if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/zip")
	}
	// The upload target's own headers (or a GCS pre-signed query string) already carry
	// whatever auth that URL needs; only add ours when the URL points back at our own API
	// host, since GCS would reject an unsigned extra header on a signed URL.
	if sameOrigin(target.URL, ctx.Auth.APIUrl) {
		ctx.Auth.SetAuthHeader(req)
	}

	httpClient := &http.Client{
		Timeout: 10 * time.Minute,
		CheckRedirect: func(redirect *http.Request, via []*http.Request) error {
			if len(via) >= maxUploadRedirects {
				return fmt.Errorf("upload stopped after %d redirects", maxUploadRedirects)
			}
			if !sameOrigin(redirect.URL.String(), ctx.Auth.APIUrl) {
				redirect.Header.Del("x-api-key")
				redirect.Header.Del("Authorization")
				redirect.Header.Del("Harness-Account")
			}
			return nil
		},
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	hlog.Debug("upload target response", "status", resp.StatusCode)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}

const maxUploadRedirects = 10

// sameOrigin compares scheme, host and effective port, so an https API URL never
// trusts an http URL on the same host.
func sameOrigin(rawURL, apiURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	a, err := url.Parse(apiURL)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, a.Scheme) && strings.EqualFold(u.Hostname(), a.Hostname()) && effectivePort(u) == effectivePort(a)
}

func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
