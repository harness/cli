// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/exprenv"
	"github.com/harness/cli/v3/pkg/hbase"
)

func testClient(apiURL string) *Client {
	return &Client{
		ctx: context.Background(),
		resolved: &auth.ResolvedAuth{
			APIUrl:    apiURL,
			AccountID: "acct",
			AuthType:  auth.AuthTypePAT,
			PATToken:  "pat.test",
		},
		http: &http.Client{},
	}
}

func TestBuildRequest_AccountIdentifier(t *testing.T) {
	tests := []struct {
		name           string
		reqNoAccountID bool
		clientNoAcctID bool
		wantPresent    bool
	}{
		{name: "default_present", wantPresent: true},
		{name: "request_suppressed", reqNoAccountID: true, wantPresent: false},
		{name: "client_suppressed", clientNoAcctID: true, wantPresent: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := testClient("https://example.test")
			c.NoAccountID = tc.clientNoAcctID
			req, u, err := c.buildRequest(Request{Method: "GET", Path: "/items", NoAccountID: tc.reqNoAccountID})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			_ = req
			got := u.Query().Get("accountIdentifier") != ""
			if got != tc.wantPresent {
				t.Fatalf("accountIdentifier present = %v, want %v (query=%q)", got, tc.wantPresent, u.RawQuery)
			}
		})
	}
}

func TestBuildRequest_PipelineHeadersReplaceNormalAuthHeader(t *testing.T) {
	c := testClient("https://example.test")
	c.resolved.Headers = map[string]string{"x-api-key": "CIManager tok123"}

	req, _, err := c.buildRequest(Request{Method: "GET", Path: "/items"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := req.Header.Get("x-api-key"); got != "CIManager tok123" {
		t.Errorf("x-api-key = %q, want %q", got, "CIManager tok123")
	}
	if got := req.Header.Get("Authorization"); got != "" {
		t.Errorf("Authorization = %q, want empty — pipeline headers must fully replace, not stack", got)
	}
}

func TestDoRequest_AccountIdentifierOmittedOnWire(t *testing.T) {
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := testClient(srv.URL)
	c.NoAccountID = true
	if _, _, err := c.DoRequest(Request{Method: "GET", Path: "/items"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := gotQuery.Get("accountIdentifier"); got != "" {
		t.Fatalf("accountIdentifier = %q, want empty", got)
	}
}

func TestDoRaw_NoRedirectIsOptIn(t *testing.T) {
	var redirectRequests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirectRequests.Add(1)
		_, _ = w.Write([]byte("final response"))
	}))
	defer target.Close()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.URL+"/final")
		w.WriteHeader(http.StatusFound)
		_, _ = w.Write([]byte("original response"))
	}))
	defer server.Close()

	c := testClient(server.URL)
	c.http.Timeout = 5 * time.Second
	var redirectChecks atomic.Int32
	c.http.CheckRedirect = func(*http.Request, []*http.Request) error {
		redirectChecks.Add(1)
		return nil
	}

	resp, err := c.DoRaw(Request{Method: http.MethodGet, Path: "/redirect", NoRedirect: true})
	if err != nil {
		t.Fatalf("DoRaw with NoRedirect: %v", err)
	}
	body, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		t.Fatalf("read original response: %v", readErr)
	}
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != target.URL+"/final" || string(body) != "original response" {
		t.Fatalf("response = status %d, location %q, body %q; want original 302 response", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	if redirectRequests.Load() != 0 || redirectChecks.Load() != 0 {
		t.Fatalf("redirect target requests = %d, configured redirect checks = %d; want 0 and 0", redirectRequests.Load(), redirectChecks.Load())
	}
	if c.http.Timeout != 5*time.Second {
		t.Fatalf("configured client timeout = %s, want 5s", c.http.Timeout)
	}

	resp, err = c.DoRaw(Request{Method: http.MethodGet, Path: "/redirect"})
	if err != nil {
		t.Fatalf("DoRaw without NoRedirect: %v", err)
	}
	body, readErr = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		t.Fatalf("read followed response: %v", readErr)
	}
	if resp.StatusCode != http.StatusOK || string(body) != "final response" {
		t.Fatalf("default response = status %d, body %q; want followed 200 response", resp.StatusCode, body)
	}
	if redirectRequests.Load() != 1 || redirectChecks.Load() != 1 {
		t.Fatalf("redirect target requests = %d, configured redirect checks = %d; want 1 and 1", redirectRequests.Load(), redirectChecks.Load())
	}
}

