// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import (
	"reflect"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

func TestRecommendationFilterBody(t *testing.T) {
	k8s := func(states []string, extra map[string]any) map[string]any {
		m := map[string]any{"recommendationStates": states}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	tests := []struct {
		name    string
		flags   map[string]any
		want    map[string]any
		wantErr bool
	}{
		{
			name:  "open tab defaults",
			flags: map[string]any{},
			want: map[string]any{
				"filterType": "CCMRecommendation", "minSaving": 1.0, "daysBack": 4,
				"k8sRecommendationFilterPropertiesDTO": k8s([]string{"OPEN"}, nil),
			},
		},
		{
			name:  "ignored takes in temporarily ignored",
			flags: map[string]any{"state": []string{"IGNORED"}},
			want: map[string]any{
				"filterType": "CCMRecommendation", "minSaving": 1.0, "daysBack": 4,
				"k8sRecommendationFilterPropertiesDTO": k8s([]string{"IGNORED", "TEMPORARILY_IGNORED"}, nil),
			},
		},
		{
			name:  "applied only drops daysBack and the saving floor",
			flags: map[string]any{"state": []string{"APPLIED"}},
			want: map[string]any{
				"filterType": "CCMRecommendation", "minSaving": 0.0,
				"k8sRecommendationFilterPropertiesDTO": k8s([]string{"APPLIED"}, nil),
			},
		},
		{
			name:  "repeated applied is still applied only",
			flags: map[string]any{"state": []string{"APPLIED", "APPLIED"}},
			want: map[string]any{
				"filterType": "CCMRecommendation", "minSaving": 0.0,
				"k8sRecommendationFilterPropertiesDTO": k8s([]string{"APPLIED"}, nil),
			},
		},
		{
			name:  "applied with open keeps the open defaults",
			flags: map[string]any{"state": []string{"OPEN", "APPLIED"}},
			want: map[string]any{
				"filterType": "CCMRecommendation", "minSaving": 1.0, "daysBack": 4,
				"k8sRecommendationFilterPropertiesDTO": k8s([]string{"OPEN", "APPLIED"}, nil),
			},
		},
		{
			name:  "min-saving 0 is honoured",
			flags: map[string]any{"min-saving": "0", "days-back": "4000"},
			want: map[string]any{
				"filterType": "CCMRecommendation", "minSaving": 0.0, "daysBack": 4000,
				"k8sRecommendationFilterPropertiesDTO": k8s([]string{"OPEN"}, nil),
			},
		},
		{
			name:  "applied window, date-only end includes the day",
			flags: map[string]any{"state": []string{"APPLIED"}, "start-time": "2026-12-01", "end-time": "2026-12-02"},
			want: map[string]any{
				"filterType": "CCMRecommendation", "minSaving": 0.0,
				"k8sRecommendationFilterPropertiesDTO": k8s([]string{"APPLIED"}, nil),
				"baseRecommendationFilterPropertiesDTO": map[string]any{
					"appliedAtStartTime": int64(1796083200000), "appliedAtEndTime": int64(1796255999999),
				},
			},
		},
		{
			name:  "one cost category entry per bucket, perspective, types and sort",
			flags: map[string]any{"cost-category": "Team", "cost-bucket": []string{"a", "b"}, "perspective": "p1", "resource-type": []string{"NODE_POOL"}, "sort": "RESOURCE_TYPE", "order": "ASCENDING"},
			want: map[string]any{
				"filterType": "CCMRecommendation", "minSaving": 1.0, "daysBack": 4,
				"k8sRecommendationFilterPropertiesDTO": k8s([]string{"OPEN"}, map[string]any{"resourceTypes": []string{"NODE_POOL"}}),
				"costCategoryDTOs": []any{
					map[string]any{"costCategory": "Team", "costBucket": "a"},
					map[string]any{"costCategory": "Team", "costBucket": "b"},
				},
				"perspectiveFilters": []any{map[string]any{"viewMetadataFilter": map[string]any{"viewId": "p1", "isPreview": false}}},
				"sortBy":             "RESOURCE_TYPE", "sortOrder": "ASCENDING",
			},
		},
		{name: "category without bucket", flags: map[string]any{"cost-category": "Team"}, wantErr: true},
		{name: "bucket without category", flags: map[string]any{"cost-bucket": []string{"a"}}, wantErr: true},
		{name: "unknown state", flags: map[string]any{"state": []string{"DONE"}}, wantErr: true},
		{name: "RESOURCE_NAME sort is a server 400", flags: map[string]any{"sort": "RESOURCE_NAME"}, wantErr: true},
		{name: "bad order", flags: map[string]any{"order": "DESC"}, wantErr: true},
		{name: "negative saving", flags: map[string]any{"min-saving": "-1"}, wantErr: true},
		{name: "days-back zero", flags: map[string]any{"days-back": "0"}, wantErr: true},
		{name: "days-back with applied only", flags: map[string]any{"state": []string{"APPLIED"}, "days-back": "7"}, wantErr: true},
		{name: "applied window without APPLIED", flags: map[string]any{"start-time": "2026-12-01"}, wantErr: true},
		{name: "applied window with open and applied", flags: map[string]any{"state": []string{"OPEN", "APPLIED"}, "end-time": "2026-12-01"}, wantErr: true},
		{name: "reversed applied window", flags: map[string]any{"state": []string{"APPLIED"}, "start-time": "2026-12-02", "end-time": "2026-12-01"}, wantErr: true},
		{name: "garbage applied time", flags: map[string]any{"state": []string{"APPLIED"}, "start-time": "soon"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := recommendationFilterBody(&cmdctx.Ctx{FlagValues: tt.flags})
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("body =\n%#v\nwant\n%#v", got, tt.want)
			}
		})
	}
}

func TestRecommendationNumbers(t *testing.T) {
	tests := []struct {
		name    string
		flags   map[string]any
		wantErr bool
	}{
		{name: "none", flags: map[string]any{}},
		{name: "valid applied savings", flags: map[string]any{"applied-savings": "12.5"}},
		{name: "zero savings", flags: map[string]any{"savings": "0"}},
		{name: "comma decimal", flags: map[string]any{"applied-savings": "12,5"}, wantErr: true},
		{name: "text savings", flags: map[string]any{"savings": "abc"}, wantErr: true},
		{name: "negative savings", flags: map[string]any{"savings": "-1"}, wantErr: true},
		{name: "infinite", flags: map[string]any{"applied-savings": "Inf"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &cmdctx.Ctx{FlagValues: tt.flags}
			if err := recommendationNumbers(ctx, cmdctx.EndpointRequest{}); (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
