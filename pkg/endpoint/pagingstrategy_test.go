// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package endpoint

import (
	"fmt"
	"reflect"
	"strconv"
	"testing"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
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

func cursorSpec() *spec.PagingSpec {
	return &spec.PagingSpec{
		PagingStrategy: spec.PagingStrategyCursor,
		PageSizeParam:  "size",
		PageSizeMax:    100,
		CursorParam:    "cursor",
		NextCursorExpr: "it.nextCursor",
	}
}

func TestCursorStrategy_Request(t *testing.T) {
	tests := []struct {
		name       string
		start      int
		count      int
		cursor     any
		wantSize   string
		wantCursor string
		wantOffset int
	}{
		{"first page uses the wanted count", 0, 20, nil, "20", "", 0},
		{"count above the max is capped", 0, 5000, nil, "100", "", 0},
		{"offset first call starts at item 0 with max pages", 40, 10, nil, "100", "", 0},
		{"later page sends the cursor and keeps the position", 100, 20, "tok", "20", "tok", 100},
		{"empty cursor counts as the first call", 0, 20, "", "20", "", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := &client.Request{}
			data := cursorStrategy{}.InjectPaging(req, cursorSpec(), tc.start, tc.count)
			cursorStrategy{}.InjectCursor(req, cursorSpec(), data, tc.cursor)

			if got := req.QueryParams["size"]; got != tc.wantSize {
				t.Errorf("size = %q, want %q", got, tc.wantSize)
			}
			if got := req.QueryParams["cursor"]; got != tc.wantCursor {
				t.Errorf("cursor = %q, want %q", got, tc.wantCursor)
			}
			if got := data.(*cursorData).startOffset; got != tc.wantOffset {
				t.Errorf("startOffset = %d, want %d", got, tc.wantOffset)
			}
		})
	}
}

func TestCursorStrategy_ExtractPaging(t *testing.T) {
	ep := &spec.EndpointSpec{Paging: cursorSpec()}
	items := []any{"a", "b"}

	t.Run("next cursor continues the walk", func(t *testing.T) {
		pr, err := cursorStrategy{}.ExtractPaging(&cmdctx.Ctx{}, ep, map[string]any{"nextCursor": "tok2"}, items, nil,
			&cursorData{startOffset: 7})
		if err != nil {
			t.Fatal(err)
		}
		if pr.Last || pr.NextCursor != "tok2" || pr.StartOffset != 7 || pr.HasTotal {
			t.Fatalf("got %+v, want not last, cursor tok2, offset 7, no total", pr)
		}
	})

	t.Run("missing or empty next cursor ends the walk", func(t *testing.T) {
		for _, raw := range []any{map[string]any{}, map[string]any{"nextCursor": ""}} {
			pr, err := cursorStrategy{}.ExtractPaging(&cmdctx.Ctx{}, ep, raw, items, nil, &cursorData{})
			if err != nil {
				t.Fatal(err)
			}
			if !pr.Last || pr.NextCursor != nil {
				t.Fatalf("raw %v: got %+v, want last with no cursor", raw, pr)
			}
		}
	})

	t.Run("empty page with a cursor does not end the walk", func(t *testing.T) {
		pr, err := cursorStrategy{}.ExtractPaging(&cmdctx.Ctx{}, ep, map[string]any{"nextCursor": "tok"}, nil, nil,
			&cursorData{})
		if err != nil {
			t.Fatal(err)
		}
		if pr.Last || pr.NextCursor != "tok" {
			t.Fatalf("got %+v, want not last with cursor tok", pr)
		}
	})

	t.Run("empty page without a cursor ends the walk", func(t *testing.T) {
		pr, _ := cursorStrategy{}.ExtractPaging(&cmdctx.Ctx{}, ep, map[string]any{}, nil, nil, &cursorData{})
		if !pr.Last {
			t.Fatalf("got %+v, want last", pr)
		}
	})
}