func TestDoRaw_NoRedirectPreservesMalformedLocation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, err := strconv.Atoi(r.URL.Query().Get("status"))
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Location", r.URL.Query().Get("location"))
		w.WriteHeader(status)
		_, _ = w.Write([]byte("original response"))
	}))
	t.Cleanup(server.Close)
	c := testClient(server.URL)
	for _, status := range []int{301, 302, 303, 307, 308} {
		for _, location := range []string{"http://%zz", "http://[::1", "/bad%escape"} {
			t.Run(http.StatusText(status)+"/"+location, func(t *testing.T) {
				t.Parallel()
				resp, err := c.DoRaw(Request{
					Method: http.MethodGet, Path: "/redirect", NoRedirect: true,
					QueryParams: map[string]string{"status": strconv.Itoa(status), "location": location},
				})
				if err != nil {
					t.Fatalf("DoRaw: %v", err)
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatalf("read response: %v", err)
				}
				if resp.StatusCode != status || resp.Header.Get("Location") != location || string(body) != "original response" {
					t.Fatalf("response = status %d, location %q, body %q; want original %d response", resp.StatusCode, resp.Header.Get("Location"), body, status)
				}
			})
		}
	}
}

func TestDoRaw_NoRedirectPreservesLateTrailers(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusFound} {
		for _, declared := range []bool{false, true} {
			t.Run(strconv.Itoa(status)+"/declared="+strconv.FormatBool(declared), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Location", "/unused")
					if declared {
						w.Header().Set("Trailer", "Final-Result")
					}
					w.WriteHeader(status)
					w.(http.Flusher).Flush()
					_, _ = io.WriteString(w, "body")
					if declared {
						w.Header().Set("Final-Result", "complete")
					} else {
						w.Header().Set(http.TrailerPrefix+"Final-Result", "complete")
					}
				}))
				t.Cleanup(server.Close)
				c := testClient(server.URL)
				c.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
				for _, noRedirect := range []bool{false, true} {
					resp, err := c.DoRaw(Request{Method: http.MethodGet, Path: "/trailers", NoRedirect: noRedirect})
					if err != nil {
						t.Fatal(err)
					}
					_, readErr := io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					if readErr != nil {
						t.Fatal(readErr)
					}
					if resp.StatusCode != status || resp.Header.Get("Location") != "/unused" || resp.Trailer.Get("Final-Result") != "complete" {
						t.Fatalf("NoRedirect=%t: response = status %d, location %q, trailers %v", noRedirect, resp.StatusCode, resp.Header.Get("Location"), resp.Trailer)
					}
				}
			})
		}
	}
}

func TestDoRaw_NoRedirectPreservesCookiesAndProxyTransport(t *testing.T) {
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "")
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "api.example.test" {
			t.Errorf("proxy target = %q, want api.example.test", r.URL.Host)
		}
		for _, name := range []string{"stored", "manual"} {
			if cookie, err := r.Cookie(name); err != nil || cookie.Value != "before" {
				t.Errorf("request cookie %q = %v, %v; want before", name, cookie, err)
			}
		}
		http.SetCookie(w, &http.Cookie{Name: "stored", Value: "after", Path: "/"})
		w.Header().Add("Location", "http://%zz")
		w.Header().Add("Location", "/another")
		w.WriteHeader(http.StatusFound)
	}))
	defer proxy.Close()
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(proxyURL)
	defer transport.CloseIdleConnections()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	apiURL, err := url.Parse("http://api.example.test")
	if err != nil {
		t.Fatal(err)
	}
	jar.SetCookies(apiURL, []*http.Cookie{{Name: "stored", Value: "before", Path: "/"}})
	c := testClient(apiURL.String())
	c.http.Transport = transport
	c.http.Jar = jar
	c.http.Timeout = 5 * time.Second
	configuredClient := *c.http

	resp, err := c.DoRaw(Request{
		Method: http.MethodGet, Path: "/redirect", NoRedirect: true,
		Headers: map[string]string{"Cookie": "manual=before"},
	})
	if err != nil {
		t.Fatalf("DoRaw: %v", err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Values("Location"); !reflect.DeepEqual(got, []string{"http://%zz", "/another"}) {
		t.Errorf("Location headers = %q, want original values", got)
	}
	if got := jar.Cookies(apiURL); len(got) != 1 || got[0].Name != "stored" || got[0].Value != "after" {
		t.Errorf("stored cookies = %v, want updated response cookie", got)
	}
	if !reflect.DeepEqual(*c.http, configuredClient) {
		t.Error("DoRaw mutated the configured HTTP client")
	}
}

func TestDoRaw_NoRedirectChecksProxyEnv(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxy.example.test/%zz")
	c := testClient("https://api.example.test")
	c.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("transport must not run when proxy validation fails")
		return nil, nil
	})
	resp, err := c.DoRaw(Request{Method: http.MethodGet, Path: "/redirect", NoRedirect: true})
	if resp != nil || err == nil || !strings.Contains(err.Error(), "HTTPS_PROXY is not a valid proxy URL") {
		t.Fatalf("DoRaw = %v, %v; want proxy validation error", resp, err)
	}
}

