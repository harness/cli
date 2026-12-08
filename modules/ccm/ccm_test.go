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
