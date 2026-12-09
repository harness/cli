// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package endpoint

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/exprenv"
	"github.com/harness/cli/v3/pkg/spec"
)

// PagingStrategy encapsulates the inject/extract logic for one paging style.
// InjectPaging mutates req with the appropriate query params and returns opaque
// state that ExtractPaging will need to interpret the response.
// ExtractPaging builds a PageResult from the raw response, response headers, and
// the opaque state produced by InjectPaging.
type PagingStrategy interface {
	InjectPaging(req *client.Request, pg *spec.PagingSpec, wantStart, wantCount int) any
	ExtractPaging(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, raw any, items []any, headers http.Header, pagingData any) (*cmdctx.PageResult, error)
}

// cursorAware is implemented by strategies whose requests depend on the previous page's
// cursor. HTTPFetchFn calls InjectCursor after InjectPaging, with the state InjectPaging returned.
type cursorAware interface {
	InjectCursor(req *client.Request, pg *spec.PagingSpec, pagingData any, cursor any)
}

// MakePagingStrategy returns the PagingStrategy implementation for strategyName.
func MakePagingStrategy(strategyName string) (PagingStrategy, error) {
	switch strategyName {
	case spec.PagingStrategyFlatList, spec.PagingStrategyNone:
		return flatListStrategy{}, nil
	case spec.PagingStrategyPageIndex:
		return pageIndexStrategy{}, nil
	case spec.PagingStrategyPageHeader:
		return pageHeaderStrategy{}, nil
	case spec.PagingStrategyOffsetLimit:
		return offsetLimitStrategy{}, nil
	case spec.PagingStrategyCursor:
		return cursorStrategy{}, nil
	default:
		return nil, fmt.Errorf("unsupported paging strategy %q", strategyName)
	}
}

// ---------------------------------------------------------------------------
// flat_list / none
// ---------------------------------------------------------------------------

type flatListStrategy struct{}

func (flatListStrategy) InjectPaging(_ *client.Request, _ *spec.PagingSpec, _, _ int) any {
	return nil
}

func (flatListStrategy) ExtractPaging(_ *cmdctx.Ctx, _ *spec.EndpointSpec, raw any, items []any, _ http.Header, _ any) (*cmdctx.PageResult, error) {
	return &cmdctx.PageResult{
		Raw:         raw,
		Items:       items,
		StartOffset: 0,
		Last:        true,
		HasTotal:    true,
		Total:       int64(len(items)),
	}, nil
}

// ---------------------------------------------------------------------------
// page_index
// ---------------------------------------------------------------------------

type pageIndexStrategy struct{}

type pageIndexData struct {
	pageIndex   int
	pageSize    int
	startOffset int
}

func (pageIndexStrategy) InjectPaging(req *client.Request, pg *spec.PagingSpec, wantStart, wantCount int) any {
	pageSize := pg.PageSizeMax
	wantEnd := wantStart + wantCount
	var pageIndex int
	if wantEnd <= pageSize {
		pageSize = wantEnd
		pageIndex = 0
	} else {
		pageIndex = wantStart / pageSize
	}
	startOffset := pageIndex * pageSize

	indexParam := pg.PageIndexParam
	if indexParam == "" {
		indexParam = "pageIndex"
	}
	if pg.PageParamsIn == spec.PageParamsInBody {
		body, _ := req.Body.(map[string]any)
		if body == nil {
			body = map[string]any{}
			req.Body = body
		}
		setDotPath(body, indexParam, pageIndex)
		if pg.PageSizeParam != "" && pageSize > 0 {
			setDotPath(body, pg.PageSizeParam, pageSize)
		}
	} else {
		if req.QueryParams == nil {
			req.QueryParams = map[string]string{}
		}
		req.QueryParams[indexParam] = strconv.Itoa(pageIndex)
		if pg.PageSizeParam != "" && pageSize > 0 {
			req.QueryParams[pg.PageSizeParam] = strconv.Itoa(pageSize)
		}
	}

	return pageIndexData{pageIndex: pageIndex, pageSize: pageSize, startOffset: startOffset}
}

