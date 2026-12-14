// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/exprenv"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/hlog"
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

func TestDoRequest_BodyFnRewritesBodyOnWire(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
		At   string `json:"at"`
	}
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&gotBody)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	_, _, err := testClient(srv.URL).DoRequest(Request{
		Method: "PUT",
		Path:   "/items",
		Body:   payload{Name: "foo", At: "t"},
		BodyFn: func(body any) (any, error) {
			m, ok := body.(map[string]any)
			if !ok {
				t.Fatalf("body = %T, want map[string]any", body)
			}
			m["at"] = map[string]any{"seconds": 1, "nanos": 0}
			return m, nil
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := map[string]any{"name": "foo", "at": map[string]any{"seconds": float64(1), "nanos": float64(0)}}
	if !reflect.DeepEqual(gotBody, want) {
		t.Fatalf("wire body = %v, want %v", gotBody, want)
	}
}

func TestDoRequest_BodyFnErrorSendsNothing(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	defer srv.Close()

	boom := errors.New("boom")
	_, _, err := testClient(srv.URL).DoRequest(Request{
		Method: "PUT",
		Path:   "/items",
		Body:   map[string]any{"a": 1},
		BodyFn: func(any) (any, error) { return nil, boom },
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want wrapping boom", err)
	}
	if called {
		t.Fatal("request was sent despite BodyFn error")
	}
}

func TestBuildRequest_BodyFnRequiresJSONBody(t *testing.T) {
	fn := func(b any) (any, error) { return b, nil }
	for name, r := range map[string]Request{
		"string body": {Method: "POST", Path: "/x", Body: "raw", BodyFn: fn},
		"nil body":    {Method: "POST", Path: "/x", BodyFn: fn},
		"stream body": {Method: "POST", Path: "/x", BodyStream: strings.NewReader("abc"), BodyLength: 3, BodyFn: fn},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := testClient("https://example.test").buildRequest(r); err == nil {
				t.Fatal("expected error, got nil")
			}
		})
	}
}

func TestDoTransform_PreviewShowsTransformedBody(t *testing.T) {
	var out strings.Builder
	c := testClient("https://example.test")
	c.previewOut = &out
	_, _, err := c.DoTransform(
		Request{Method: "PUT", Path: "/items", Body: map[string]any{"at": "t"}},
		func(body any) (any, error) {
			body.(map[string]any)["at"] = map[string]any{"seconds": 1}
			return body, nil
		},
	)
	if !errors.Is(err, ErrRequestPreviewed) {
		t.Fatalf("err = %v, want ErrRequestPreviewed", err)
	}
	if !strings.Contains(out.String(), `"seconds": 1`) || strings.Contains(out.String(), `"t"`) {
		t.Fatalf("preview = %q, want transformed body", out.String())
	}
}

func TestDoRequest_BodyFnStringResultSentAsJSONString(t *testing.T) {
	var gotBody, gotType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody, gotType = string(b), r.Header.Get("Content-Type")
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	_, _, err := testClient(srv.URL).DoRequest(Request{
		Method: "PUT",
		Path:   "/items",
		Body:   json.RawMessage(`"x"`),
		BodyFn: func(b any) (any, error) { return b, nil },
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotBody != `"x"` || gotType != "application/json" {
		t.Fatalf("wire body = %q, Content-Type = %q; want %q, application/json", gotBody, gotType, `"x"`)
	}
}

func TestBuildRequest_BodyFnNilResultIsError(t *testing.T) {
	_, _, err := testClient("https://example.test").buildRequest(Request{
		Method: "PUT",
		Path:   "/items",
		Body:   map[string]any{"a": 1},
		BodyFn: func(any) (any, error) { return nil, nil },
	})
	if err == nil {
		t.Fatal("expected error for nil BodyFn result")
	}
}

const sensitiveFixture = "synthetic-private-payload"

type privacyTransport func(*http.Request) (*http.Response, error)

func (f privacyTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type privacyReader struct{}

func (privacyReader) Read([]byte) (int, error) { return 0, errors.New(sensitiveFixture) }
func (privacyReader) Close() error             { return nil }

type privacyMarshaler struct{ called *bool }

func (m privacyMarshaler) MarshalJSON() ([]byte, error) {
	if m.called != nil {
		*m.called = true
	}
	return nil, errors.New(sensitiveFixture)
}

func assertPrivateError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		if strings.Contains(fmt.Sprintf("%+v", e), sensitiveFixture) {
			t.Fatal("error or chained cause exposed the synthetic fixture")
		}
	}
}

func TestSensitiveRequestErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Harness-Trace-Id", sensitiveFixture)
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprintf(w, `{"message":%q,"correlationId":%q}`, sensitiveFixture, sensitiveFixture)
	}))
	defer server.Close()

	c := testClient(server.URL)
	result, headers, err := c.DoRequest(Request{Method: "POST", Path: "/" + sensitiveFixture, Body: sensitiveFixture, Sensitive: true})
	assertPrivateError(t, err)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden {
		t.Fatalf("expected typed 403, got %T", err)
	}
	if result != nil || headers != nil || apiErr.URL != "" || apiErr.Method != "" || apiErr.Header != nil || apiErr.Body != nil {
		t.Fatal("sensitive API error retained response or request details")
	}

	called := false
	_, _, err = c.DoRequest(Request{Method: "POST", Path: "/", Body: map[string]any{"nested": privacyMarshaler{called: &called}}, Sensitive: true})
	if !errors.Is(err, ErrSensitiveBodyUnsupported) || called {
		t.Fatal("sensitive request invoked a custom marshaler")
	}
	original := errors.New(sensitiveFixture)
	_, _, err = c.DoTransform(Request{Method: "POST", Path: "/", Body: map[string]any{}, Sensitive: true}, func(any) (any, error) { called = true; return nil, original })
	if !errors.Is(err, ErrSensitiveHooksUnsupported) || called {
		t.Fatal("sensitive request invoked a transform")
	}

	for name, transport := range map[string]privacyTransport{
		"network": func(*http.Request) (*http.Response, error) { return nil, original },
		"read": func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: privacyReader{}}, nil
		},
		"decode": func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(sensitiveFixture))}, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := testClient("http://localhost")
			c.http.Transport = transport
			_, _, err := c.DoRequest(Request{Method: "POST", Path: "/", Body: sensitiveFixture, Sensitive: true})
			assertPrivateError(t, err)
			if errors.Is(err, original) {
				t.Fatal("original cause remains in the chain")
			}
		})
	}
}

