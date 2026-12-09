// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import (
	"reflect"
	"testing"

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
		{"defaults", map[string]any{"max": "10", "skip": "0"}, false},
		{"decimal amount", map[string]any{"min-amount": "10.5", "min-anomalous-spend": "0"}, false},
		{"trailing junk", map[string]any{"min-amount": "10oops"}, true},
		{"max not a number", map[string]any{"max": "abc"}, true},
		{"max fractional", map[string]any{"max": "2.5"}, true},
		{"negative skip", map[string]any{"skip": "-1"}, true},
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