func (pageIndexStrategy) ExtractPaging(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, raw any, items []any, _ http.Header, pagingData any) (*cmdctx.PageResult, error) {
	d := pagingData.(pageIndexData)

	pr := &cmdctx.PageResult{
		Raw:         raw,
		Items:       items,
		StartOffset: d.startOffset,
	}

	if ep.Paging.TotalExpr != "" {
		exprEnv := exprenv.WithIt(exprenv.Make(ctx), raw)
		v, ok := exprenv.EvalExprAny(exprEnv, ep.Paging.TotalExpr)
		if !ok {
			return nil, fmt.Errorf("page_index: total_expr %q did not resolve", ep.Paging.TotalExpr)
		}
		n, err := toInt64(v)
		if err != nil {
			return nil, fmt.Errorf("page_index: total_expr %q resolved to unexpected type %T", ep.Paging.TotalExpr, v)
		}
		pr.HasTotal, pr.Total = true, n
	}

	pr.Last = len(items) == 0 ||
		(d.pageSize > 0 && len(items) < d.pageSize) ||
		(pr.HasTotal && int64(d.startOffset+len(items)) >= pr.Total)

	return pr, nil
}

// ---------------------------------------------------------------------------
// page_header
// ---------------------------------------------------------------------------

type pageHeaderStrategy struct{}

type pageHeaderData struct {
	pageIndex   int
	pageSize    int
	startOffset int
}

func (pageHeaderStrategy) InjectPaging(req *client.Request, pg *spec.PagingSpec, wantStart, wantCount int) any {
	pageSize := pg.PageSizeMax
	wantEnd := wantStart + wantCount
	var pageIndex int
	if wantEnd <= pageSize {
		pageSize = wantEnd
		pageIndex = 0
	} else {
		pageIndex = wantStart / pageSize
	}
	startOffset := pageIndex * pageSize

	indexParam := pg.PageIndexParam
	if indexParam == "" {
		indexParam = "pageIndex"
	}
	if req.QueryParams == nil {
		req.QueryParams = map[string]string{}
	}
	req.QueryParams[indexParam] = strconv.Itoa(pageIndex + pg.PageBase)
	if pg.PageSizeParam != "" && pageSize > 0 {
		req.QueryParams[pg.PageSizeParam] = strconv.Itoa(pageSize)
	}

	return pageHeaderData{pageIndex: pageIndex, pageSize: pageSize, startOffset: startOffset}
}

func (pageHeaderStrategy) ExtractPaging(_ *cmdctx.Ctx, ep *spec.EndpointSpec, raw any, items []any, headers http.Header, pagingData any) (*cmdctx.PageResult, error) {
	d := pagingData.(pageHeaderData)

	totalHeader := ep.Paging.TotalHeader
	if totalHeader == "" {
		totalHeader = "X-Total-Elements"
	}

	pr := &cmdctx.PageResult{
		Raw:         raw,
		Items:       items,
		StartOffset: d.startOffset,
	}
	if v, err := strconv.ParseInt(headers.Get(totalHeader), 10, 64); err == nil {
		pr.HasTotal, pr.Total = true, v
	} else if ep.Paging.IsCountable() {
		return nil, fmt.Errorf("page_header: missing or invalid %s header", totalHeader)
	}

	pr.Last = len(items) == 0 ||
		(d.pageSize > 0 && len(items) < d.pageSize) ||
		(pr.HasTotal && int64(d.startOffset+len(items)) >= pr.Total)

	return pr, nil
}

// ---------------------------------------------------------------------------
// offset_limit
// ---------------------------------------------------------------------------

// offsetLimitStrategy sends offset=wantStart and limit=pageSize directly.
// Used for APIs that use item-count offsets rather than page numbers (e.g. FME).
type offsetLimitStrategy struct{}

type offsetLimitData struct {
	offset   int
	pageSize int
}

func (offsetLimitStrategy) InjectPaging(req *client.Request, pg *spec.PagingSpec, wantStart, wantCount int) any {
	pageSize := pg.PageSizeMax
	if wantCount < pageSize {
		pageSize = wantCount
	}
	offset := wantStart

	offsetParam := pg.PageIndexParam
	if offsetParam == "" {
		offsetParam = "offset"
	}
	if pg.PageParamsIn == spec.PageParamsInBody {
		body, _ := req.Body.(map[string]any)
		if body == nil {
			body = map[string]any{}
			req.Body = body
		}
		setDotPath(body, offsetParam, offset)
		if pg.PageSizeParam != "" && pageSize > 0 {
			setDotPath(body, pg.PageSizeParam, pageSize)
		}
	} else {
		if req.QueryParams == nil {
			req.QueryParams = map[string]string{}
		}
		req.QueryParams[offsetParam] = strconv.Itoa(offset)
		if pg.PageSizeParam != "" && pageSize > 0 {
			req.QueryParams[pg.PageSizeParam] = strconv.Itoa(pageSize)
		}
	}

	return offsetLimitData{offset: offset, pageSize: pageSize}
}

