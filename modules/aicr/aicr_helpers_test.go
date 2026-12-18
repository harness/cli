// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aicr

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/registry"
	"github.com/harness/cli/v3/pkg/spec"
	"go.yaml.in/yaml/v3"
)

type reply struct {
	status int
	body   string
	total  string
}

func ok(body string) reply               { return reply{http.StatusOK, body, ""} }
func resp(status int, body string) reply { return reply{status, body, ""} }
func paged(body, total string) reply     { return reply{http.StatusOK, body, total} }

type recordedReq struct{ method, path, query, body string }

// fakeAICR serves "METHOD /escaped/path[?query-substring]" routes and records every
// request; an unrouted request is a 404.
type fakeAICR struct {
	URL    string
	mu     sync.Mutex
	reqs   []recordedReq
	routes map[string]reply
}

func newFake(t *testing.T, routes map[string]reply) *fakeAICR {
	t.Helper()
	f := &fakeAICR{routes: routes}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	return f
}

func (f *fakeAICR) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, recordedReq{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, string(raw)})
	rep := resp(http.StatusNotFound, `{"message":"not found"}`)
	best := -1
	for key, v := range f.routes {
		route, query, _ := strings.Cut(key, "?")
		if route == r.Method+" "+r.URL.EscapedPath() && strings.Contains(r.URL.RawQuery, query) && len(query) > best {
			rep, best = v, len(query)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if rep.total != "" {
		w.Header().Set("X-Total", rep.total)
	}
	w.WriteHeader(rep.status)
	w.Write([]byte(rep.body))
}

func (f *fakeAICR) set(route string, r reply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[route] = r
}

func (f *fakeAICR) unsafe() []recordedReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recordedReq
	for _, r := range f.reqs {
		if r.method != http.MethodGet {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeAICR) count(pathPart string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.reqs {
		if strings.Contains(r.path, pathPart) {
			n++
		}
	}
	return n
}

type aicrSpecFile struct {
	Nouns    []spec.NounDef     `yaml:"nouns"`
	Commands []spec.CommandSpec `yaml:"commands"`
}

var (
	specOnce      sync.Once
	loadedSpec    aicrSpecFile
	loadedSpecErr error
)

// specResolver answers spec, noun, field-type and validator lookups for real endpoints.
type specResolver struct{ cmdctx.Resolver }

func (specResolver) GetSpec(verb, noun string) *spec.CommandSpec {
	for i := range loadedSpec.Commands {
		if cs := &loadedSpec.Commands[i]; cs.Verb == verb && cs.FullNoun() == noun {
			return cs
		}
	}
	return nil
}

func (specResolver) ResolveFieldType(id string) (cmdctx.FieldTypeHandler, bool) {
	return registry.New().ResolveFieldType(id)
}

func (specResolver) ResolveQueryParamsFn(id string) cmdctx.QueryParamsFn {
	if id == aicrSettingQueryParamsFnID {
		return aicrSettingQueryParamsFn
	}
	return nil
}

func (specResolver) ResolveEndpointValidator(id string) cmdctx.EndpointValidatorFn {
	if id == aicrIDsValidatorID {
		return aicrIDsValidator
	}
	return nil
}

func (specResolver) ResolveTextFormatter(string) cmdctx.TextFormatterFn { return nil }
func (specResolver) ResolveBodyTransformFn(string) cmdctx.BodyTransformFn { return nil }

func (specResolver) GetNoun(noun string) *spec.NounDef {
	for i := range loadedSpec.Nouns {
		if loadedSpec.Nouns[i].Noun == noun {
			return &loadedSpec.Nouns[i]
		}
	}
	return nil
}

func loadAICRSpec(t *testing.T) {
	t.Helper()
	specOnce.Do(func() {
		data, err := spec.Read("aicr.spec.yaml")
		if err == nil {
			err = yaml.Unmarshal(data, &loadedSpec)
		}
		loadedSpecErr = err
	})
	if loadedSpecErr != nil {
		t.Fatal(loadedSpecErr)
	}
}

func testCtx(t *testing.T, f *fakeAICR, ids map[string]string, flags map[string]any) *cmdctx.Ctx {
	t.Helper()
	loadAICRSpec(t)
	ctx := &cmdctx.Ctx{
		Context:       context.Background(),
		Auth:          &auth.ResolvedAuth{AuthType: auth.AuthTypePAT, APIUrl: f.URL, AccountID: "acct", PATToken: "t"},
		Resolver:      specResolver{},
		FlagValues:    map[string]any{},
		ProvidedFlags: map[string]bool{},
		Ids:           ids,
	}
	ctx.FormatFlags.OutFile = filepath.Join(t.TempDir(), "out")
	for k, v := range flags {
		ctx.SetFlag(k, v)
	}
	return ctx
}
