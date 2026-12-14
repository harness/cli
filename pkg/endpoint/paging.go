// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package endpoint

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/exprenv"
	"github.com/harness/cli/v3/pkg/hlog"
	"github.com/harness/cli/v3/pkg/spec"
)

// ErrSensitiveFetchUnsupported prevents custom fetchers from bypassing the client policy.
var ErrSensitiveFetchUnsupported = errors.New("sensitive requests do not support custom paging fetchers")

func sanitizePagingError(err error) error {
	if errors.Is(err, ErrSensitiveFetchUnsupported) {
		return ErrSensitiveFetchUnsupported
	}
	return client.SanitizeSensitiveError(err)
}

// ResolveFetchFn returns the FetchFn to use for ep. If ep.FetchFn is set it is
// looked up through ctx.Resolver; otherwise HTTPFetchFn is returned.
func ResolveFetchFn(ctx *cmdctx.Ctx, ep *spec.EndpointSpec) (cmdctx.FetchFn, error) {
	if ep.FetchFn == "" {
		return HTTPFetchFn, nil
	}
	if ctx.SensitiveHTTP {
		return nil, ErrSensitiveFetchUnsupported
	}
	if ctx.Resolver == nil {
		return nil, fmt.Errorf("fetch_fn %q declared but no resolver available", ep.FetchFn)
	}
	return ctx.Resolver.ResolveFetchFn(ep.FetchFn)
}

// ValidateSensitiveEndpoint rejects hooks and mutation strategies before they can run.
func ValidateSensitiveEndpoint(ep *spec.EndpointSpec) error {
	if ep.BodyFn != "" || ep.BodyTransform != "" || ep.QueryParamsFn != "" || len(ep.ValidatorsEndpoint) != 0 || ep.UpdateStrategy != "" || ep.CreateStrategy != "" {
		return client.ErrSensitiveHooksUnsupported
	}
	if ep.FetchFn != "" {
		return ErrSensitiveFetchUnsupported
	}
	return nil
}

// BuildRequest resolves path and base query params from ctx and ep into a client.Request.
func BuildRequest(ctx *cmdctx.Ctx, ep *spec.EndpointSpec) (_ *client.Request, resultErr error) {
	if ctx.SensitiveHTTP {
		defer func() { resultErr = sanitizePagingError(resultErr) }()
		if err := ValidateSensitiveEndpoint(ep); err != nil {
			return nil, err
		}
		if err := client.ValidateSensitiveValue(ctx.FlagValues); err != nil {
			return nil, err
		}
	}
	a := ctx.Auth
	if a == nil {
		return nil, fmt.Errorf("BuildRequest requires auth")
	}
	switch ctx.Level {
	case "org":
		copy := *a
		copy.ProjectID = ""
		a = &copy
	case "account":
		copy := *a
		copy.OrgID = ""
		copy.ProjectID = ""
		a = &copy
	}
	if ctx.SensitiveHTTP {
		scoped := *ctx
		scoped.Auth = a
		ctx = &scoped
	} else {
		origAuth := ctx.Auth
		ctx.Auth = a
		defer func() { ctx.Auth = origAuth }()
	}

	exprEnv := exprenv.Make(ctx)
	path, err := exprenv.ResolvePath(exprEnv, ep.Path)
	if err != nil {
		return nil, fmt.Errorf("resolving path %q: %w", ep.Path, err)
	}
	qp := map[string]string{
		"orgIdentifier":     a.OrgID,
		"projectIdentifier": a.ProjectID,
	}
	for paramName, exprStr := range ep.QueryParams {
		if result := exprenv.EvalExpr(exprEnv, exprStr); result != "" {
			qp[paramName] = result
		}
	}
	if err := ApplyQueryParamsFn(ctx, ep, qp); err != nil {
		return nil, err
	}
	method := ep.Method
	if method == "" {
		method = http.MethodGet
	}
	req := &client.Request{
		Method:      method,
		Path:        path,
		QueryParams: qp,
		NoAccountID: ep.NoAccountID,
		Sensitive:   ctx.SensitiveHTTP,
	}
	switch {
	case ep.BodyFn != "":
		if ctx.Resolver == nil {
			return nil, fmt.Errorf("body_fn %q declared but no resolver available", ep.BodyFn)
		}
		bf := ctx.Resolver.ResolveBodyFn(ep.BodyFn)
		if bf == nil {
			return nil, fmt.Errorf("body_fn %q not registered", ep.BodyFn)
		}
		body, err := bf(ctx)
		if err != nil {
			return nil, err
		}
		req.Body = body
	case len(ep.BodyParams) > 0:
		body, err := buildBody(ep, exprEnv)
		if err != nil {
			return nil, err
		}
		req.Body = body
	}
	if req.Body == nil && (method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch) {
		// gRPC-gateway rejects POST/PUT/PATCH with no body; send empty object.
		req.Body = map[string]any{}
	}
	if method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch {
		req.BodyContentType = "application/json"
	}
	if rb, ok := req.Body.(*cmdctx.RawBody); ok {
		req.Body, req.BodyContentType = rb.Content, rb.ContentType
	}
	if len(ep.RequestHeaders) > 0 {
		req.Headers = evalRequestHeaders(ep, exprEnv)
	}
	return req, nil
}

