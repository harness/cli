// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package endpoint

import (
	"reflect"
	"testing"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/spec"
)

func TestPageIndexInjectPaging_BodyMode(t *testing.T) {
	tests := []struct {
		name      string
		start     int
		count     int
		wantIndex int
		wantSize  int
	}{
		{"count fits in one page", 0, 10, 0, 10},
		{"count one past the page boundary", 0, 11, 0, 10},
		{"short first page uses count as size", 5, 3, 0, 8},
		{"offset at the page boundary", 10, 5, 1, 10},
		{"offset one before the page boundary", 9, 2, 0, 10},
		{"offset deep in a later page", 25, 5, 2, 10},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pg := &spec.PagingSpec{
				PagingStrategy: spec.PagingStrategyPageIndex,
				PageParamsIn:   spec.PageParamsInBody,
				PageIndexParam: "pageIndex",
				PageSizeParam:  "pageSize",
				PageSizeMax:    10,
			}
			req := &client.Request{Body: map[string]any{
				"searchTerm": "keep",
				"pageIndex":  99,
				"pageSize":   "1000",
			}}

			pageIndexStrategy{}.InjectPaging(req, pg, tc.start, tc.count)

			want := map[string]any{"searchTerm": "keep", "pageIndex": tc.wantIndex, "pageSize": tc.wantSize}
			if !reflect.DeepEqual(req.Body, want) {
				t.Fatalf("body = %v, want %v", req.Body, want)
			}
			if len(req.QueryParams) != 0 {
				t.Fatalf("query params = %v, want none in body mode", req.QueryParams)
			}
		})
	}
}

func TestPageIndexInjectPaging_BodyModeNilBody(t *testing.T) {
	pg := &spec.PagingSpec{
		PagingStrategy: spec.PagingStrategyPageIndex,
		PageParamsIn:   spec.PageParamsInBody,
		PageSizeParam:  "pageSize",
		PageSizeMax:    10,
	}
	req := &client.Request{}

	pageIndexStrategy{}.InjectPaging(req, pg, 10, 5)

	want := map[string]any{"pageIndex": 1, "pageSize": 10}
	if !reflect.DeepEqual(req.Body, want) {
		t.Fatalf("body = %v, want %v (default pageIndex name)", req.Body, want)
	}
}

func TestPageIndexInjectPaging_QueryModeLeavesBodyAlone(t *testing.T) {
	pg := &spec.PagingSpec{
		PagingStrategy: spec.PagingStrategyPageIndex,
		PageIndexParam: "pageIndex",
		PageSizeParam:  "pageSize",
		PageSizeMax:    10,
	}
	req := &client.Request{Body: map[string]any{"searchTerm": "keep"}}

	pageIndexStrategy{}.InjectPaging(req, pg, 10, 5)

	if want := map[string]any{"searchTerm": "keep"}; !reflect.DeepEqual(req.Body, want) {
		t.Fatalf("body = %v, want %v", req.Body, want)
	}
	if want := map[string]string{"pageIndex": "1", "pageSize": "10"}; !reflect.DeepEqual(req.QueryParams, want) {
		t.Fatalf("query params = %v, want %v", req.QueryParams, want)
	}
}

func TestOffsetLimitInjectPaging_BodyMode(t *testing.T) {
	pg := &spec.PagingSpec{
		PagingStrategy: spec.PagingStrategyOffsetLimit,
		PageParamsIn:   spec.PageParamsInBody,
		PageSizeParam:  "limit",
		PageSizeMax:    10,
	}
	tests := []struct {
		name       string
		body       any
		start      int
		count      int
		wantOffset int
		wantLimit  int
	}{
		{"keeps filters and writes item offset", map[string]any{"searchText": "keep", "offset": 99}, 25, 5, 25, 5},
		{"limit capped at page_size_max", map[string]any{}, 20, 50, 20, 10},
		{"nil body becomes an object", nil, 0, 10, 0, 10},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := &client.Request{Body: tc.body}
			offsetLimitStrategy{}.InjectPaging(req, pg, tc.start, tc.count)

			body, _ := req.Body.(map[string]any)
			if body["offset"] != tc.wantOffset || body["limit"] != tc.wantLimit {
				t.Fatalf("body = %v, want offset=%d limit=%d", req.Body, tc.wantOffset, tc.wantLimit)
			}
			if tc.name == "keeps filters and writes item offset" && body["searchText"] != "keep" {
				t.Fatalf("body = %v, filter dropped", req.Body)
			}
			if len(req.QueryParams) != 0 {
				t.Fatalf("query params = %v, want none in body mode", req.QueryParams)
			}
		})
	}
}

func TestInjectPaging_BodyModeDottedParams(t *testing.T) {
	pg := &spec.PagingSpec{
		PagingStrategy: spec.PagingStrategyOffsetLimit,
		PageParamsIn:   spec.PageParamsInBody,
		PageIndexParam: "filter.offset",
		PageSizeParam:  "filter.limit",
		PageSizeMax:    100,
	}
	req := &client.Request{Body: map[string]any{"filter": map[string]any{"status": "open"}, "other": 1}}
	offsetLimitStrategy{}.InjectPaging(req, pg, 20, 10)

	want := map[string]any{"filter": map[string]any{"status": "open", "offset": 20, "limit": 10}, "other": 1}
	if !reflect.DeepEqual(req.Body, want) {
		t.Fatalf("body = %v, want %v", req.Body, want)
	}

	pg.PagingStrategy = spec.PagingStrategyPageIndex
	pg.PageIndexParam = "filter.page"
	req = &client.Request{}
	pageIndexStrategy{}.InjectPaging(req, pg, 0, 10)
	want = map[string]any{"filter": map[string]any{"page": 0, "limit": 10}}
	if !reflect.DeepEqual(req.Body, want) {
		t.Fatalf("page_index body = %v, want %v", req.Body, want)
	}
}

func TestInjectPaging_BodyModeKeepsTypedNestedFilter(t *testing.T) {
	pg := &spec.PagingSpec{
		PagingStrategy: spec.PagingStrategyOffsetLimit,
		PageParamsIn:   spec.PageParamsInBody,
		PageIndexParam: "filter.offset",
		PageSizeParam:  "filter.limit",
		PageSizeMax:    100,
	}
	body, err := asJSONObject(map[string]any{"filter": map[string]string{"status": "open"}})
	if err != nil {
		t.Fatal(err)
	}
	req := &client.Request{Body: body}
	offsetLimitStrategy{}.InjectPaging(req, pg, 0, 10)

	got := req.Body.(map[string]any)["filter"].(map[string]any)
	if got["status"] != "open" || got["limit"] != 10 {
		t.Fatalf("filter = %v, want status kept and limit=10", got)
	}
}
