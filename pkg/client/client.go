// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/hlog"
	"github.com/harness/cli/v3/pkg/httpclient"
)

// DoWithProxyCheck fails on an unparseable proxy env var, which http.ProxyFromEnvironment would silently ignore.
func DoWithProxyCheck(hc *http.Client, req *http.Request) (*http.Response, error) {
	return httpclient.DoWithProxyCheck(hc, req)
}

func networkError(err error, apiURL string) error {
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return fmt.Errorf("cannot reach %s — host not found. Check the API URL in your profile.", apiURL)
	}
	var uerr *url.Error
	if errors.As(err, &uerr) {
		return uerr.Err
	}
	return err
}

func isHTML(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	prefix := strings.ToLower(string(body[:min(len(body), 100)]))
	return body[0] == '<' || strings.Contains(prefix, "<!doctype") || strings.Contains(prefix, "<html")
}

func APIErrorMessage(status int, body []byte) string {
	if isHTML(body) {
		switch status {
		case 401:
			return "Unauthorized — API key is invalid or expired. Verify your token with 'harness auth status'."
		case 403:
			return "Forbidden — access denied. Check your account ID, RBAC permissions, or network restrictions."
		default:
			return "Harness returned an HTML page (possible redirect, proxy, or WAF). Check your API URL and credentials."
		}
	}
	// Try to extract a message from JSON
	var parsed struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &parsed) == nil && parsed.Message != "" {
		return parsed.Message
	}
	if len(body) > 200 {
		return string(body[:200]) + "..."
	}
	return string(body)
}

// logCorrelationIDs debug-logs server-side IDs (the X-Harness-Trace-Id header and
// the correlationId field of a JSON error body) so a CLI run can be matched to
// server logs. Best effort: it never returns an error and never reads or consumes
// a response body. Pass body only when it is already in memory (nil for streams).
func logCorrelationIDs(method, path string, h http.Header, body []byte) {
	traceID, correlationID := extractCorrelationIDs(h, body)
	if traceID == "" && correlationID == "" {
		return
	}
	args := []any{}
	if traceID != "" {
		args = append(args, "trace_id", traceID)
	}
	if correlationID != "" {
		args = append(args, "correlation_id", correlationID)
	}
	hlog.Debug("server correlation ids "+method+" "+path, args...)
}

// extractCorrelationIDs returns the trace ID from the response header and the
// correlationId from a JSON body, either of which may be empty.
func extractCorrelationIDs(h http.Header, body []byte) (traceID, correlationID string) {
	traceID = h.Get("X-Harness-Trace-Id")
	// Cheap pre-check: valid JSON containing the field must contain this key
	// verbatim, so skip the parse otherwise. Invalid JSON fails fast in Unmarshal.
	if bytes.Contains(body, []byte(`"correlationId"`)) {
		var parsed struct {
			CorrelationID string `json:"correlationId"`
		}
		if json.Unmarshal(body, &parsed) == nil {
			correlationID = parsed.CorrelationID
		}
	}
	return traceID, correlationID
}

// APIError is a non-2xx response from the Harness API. Error() keeps the short
// "API error <status>: <message>" form that callers match on; the full request and
// response are logged at debug level.
type APIError struct {
	Status int
	Msg    string
	Method string
	URL    string
	Header http.Header
	Body   []byte
}

func (e *APIError) Error() string {
	return fmt.Sprintf("API error %d: %s", e.Status, e.Msg)
}

func redactHeaders(h http.Header) http.Header {
	out := h.Clone()
	for _, k := range []string{"Set-Cookie", "Authorization"} {
		if out.Get(k) != "" {
			out.Set(k, "[redacted]")
		}
	}
	return out
}

// BodyFunc rewrites a request body just before it is sent. It receives the body
// round-tripped through JSON (maps are map[string]any, numbers are float64).
type BodyFunc func(body any) (any, error)

