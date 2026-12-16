// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package endpoint

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/spec"
)

func TestBuildRequest_NoAccountID(t *testing.T) {
	tests := []struct {
		name string
		ep   *spec.EndpointSpec
		want bool
	}{
		{name: "default_false", ep: &spec.EndpointSpec{Path: "/items"}, want: false},
		{name: "propagated_true", ep: &spec.EndpointSpec{Path: "/items", NoAccountID: true}, want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &cmdctx.Ctx{
				Context: context.Background(),
				Auth: &auth.ResolvedAuth{
					AccountID: "acct",
					OrgID:     "org",
					ProjectID: "proj",
				},
			}
			req, err := BuildRequest(ctx, tc.ep)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if req.NoAccountID != tc.want {
				t.Fatalf("req.NoAccountID = %v, want %v", req.NoAccountID, tc.want)
			}
		})
	}
}

type bodyFnResolver struct {
	cmdctx.Resolver
	fn cmdctx.CreateBodyFn
}

func (r bodyFnResolver) ResolveBodyFn(string) cmdctx.CreateBodyFn { return r.fn }
func (r bodyFnResolver) GetNoun(string) *spec.NounDef             { return nil }
func (r bodyFnResolver) GetSpec(string, string) *spec.CommandSpec { return nil }

func bodyFnCtx(fn cmdctx.CreateBodyFn) *cmdctx.Ctx {
	return &cmdctx.Ctx{
		Context:  context.Background(),
		Auth:     &auth.ResolvedAuth{AccountID: "acct"},
		Resolver: bodyFnResolver{fn: fn},
	}
}

func bodyPagingEP() *spec.EndpointSpec {
	return &spec.EndpointSpec{
		Method: "POST",
		Path:   "/items",
		BodyFn: "list_body",
		Paging: &spec.PagingSpec{
			PagingStrategy: "page_index",
			PageParamsIn:   spec.PageParamsInBody,
			PageSizeParam:  "pageSize",
			PageSizeMax:    50,
		},
	}
}

func TestBuildRequest_BodyFnFiltersSurviveBodyPaging(t *testing.T) {
	ctx := bodyFnCtx(func(*cmdctx.Ctx) (any, error) {
		return map[string]any{"filter": "foo"}, nil
	})
	ep := bodyPagingEP()
	req, err := BuildRequest(ctx, ep)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	strategy, _ := MakePagingStrategy(ep.Paging.PagingStrategy)
	strategy.InjectPaging(req, ep.Paging, 0, 20)
	body, _ := req.Body.(map[string]any)
	if body["filter"] != "foo" || body["pageIndex"] != 0 || body["pageSize"] != 20 {
		t.Fatalf("body = %v, want filter kept and paging keys added", req.Body)
	}
}

func TestHTTPFetchFn_BodyFnNonObjectRejectedForBodyPaging(t *testing.T) {
	for name, body := range map[string]any{
		"raw_body": &cmdctx.RawBody{ContentType: "application/yaml", Content: "a: b"},
		"array":    []any{"x"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := bodyFnCtx(func(*cmdctx.Ctx) (any, error) { return body, nil })
			if _, err := HTTPFetchFn(ctx, bodyPagingEP(), 0, 20, nil); err == nil ||
				!strings.Contains(err.Error(), "JSON object request body") {
				t.Fatalf("err = %v, want JSON object request body error", err)
			}
		})
	}
}

func TestBuildRequest_BodyFnQueryPaging(t *testing.T) {
	ep := bodyPagingEP()
	ep.Paging.PageParamsIn = ""

	t.Run("nil_body_becomes_empty_object", func(t *testing.T) {
		req, err := BuildRequest(bodyFnCtx(func(*cmdctx.Ctx) (any, error) { return nil, nil }), ep)
		if err != nil {
			t.Fatalf("BuildRequest: %v", err)
		}
		if body, ok := req.Body.(map[string]any); !ok || len(body) != 0 {
			t.Fatalf("body = %#v, want empty object", req.Body)
		}
	})

	t.Run("raw_body_keeps_content_and_type", func(t *testing.T) {
		rb := &cmdctx.RawBody{ContentType: "application/yaml", Content: "a: b"}
		req, err := BuildRequest(bodyFnCtx(func(*cmdctx.Ctx) (any, error) { return rb, nil }), ep)
		if err != nil {
			t.Fatalf("BuildRequest: %v", err)
		}
		if req.Body != "a: b" || req.BodyContentType != "application/yaml" {
			t.Fatalf("body = %#v, content type = %q, want raw yaml", req.Body, req.BodyContentType)
		}
	})
}