func TestDoRaw_NoRedirectTimeoutAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name          string
		cancelContext bool
		streamBody    bool
	}{
		{name: "timeout_before_headers"},
		{name: "timeout_during_body", streamBody: true},
		{name: "cancel_before_headers", cancelContext: true},
		{name: "cancel_during_body", cancelContext: true, streamBody: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(started)
				if tc.streamBody {
					w.Header().Set("Location", "http://%zz")
					w.Header().Set("Content-Length", "10")
					w.WriteHeader(http.StatusFound)
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			}))
			defer server.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c := testClient(server.URL)
			c.ctx = ctx
			c.http.Timeout = 100 * time.Millisecond
			wantErr := context.DeadlineExceeded
			if tc.cancelContext {
				c.http.Timeout = 5 * time.Second
				wantErr = context.Canceled
				if !tc.streamBody {
					go func() {
						select {
						case <-started:
							cancel()
						case <-ctx.Done():
						}
					}()
				}
			}

			resp, err := c.DoRaw(Request{Method: http.MethodGet, Path: "/redirect", NoRedirect: true})
			if tc.streamBody {
				if err != nil {
					t.Fatalf("DoRaw: %v", err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "http://%zz" {
					t.Fatalf("response = status %d, location %q; want original redirect", resp.StatusCode, resp.Header.Get("Location"))
				}
				if tc.cancelContext {
					cancel()
				}
				_, err = io.ReadAll(resp.Body)
			} else if resp != nil {
				resp.Body.Close()
				t.Fatal("DoRaw returned a response before headers arrived")
			}
			if !errors.Is(err, wantErr) {
				t.Fatalf("error = %v, want %v", err, wantErr)
			}
		})
	}
}

func TestDoRaw_NoRedirectPreservesLegacyTransportTimeout(t *testing.T) {
	transport := &legacyCancelTransport{canceled: make(chan struct{})}
	c := testClient("https://localhost")
	c.http.Transport = transport
	c.http.Timeout = 20 * time.Millisecond
	resp, err := c.DoRaw(Request{Method: http.MethodGet, Path: "/redirect", NoRedirect: true})
	if resp != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("DoRaw = %v, %v; want client timeout", resp, err)
	}
	select {
	case <-transport.canceled:
	default:
		t.Fatal("client timeout did not reach transport.CancelRequest")
	}
}

type legacyCancelTransport struct {
	canceled chan struct{}
}

func (t *legacyCancelTransport) RoundTrip(*http.Request) (*http.Response, error) {
	select {
	case <-t.canceled:
		return nil, errors.New("legacy transport canceled")
	case <-time.After(time.Second):
		return nil, errors.New("transport cancellation was not propagated")
	}
}