// Request describes a single HTTP request to the Harness API.
type Request struct {
	Method      string
	Path        string
	QueryParams map[string]string
	// Body is always fully materialized: string → sent as-is with BodyContentType;
	// any other type → JSON-marshaled, BodyContentType defaults to "application/json".
	Body            any
	BodyContentType string
	// BodyStream, when non-nil, is sent as the raw body instead of Body. It is read at
	// most once, so a request with a stream body is not retried or replayed.
	BodyStream io.Reader
	// BodyFn, when non-nil, rewrites a JSON Body after it is assembled and before it is
	// marshaled. It requires a non-string Body and no BodyStream.
	BodyFn BodyFunc
	// BodyLength is the byte length of BodyStream, sent as Content-Length.
	BodyLength int64
	Headers    map[string]string
	// NoAccountID, when true, omits the accountIdentifier query param for this request.
	NoAccountID bool
	// Sensitive suppresses request-body diagnostics, sanitizes errors, and refuses redirects.
	// Only plain JSON values are accepted; transforms, streams, and SSO refresh are unsupported.
	Sensitive bool
}

// Client makes authenticated HTTP requests to the Harness API.
type Client struct {
	ctx        context.Context
	resolved   *auth.ResolvedAuth
	http       *http.Client
	previewOut io.Writer
	cliCommand string // value for X-CLI-Command header; "completion" for completion requests
	sensitive  bool
	// NoAccountID, when true, omits the accountIdentifier query param from every
	// request made by this Client. Set by callers that build requests via the
	// Get/Post/Put/Delete/etc. shorthand methods, which don't accept per-request options.
	NoAccountID bool
}

func (c *Client) isSensitive(r Request) bool {
	return c.sensitive || r.Sensitive
}

// New creates a Client from a command context.
func New(cc *cmdctx.Ctx) *Client {
	parts := []string{}
	if cc.Verb != "" {
		parts = append(parts, cc.Verb)
	}
	if cc.Noun != "" {
		parts = append(parts, cc.Noun)
	}
	cmd := strings.Join(parts, " ")
	if cc.IsCompletion {
		cmd = "completion"
	}
	return &Client{
		ctx:        cc.Context,
		resolved:   cc.Auth,
		http:       &http.Client{Timeout: 30 * time.Second},
		previewOut: cc.RequestPreview,
		cliCommand: cmd,
		sensitive:  cc.SensitiveHTTP,
	}
}

// NewWithAuth creates a Client from a bare context and resolved auth, with no
// CLI command metadata. Used for pre-command flows like login that have no Ctx.
func NewWithAuth(ctx context.Context, resolved *auth.ResolvedAuth) *Client {
	return &Client{
		ctx:      ctx,
		resolved: resolved,
		http:     &http.Client{Timeout: 30 * time.Second},
	}
}

// Get performs a GET request.
func (c *Client) Get(path string, queryParams map[string]string) (any, http.Header, error) {
	return c.do("GET", path, queryParams, nil)
}

// Post performs a POST request with an optional JSON body.
func (c *Client) Post(path string, queryParams map[string]string, body any) (any, http.Header, error) {
	return c.do("POST", path, queryParams, body)
}

// Put performs a PUT request with an optional JSON body.
func (c *Client) Put(path string, queryParams map[string]string, body any) (any, http.Header, error) {
	return c.do("PUT", path, queryParams, body)
}

// Delete performs a DELETE request.
func (c *Client) Delete(path string, queryParams map[string]string) (any, http.Header, error) {
	return c.do("DELETE", path, queryParams, nil)
}

// DeleteWithBody performs a DELETE request with a JSON body.
func (c *Client) DeleteWithBody(path string, queryParams map[string]string, body any) (any, http.Header, error) {
	return c.do("DELETE", path, queryParams, body)
}

// PostRaw performs a POST request with a raw string body and explicit Content-Type.
func (c *Client) PostRaw(path string, queryParams map[string]string, body, contentType string) (any, http.Header, error) {
	return c.DoRequest(Request{Method: "POST", Path: path, QueryParams: queryParams, Body: body, BodyContentType: contentType})
}

// PutRaw performs a PUT request with a raw string body and explicit Content-Type.
func (c *Client) PutRaw(path string, queryParams map[string]string, body, contentType string) (any, http.Header, error) {
	return c.DoRequest(Request{Method: "PUT", Path: path, QueryParams: queryParams, Body: body, BodyContentType: contentType})
}

// Patch performs a PATCH request with an optional JSON body.
func (c *Client) Patch(path string, queryParams map[string]string, body any) (any, http.Header, error) {
	return c.do("PATCH", path, queryParams, body)
}

// PatchRaw performs a PATCH request with a raw string body and explicit Content-Type.
func (c *Client) PatchRaw(path string, queryParams map[string]string, body, contentType string) (any, http.Header, error) {
	return c.DoRequest(Request{Method: "PATCH", Path: path, QueryParams: queryParams, Body: body, BodyContentType: contentType})
}