func TestSensitiveRedirects(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307, 308} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			t.Run(fmt.Sprintf("%d/%s", status, method), func(t *testing.T) {
				type received struct{ method, body string }
				destRequests := make(chan received, 1)
				var destCount, redirectChecks atomic.Int64
				dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					destCount.Add(1)
					body, _ := io.ReadAll(r.Body)
					destRequests <- received{r.Method, string(body)}
					fmt.Fprint(w, `{"ok":true}`)
				}))
				defer dest.Close()
				source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Location", dest.URL+"/"+sensitiveFixture+"?value="+sensitiveFixture)
					w.Header().Set("X-Private", sensitiveFixture)
					w.WriteHeader(status)
					fmt.Fprint(w, sensitiveFixture)
				}))
				defer source.Close()
				c := testClient(source.URL)
				c.http.CheckRedirect = func(*http.Request, []*http.Request) error { redirectChecks.Add(1); return nil }
				for _, contextSensitive := range []bool{false, true} {
					c.sensitive = contextSensitive
					r := Request{Method: method, Path: "/" + sensitiveFixture, Sensitive: !contextSensitive}
					if method == http.MethodPost {
						r.Body = map[string]any{"value": sensitiveFixture}
					}
					result, headers, err := c.DoRequest(r)
					var apiErr *APIError
					if !errors.As(err, &apiErr) || apiErr.Status != status {
						t.Fatalf("expected typed redirect status %d, got %T", status, err)
					}
					assertPrivateError(t, err)
					if result != nil || headers != nil || apiErr.Method != "" || apiErr.URL != "" || apiErr.Header != nil || apiErr.Body != nil || errors.Unwrap(err) != nil {
						t.Fatal("redirect error retained request or response details")
					}
					if destCount.Load() != 0 || redirectChecks.Load() != 0 {
						t.Fatal("sensitive redirect was followed or custom redirect callback was invoked")
					}
				}
				c.sensitive = false
				r := Request{Method: method, Path: "/default"}
				if method == http.MethodPost {
					r.Body = map[string]any{"value": sensitiveFixture}
				}
				result, _, err := c.DoRequest(r)
				if err != nil || result.(map[string]any)["ok"] != true || destCount.Load() != 1 || redirectChecks.Load() != 1 {
					t.Fatal("default redirect behavior changed")
				}
				got := <-destRequests
				wantMethod := method
				if method == http.MethodPost && status != 307 && status != 308 {
					wantMethod = http.MethodGet
				}
				if got.method != wantMethod || (wantMethod == http.MethodPost && !strings.Contains(got.body, sensitiveFixture)) {
					t.Fatal("default redirect method or replayed body changed")
				}
			})
		}
	}
}

