package registry

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/spec"
)

func TestBodyTransform_GetThenPut(t *testing.T) {
	getResp := `{"data":{"name":"old","at":"t"}}`
	ep := &spec.EndpointSpec{
		Path:           "/widgets/w1",
		Method:         "PUT",
		UpdateStrategy: spec.UpdateStrategyGetThenPut,
		UpdateBodyPick: "it.data",
		BodyTransform:  "test:fix",
	}

	t.Run("sees_body_after_set_and_sends_transformed", func(t *testing.T) {
		srv, caps := sequenceServer(t, []string{getResp, `{}`})
		ctx := testCtx(srv.URL, nil)
		ctx.Noun = "widget"
		reg := testNounRegistry(t)
		reg.RegisterBodyTransformFn("test:fix", func(ctx *cmdctx.Ctx, body any) (any, error) {
			m := body.(map[string]any)
			keys := make([]string, 0, len(ctx.SetArgs))
			for k := range ctx.SetArgs {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			m["at"] = map[string]any{"seconds": float64(1)}
			m["updateMask"] = strings.Join(keys, ",")
			return m, nil
		})
		ctx.Resolver = reg
		ctx.SetArgs = map[string]string{"name": "foo"}

		if _, _, err := callEndpointFull(ctx, ep, nil); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		put := bodyMap(t, (*caps)[1].body)
		if put["name"] != "foo" || put["updateMask"] != "name" {
			t.Fatalf("PUT body = %v, want name=foo (mutation applied before transform) and updateMask=name", put)
		}
		if at, ok := put["at"].(map[string]any); !ok || at["seconds"] != float64(1) {
			t.Fatalf("PUT body at = %v, want {seconds:1}", put["at"])
		}
	})

	t.Run("transform_error_sends_no_put", func(t *testing.T) {
		srv, caps := sequenceServer(t, []string{getResp, `{}`})
		ctx := testCtx(srv.URL, nil)
		ctx.Noun = "widget"
		reg := testNounRegistry(t)
		boom := errors.New("boom")
		reg.RegisterBodyTransformFn("test:fix", func(*cmdctx.Ctx, any) (any, error) { return nil, boom })
		ctx.Resolver = reg

		_, _, err := callEndpointFull(ctx, ep, nil)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want wrapping boom", err)
		}
		if len(*caps) != 1 || (*caps)[0].method != "GET" {
			t.Fatalf("requests = %v, want GET only", *caps)
		}
	})
}

func TestSensitiveEndpointRejectsHooksBeforeExecution(t *testing.T) {
	for name, ep := range map[string]spec.EndpointSpec{
		"body":            {Method: "POST", BodyFn: "test:hook"},
		"transform":       {Method: "POST", BodyParams: map[string]string{"value": `flags.value`}, BodyTransform: "test:hook"},
		"query":           {Method: "GET", QueryParamsFn: "test:hook"},
		"validator":       {Method: "POST", ValidatorsEndpoint: []string{"test:hook"}},
		"update strategy": {Method: "PUT", UpdateStrategy: spec.UpdateStrategyGetThenPut},
		"create strategy": {Method: "POST", CreateStrategy: spec.CreateStrategySetFields},
	} {
		for _, preview := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/preview=%t", name, preview), func(t *testing.T) {
				called := false
				reg := New()
				reg.RegisterBodyFn("test:hook", func(*cmdctx.Ctx) (any, error) { called = true; return nil, nil })
				reg.RegisterBodyTransformFn("test:hook", func(*cmdctx.Ctx, any) (any, error) { called = true; return nil, nil })
				reg.RegisterQueryParamsFn("test:hook", func(*cmdctx.Ctx) (map[string]string, error) { called = true; return nil, nil })
				reg.RegisterEndpointValidatorFn("test:hook", func(*cmdctx.Ctx, cmdctx.EndpointRequest) error { called = true; return nil })
				ctx := testCtx("https://example.test", map[string]any{"value": "synthetic-sensitive"})
				ctx.Resolver, ctx.SensitiveHTTP = reg, true
				var out bytes.Buffer
				if preview {
					ctx.RequestPreview = &out
				}
				ep.Path = "/items"
				_, err := CallEndpoint(ctx, &ep)
				if !errors.Is(err, client.ErrSensitiveHooksUnsupported) || called || out.Len() != 0 {
					t.Fatal("sensitive endpoint invoked a hook or previewed an unsupported request")
				}
			})
		}
	}
}

