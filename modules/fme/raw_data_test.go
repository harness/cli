// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package fme

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/registry"
	"github.com/harness/cli/v3/pkg/specloader"
)

// runRawDataList drives the real `list <noun>` spec against a stub that returns body,
// recording every request's query.
func runRawDataList(t *testing.T, noun string, flags map[string]any, pf cmdctx.PagingFlags, body string) ([]any, []url.Values, error) {
	t.Helper()
	var queries []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query())
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)

	reg := registry.New()
	if err := specloader.LoadSpecs(reg); err != nil {
		t.Fatal(err)
	}
	cs := reg.GetSpec("list", noun)
	if cs == nil || cs.Endpoint == nil {
		t.Fatalf("list %s is not registered", noun)
	}

	out := filepath.Join(t.TempDir(), "out")
	t.Cleanup(func() {
		if err := hbase.Cleanup(); err != nil {
			t.Error(err)
		}
	})
	ctx := &cmdctx.Ctx{
		Context: context.Background(),
		Auth: &auth.ResolvedAuth{
			APIUrl:    srv.URL,
			AccountID: "acct",
			OrgID:     "org",
			ProjectID: "proj",
			PATToken:  "pat.test",
			AuthType:  auth.AuthTypePAT,
		},
		Verb:        cs.Verb,
		VerbHandler: cs.Verb,
		Noun:        cs.FullNoun(),
		Resolver:    reg,
		FlagValues:  flags,
		PagingFlags: pf,
		FormatFlags: cmdctx.FormatFlags{Format: "json", OutFile: out},
	}
	if err := registry.RunListEndpoint(ctx, cs.Endpoint); err != nil {
		return nil, queries, err
	}
	b, _ := os.ReadFile(out)
	var items []any
	if err := json.Unmarshal(b, &items); err != nil {
		t.Fatalf("output is not a JSON array: %v\n%s", err, b)
	}
	return items, queries, nil
}

// rawPage returns a three-row response for either noun.
func rawPage(hasMore bool) string {
	return fmt.Sprintf(`{"data":[{"key":"u1"},{"key":"u2"},{"key":"u3"}],"limit":3,"hasMore":%t}`, hasMore)
}

var rawDataNouns = []struct {
	noun  string
	flags map[string]any
}{
	{"impression", map[string]any{"flag": "checkout", "env": "env-1"}},
	{"event", map[string]any{"event-type": "purchase", "env": "env-1"}},
}

func TestRawDataListSendsLimitInOneRequestWithoutCursor(t *testing.T) {
	for _, n := range rawDataNouns {
		_, queries, err := runRawDataList(t, n.noun, n.flags, cmdctx.PagingFlags{Limit: 3}, rawPage(true))
		if err != nil {
			t.Fatalf("%s: %v", n.noun, err)
		}
		if len(queries) != 1 || queries[0].Get("limit") != "3" || queries[0].Has("cursor") {
			t.Fatalf("%s: queries = %v, want one request with limit=3 and no cursor", n.noun, queries)
		}
	}
}

func TestRawDataListAllCapsLimitAndFailsWhenMoreRowsExist(t *testing.T) {
	for _, n := range rawDataNouns {
		items, queries, err := runRawDataList(t, n.noun, n.flags, cmdctx.PagingFlags{All: true}, rawPage(false))
		if err != nil || len(items) != 3 {
			t.Fatalf("%s: --all with hasMore=false: items=%v err=%v", n.noun, items, err)
		}
		if len(queries) != 1 || queries[0].Get("limit") != "500" {
			t.Fatalf("%s: --all queries = %v, want one request with limit=500", n.noun, queries)
		}

		if _, _, err := runRawDataList(t, n.noun, n.flags, cmdctx.PagingFlags{All: true}, rawPage(true)); err == nil {
			t.Fatalf("%s: --all with hasMore=true must fail instead of returning a partial list", n.noun)
		}
	}
}

func TestRawDataListOffsetSlicesLocally(t *testing.T) {
	items, _, err := runRawDataList(t, "impression", rawDataNouns[0].flags, cmdctx.PagingFlags{Offset: 1, Limit: 1}, rawPage(true))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].(map[string]any)["key"] != "u2" {
		t.Fatalf("--offset 1 --limit 1 items = %v, want [u2]", items)
	}
}
