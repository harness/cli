// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import (
	"reflect"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

func TestBudgetUpdateBody(t *testing.T) {
	t.Run("drops derived scope keys and keeps type-specific ones", func(t *testing.T) {
		body := map[string]any{
			"name": "b",
			"scope": map[string]any{
				"type": "COST_BUCKET", "costCategoryId": "cc", "costBucketId": "cb",
				"entityIds": []any{"x"}, "entityNames": []any{"y"}, "budgetScopeType": "COST_BUCKET",
			},
		}
		got, err := budgetUpdateBody(nil, body)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]any{
			"name":  "b",
			"scope": map[string]any{"type": "COST_BUCKET", "costCategoryId": "cc", "costBucketId": "cb"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("body without scope is unchanged", func(t *testing.T) {
		got, err := budgetUpdateBody(nil, map[string]any{"name": "b"})
		if err != nil || !reflect.DeepEqual(got, map[string]any{"name": "b"}) {
			t.Fatalf("got %v, %v", got, err)
		}
	})

	t.Run("non-object body is an error", func(t *testing.T) {
		if _, err := budgetUpdateBody(nil, []any{}); err == nil {
			t.Fatal("want error")
		}
	})
}

func TestGroupAmountIDs(t *testing.T) {
	flags := func(budgets, groups []string) *cmdctx.Ctx {
		return &cmdctx.Ctx{FlagValues: map[string]any{"budget-id": budgets, "group-id": groups}}
	}
	tests := []struct {
		name    string
		ctx     *cmdctx.Ctx
		want    []string
		wantErr bool
	}{
		{"budgets only", flags([]string{"a", "b"}, nil), []string{"a", "b"}, false},
		{"groups only", flags(nil, []string{"g"}), []string{"g"}, false},
		{"both is rejected", flags([]string{"a"}, []string{"g"}), nil, true},
		{"neither is rejected", flags(nil, nil), nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := groupAmountIDs(tt.ctx)
			if (err != nil) != tt.wantErr || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
}

func TestAnomalyWindow(t *testing.T) {
	tests := []struct {
		name       string
		start, end string
		wantErr    bool
	}{
		{"no times", "", "", false},
		{"dates", "2026-12-01", "2026-12-02", false},
		{"same day", "2026-12-01", "2026-12-01", false},
		{"rfc3339 with offset", "2026-12-01T10:00:00+05:30", "2026-12-02T00:00:00Z", false},
		{"datetime start within date-only end day", "2026-12-01T12:00:00Z", "2026-12-01", false},
		{"datetime start after date-only end day", "2026-12-02T00:00:00Z", "2026-12-01", true},
		{"only start", "2026-12-01", "", false},
		{"garbage start", "garbage", "", true},
		{"zone-less datetime", "", "2026-12-01T10:00:00", true},
		{"impossible date", "2026-02-31", "", true},
		{"reversed", "2026-12-02", "2026-12-01", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &cmdctx.Ctx{FlagValues: map[string]any{"start-time": tt.start, "end-time": tt.end}}
			if err := anomalyWindow(ctx, cmdctx.EndpointRequest{}); (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestAnomalyNumbers(t *testing.T) {
	tests := []struct {
		name    string
		flags   map[string]any
		wantErr bool
	}{
		{"none set", map[string]any{}, false},
		{"decimal amount", map[string]any{"min-amount": "10.5", "min-anomalous-spend": "0"}, false},
		{"trailing junk", map[string]any{"min-amount": "10oops"}, true},
		{"negative spend", map[string]any{"min-anomalous-spend": "-5"}, true},
		{"nan amount", map[string]any{"min-amount": "NaN"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &cmdctx.Ctx{FlagValues: tt.flags}
			if err := anomalyNumbers(ctx, cmdctx.EndpointRequest{}); (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestWriteOperation(t *testing.T) {
	cases := []struct {
		name, doc, want string
	}{
		{"anonymous query", `{ a { b } }`, ""},
		{"named query", `query Q($x: Int) { a(x: $x) { b } }`, ""},
		{"mutation", `mutation M { deleteThing(id: "1") { ok } }`, "mutation"},
		{"subscription", `subscription S { tick }`, "subscription"},
		{"mutation after a query", "query Q { a }\nmutation M { b }", "mutation"},
		{"word in a field name", `query { mutation { id } }`, ""},
		{"word in a string", `query { a(s: "mutation x") { b } }`, ""},
		{"word in a block string", "query { a(s: \"\"\"mutation\"\"\") { b } }", ""},
		{"word in a comment", "# mutation M {\nquery { a }", ""},
		{"escaped quote in a string", `query { a(s: "say \"mutation\"") { b } }`, ""},
		{"fragment definition", `fragment F on Cost { value } query { a { ...F } }`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := writeOperation(c.doc); got != c.want {
				t.Fatalf("writeOperation = %q, want %q", got, c.want)
			}
		})
	}
}

func TestGraphqlErrors(t *testing.T) {
	if err := graphqlErrors(map[string]any{"data": map[string]any{}}); err != nil {
		t.Fatalf("no errors key: %v", err)
	}
	if err := graphqlErrors(map[string]any{"errors": []any{}}); err != nil {
		t.Fatalf("empty errors: %v", err)
	}
	resp := map[string]any{"data": nil, "errors": []any{
		map[string]any{"message": "bad field"},
		map[string]any{"message": "second"},
	}}
	err := graphqlErrors(resp)
	if err == nil || err.Error() != "GraphQL error: bad field; second" {
		t.Fatalf("got %v", err)
	}
}

func TestPresetWindow(t *testing.T) {
	now := time.Date(2026, time.February, 10, 15, 4, 5, 0, time.UTC)
	cases := []struct {
		preset, start, end string
	}{
		{"LAST_7", "2026-02-04", "2026-02-10"},
		{"LAST_30_DAYS", "2026-01-11", "2026-02-10"},
		{"THIS_MONTH", "2026-02-01", "2026-02-28"},
		{"THIS_QUARTER", "2026-01-01", "2026-02-10"},
		{"LAST_MONTH", "2026-01-01", "2026-01-31"},
		{"LAST_QUARTER", "2025-10-01", "2025-12-31"},
		{"LAST_YEAR", "2025-01-01", "2025-12-31"},
		{"LAST_3_MONTHS", "2025-11-01", "2026-01-31"},
		{"LAST_12_MONTHS", "2025-02-01", "2026-01-31"},
	}
	for _, tc := range cases {
		s, e, ok := presetWindow(tc.preset, now)
		if !ok {
			t.Fatalf("%s: not recognised", tc.preset)
		}
		if got := s.Format("2006-01-02"); got != tc.start {
			t.Errorf("%s start = %s, want %s", tc.preset, got, tc.start)
		}
		if got := e.Format("2006-01-02"); got != tc.end {
			t.Errorf("%s end = %s, want %s", tc.preset, got, tc.end)
		}
	}
}

func TestResolveWindow(t *testing.T) {
	now := time.Date(2026, time.February, 10, 0, 0, 0, 0, time.UTC)
	s, e, err := resolveWindow("LAST_7", "2026-01-01", "2026-01-31", now)
	if err != nil {
		t.Fatal(err)
	}
	if s != time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli() {
		t.Errorf("start = %d", s)
	}
	if want := time.Date(2026, 1, 31, 23, 59, 59, 999_000_000, time.UTC).UnixMilli(); e != want {
		t.Errorf("date-only end = %d, want %d (whole day included)", e, want)
	}
	if _, e, _ := resolveWindow("", "2026-01-01T00:00:00Z", "2026-01-31T12:00:00Z", now); e != time.Date(2026, 1, 31, 12, 0, 0, 0, time.UTC).UnixMilli() {
		t.Errorf("datetime end must not be extended, got %d", e)
	}
	if s, _, _ := resolveWindow("", "1767225600123", "1767312000000", now); s != 1767225600123 {
		t.Errorf("epoch ms start lost precision: %d", s)
	}
	for name, args := range map[string][3]string{
		"start only":   {"", "2026-01-01", ""},
		"end only":     {"", "", "2026-01-01"},
		"garbage":      {"", "garbage", "2026-01-01"},
		"start > end":  {"", "2026-02-01", "2026-01-01"},
		"unknown name": {"NOPE", "", ""},
	} {
		if _, _, err := resolveWindow(args[0], args[1], args[2], now); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestBuildGroupBy(t *testing.T) {
	field := func(v string) map[string]any {
		return buildGroupBy(v)[0].(map[string]any)["entityGroupBy"].(map[string]any)
	}
	if f := field(""); f["fieldId"] != "product" {
		t.Errorf("default group-by = %v", f)
	}
	if f := field("awsServicecode"); f["identifier"] != "AWS" || f["fieldName"] != "Service" {
		t.Errorf("predefined = %v", f)
	}
	if f := field("team"); f["fieldId"] != "labels.value" || f["fieldName"] != "team" || f["identifier"] != "LABEL_V2" {
		t.Errorf("label key = %v", f)
	}
}

func TestFilterField(t *testing.T) {
	if _, _, err := filterField("", ""); err == nil {
		t.Error("missing --type must fail")
	}
	if _, _, err := filterField("label_value", ""); err == nil {
		t.Error("label_value without --key must fail")
	}
	f, op, _ := filterField("label_key", "")
	if op != "NOT_NULL" || f["fieldId"] != "labels.key" || f["identifier"] != "LABEL_V2" {
		t.Errorf("label_key = %v %s", f, op)
	}
	f, op, _ = filterField("label_value", "tier")
	if op != "IN" || f["fieldId"] != "labels.value" || f["fieldName"] != "tier" || f["identifier"] != "LABEL_V2" {
		t.Errorf("label_value = %v %s", f, op)
	}
	if f, _, _ = filterField("region", ""); f["identifier"] != "COMMON" {
		t.Errorf("region = %v", f)
	}
}

func TestCommitmentValidators(t *testing.T) {
	win := []struct {
		name    string
		flags   map[string]any
		wantErr bool
	}{
		{"none", map[string]any{}, false},
		{"dates", map[string]any{"start-time": "2026-11-01", "end-time": "2026-11-30"}, false},
		{"rfc3339", map[string]any{"start-time": "2026-11-01T10:00:00Z"}, false},
		{"garbage", map[string]any{"start-time": "yesterday"}, true},
		{"reversed", map[string]any{"start-time": "2026-12-01", "end-time": "2026-11-01"}, true},
	}
	for _, tt := range win {
		t.Run("window/"+tt.name, func(t *testing.T) {
			if err := commitmentWindow(&cmdctx.Ctx{FlagValues: tt.flags}, cmdctx.EndpointRequest{}); (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
	for v, wantErr := range map[string]bool{"0": false, "70.5": false, "100": false, "101": true, "-1": true, "abc": true, "NaN": true, "": true} {
		t.Run("coverage/"+v, func(t *testing.T) {
			ctx := &cmdctx.Ctx{FlagValues: map[string]any{"target-coverage": v}}
			if err := commitmentCoverage(ctx, cmdctx.EndpointRequest{}); (err != nil) != wantErr {
				t.Fatalf("err = %v, wantErr %v", err, wantErr)
			}
		})
	}
}