// ExtractItems applies ep.ItemsExpr to raw and returns the resulting slice.
// Returns nil when the expression doesn't resolve.
func ExtractItems(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, raw any) []any {
	exprEnv := exprenv.WithIt(exprenv.Make(ctx), raw)
	items, _ := exprenv.EvalItemsExpr(exprEnv, ep.ItemsExpr)
	return items
}

// HTTPFetchFn is the default FetchFn for spec-declared endpoints. It composes
// BuildRequest → InjectPaging → DoRequest → ExtractItems → ExtractPaging.
func HTTPFetchFn(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, wantStart, wantCount int, cursor any) (_ *cmdctx.PageResult, resultErr error) {
	if ctx.SensitiveHTTP {
		defer func() { resultErr = sanitizePagingError(resultErr) }()
		if err := ValidateSensitiveEndpoint(ep); err != nil {
			return nil, err
		}
	}
	pg := ep.Paging
	if pg == nil {
		return nil, fmt.Errorf("HTTPFetchFn called on endpoint with no paging spec")
	}
	strategy, err := MakePagingStrategy(pg.PagingStrategy)
	if err != nil {
		return nil, err
	}
	req, err := BuildRequest(ctx, ep)
	if err != nil {
		return nil, err
	}
	if err := runValidators(ctx, ep, cmdctx.EndpointRequest{
		Method:      req.Method,
		Path:        req.Path,
		QueryParams: req.QueryParams,
		Body:        req.Body,
		ContentType: req.BodyContentType,
	}); err != nil {
		return nil, err
	}
	if pg.PageParamsIn == spec.PageParamsInBody && req.Body != nil {
		if req.Body, err = asJSONObject(req.Body); err != nil {
			return nil, err
		}
	}
	pagingData := strategy.InjectPaging(req, pg, wantStart, wantCount)
	if ca, ok := strategy.(cursorAware); ok {
		ca.InjectCursor(req, pg, pagingData, cursor)
	}
	raw, headers, err := client.New(ctx).DoRequest(*req)
	if err != nil {
		if !ctx.SensitiveHTTP {
			hlog.Debug("HTTPFetchFn error", "noun", ctx.Noun, "err", err)
		}
		return nil, err
	}
	items := ExtractItems(ctx, ep, raw)
	if !ctx.SensitiveHTTP {
		hlog.Debug("HTTPFetchFn", "noun", ctx.Noun, "strategy", pg.PagingStrategy, "items", len(items))
	}
	return strategy.ExtractPaging(ctx, ep, raw, items, headers, pagingData)
}

// asJSONObject returns body as a plain map, round-tripping it through JSON so
// structs and typed maps, nested ones included, become map[string]any that
// setDotPath can extend. Numbers come back as float64.
func asJSONObject(body any) (map[string]any, error) {
	if m, ok := body.(map[string]any); ok && m == nil {
		return map[string]any{}, nil
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("page_params_in: body requires a JSON object request body, got %T: %w", body, err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil || m == nil {
		return nil, fmt.Errorf("page_params_in: body requires a JSON object request body, got %T", body)
	}
	return m, nil
}

// runValidators runs each of ep.ValidatorsEndpoint against req, returning the
// first error encountered.
func runValidators(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, req cmdctx.EndpointRequest) error {
	if len(ep.ValidatorsEndpoint) == 0 || ctx.Resolver == nil {
		return nil
	}
	for _, id := range ep.ValidatorsEndpoint {
		fn := ctx.Resolver.ResolveEndpointValidator(id)
		if fn == nil {
			return fmt.Errorf("validators_endpoint %q not registered", id)
		}
		if err := fn(ctx, req); err != nil {
			return err
		}
	}
	return nil
}

func evalRequestHeaders(ep *spec.EndpointSpec, exprEnv map[string]any) map[string]string {
	result := make(map[string]string, len(ep.RequestHeaders))
	for name, headerExpr := range ep.RequestHeaders {
		if v := exprenv.EvalExpr(exprEnv, headerExpr); v != "" {
			result[name] = v
		}
	}
	return result
}

func buildBody(ep *spec.EndpointSpec, exprEnv map[string]any) (map[string]any, error) {
	body := make(map[string]any)
	for dotPath, exprStr := range ep.BodyParams {
		result, err := exprenv.EvalExprAnyErr(exprEnv, exprStr)
		if err != nil {
			return nil, fmt.Errorf("body_params[%q]: %w", dotPath, err)
		}
		if result != nil {
			setDotPath(body, dotPath, result)
		}
	}
	return body, nil
}

func setDotPath(m map[string]any, path string, val any) {
	parts := strings.SplitN(path, ".", 2)
	if len(parts) == 1 {
		m[parts[0]] = val
		return
	}
	child, ok := m[parts[0]].(map[string]any)
	if !ok {
		child = map[string]any{}
		m[parts[0]] = child
	}
	setDotPath(child, parts[1], val)
}

func toInt64(v any) (int64, error) {
	switch n := v.(type) {
	case int64:
		return n, nil
	case float64:
		return int64(n), nil
	case int:
		return int64(n), nil
	case string:
		var i int64
		_, err := fmt.Sscanf(n, "%d", &i)
		if err != nil {
			return 0, fmt.Errorf("cannot parse %q as int64", n)
		}
		return i, nil
	default:
		return 0, fmt.Errorf("cannot convert %T to int64", v)
	}
}