func (t *legacyCancelTransport) CancelRequest(*http.Request) {
	close(t.canceled)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestDoRequest_APIErrorFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		w.Write([]byte(`{"message":"boom"}`))
	}))
	defer srv.Close()

	_, _, err := testClient(srv.URL).Get("/p", nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("want *APIError, got %T: %v", err, err)
	}
	if err.Error() != "API error 500: boom" {
		t.Errorf("Error() = %q, callers match on the %q prefix", err.Error(), "API error ")
	}
	if apiErr.Method != "GET" || !strings.Contains(apiErr.URL, "/p") || string(apiErr.Body) != `{"message":"boom"}` {
		t.Errorf("apiErr = %+v", apiErr)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestExtractCorrelationIDs(t *testing.T) {
	h := http.Header{}
	h.Set("X-Harness-Trace-Id", "abc123")
	cases := []struct {
		name        string
		h           http.Header
		body        []byte
		trace, corr string
	}{
		{"nil header and body", nil, nil, "", ""},
		{"header only", h, nil, "abc123", ""},
		{"body with correlationId", nil, []byte(`{"correlationId":"c-1"}`), "", "c-1"},
		{"both", h, []byte(`{"correlationId":"c-1"}`), "abc123", "c-1"},
		{"non-JSON body", h, []byte("<html>oops</html>"), "abc123", ""},
		{"JSON array body", h, []byte(`[1,2,3]`), "abc123", ""},
		{"wrong type correlationId", h, []byte(`{"correlationId":42}`), "abc123", ""},
		{"empty JSON", nil, []byte(`{}`), "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			trace, corr := extractCorrelationIDs(tc.h, tc.body)
			if trace != tc.trace || corr != tc.corr {
				t.Fatalf("got (%q, %q), want (%q, %q)", trace, corr, tc.trace, tc.corr)
			}
			logCorrelationIDs("GET", "/v1/x", tc.h, tc.body) // must not panic
		})
	}
}

type failingReader struct{ t *testing.T }

func (r failingReader) Read([]byte) (int, error) {
	r.t.Helper()
	r.t.Fatal("stream body must not be read")
	return 0, nil
}

func TestBuildRequest_BodyStreamSetsLengthAndContentType(t *testing.T) {
	c := testClient("https://example.test")
	req, _, err := c.buildRequest(Request{
		Method:          "POST",
		Path:            "/upload",
		BodyStream:      strings.NewReader("hello"),
		BodyLength:      5,
		BodyContentType: "application/octet-stream",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if req.ContentLength != 5 {
		t.Fatalf("ContentLength = %d, want 5", req.ContentLength)
	}
	if got := req.Header.Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("Content-Type = %q, want application/octet-stream", got)
	}
}

func TestPreviewRequest_BodyStreamNotRead(t *testing.T) {
	var out strings.Builder
	c := testClient("https://example.test")
	c.previewOut = &out
	_, _, err := c.DoRequest(Request{
		Method:          "POST",
		Path:            "/upload",
		BodyStream:      failingReader{t},
		BodyLength:      3,
		BodyContentType: "application/octet-stream",
	})
	if !errors.Is(err, ErrRequestPreviewed) {
		t.Fatalf("err = %v, want ErrRequestPreviewed", err)
	}
	if !strings.Contains(out.String(), "<binary 3 bytes>") {
		t.Fatalf("preview = %q, want <binary 3 bytes>", out.String())
	}
}

func TestDoRequest_EmptyBodyStreamSendsZeroLengthNotChunked(t *testing.T) {
	var gotLen int64
	var chunked bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotLen = r.ContentLength
		chunked = len(r.TransferEncoding) > 0
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	_, _, err := testClient(srv.URL).DoRequest(Request{
		Method:          "POST",
		Path:            "/upload",
		BodyStream:      io.NopCloser(strings.NewReader("")),
		BodyLength:      0,
		BodyContentType: "application/octet-stream",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotLen != 0 || chunked {
		t.Fatalf("ContentLength = %d chunked = %v, want 0 and not chunked", gotLen, chunked)
	}
}

func TestBuildRequest_MultiParamQuery(t *testing.T) {
	multi := func(expr string) string {
		return exprenv.EvalExpr(exprenv.Make(&cmdctx.Ctx{}), expr)
	}
	tests := []struct {
		name  string
		value string
		want  []string
	}{
		{"repeats_key", multi(`multiparam(["a", "b"])`), []string{"a", "b"}},
		{"keeps_special_chars", multi(`multiparam(["a,b", "c&d=e"])`), []string{"a,b", "c&d=e"}},
		{"empty_list_omits_key", multi(`multiparam([])`), nil},
		{"plain_value_unchanged", "a", []string{"a"}},
		{"malformed_marker_stays_literal", hbase.MultiParamPrefix + "not-json", []string{hbase.MultiParamPrefix + "not-json"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := testClient("https://example.test")
			_, u, err := c.buildRequest(Request{Method: "GET", Path: "/items?kind=stale", QueryParams: map[string]string{"kind": tc.value}})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := u.Query()["kind"]; !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("kind = %q, want %q (query=%q)", got, tc.want, u.RawQuery)
			}
		})
	}
}