// DoRequest executes a Request and returns the decoded JSON response body, response headers, and any error.
// If Body is a string, it is sent as-is using BodyContentType. Otherwise Body is JSON-marshaled and
// BodyContentType defaults to "application/json". Extra per-request headers may be set via Headers.
func (c *Client) DoRequest(r Request) (_ any, _ http.Header, resultErr error) {
	sensitive := c.isSensitive(r)
	if sensitive {
		defer func() { resultErr = SanitizeSensitiveError(resultErr) }()
	}
	req, u, err := c.buildRequest(r)
	if err != nil {
		return nil, nil, err
	}
	if err := c.previewRequest(req, sensitive); err != nil {
		return nil, nil, err
	}

	start := time.Now()
	var resp *http.Response
	if sensitive {
		hc := *c.http
		transport := hc.Transport
		if transport == nil {
			transport = http.DefaultTransport
		}
		hc.Transport = noRedirectTransport{transport}
		hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err = httpclient.DoWithProxyCheckQuiet(&hc, req)
	} else {
		resp, err = DoWithProxyCheck(c.http, req)
	}
	elapsed := time.Since(start).Milliseconds()
	if err != nil {
		if sensitive {
			hlog.Info("sensitive API request failed", "ms", elapsed)
			return nil, nil, err
		}
		nerr := networkError(err, c.resolved.APIUrl)
		hlog.Info(r.Method+" "+u.Path, "ms", elapsed, "error", nerr)
		return nil, nil, fmt.Errorf("API request failed: %w", nerr)
	}
	defer resp.Body.Close()
	if sensitive {
		hlog.Info("sensitive API request", "status", resp.StatusCode, "ms", elapsed)
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, nil, &APIError{Status: resp.StatusCode, Msg: "response body omitted"}
		}
	} else {
		hlog.Info(r.Method+" "+u.Path, "status", resp.StatusCode, "ms", elapsed, "url", u.String(), "jwt", c.resolved.AuthType == auth.AuthTypeSSO)
	}

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("reading API response: %w", err)
	}
	if !sensitive {
		logCorrelationIDs(r.Method, u.Path, resp.Header, respBody)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		apiErr := &APIError{
			Status: resp.StatusCode,
			Msg:    APIErrorMessage(resp.StatusCode, respBody),
			Method: r.Method,
			URL:    u.String(),
			Header: resp.Header,
			Body:   respBody,
		}
		hlog.Debug("API error", "status", apiErr.Status, "method", apiErr.Method, "url", apiErr.URL,
			"headers", redactHeaders(apiErr.Header), "body", string(apiErr.Body))
		return nil, resp.Header, apiErr
	}
	if len(respBody) == 0 {
		return nil, resp.Header, nil
	}
	var result any
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, nil, fmt.Errorf("malformed API response: %w", err)
	}
	return result, resp.Header, nil
}

type noRedirectTransport struct{ http.RoundTripper }

func (t noRedirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(req)
	if err != nil || resp == nil || resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return resp, err
	}
	// net/http parses Location before CheckRedirect, so even malformed locations must be hidden.
	redacted := *resp
	redacted.Header = resp.Header.Clone()
	redacted.Header.Del("Location")
	return &redacted, nil
}

// DoTransform is DoRequest with fn set as the request's BodyFn.
func (c *Client) DoTransform(r Request, fn BodyFunc) (any, http.Header, error) {
	r.BodyFn = fn
	return c.DoRequest(r)
}

// DoRaw executes a Request and returns the raw *http.Response. The caller is responsible
// for closing resp.Body. Sensitive requests are rejected; use DoRequest instead.
func (c *Client) DoRaw(r Request) (*http.Response, error) {
	if c.isSensitive(r) {
		return nil, ErrSensitiveRawUnsupported
	}
	req, u, err := c.buildRequest(r)
	if err != nil {
		return nil, err
	}
	if err := c.previewRequest(req, false); err != nil {
		return nil, err
	}
	resp, err := DoWithProxyCheck(c.http, req)
	if err != nil {
		nerr := networkError(err, c.resolved.APIUrl)
		hlog.Info(r.Method+" "+u.Path, "error", nerr)
		return nil, fmt.Errorf("API request failed: %w", nerr)
	}
	hlog.Info(r.Method+" "+u.Path, "status", resp.StatusCode, "url", u.String(), "jwt", c.resolved.AuthType == auth.AuthTypeSSO)
	logCorrelationIDs(r.Method, u.Path, resp.Header, nil)
	return resp, nil
}

