// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package endpoint

import (
	"reflect"
	"strconv"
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

func TestPageIndexInjectPaging_PageBase(t *testing.T) {
	tests := []struct {
		name      string
		inBody    bool
		base      int
		start     int
		count     int
		wantPage  int
		wantSize  int
		wantStart int
	}{
		{"query one-based first page", false, 1, 0, 10, 1, 10, 0},
		{"query one-based later page", false, 1, 25, 5, 3, 10, 20},
		{"query zero-based unchanged", false, 0, 25, 5, 2, 10, 20},
		{"body one-based first page", true, 1, 0, 10, 1, 10, 0},
		{"body one-based later page", true, 1, 10, 5, 2, 10, 10},
		{"body zero-based unchanged", true, 0, 10, 5, 1, 10, 10},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pg := &spec.PagingSpec{
				PagingStrategy: spec.PagingStrategyPageIndex,
				PageIndexParam: "page",
				PageSizeParam:  "size",
				PageSizeMax:    10,
				PageBase:       tc.base,
			}
			if tc.inBody {
				pg.PageParamsIn = spec.PageParamsInBody
			}
			req := &client.Request{}

			data := pageIndexStrategy{}.InjectPaging(req, pg, tc.start, tc.count).(pageIndexData)

			var gotPage any
			if tc.inBody {
				gotPage = req.Body.(map[string]any)["page"]
			} else {
				gotPage = req.QueryParams["page"]
			}
			wantPage := any(tc.wantPage)
			if !tc.inBody {
				wantPage = strconv.Itoa(tc.wantPage)
			}
			if gotPage != wantPage {
				t.Fatalf("page = %v, want %v", gotPage, wantPage)
			}
			if data.pageSize != tc.wantSize || data.startOffset != tc.wantStart {
				t.Fatalf("pageSize=%d startOffset=%d, want %d and %d", data.pageSize, data.startOffset, tc.wantSize, tc.wantStart)
			}
		})
	}
}