func TestSensitiveRedirectMalformedLocation(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307, 308} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", "http://["+sensitiveFixture)
				w.WriteHeader(status)
				fmt.Fprint(w, sensitiveFixture)
			}))
			defer source.Close()
			_, _, err := testClient(source.URL).DoRequest(Request{Method: "POST", Path: "/", Body: sensitiveFixture, Sensitive: true})
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != status {
				t.Fatalf("malformed redirect did not retain status %d", status)
			}
			assertPrivateError(t, err)
		})
	}
}

func TestSensitiveRedirectsConcurrentWithDefaults(t *testing.T) {
	var destCount atomic.Int64
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		destCount.Add(1)
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer dest.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", dest.URL)
		w.WriteHeader(http.StatusTemporaryRedirect)
		fmt.Fprint(w, sensitiveFixture)
	}))
	defer source.Close()
	c := testClient(source.URL)
	const workers = 20
	failures := make(chan bool, workers)
	var wg sync.WaitGroup
	for i := range workers {
		sensitive := i%2 == 0
		wg.Go(func() {
			result, _, err := c.DoRequest(Request{Method: http.MethodPost, Path: "/", Body: sensitiveFixture, Sensitive: sensitive})
			if sensitive {
				var apiErr *APIError
				failures <- !errors.As(err, &apiErr) || apiErr.Status != http.StatusTemporaryRedirect || strings.Contains(err.Error(), sensitiveFixture)
			} else {
				failures <- err != nil || result == nil
			}
		})
	}
	wg.Wait()
	close(failures)
	for failed := range failures {
		if failed {
			t.Fatal("concurrent redirect policies interfered")
		}
	}
	if destCount.Load() != workers/2 {
		t.Fatal("a sensitive request followed a redirect, or a default request did not")
	}
}

func TestSensitiveAPIBaseValidation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	for name, base := range map[string]string{
		"userinfo":             "http://" + sensitiveFixture + "@" + host,
		"empty userinfo":       "http://@" + host,
		"query":                server.URL + "?value=" + sensitiveFixture,
		"empty query":          server.URL + "?",
		"fragment":             server.URL + "#" + sensitiveFixture,
		"empty fragment":       server.URL + "#",
		"missing host":         "http:///" + sensitiveFixture,
		"port without host":    "http://:8080",
		"unsupported scheme":   "ftp://" + host,
		"malformed escape":     server.URL + "/%zz" + sensitiveFixture,
		"invalid UTF-8":        server.URL + "/%ff",
		"control":              server.URL + "/%00",
		"traversal":            server.URL + "/prefix/../" + sensitiveFixture,
		"dot segment":          server.URL + "/prefix/./" + sensitiveFixture,
		"encoded traversal":    server.URL + "/prefix/%2e%2e/" + sensitiveFixture,
		"encoded plain prefix": server.URL + "/gate%77ay",
		"encoded space":        server.URL + "/base%20v1",
		"escaped slash":        server.URL + "/prefix%2f" + sensitiveFixture,
		"escaped backslash":    server.URL + "/prefix%5c" + sensitiveFixture,
		"double encoding":      server.URL + "/prefix/%252e%252e",
		"backslash":            server.URL + "/prefix\\..",
	} {
		t.Run(name, func(t *testing.T) {
			c := testClient(base)
			c.resolved.AuthType = auth.AuthTypeSSO
			c.resolved.Source = "profile:test"
			c.resolved.SSOToken = sensitiveFixture
			called := false
			c.http.Transport = privacyTransport(func(*http.Request) (*http.Response, error) {
				called = true
				return nil, errors.New(sensitiveFixture)
			})
			_, _, err := c.DoRequest(Request{Method: "POST", Path: "/endpoint", Body: sensitiveFixture, Sensitive: true})
			if !errors.Is(err, ErrSensitiveAPIURLInvalid) || called {
				t.Fatal("invalid base was not rejected before authentication or transport")
			}
			assertPrivateError(t, err)
			var out strings.Builder
			c.previewOut = &out
			_, _, err = c.DoRequest(Request{Method: "POST", Path: "/endpoint", Body: sensitiveFixture, Sensitive: true})
			if !errors.Is(err, ErrSensitiveAPIURLInvalid) || out.Len() != 0 || called {
				t.Fatal("preview accepted an invalid API base")
			}
		})
	}
	// A non-sensitive request retains the previous URL handling.
	c := testClient(server.URL + "/base?value=" + sensitiveFixture)
	if _, _, err := c.Get("/endpoint", nil); err != nil {
		t.Fatal("default URL handling changed")
	}
}