// DoStream executes a Request using a long-lived HTTP client suitable for streaming responses
// (e.g. SSE). The caller closes resp.Body. Sensitive requests are rejected.
func (c *Client) DoStream(r Request, timeout time.Duration) (*http.Response, error) {
	if c.isSensitive(r) {
		return nil, ErrSensitiveRawUnsupported
	}
	req, u, err := c.buildRequest(r)
	if err != nil {
		return nil, err
	}
	if err := c.previewRequest(req, false); err != nil {
		return nil, err
	}
	hc := &http.Client{Timeout: timeout}
	resp, err := DoWithProxyCheck(hc, req)
	if err != nil {
		nerr := networkError(err, c.resolved.APIUrl)
		hlog.Info(r.Method+" "+u.Path, "error", nerr)
		return nil, fmt.Errorf("API request failed: %w", nerr)
	}
	hlog.Info(r.Method+" "+u.Path, "status", resp.StatusCode, "url", u.String(), "jwt", c.resolved.AuthType == auth.AuthTypeSSO)
	logCorrelationIDs(r.Method, u.Path, resp.Header, nil)
	return resp, nil
}

var ErrRequestPreviewed = errors.New("request previewed")

// ErrSensitiveRawUnsupported prevents raw responses from bypassing error-body protection.
var ErrSensitiveRawUnsupported = errors.New("sensitive requests do not support raw or streaming responses")

// ErrSensitiveHooksUnsupported indicates that a request uses an untrusted callback or strategy.
var ErrSensitiveHooksUnsupported = errors.New("sensitive requests do not support custom hooks or mutation strategies")

// ErrSensitiveBodyUnsupported indicates that a body can invoke caller-supplied code.
var ErrSensitiveBodyUnsupported = errors.New("sensitive requests require plain JSON data or strings")

// ErrSensitiveSSORefreshUnsupported prevents an SSO refresh from bypassing the policy.
var ErrSensitiveSSORefreshUnsupported = errors.New("sensitive requests cannot refresh SSO credentials; refresh them first")

// ErrSensitiveAPIURLInvalid indicates that the API base URL is unsafe for a sensitive request.
var ErrSensitiveAPIURLInvalid = errors.New("invalid API base URL for sensitive request")

// ErrSensitiveRequestPathInvalid indicates an unsafe request path.
var ErrSensitiveRequestPathInvalid = errors.New("invalid path for sensitive request")

var sensitiveErrors = []error{
	ErrSensitiveRawUnsupported,
	ErrSensitiveHooksUnsupported,
	ErrSensitiveBodyUnsupported,
	ErrSensitiveSSORefreshUnsupported,
	ErrSensitiveAPIURLInvalid,
	ErrSensitiveRequestPathInvalid,
}

// SanitizeSensitiveError removes arbitrary causes while retaining status and cancellation.
func SanitizeSensitiveError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrRequestPreviewed) {
		return ErrRequestPreviewed
	}
	for _, safe := range sensitiveErrors {
		if errors.Is(err, safe) {
			return safe
		}
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		return &APIError{Status: apiErr.Status, Msg: "response body omitted"}
	}
	var timeout *cmdctx.TimeoutError
	if errors.As(err, &timeout) && timeout != nil {
		return &cmdctx.TimeoutError{Secs: timeout.Secs}
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, cause) {
			return fmt.Errorf("sensitive API request failed: %w", cause)
		}
	}
	return errors.New("sensitive API request failed")
}

func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	return false
}

func (c *Client) previewRequest(req *http.Request, sensitive bool) error {
	if c.previewOut == nil || isSafeMethod(req.Method) {
		return nil
	}
	if sensitive {
		if _, err := io.WriteString(c.previewOut, "Sensitive request (body omitted)\n"); err != nil {
			return err
		}
		return ErrRequestPreviewed
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "%s %s\n", req.Method, req.URL.String())
	if req.Body != nil && req.GetBody == nil {
		fmt.Fprintf(&out, "<binary %d bytes>\n", req.ContentLength)
	} else if req.Body != nil {
		body, err := req.GetBody()
		if err != nil {
			return fmt.Errorf("reading request preview: %w", err)
		}
		defer body.Close()
		data, err := io.ReadAll(body)
		if err != nil {
			return fmt.Errorf("reading request preview: %w", err)
		}
		if len(data) > 0 {
			var pretty bytes.Buffer
			if json.Indent(&pretty, data, "", "  ") == nil {
				data = pretty.Bytes()
			}
			out.Write(data)
			out.WriteByte('\n')
		}
	}
	if _, err := c.previewOut.Write(out.Bytes()); err != nil {
		return fmt.Errorf("writing request preview: %w", err)
	}
	return ErrRequestPreviewed
}