func TestAsJSONObject(t *testing.T) {
	type req struct {
		Filter string `json:"filter"`
	}
	for name, tc := range map[string]struct {
		body    any
		want    map[string]any
		wantErr bool
	}{
		"map_unchanged": {body: map[string]any{"a": "b"}, want: map[string]any{"a": "b"}},
		"nested_typed_map": {
			body: map[string]any{"filter": map[string]string{"status": "open"}},
			want: map[string]any{"filter": map[string]any{"status": "open"}},
		},
		"nil_map":     {body: map[string]any(nil), want: map[string]any{}},
		"struct":      {body: req{Filter: "foo"}, want: map[string]any{"filter": "foo"}},
		"string_map":  {body: map[string]string{"a": "b"}, want: map[string]any{"a": "b"}},
		"array":       {body: []string{"x"}, wantErr: true},
		"string":      {body: "a: b", wantErr: true},
		"nil_pointer": {body: (*req)(nil), wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := asJSONObject(tc.body)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if !tc.wantErr && !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

type fetchFnResolver struct {
	cmdctx.Resolver
	fn cmdctx.FetchFn
}

func (r fetchFnResolver) ResolveFetchFn(string) (cmdctx.FetchFn, error) { return r.fn, nil }
func (r fetchFnResolver) GetNoun(string) *spec.NounDef                  { return nil }
func (r fetchFnResolver) GetSpec(string, string) *spec.CommandSpec      { return nil }

// fakePageIndexAPI serves total items through the real page_index strategy,
// reporting totalItems only when withTotal is set, and records the requested page sizes.
func fakePageIndexAPI(total int, withTotal bool, sizes *[]int) cmdctx.FetchFn {
	return func(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, wantStart, wantCount int, _ any) (*cmdctx.PageResult, error) {
		st := pageIndexStrategy{}
		req := &client.Request{}
		data := st.InjectPaging(req, ep.Paging, wantStart, wantCount)
		page, _ := strconv.Atoi(req.QueryParams["page"])
		size, _ := strconv.Atoi(req.QueryParams["size"])
		*sizes = append(*sizes, size)
		lo := min((page-ep.Paging.PageBase)*size, total)
		hi := min(lo+size, total)
		items := make([]any, 0, hi-lo)
		for i := lo; i < hi; i++ {
			items = append(items, i)
		}
		raw := map[string]any{"totalItems": total}
		return st.ExtractPaging(ctx, ep, raw, items, nil, data)
	}
}

func TestFetchItems_PageIndexDriver(t *testing.T) {
	tests := []struct {
		name      string
		total     int
		withTotal bool
		pageSize  int
		max       int
		limit     int
		all       bool
		wantItems int
		wantSizes []int
	}{
		{"page_size_default honored", 100, true, 30, 100, 0, false, 30, []int{30}},
		{"unset page_size_default falls back to 20", 100, true, 0, 100, 0, false, 20, []int{20}},
		{"explicit limit beats page_size_default", 100, true, 30, 100, 5, false, 5, []int{5}},
		{"full last page then empty page terminates", 20, false, 10, 10, 0, true, 20, []int{10, 10, 10}},
		{"total_expr stops without an extra request", 20, true, 10, 10, 0, true, 20, []int{10, 10}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var sizes []int
			pg := &spec.PagingSpec{
				PagingStrategy:  spec.PagingStrategyPageIndex,
				PageIndexParam:  "page",
				PageSizeParam:   "size",
				PageSizeDefault: tc.pageSize,
				PageSizeMax:     tc.max,
				PageBase:        1,
			}
			if tc.withTotal {
				pg.TotalExpr = "it.totalItems"
			}
			ep := &spec.EndpointSpec{FetchFn: "fake", Paging: pg}
			ctx := &cmdctx.Ctx{
				Context:  context.Background(),
				Auth:     &auth.ResolvedAuth{AccountID: "acct"},
				Resolver: fetchFnResolver{fn: fakePageIndexAPI(tc.total, tc.withTotal, &sizes)},
			}

			items, _, err := FetchItems(ctx, ep, cmdctx.PagingFlags{All: tc.all, Limit: tc.limit})
			if err != nil {
				t.Fatalf("FetchItems: %v", err)
			}
			if len(items) != tc.wantItems || !reflect.DeepEqual(sizes, tc.wantSizes) {
				t.Fatalf("items=%d sizes=%v, want items=%d sizes=%v", len(items), sizes, tc.wantItems, tc.wantSizes)
			}
		})
	}
}