func TestSensitiveAPIBasePrefixes(t *testing.T) {
	received := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.URL.EscapedPath()
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer server.Close()
	for _, tc := range []struct{ base, path, want string }{
		{"", "/items", "/items"},
		{"/", "/items", "/items"},
		{"/base", "/items", "/base/items"},
		{"/base/", "/items", "/base/items"},
		{"/gateway", "/gateway/items", "/gateway/items"},
		{"/base", "/items/feat%2Fbranch", "/base/items/feat%2Fbranch"},
	} {
		t.Run(tc.base, func(t *testing.T) {
			c := testClient(server.URL + tc.base)
			result, _, err := c.DoRequest(Request{Method: "POST", Path: tc.path, Body: map[string]any{"value": sensitiveFixture}, Sensitive: true})
			if err != nil || result.(map[string]any)["ok"] != true || <-received != tc.want {
				t.Fatal("valid sensitive base prefix did not reach the expected endpoint")
			}
		})
	}
}

func TestSensitiveRequestPathValidation(t *testing.T) {
	var sourceCalls, targetCalls atomic.Int64
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sourceCalls.Add(1)
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer source.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalls.Add(1)
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer target.Close()
	for name, path := range map[string]string{
		"authority switch":  "@" + strings.TrimPrefix(target.URL, "http://") + "/" + sensitiveFixture,
		"relative":          "relative/" + sensitiveFixture,
		"empty":             "",
		"scheme relative":   "//" + strings.TrimPrefix(target.URL, "http://") + "/" + sensitiveFixture,
		"query":             "/items?value=" + sensitiveFixture,
		"empty query":       "/items?",
		"fragment":          "/items#" + sensitiveFixture,
		"empty fragment":    "/items#",
		"dot":               "/./" + sensitiveFixture,
		"traversal":         "/base/../" + sensitiveFixture,
		"encoded dot":       "/base/%2e%2e/" + sensitiveFixture,
		"encoded slash":     "/base%2f..%2f" + sensitiveFixture,
		"backslash":         "/base\\..\\" + sensitiveFixture,
		"escaped backslash": "/base%5c..%5c" + sensitiveFixture,
		"malformed":         "/%zz" + sensitiveFixture,
	} {
		t.Run(name, func(t *testing.T) {
			c := testClient(source.URL + "/gateway")
			_, _, err := c.DoRequest(Request{Method: "POST", Path: path, Body: sensitiveFixture, Sensitive: true})
			if !errors.Is(err, ErrSensitiveRequestPathInvalid) {
				t.Fatal("invalid sensitive path was not rejected")
			}
			assertPrivateError(t, err)
			var out strings.Builder
			c.previewOut = &out
			_, _, err = c.DoRequest(Request{Method: "POST", Path: path, Body: sensitiveFixture, Sensitive: true})
			if !errors.Is(err, ErrSensitiveRequestPathInvalid) || out.Len() != 0 {
				t.Fatal("preview accepted an invalid sensitive path")
			}
		})
	}
	if sourceCalls.Load() != 0 || targetCalls.Load() != 0 {
		t.Fatal("an invalid sensitive request was sent")
	}
	if _, _, err := testClient(source.URL).Get("/items?value=fixture", nil); err != nil {
		t.Fatal("default query-in-path handling changed")
	}
}

func TestSensitiveCallbacksRejectedBeforePreview(t *testing.T) {
	c := testClient("http://localhost")
	var out strings.Builder
	c.previewOut = &out
	called := false
	_, _, err := c.DoTransform(Request{Method: "POST", Path: "/", Body: map[string]any{}, Sensitive: true}, func(any) (any, error) { called = true; return nil, nil })
	if !errors.Is(err, ErrSensitiveHooksUnsupported) || called || out.Len() != 0 {
		t.Fatal("preview invoked a sensitive transform")
	}
	_, _, err = c.DoRequest(Request{Method: "POST", Path: "/", Body: privacyMarshaler{called: &called}, Sensitive: true})
	if !errors.Is(err, ErrSensitiveBodyUnsupported) || called || out.Len() != 0 {
		t.Fatal("preview invoked a sensitive marshaler")
	}
	_, _, err = c.DoRequest(Request{Method: "POST", Path: "/", BodyStream: failingReader{t}, Sensitive: true})
	if !errors.Is(err, ErrSensitiveBodyUnsupported) || out.Len() != 0 {
		t.Fatal("preview accepted a sensitive request stream")
	}
}