func decodeMultiParam(v string) ([]string, bool) {
	rest, ok := strings.CutPrefix(v, hbase.MultiParamPrefix)
	if !ok {
		return nil, false
	}
	var values []string
	if err := json.Unmarshal([]byte(rest), &values); err != nil {
		return nil, false
	}
	return values, true
}

// buildRequest prepares an authenticated *http.Request from r, including token refresh.
func (c *Client) buildRequest(r Request) (*http.Request, *url.URL, error) {
	sensitive := c.isSensitive(r)
	var u *url.URL
	if sensitive {
		if !validSensitiveAPIURL(c.resolved.APIUrl) {
			return nil, nil, ErrSensitiveAPIURLInvalid
		}
		if !validSensitiveRequestPath(r.Path) {
			return nil, nil, ErrSensitiveRequestPathInvalid
		}
		base, _ := url.Parse(c.resolved.APIUrl)
		joined, err := url.Parse(auth.JoinAPIURL(strings.TrimRight(c.resolved.APIUrl, "/"), r.Path))
		if err != nil || joined.Scheme != base.Scheme || joined.Host != base.Host || joined.User != nil {
			return nil, nil, ErrSensitiveRequestPathInvalid
		}
		u = joined
		if r.BodyFn != nil {
			return nil, nil, ErrSensitiveHooksUnsupported
		}
		if r.BodyStream != nil {
			return nil, nil, ErrSensitiveBodyUnsupported
		}
		if err := ValidateSensitiveValue(r.Body); err != nil {
			return nil, nil, err
		}
	}
	// A previewed write must not refresh SSO credentials as a side effect.
	if c.previewOut == nil || isSafeMethod(r.Method) {
		now := time.Now()
		if sensitive && c.resolved.AuthType == auth.AuthTypeSSO && strings.HasPrefix(c.resolved.Source, "profile:") && auth.IsAccessTokenExpiringSoon(c.resolved.SSOToken, now) {
			return nil, nil, ErrSensitiveSSORefreshUnsupported
		}
		if err := auth.CheckAndUpdateAccessToken(c.resolved, now); err != nil {
			return nil, nil, err
		}
	}

	if !sensitive {
		var err error
		u, err = url.Parse(auth.JoinAPIURL(c.resolved.APIUrl, r.Path))
		if err != nil {
			return nil, nil, fmt.Errorf("building URL: %w", err)
		}
	}
	q := u.Query()
	if !r.NoAccountID && !c.NoAccountID {
		q.Set("accountIdentifier", c.resolved.AccountID)
	}
	for k, v := range r.QueryParams {
		if values, ok := decodeMultiParam(v); ok {
			q.Del(k)
			for _, item := range values {
				q.Add(k, item)
			}
		} else if v != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()

	body := r.Body
	if r.BodyFn != nil {
		var err error
		if body, err = applyBodyFn(r); err != nil {
			return nil, nil, err
		}
	}

	var bodyReader io.Reader
	contentType := r.BodyContentType
	if r.BodyStream != nil {
		bodyReader = r.BodyStream
		if !sensitive {
			hlog.Debug(r.Method+" "+u.Path, "body_stream_bytes", r.BodyLength)
		}
	} else if body != nil {
		if s, ok := body.(string); ok {
			bodyReader = strings.NewReader(s)
			if !sensitive {
				hlog.Debug(r.Method + " " + u.Path)
			}
		} else {
			b, err := json.Marshal(body)
			if err != nil {
				return nil, nil, fmt.Errorf("encoding API request body: %w", err)
			}
			if !sensitive {
				hlog.Debug(r.Method+" "+u.Path, "body_bytes", len(b), "body", string(b))
			}
			bodyReader = strings.NewReader(string(b))
			if contentType == "" {
				contentType = "application/json"
			}
		}
	} else if !sensitive {
		hlog.Debug(r.Method + " " + u.Path)
	}

	req, err := http.NewRequestWithContext(c.ctx, r.Method, u.String(), bodyReader)
	if err != nil {
		return nil, nil, fmt.Errorf("creating API request: %w", err)
	}
	req.Header.Set("X-Harness-CLI-Request", hbase.Version)
	req.Header.Set("X-Harness-CLI-Run-ID", hbase.RunID)
	if c.cliCommand != "" {
		req.Header.Set("X-CLI-Command", c.cliCommand)
	}
	if r.BodyStream != nil {
		req.ContentLength = r.BodyLength
		req.GetBody = nil
		if r.BodyLength == 0 {
			req.Body = http.NoBody
		}
	}
	c.resolved.SetAuthHeader(req)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range r.Headers {
		req.Header.Set(k, v)
	}
	return req, u, nil
}

func validSensitiveAPIURL(base string) bool {
	if strings.ContainsAny(base, "?#") {
		return false
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Opaque != "" || u.Hostname() == "" || u.User != nil || strings.Contains(u.EscapedPath(), "%") {
		return false
	}
	for _, escaped := range strings.Split(u.EscapedPath(), "/") {
		part, err := url.PathUnescape(escaped)
		if err != nil || part == "." || part == ".." || strings.ContainsAny(part, "/\\%") || !utf8.ValidString(part) || strings.IndexFunc(part, unicode.IsControl) >= 0 {
			return false
		}
	}
	return true
}

func validSensitiveRequestPath(path string) bool {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "?#\\") {
		return false
	}
	u, err := url.ParseRequestURI(path)
	if err != nil || u.Scheme != "" || u.Host != "" || !utf8.ValidString(u.Path) || strings.Contains(u.Path, "\\") || strings.IndexFunc(u.Path, unicode.IsControl) >= 0 {
		return false
	}
	for _, part := range strings.Split(u.Path, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

// ValidateSensitiveValue rejects values that can execute caller-supplied code during encoding or evaluation.
func ValidateSensitiveValue(value any) error {
	if !isPlainJSONValue(reflect.ValueOf(value), 0) {
		return ErrSensitiveBodyUnsupported
	}
	return nil
}

// isPlainJSONValue rejects executable marshalers and bounds recursion for cyclic values.
func isPlainJSONValue(v reflect.Value, depth int) bool {
	if !v.IsValid() {
		return true
	}
	if depth > 100 {
		return false
	}
	if v.Kind() == reflect.Interface {
		if v.IsNil() {
			return true
		}
		return isPlainJSONValue(v.Elem(), depth+1)
	}
	t := v.Type()
	if t.NumMethod() != 0 || reflect.PointerTo(t).NumMethod() != 0 {
		return false
	}
	switch v.Kind() {
	case reflect.Bool, reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return true
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			if !isPlainJSONValue(v.Index(i), depth+1) {
				return false
			}
		}
		return true
	case reflect.Map:
		if t.Key().Kind() != reflect.String || !isPlainJSONValue(reflect.Zero(t.Key()), depth+1) {
			return false
		}
		iter := v.MapRange()
		for iter.Next() {
			if !isPlainJSONValue(iter.Value(), depth+1) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func applyBodyFn(r Request) (any, error) {
	if r.BodyStream != nil || r.Body == nil {
		return nil, errors.New("BodyFn requires a JSON body")
	}
	if _, isString := r.Body.(string); isString {
		return nil, errors.New("BodyFn requires a JSON body")
	}
	raw, err := json.Marshal(r.Body)
	if err != nil {
		return nil, fmt.Errorf("encoding API request body: %w", err)
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return nil, fmt.Errorf("decoding API request body: %w", err)
	}
	out, err := r.BodyFn(generic)
	if err != nil {
		return nil, fmt.Errorf("transforming request body: %w", err)
	}
	if out == nil {
		return nil, errors.New("BodyFn returned a nil body")
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encoding transformed request body: %w", err)
	}
	// RawMessage is not a string, so a transformed JSON string never takes the raw-string path.
	return json.RawMessage(b), nil
}

func (c *Client) do(method, path string, queryParams map[string]string, body any) (any, http.Header, error) {
	return c.DoRequest(Request{Method: method, Path: path, QueryParams: queryParams, Body: body})
}