func TestCursorStrategy_HasMoreWithoutCursor(t *testing.T) {
	pg := cursorSpec()
	pg.HasMoreExpr = "it.hasMore"
	ep := &spec.EndpointSpec{Paging: pg}
	items := []any{"a", "b"}
	more := map[string]any{"hasMore": true}

	t.Run("more wanted than the page holds is an error", func(t *testing.T) {
		_, err := cursorStrategy{}.ExtractPaging(&cmdctx.Ctx{}, ep, more, items, nil, &cursorData{wantEnd: 100})
		if err == nil {
			t.Fatal("want an error: hasMore is true, no cursor, and more items are wanted")
		}
	})

	t.Run("a page that already covers the request is fine", func(t *testing.T) {
		pr, err := cursorStrategy{}.ExtractPaging(&cmdctx.Ctx{}, ep, more, items, nil, &cursorData{wantEnd: 2})
		if err != nil || !pr.Last {
			t.Fatalf("got %+v, err %v, want last without error", pr, err)
		}
	})

	t.Run("hasMore false ends quietly", func(t *testing.T) {
		pr, err := cursorStrategy{}.ExtractPaging(&cmdctx.Ctx{}, ep, map[string]any{"hasMore": false}, items, nil,
			&cursorData{wantEnd: 100})
		if err != nil || !pr.Last {
			t.Fatalf("got %+v, err %v, want last without error", pr, err)
		}
	})

	t.Run("without has_more_expr the check is off", func(t *testing.T) {
		plain := &spec.EndpointSpec{Paging: cursorSpec()}
		pr, err := cursorStrategy{}.ExtractPaging(&cmdctx.Ctx{}, plain, more, items, nil, &cursorData{wantEnd: 100})
		if err != nil || !pr.Last {
			t.Fatalf("got %+v, err %v, want last without error", pr, err)
		}
	})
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

type pagesResolver struct {
	cmdctx.Resolver
	fn cmdctx.FetchFn
}

func (r pagesResolver) ResolveFetchFn(string) (cmdctx.FetchFn, error) { return r.fn, nil }

// TestFetchRange_EmptyPageWithCursorKeepsWalking checks the driver: an empty page that still names a
// next cursor must not end the walk or trip the stall guard.
func TestFetchRange_EmptyPageWithCursorKeepsWalking(t *testing.T) {
	pages := []*cmdctx.PageResult{
		{Items: []any{"a", "b"}, StartOffset: 0, NextCursor: "c1"},
		{Items: nil, StartOffset: 2, NextCursor: "c2"},
		{Items: []any{"c"}, StartOffset: 2, Last: true},
	}
	call := 0
	fn := func(_ *cmdctx.Ctx, _ *spec.EndpointSpec, _ int, _ int, _ any) (*cmdctx.PageResult, error) {
		p := pages[call]
		call++
		return p, nil
	}
	ctx := &cmdctx.Ctx{Resolver: pagesResolver{fn: fn}}
	ep := &spec.EndpointSpec{FetchFn: "pages", Paging: cursorSpec()}

	items, _, err := fetchRange(ctx, ep, 0, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 || call != 3 {
		t.Fatalf("items %v after %d fetches, want 3 items after 3 fetches", items, call)
	}
}

func cursorWalk(t *testing.T, pages func(call int) *cmdctx.PageResult) (items []any, calls int, err error) {
	t.Helper()
	fn := func(_ *cmdctx.Ctx, _ *spec.EndpointSpec, _ int, _ int, _ any) (*cmdctx.PageResult, error) {
		calls++
		return pages(calls - 1), nil
	}
	ctx := &cmdctx.Ctx{Resolver: pagesResolver{fn: fn}}
	ep := &spec.EndpointSpec{FetchFn: "pages", Paging: cursorSpec()}
	items, _, err = fetchRange(ctx, ep, 0, 1000, nil)
	return items, calls, err
}

func TestFetchRange_CursorCycleFails(t *testing.T) {
	cursors := []string{"A", "B", "A"}
	_, calls, err := cursorWalk(t, func(i int) *cmdctx.PageResult {
		return &cmdctx.PageResult{Items: []any{i}, StartOffset: i, NextCursor: cursors[i%3]}
	})
	if err == nil || calls != 3 {
		t.Fatalf("calls %d err %v, want an error on the third fetch when cursor A repeats", calls, err)
	}
}

func TestFetchRange_EndlessEmptyPagesFail(t *testing.T) {
	_, calls, err := cursorWalk(t, func(i int) *cmdctx.PageResult {
		return &cmdctx.PageResult{StartOffset: 0, NextCursor: fmt.Sprintf("c%d", i)}
	})
	if err == nil || calls != maxConsecutiveEmptyPages+1 {
		t.Fatalf("calls %d err %v, want an error after %d empty pages", calls, err, maxConsecutiveEmptyPages+1)
	}
}

func TestFetchRange_EmptyPagesResetWhenItemsReturn(t *testing.T) {
	// 15 empty pages, one with items, 15 more empty pages: never 21 in a row.
	_, _, err := cursorWalk(t, func(i int) *cmdctx.PageResult {
		pr := &cmdctx.PageResult{StartOffset: 0, NextCursor: fmt.Sprintf("c%d", i)}
		switch {
		case i == 15:
			pr.Items = []any{"x"}
		case i >= 31:
			pr.NextCursor, pr.Last = nil, true
		}
		if i > 15 {
			pr.StartOffset = 1
		}
		return pr
	})
	if err != nil {
		t.Fatalf("err %v, want none: empty pages are never more than the cap in a row", err)
	}
}
