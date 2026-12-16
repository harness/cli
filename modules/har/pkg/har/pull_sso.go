// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hbase"
)

type ssoFileSelector struct {
	registry, name, version, filename, kind string
}

func validSSOPath(value string) bool {
	if strings.Contains(value, "\\") || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == "" || part == "." || part == ".." || part == "+" {
			return false
		}
	}
	return true
}

func ssoSelector(ctx *cmdctx.Ctx) (ssoFileSelector, error) {
	// Split only the registry. The artifact identifier itself can be scoped.
	registry, name, _ := strings.Cut(ctx.Id, "/")
	s := ssoFileSelector{
		registry: registry, name: name,
		version:  cmdctx.GetString(ctx.FlagValues, "version"),
		filename: cmdctx.GetString(ctx.FlagValues, "filename"),
		kind:     strings.ToLower(cmdctx.GetString(ctx.FlagValues, "package-type")),
	}
	switch s.kind {
	case "", "generic", "maven", "npm", "python", "nuget", "rpm", "go", "cargo",
		"composer", "conda", "dart", "swift", "debian", "ruby", "puppet", "conan",
		"terraform", "cran", "alpine", "wolfi", "huggingface:model", "huggingface:dataset":
	case "docker", "helm", "oci":
		return s, errors.New("SSO file pull does not implement OCI manifests or layers")
	default:
		return s, fmt.Errorf("unsupported SSO file package type %q", s.kind)
	}
	if !validSSOPath(registry) || !validSSOPath(name) || !validSSOPath(s.version) ||
		strings.Contains(s.version, "/") || !validSSOPath(s.filename) ||
		!filepath.IsLocal(path.Base(s.filename)) {
		return s, errors.New("expected <registry>/<package>, --version and --filename with safe relative paths")
	}
	return s, nil
}

// Keep the CLI JWT on the authenticated API origin. Never retry with an API key.
func pullFileSSO(ctx *cmdctx.Ctx, transport http.RoundTripper) error {
	s, err := ssoSelector(ctx)
	if err != nil {
		return err
	}
	scoped := cmdctx.GetBool(ctx.FlagValues, "sso-scoped-token")
	if scoped && s.kind != "" && s.kind != "generic" {
		return errors.New("--sso-scoped-token only supports Generic packages")
	}
	if len(ctx.Args) != 1 {
		return errors.New("pull artifact requires one destination directory")
	}
	dest := ctx.Args[0]
	if info, err := os.Stat(dest); err != nil || !info.IsDir() {
		return fmt.Errorf("cannot access destination directory %q", dest)
	}
	a := ctx.ScopedAuth()
	if a.AccountID == "" || (a.ProjectID != "" && a.OrgID == "") {
		return errors.New("incomplete SSO account or project scope")
	}
	for _, id := range []string{a.AccountID, a.OrgID, a.ProjectID} {
		if id != "" && (!validSSOPath(id) || strings.Contains(id, "/")) {
			return errors.New("invalid SSO scope")
		}
	}
	if scoped && a.APIUrl != pullGateway {
		return errors.New("--sso-scoped-token requires the Harness SaaS SSO gateway")
	}
	base, err := url.Parse(a.APIUrl)
	if err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return errors.New("SSO download requires an HTTPS API base URL")
	}
	hc := &http.Client{
		Transport:     transport,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	file, err := findSSOFile(ctx, hc, a, s)
	if err != nil {
		return err
	}
	hc.Timeout = 30 * time.Minute
	hc.CheckRedirect = ssoStorageRedirect
	// Only the caller's leaf filename is used on disk. Remote subdirectories
	// never become local paths, even if the destination contains symlinks.
	out := filepath.Join(dest, path.Base(s.filename))
	digest, err := ssoDigest(file)
	if err != nil {
		return err
	}
	if scoped {
		if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("expected an unused destination path %q", out)
		}
		// The package endpoint accepts a registry token. The CLI JWT stays
		// on the gateway for metadata, issuance, verification and revocation.
		hc.Timeout = 5 * time.Minute
		return withSSOPullToken(ctx.Context, a, s.registry, transport, func(token string) error {
			return downloadScopedFile(ctx, hc, a.AccountID, s.registry, file.Path, token, out, digest)
		})
	}
	q := url.Values{
		"routingId":           {a.AccountID},
		"account_identifier":  {a.AccountID},
		"registry_identifier": {s.registry},
		"path":                {file.Path},
	}
	// The gateway takes the canonical path as a query value and a flattened display name.
	filename := url.PathEscape(strings.ReplaceAll(file.Name, "/", "_"))
	req, err := ssoFilesRequest(ctx, a, "v2/files/"+filename, q)
	if err != nil {
		return err
	}
	return downloadSSOFile(hc, req, out, digest)
}

type ssoFile struct {
	Name      string
	Path      string
	Checksums []string
}