func TestSensitiveEndpointBodyParams(t *testing.T) {
	const fixture = "synthetic-registry-sensitive"
	srv, cap := captureServer(t, `{"value":"`+fixture+`"}`)
	ctx := testCtx(srv.URL, map[string]any{"value": fixture})
	ctx.SensitiveHTTP = true
	result, err := CallEndpoint(ctx, &spec.EndpointSpec{Path: "/items", Method: "POST", BodyParams: map[string]string{"value": `flags.value`}})
	if err != nil || result.(map[string]any)["value"] != fixture || bodyMap(t, cap.body)["value"] != fixture {
		t.Fatal("sensitive body_params request did not preserve the body and result")
	}
}

func TestSensitiveEndpointDoesNotRender(t *testing.T) {
	srv, cap := captureServer(t, `{"value":"synthetic-private"}`)
	ctx := testCtx(srv.URL, nil)
	ctx.SensitiveHTTP = true
	ep := &spec.EndpointSpec{Path: "/items", ListTransformFn: "test:hook"}
	if _, err := RunEndpoint(ctx, ep); !errors.Is(err, ErrSensitiveEndpointRenderingUnsupported) {
		t.Fatal("sensitive endpoint rendering was not rejected")
	}
	if err := RunListEndpoint(ctx, ep); !errors.Is(err, ErrSensitiveEndpointRenderingUnsupported) || cap.method != "" {
		t.Fatal("sensitive list rendering sent a request")
	}
}

func TestSensitiveEndpointParallel(t *testing.T) {
	const fixture = "synthetic-parallel-sensitive"
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusConflict)
		fmt.Fprintf(w, `{"message":%q}`, fixture)
	}))
	defer srv.Close()
	ctx := testCtx(srv.URL, map[string]any{"value": fixture})
	ctx.SensitiveHTTP, ctx.Level = true, "account"
	ep := &spec.EndpointSpec{Path: "/items", Method: "POST", BodyParams: map[string]string{"value": `flags.value`}}
	const workers = 16
	var wg sync.WaitGroup
	failures := make(chan bool, workers)
	for range workers {
		wg.Go(func() {
			_, err := CallEndpoint(ctx, ep)
			var apiErr *client.APIError
			failures <- !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || strings.Contains(err.Error(), fixture)
		})
	}
	wg.Wait()
	close(failures)
	for failed := range failures {
		if failed {
			t.Fatal("parallel sensitive request leaked or lost its status")
		}
	}
	if calls.Load() != workers {
		t.Fatal("not all requests reached the server")
	}
}

func TestSensitiveEndpointIDHintIsNotAppended(t *testing.T) {
	const fixture = "synthetic-id-hint"
	ctx := &cmdctx.Ctx{SensitiveHTTP: true, IdHint: fixture}
	err := withIdHint(ctx, &client.APIError{Status: http.StatusBadRequest, Msg: "response body omitted"})
	if strings.Contains(err.Error(), fixture) {
		t.Fatal("sensitive error included an ID hint")
	}
}