func TestSensitiveSSORefreshFailsClosed(t *testing.T) {
	calls := 0
	discovery := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, sensitiveFixture)
	}))
	defer discovery.Close()
	t.Setenv(hbase.EnvSSOAuthServerURL, discovery.URL)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) }))
	defer api.Close()
	token := func(exp int64) string {
		return "e30." + base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, exp))) + ".fixture"
	}
	resolved := &auth.ResolvedAuth{APIUrl: api.URL, AuthType: auth.AuthTypeSSO, Source: "profile:test", SSOToken: token(1), RefreshToken: token(time.Now().Add(time.Hour).Unix())}
	c := NewWithAuth(context.Background(), resolved)
	_, _, err := c.DoRequest(Request{Method: "GET", Path: "/", Sensitive: true})
	if !errors.Is(err, ErrSensitiveSSORefreshUnsupported) || calls != 0 {
		t.Fatal("sensitive request attempted SSO discovery")
	}
	var preview strings.Builder
	c.previewOut = &preview
	_, _, err = c.DoRequest(Request{Method: "POST", Path: "/", Body: sensitiveFixture, Sensitive: true})
	if !errors.Is(err, ErrRequestPreviewed) || calls != 0 || strings.Contains(preview.String(), sensitiveFixture) {
		t.Fatal("sensitive preview attempted SSO refresh or exposed its body")
	}
	c.previewOut = nil
	_, _, err = c.Get("/", nil)
	if err == nil || calls != 1 {
		t.Fatal("default SSO refresh behavior changed")
	}
	resolved.SSOToken = token(time.Now().Add(time.Hour).Unix())
	_, _, err = c.DoRequest(Request{Method: "GET", Path: "/", Sensitive: true})
	if err != nil || calls != 1 {
		t.Fatal("valid profile SSO token should not require a refresh")
	}
}

func TestSensitiveSentinelErrorsPreserved(t *testing.T) {
	for _, sentinel := range []error{
		ErrSensitiveRawUnsupported,
		ErrSensitiveHooksUnsupported,
		ErrSensitiveBodyUnsupported,
		ErrSensitiveSSORefreshUnsupported,
		ErrSensitiveAPIURLInvalid,
		ErrSensitiveRequestPathInvalid,
	} {
		t.Run(sentinel.Error(), func(t *testing.T) {
			if got := SanitizeSensitiveError(fmt.Errorf("private: %w", sentinel)); got != sentinel {
				t.Fatalf("got %v, want %v", got, sentinel)
			}
		})
	}
}

func TestSensitiveRequestCancellation(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			c := testClient("http://localhost")
			c.http.Transport = privacyTransport(func(*http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("%s: %w", sensitiveFixture, cause)
			})
			_, _, err := c.DoRequest(Request{Method: "GET", Path: "/", Sensitive: true})
			assertPrivateError(t, err)
			if !errors.Is(err, cause) {
				t.Fatalf("lost %v", cause)
			}
		})
	}
}

func TestSensitiveRequestCommandTimeoutCause(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(&cmdctx.TimeoutError{Secs: 2})
	c := testClient("http://localhost")
	c.ctx = ctx
	_, _, err := c.DoRequest(Request{Method: "GET", Path: "/" + sensitiveFixture, Sensitive: true})
	assertPrivateError(t, err)
	var timeout *cmdctx.TimeoutError
	if !errors.As(err, &timeout) || timeout.Secs != 2 {
		t.Fatal("lost command timeout cause")
	}
}