func (offsetLimitStrategy) ExtractPaging(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, raw any, items []any, _ http.Header, pagingData any) (*cmdctx.PageResult, error) {
	d := pagingData.(offsetLimitData)

	pr := &cmdctx.PageResult{
		Raw:         raw,
		Items:       items,
		StartOffset: d.offset,
	}

	if ep.Paging.TotalExpr != "" {
		exprEnv := exprenv.WithIt(exprenv.Make(ctx), raw)
		v, ok := exprenv.EvalExprAny(exprEnv, ep.Paging.TotalExpr)
		if !ok {
			return nil, fmt.Errorf("offset_limit: total_expr %q did not resolve", ep.Paging.TotalExpr)
		}
		n, err := toInt64(v)
		if err != nil {
			return nil, fmt.Errorf("offset_limit: total_expr %q resolved to unexpected type %T", ep.Paging.TotalExpr, v)
		}
		pr.HasTotal, pr.Total = true, n
	}

	pr.Last = len(items) == 0 ||
		(d.pageSize > 0 && len(items) < d.pageSize) ||
		(pr.HasTotal && int64(d.offset+len(items)) >= pr.Total)

	return pr, nil
}

// ---------------------------------------------------------------------------
// cursor
// ---------------------------------------------------------------------------

// cursorStrategy walks pages with opaque tokens: each response names the next page's cursor and
// the next request sends it back. There is no random access, so a first request with wantStart > 0
// starts from the first page and the driver's slice math skips the leading items; the driver then
// carries the cursor forward (pos is the absolute index of the next item).
type cursorStrategy struct{}

type cursorData struct {
	wantCount   int
	startOffset int
	// wantEnd is the absolute index the caller wants items up to, so a page that already covers it
	// needs no further cursor.
	wantEnd int
	// sentCursor is the cursor this request carried, to catch a server that returns it again.
	sentCursor string
}

func (cursorStrategy) InjectPaging(req *client.Request, pg *spec.PagingSpec, wantStart, wantCount int) any {
	pageSize := min(pg.PageSizeMax, wantCount)
	if wantStart > 0 {
		// Skipping to an offset walks every earlier page, so use the largest pages.
		pageSize = pg.PageSizeMax
	}
	if req.QueryParams == nil {
		req.QueryParams = map[string]string{}
	}
	if pg.PageSizeParam != "" && pageSize > 0 {
		req.QueryParams[pg.PageSizeParam] = strconv.Itoa(pageSize)
	}
	return &cursorData{wantCount: wantCount, startOffset: wantStart, wantEnd: wantStart + wantCount}
}

func (cursorStrategy) InjectCursor(req *client.Request, pg *spec.PagingSpec, pagingData any, cursor any) {
	d := pagingData.(*cursorData)
	token, _ := cursor.(string)
	if token == "" {
		// First call: the response starts at item 0 whatever offset was wanted.
		d.startOffset = 0
		return
	}
	req.QueryParams[pg.CursorParam] = token
	d.sentCursor = token
	// Mid-walk, only the remaining items are wanted: undo the max page size used to skip ahead.
	if pg.PageSizeParam != "" && d.wantCount > 0 {
		req.QueryParams[pg.PageSizeParam] = strconv.Itoa(min(pg.PageSizeMax, d.wantCount))
	}
}

func (cursorStrategy) ExtractPaging(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, raw any, items []any, _ http.Header, pagingData any) (*cmdctx.PageResult, error) {
	d := pagingData.(*cursorData)
	pr := &cmdctx.PageResult{Raw: raw, Items: items, StartOffset: d.startOffset}

	exprEnv := exprenv.WithIt(exprenv.Make(ctx), raw)
	if v, ok := exprenv.EvalExprAny(exprEnv, ep.Paging.NextCursorExpr); ok {
		if token, isString := v.(string); isString && token != "" {
			pr.NextCursor = token
		}
	}
	if pr.NextCursor == nil {
		// No cursor ends the walk. If the response still says more results exist, ending quietly would
		// drop them, so fail when the caller wanted items beyond this page.
		more, ok := exprenv.EvalExprAny(exprEnv, ep.Paging.HasMoreExpr)
		if hasMore, _ := more.(bool); ep.Paging.HasMoreExpr != "" && ok && hasMore &&
			d.startOffset+len(items) < d.wantEnd {
			return nil, fmt.Errorf("the response reports more results but returned no cursor, " +
				"so the remaining items cannot be fetched (is cursor paging enabled on the server?)")
		}
	} else if pr.NextCursor == d.sentCursor {
		return nil, fmt.Errorf("the server returned the cursor it was sent, so paging cannot advance")
	}
	// An empty page is not the end by itself: only a missing cursor is.
	pr.Last = pr.NextCursor == nil
	return pr, nil
}