func TestBodyTransform_DefaultWritePath(t *testing.T) {
	srv, cap := captureServer(t, `{}`)
	ctx := testCtx(srv.URL, nil)
	reg := testNounRegistry(t)
	reg.RegisterBodyTransformFn("test:fix", func(_ *cmdctx.Ctx, body any) (any, error) {
		body.(map[string]any)["added"] = true
		return body, nil
	})
	ctx.Resolver = reg
	ep := &spec.EndpointSpec{
		Path:          "/widgets",
		Method:        "POST",
		BodyParams:    map[string]string{"name": `"w"`},
		BodyTransform: "test:fix",
	}
	if _, _, err := callEndpointFull(ctx, ep, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := bodyMap(t, cap.body)
	if got["name"] != "w" || got["added"] != true {
		t.Fatalf("body = %v, want name=w and added=true", got)
	}
	if cap.contentType != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", cap.contentType)
	}
}

func TestValidateEndpointConstraints_BodyTransform(t *testing.T) {
	for name, tc := range map[string]struct {
		ep      spec.EndpointSpec
		wantErr string
	}{
		"get":        {spec.EndpointSpec{Method: "GET", BodyTransform: "m:f"}, "POST, PUT or PATCH"},
		"yaml":       {spec.EndpointSpec{Method: "PUT", ContentType: "application/yaml", BodyTransform: "m:f"}, "JSON body"},
		"kv":         {spec.EndpointSpec{Method: "PUT", UpdateStrategy: spec.UpdateStrategyGetThenPutKV, BodyTransform: "m:f"}, "not supported"},
		"set-fields": {spec.EndpointSpec{Method: "POST", CreateStrategy: spec.CreateStrategySetFields, BodyTransform: "m:f"}, "not supported"},
		"file-body":  {spec.EndpointSpec{Method: "POST", FileBody: spec.FileBodyOptional, BodyTransform: "m:f"}, "file_body"},
		"no-body":    {spec.EndpointSpec{Method: "POST", BodyTransform: "m:f"}, "needs a body"},
	} {
		t.Run(name, func(t *testing.T) {
			ep := tc.ep
			err := validateEndpointConstraints(&spec.CommandSpec{Command: "update widget", HandlerType: spec.HandlerEndpoint, VerbHandler: VerbUpdate, Endpoint: &ep})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateEndpointConstraints_BodyTransformAllowed(t *testing.T) {
	for name, ep := range map[string]spec.EndpointSpec{
		"body_params":       {Method: "POST", BodyParams: map[string]string{"a": "1"}, BodyTransform: "m:f"},
		"empty body_params": {Method: "POST", BodyParams: map[string]string{}, BodyTransform: "m:f"},
		"body_fn":           {Method: "POST", BodyFn: "m:body", BodyTransform: "m:f"},
		"get-then-put":      {Method: "PUT", UpdateStrategy: spec.UpdateStrategyGetThenPut, BodyTransform: "m:f"},
		"get-then-patch":    {Method: "PATCH", UpdateStrategy: spec.UpdateStrategyGetThenPatch, BodyTransform: "m:f"},
	} {
		t.Run(name, func(t *testing.T) {
			ep := ep
			cs := &spec.CommandSpec{Command: "update widget", HandlerType: spec.HandlerEndpoint, VerbHandler: VerbUpdate, Endpoint: &ep}
			if err := validateEndpointConstraints(cs); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestValidateEndpointConstraints_BodyTransformRejectsPaging(t *testing.T) {
	cs := &spec.CommandSpec{
		Command:     "list widget",
		HandlerType: spec.HandlerEndpoint,
		VerbHandler: VerbList,
		Endpoint: &spec.EndpointSpec{
			Method:        "POST",
			ItemsExpr:     "it",
			BodyParams:    map[string]string{"a": "1"},
			BodyTransform: "m:f",
			Paging:        &spec.PagingSpec{PagingStrategy: spec.PagingStrategyFlatList},
		},
	}
	err := validateEndpointConstraints(cs)
	if err == nil || !strings.Contains(err.Error(), "body_transform is not supported with paging") {
		t.Fatalf("err = %v, want body_transform paging rejection", err)
	}
}