func TestSensitiveSuccessPreviewAndVariants(t *testing.T) {
	var gotBody, gotAuth, gotAccount string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotBody, gotAuth, gotAccount = string(body), r.Header.Get("x-api-key"), r.URL.Query().Get("accountIdentifier")
		fmt.Fprintf(w, `{"value":%q}`, sensitiveFixture)
	}))
	defer server.Close()
	cc := &cmdctx.Ctx{Context: context.Background(), Auth: testClient(server.URL).resolved, SensitiveHTTP: true}
	c := New(cc)
	result, _, err := c.Post("/", nil, map[string]any{"value": sensitiveFixture})
	if err != nil || result.(map[string]any)["value"] != sensitiveFixture || !strings.Contains(gotBody, sensitiveFixture) || gotAuth == "" || gotAccount != "acct" {
		t.Fatal("sensitive request did not preserve wire auth/scope or decoded result")
	}
	if c.http.Timeout != 30*time.Second {
		t.Fatal("sensitive request changed the timeout")
	}

	var out strings.Builder
	cc.RequestPreview = &out
	_, _, err = New(cc).Post("/"+sensitiveFixture, map[string]string{"q": sensitiveFixture}, sensitiveFixture)
	if !errors.Is(err, ErrRequestPreviewed) || strings.Contains(out.String(), sensitiveFixture) || out.Len() == 0 {
		t.Fatal("sensitive preview was not safely suppressed")
	}

	for _, contextSensitive := range []bool{false, true} {
		c := testClient(server.URL)
		c.sensitive = contextSensitive
		r := Request{Method: "POST", Path: "/", Body: sensitiveFixture, Sensitive: !contextSensitive}
		if _, err := c.DoRaw(r); !errors.Is(err, ErrSensitiveRawUnsupported) {
			t.Fatal("sensitive raw request was not rejected")
		}
		if _, err := c.DoStream(r, time.Second); !errors.Is(err, ErrSensitiveRawUnsupported) {
			t.Fatal("sensitive streaming request was not rejected")
		}
	}
}

func TestSensitiveHTTPLogging(t *testing.T) {
	logPath := os.Getenv("SYNTHETIC_PRIVACY_LOG")
	if logPath == "" {
		logPath = filepath.Join(t.TempDir(), "debug.log")
		cmd := exec.Command(os.Args[0], "-test.run=^TestSensitiveHTTPLogging$")
		cmd.Env = append(os.Environ(), "SYNTHETIC_PRIVACY_LOG="+logPath)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("logging subprocess failed: %v: %s", err, output)
		}
		log, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(log), sensitiveFixture) {
			t.Fatal("sensitive request data appeared in debug/info logs")
		}
		if !strings.Contains(string(log), "synthetic-default-body") || !strings.Contains(string(log), "synthetic-default-response") {
			t.Fatal("default debug logging changed")
		}
		return
	}
	hlog.SetDebugFile(logPath)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, sensitiveFixture) {
			w.Header().Set("X-Harness-Trace-Id", sensitiveFixture)
			if !strings.HasSuffix(r.URL.Path, "/success") {
				w.WriteHeader(http.StatusForbidden)
			}
			fmt.Fprintf(w, `{"message":%q,"correlationId":%q}`, sensitiveFixture, sensitiveFixture)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"message":"synthetic-default-response"}`)
	}))
	defer server.Close()
	c := testClient(server.URL)
	_, _, _ = c.DoRequest(Request{Method: "POST", Path: "/" + sensitiveFixture, QueryParams: map[string]string{"q": sensitiveFixture}, Body: map[string]any{"value": sensitiveFixture}, Sensitive: true})
	_, _, _ = c.DoRequest(Request{Method: "POST", Path: "/" + sensitiveFixture + "/success", Body: sensitiveFixture, Sensitive: true})
	_, _, _ = c.DoRequest(Request{Method: "POST", Path: "/default", Body: map[string]any{"value": "synthetic-default-body"}})
	c.http.Transport = privacyTransport(func(*http.Request) (*http.Response, error) { return nil, errors.New(sensitiveFixture) })
	_, _, _ = c.DoRequest(Request{Method: "POST", Path: "/" + sensitiveFixture, Body: sensitiveFixture, Sensitive: true})
	if err := os.Setenv("HTTP_PROXY", "http://"+sensitiveFixture+".example:8080"); err != nil {
		t.Fatal(err)
	}
	c.resolved.APIUrl = "http://api.example"
	_, _, _ = c.DoRequest(Request{Method: "POST", Path: "/", Body: sensitiveFixture, Sensitive: true})
	_, _, _ = c.DoRequest(Request{Method: "POST", Path: "@" + sensitiveFixture, Body: sensitiveFixture, Sensitive: true})
	c.resolved.APIUrl = server.URL + "/gate%77ay"
	_, _, _ = c.DoRequest(Request{Method: "POST", Path: "/" + sensitiveFixture, Body: sensitiveFixture, Sensitive: true})
}
