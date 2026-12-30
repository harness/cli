// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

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

func TestAPIErrorMessage(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{name: "message precedence", status: 402, body: `{"message":"legacy message","detail":"problem detail","title":"problem title"}`, want: "legacy message"},
		{name: "wrong detail type preserves message", status: 400, body: `{"detail":["a"],"message":"M"}`, want: "M"},
		{name: "wrong title type preserves message", status: 400, body: `{"title":5,"message":"M"}`, want: "M"},
		{name: "wrong message type falls back to detail", status: 400, body: `{"message":123,"detail":"d"}`, want: "d"},
		{name: "wrong detail type falls back to title", status: 400, body: `{"detail":{"x":1},"title":"T"}`, want: "T"},
		{name: "governance errors", status: 422, body: `{"type":"https://developer.harness.io/docs/api-reference/errors#governance-error","status":422,"title":"Governance Policy Violation","errorType":"governanceError","detail":"One or more governance policies returned ERROR","instance":"/v4/feature-flag-definitions/my-flag","errors":[{"errorType":"governancePolicy","title":"require-jira-link","detail":"JIRA issue reference is required"}]}`, want: "One or more governance policies returned ERROR; require-jira-link: JIRA issue reference is required"},
		{name: "malformed errors entries", status: 400, body: `{"title":"Validation failed","errors":[null,42,"bad",[],{"title":5,"detail":{}},{"title":"Title only"},{"detail":"Detail only"},{"title":"Both","detail":"Present"}]}`, want: "Validation failed; Title only; Detail only; Both: Present"},
		{name: "very long errors entries", status: 422, body: `{"detail":"Governance failure","errors":[{"title":"` + strings.Repeat("x", 300) + `","detail":"` + strings.Repeat("y", 300) + `"}]}`, want: "Governance failure; " + strings.Repeat("x", maxAPIErrorDisplayLen-len("Governance failure; ")) + "..."},
		{name: "trimmed detail", status: 402, body: `{"status":402,"title":"Payment Required","detail":"  Account is read-only\n"}`, want: "Account is read-only"},
		{name: "blank detail title fallback", status: 402, body: `{"status":402,"title":"  Payment Required\n","detail":" \t"}`, want: "Payment Required"},
		{name: "oversized detail", status: 402, body: `{"status":402,"detail":"` + strings.Repeat("x", 1000) + `"}`, want: strings.Repeat("x", 200) + "..."},
		{name: "multibyte detail truncation", status: 402, body: `{"detail":"` + strings.Repeat("界", 201) + `"}`, want: strings.Repeat("界", 200) + "..."},
		{name: "missing fields raw fallback", status: 402, body: `{"status":402,"errorType":"paymentRequired"}`, want: `{"status":402,"errorType":"paymentRequired"}`},
		{name: "malformed JSON raw fallback", status: 402, body: `{"detail":`, want: `{"detail":`},
		{name: "generic non-402", status: 400, body: `{"title":"Bad Request","detail":"Invalid identifier"}`, want: "Invalid identifier"},
		{name: "plain text raw fallback", status: 500, body: "upstream unavailable", want: "upstream unavailable"},
		{name: "HTML behavior", status: 500, body: `<html><body>{"detail":"not used"}</body></html>`, want: "Harness returned an HTML page (possible redirect, proxy, or WAF). Check your API URL and credentials."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := APIErrorMessage(tt.status, []byte(tt.body)); got != tt.want {
				t.Fatalf("APIErrorMessage() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDoRequest_APIErrorProblemJSONBehindBasePath(t *testing.T) {
	const path = "/ng/api/connectors"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if want := "/gateway" + path; r.URL.Path != want {
			t.Errorf("request path = %q, want %q", r.URL.Path, want)
		}
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"title":"Bad Request","detail":"Invalid identifier"}`))
	}))
	defer srv.Close()

	_, _, err := testClient(srv.URL + "/gateway").DoRequest(Request{Method: http.MethodGet, Path: path})
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("want *APIError, got %T: %v", err, err)
	}
	if apiErr.Msg != "Invalid identifier" {
		t.Errorf("error message = %q, want %q", apiErr.Msg, "Invalid identifier")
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
