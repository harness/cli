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
func runRawDataList(t *testing.T, noun string, flags map[string]any, pf cmdctx.PagingFlags, body string) ([]any, []url.Values) {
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
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	var items []any
	if err := json.Unmarshal(b, &items); err != nil {
		t.Fatalf("output is not a JSON array: %v\n%s", err, b)
	}
	return items, queries
}

const rawImpressions = `{"data":[{"key":"u1","treatment":"on"},{"key":"u2","treatment":"off"},{"key":"u3","treatment":"on"}],` +
	`"limit":3,"hasMore":true,"startAt":"2026-12-01T10:00:00Z","endAt":"2026-12-01T11:00:00Z"}`

func TestListImpressionSendsFiltersAndLimitInOneRequest(t *testing.T) {
	flags := map[string]any{
		"flag": "checkout", "env": "env-1", "start-time": "2026-12-01T10:00:00Z",
		"end-time": "2026-12-01T11:00:00Z", "key": "u1", "treatment": "on",
	}
	items, queries := runRawDataList(t, "impression", flags, cmdctx.PagingFlags{Limit: 300}, rawImpressions)
	if len(queries) != 1 {
		t.Fatalf("requests = %d, want 1", len(queries))
	}
	want := map[string]string{
		"account_id": "acct", "organization_identifier": "org", "project_identifier": "proj",
		"feature_flag_name": "checkout", "environment_id": "env-1", "start_time": "2026-12-01T10:00:00Z",
		"end_time": "2026-12-01T11:00:00Z", "key": "u1", "treatment": "on", "limit": "300",
	}
	for k, v := range want {
		if got := queries[0].Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if queries[0].Has("cursor") {
		t.Errorf("cursor must never be sent: %v", queries[0])
	}
	if len(items) != 3 {
		t.Fatalf("items = %v", items)
	}
}

func TestListImpressionLimitCapsAtApiMaxAndOffsetSlicesLocally(t *testing.T) {
	flags := map[string]any{"flag": "checkout", "env": "env-1"}
	_, queries := runRawDataList(t, "impression", flags, cmdctx.PagingFlags{All: true}, rawImpressions)
	if len(queries) != 1 || queries[0].Get("limit") != "500" {
		t.Fatalf("--all queries = %v, want one request with limit=500", queries)
	}

	items, _ := runRawDataList(t, "impression", flags, cmdctx.PagingFlags{Offset: 1, Limit: 1}, rawImpressions)
	if len(items) != 1 || items[0].(map[string]any)["key"] != "u2" {
		t.Fatalf("--offset 1 --limit 1 items = %v, want [u2]", items)
	}
}

func TestListEventSendsFilters(t *testing.T) {
	flags := map[string]any{"event-type": "purchase", "env": "env-1", "traffic-type": "user", "key": "u1"}
	body := `{"data":[{"key":"u1","eventTypeId":"purchase"}],"limit":20,"hasMore":false}`
	items, queries := runRawDataList(t, "event", flags, cmdctx.PagingFlags{}, body)
	if len(queries) != 1 {
		t.Fatalf("requests = %d, want 1", len(queries))
	}
	want := map[string]string{
		"event_type_id": "purchase", "environment_id": "env-1", "traffic_type": "user", "key": "u1", "limit": "20",
	}
	for k, v := range want {
		if got := queries[0].Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if len(items) != 1 {
		t.Fatalf("items = %v", items)
	}
}