func ssoFilesRequest(ctx *cmdctx.Ctx, a *auth.ResolvedAuth, route string, q url.Values) (*http.Request, error) {
	if err := auth.CheckAndUpdateAccessToken(a, time.Now()); err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(a.APIUrl, "/") + "/har/api/" + route
	req, err := http.NewRequestWithContext(ctx.Context, http.MethodGet, endpoint+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	a.SetAuthHeader(req)
	req.Header.Set("Accept-Encoding", "identity")
	return req, nil
}

// The list is scoped to a single package and version. Validate known layouts
// without rewriting the canonical path used by the v2 download endpoint.
func (s ssoFileSelector) matches(f ssoFile) bool {
	p := strings.TrimPrefix(f.Path, "/")
	if !validSSOPath(p) || f.Name == "" || !strings.HasSuffix("/"+p, "/"+s.filename) {
		return false
	}
	// A registry may return a nested Name, a basename, or the full node path.
	if f.Name != s.filename && f.Name != path.Base(s.filename) && strings.TrimPrefix(f.Name, "/") != p {
		return false
	}
	prefix := strings.TrimSuffix(p, "/"+s.filename)
	standard := s.name + "/" + s.version
	if prefix == standard {
		return true
	}
	if s.kind == "" || s.kind == "maven" {
		group, artifact, ok := strings.Cut(s.name, ":")
		if ok && prefix == strings.ReplaceAll(group, ".", "/")+"/"+artifact+"/"+s.version {
			return true
		}
	}
	if (s.kind == "" || s.kind == "go") && prefix == s.name+"/@v/"+s.version {
		return true
	}
	if (s.kind == "" || s.kind == "cargo") && prefix == "crates/"+standard {
		return true
	}
	if s.kind == "" || s.kind == "rpm" {
		// RPM versions are [epoch:]version-release.arch.
		if i := strings.LastIndexByte(s.version, '.'); i > 0 {
			v, arch := s.version[:i], s.version[i+1:]
			epoch, release, hasEpoch := strings.Cut(v, ":")
			if hasEpoch {
				v, arch = release, arch+"/"+epoch
			}
			if prefix == s.name+"/"+v+"/"+arch {
				return true
			}
		}
	}
	if subtype, ok := strings.CutPrefix(s.kind, "huggingface:"); ok {
		return prefix == subtype+"/"+standard
	}
	// Other file-backed formats can store files under opaque platform-specific
	// prefixes. Require the exact Name from this version, never a basename guess.
	switch s.kind {
	case "composer", "conda", "dart", "swift", "debian", "ruby", "puppet", "conan",
		"terraform", "cran", "alpine", "wolfi":
		return f.Name == s.filename
	}
	return false
}

// Use the same metadata as "list artifact_file". Never execute downloadCommand
// or pass credentials to a URL supplied in the file listing.
func findSSOFile(ctx *cmdctx.Ctx, hc *http.Client, a *auth.ResolvedAuth, s ssoFileSelector) (ssoFile, error) {
	parts := strings.Split(s.name, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	scope := scopePath(url.PathEscape(a.AccountID), url.PathEscape(a.OrgID), url.PathEscape(a.ProjectID))
	route := fmt.Sprintf("v1/registry/%s/%s/+/artifact/%s/+/version/%s/files",
		scope, url.PathEscape(s.registry), strings.Join(parts, "/"), url.PathEscape(s.version))
	const pageSize, maxPages = 20, 1000
	q := url.Values{"accountIdentifier": {a.AccountID}, "size": {strconv.Itoa(pageSize)}}
	if subtype, ok := strings.CutPrefix(s.kind, "huggingface:"); ok {
		q.Set("artifact_type", subtype)
	}
	var match ssoFile
	seen := 0
	for page := 0; ; page++ {
		if page >= maxPages {
			return ssoFile{}, errors.New("SSO metadata page limit reached before listing completed")
		}
		q.Set("page", strconv.Itoa(page))
		req, err := ssoFilesRequest(ctx, a, route, q)
		if err != nil {
			return ssoFile{}, err
		}
		resp, err := hc.Do(req)
		if err != nil {
			return ssoFile{}, fmt.Errorf("SSO metadata request: %w", err)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return ssoFile{}, fmt.Errorf("SSO metadata: HTTP %d", resp.StatusCode)
		}
		var result struct {
			Data struct {
				Files     []ssoFile
				PageIndex *int
				PageCount int
				ItemCount int
			}
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&result)
		resp.Body.Close()
		if err != nil {
			return ssoFile{}, fmt.Errorf("decoding SSO file list: %w", err)
		}
		d := result.Data
		seen += len(d.Files)
		// An unnumbered, short first page can be the whole list. Never
		// interpret a full page as complete without a count, or accept a
		// continuation if the server did not confirm which page it returned.
		if len(d.Files) >= pageSize && d.PageCount <= 0 && d.ItemCount <= 0 {
			return ssoFile{}, errors.New("full SSO metadata page lacks continuation information")
		}
		if page > 0 && d.PageIndex == nil {
			return ssoFile{}, errors.New("SSO metadata continuation lacks a page index")
		}
		more := page+1 < d.PageCount || seen < d.ItemCount
		if (d.PageIndex != nil && *d.PageIndex != page) || (more && len(d.Files) == 0) ||
			(d.PageCount > 0 && page >= d.PageCount) || (d.ItemCount > 0 && seen > d.ItemCount) {
			return ssoFile{}, errors.New("inconsistent SSO metadata pagination")
		}
		for _, f := range d.Files {
			if !s.matches(f) {
				continue
			}
			if match.Path != "" {
				return ssoFile{}, errors.New("ambiguous artifact file")
			}
			match = f
		}
		if !more {
			break
		}
	}
	if match.Path == "" {
		return ssoFile{}, fmt.Errorf("no matching file %q in metadata for %s@%s", s.filename, s.name, s.version)
	}
	return match, nil
}

var ssoStorageS3Host = regexp.MustCompile(`^([a-z0-9.-]+\.)?s3([.-][a-z0-9-]+)?\.amazonaws\.com$`)

// The API gateway uses 302 and the Generic package endpoint uses 307.
// Only follow one signed HTTPS storage redirect, stripping all CLI headers.
func ssoStorageRedirect(req *http.Request, via []*http.Request) error {
	u := req.URL
	host := strings.ToLower(u.Hostname())
	if len(via) != 1 || req.Response == nil ||
		(req.Response.StatusCode != http.StatusFound && req.Response.StatusCode != http.StatusTemporaryRedirect) ||
		u.Scheme != "https" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return http.ErrUseLastResponse
	}
	gcs := host == "storage.googleapis.com" || strings.HasSuffix(host, ".storage.googleapis.com")
	s3 := ssoStorageS3Host.MatchString(host)
	azure := strings.HasSuffix(host, ".blob.core.windows.net")
	q := u.Query()
	if !(gcs && (q.Get("X-Goog-Signature") != "" || (q.Get("GoogleAccessId") != "" && q.Get("Signature") != "")) ||
		s3 && q.Get("X-Amz-Signature") != "" || azure && q.Get("sig") != "") {
		return http.ErrUseLastResponse
	}
	req.Header = http.Header{"Accept-Encoding": {"identity"}}
	return nil
}

func ssoDigest(f ssoFile) (string, error) {
	var expected string
	for _, checksum := range f.Checksums {
		algorithm, digest, ok := strings.Cut(checksum, ":")
		if ok && strings.EqualFold(strings.TrimSpace(algorithm), "SHA-256") {
			if expected != "" || strings.TrimSpace(digest) == "" {
				return "", errors.New("missing or ambiguous SHA-256 digest")
			}
			expected = strings.TrimSpace(digest)
		}
	}
	if sum, err := hex.DecodeString(expected); err != nil || len(sum) != sha256.Size {
		return "", errors.New("registry did not supply a valid SHA-256 digest")
	}
	return expected, nil
}

func downloadScopedFile(ctx *cmdctx.Ctx, hc *http.Client, account, registry, filePath, token, out, digest string) error {
	subpath := registry + "/files/" + strings.TrimPrefix(filePath, "/")
	endpoint, err := buildPkgURL(hbase.DefaultRegistryURL, account, subpath)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx.Context, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("x-api-key", token)
	auth.SetAccountHeader(req, account)
	req.Header.Set("Accept-Encoding", "identity")
	return downloadSSOFile(hc, req, out, digest)
}

func downloadSSOFile(hc *http.Client, req *http.Request, out, expected string) error {
	resp, err := hc.Do(req)
	if err != nil {
		if req.Context().Err() != nil {
			return req.Context().Err()
		}
		return errors.New("SSO file download failed during transport")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("SSO file download: HTTP %d", resp.StatusCode)
	}
	tmp, err := os.CreateTemp(filepath.Dir(out), ".harness-pull-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, h), resp.Body)
	closeErr := tmp.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if !strings.EqualFold(expected, hex.EncodeToString(h.Sum(nil))) {
		return errors.New("SSO file download failed SHA-256 verification")
	}
	// Publish only a verified file. Linking the completed temporary file
	// fails atomically if the destination exists, including a dangling symlink.
	if err := os.Link(tmp.Name(), out); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("destination %q already exists: %w", out, os.ErrExist)
		}
		return fmt.Errorf("publishing verified artifact: %w", err)
	}
	fmt.Fprintf(os.Stderr, "Saved %s (%d bytes, SHA-256 verified)\n", out, n)
	return nil
}
