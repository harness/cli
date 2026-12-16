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

func TestRecommendationTicketBody(t *testing.T) {
	tests := []struct {
		name    string
		fv      map[string]any
		want    map[string]any
		wantErr bool
	}{
		{
			name: "jira create",
			fv: map[string]any{
				"resource-type": "NODE_POOL", "project-key": "OPS", "issue-type": "Task",
				"field": []string{"summary=Resize pool", "labels=a=b"},
			},
			want: map[string]any{
				"recommendationId": "rec1", "resourceType": "NODE_POOL", "projectKey": "OPS", "issueType": "Task",
				"fields": map[string]string{"summary": "Resize pool", "labels": "a=b"},
			},
		},
		{
			name: "attach has no fields",
			fv:   map[string]any{"issue-key": "OPS-1"},
			want: map[string]any{"recommendationId": "rec1", "issueKey": "OPS-1"},
		},
		{
			name: "detach without transition",
			fv:   map[string]any{"transition-id": ""},
			want: map[string]any{"recommendationId": "rec1"},
		},
		{
			name: "servicenow create",
			fv:   map[string]any{"resource-type": "EC2_INSTANCE", "ticket-type": "incident", "field": []string{"short_description=Resize"}},
			want: map[string]any{
				"recommendationId": "rec1", "resourceType": "EC2_INSTANCE", "ticketType": "incident",
				"fields": map[string]string{"short_description": "Resize"},
			},
		},
		{
			name: "servicenow attach",
			fv:   map[string]any{"ticket-type": "incident", "ticket-number": "INC0010001"},
			want: map[string]any{"recommendationId": "rec1", "ticketType": "incident", "ticketNumber": "INC0010001"},
		},
		{
			name: "no --field sends no fields",
			fv:   map[string]any{"resource-type": "AZURE_DISK", "field": []string(nil)},
			want: map[string]any{"recommendationId": "rec1", "resourceType": "AZURE_DISK"},
		},
		{name: "field without =", fv: map[string]any{"field": []string{"summary"}}, wantErr: true},
		{name: "field with empty key", fv: map[string]any{"field": []string{"=x"}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := recommendationTicketBody(&cmdctx.Ctx{Id: "rec1", FlagValues: tt.fv})
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestRecommendationIgnoreBody(t *testing.T) {
	tests := []struct {
		name     string
		fv       map[string]any
		want     map[string]any
		wantErr  bool
		provided []string
	}{
		{
			name: "workload and azure vm with days and comment",
			fv: map[string]any{
				"workload": []string{"prod/default/api"}, "azure-vm": []string{"sub/rg/vm1", "sub/rg/vm2"},
				"days": "30", "comment": "planned migration",
			},
			want: map[string]any{
				"workloads": []map[string]string{{"clusterName": "prod", "namespace": "default", "workloadName": "api"}},
				"azureVmIds": []map[string]string{
					{"subscriptionId": "sub", "resourceGroupId": "rg", "vmName": "vm1"},
					{"subscriptionId": "sub", "resourceGroupId": "rg", "vmName": "vm2"},
				},
				"durationInDays": 30, "comments": "planned migration",
			},
		},
		{
			name: "remove sends no days or comment",
			fv:   map[string]any{"nodepool": []string{"prod/pool-a"}, "days": "", "comment": ""},
			want: map[string]any{"nodepools": []map[string]string{{"clusterName": "prod", "nodepoolName": "pool-a"}}},
		},
		{name: "explicitly empty days", fv: map[string]any{"workload": []string{"prod/default/api"}, "days": ""}, provided: []string{"days"}, wantErr: true},
		{name: "no resource", fv: map[string]any{"days": "7"}, wantErr: true},
		{name: "too few parts", fv: map[string]any{"workload": []string{"prod/api"}}, wantErr: true},
		{name: "too many parts", fv: map[string]any{"nodepool": []string{"prod/a/b"}}, wantErr: true},
		{name: "empty part", fv: map[string]any{"ec2-instance": []string{"123/"}}, wantErr: true},
		{name: "zero days", fv: map[string]any{"nodepool": []string{"c/p"}, "days": "0"}, wantErr: true},
		{name: "text days", fv: map[string]any{"nodepool": []string{"c/p"}, "days": "soon"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &cmdctx.Ctx{FlagValues: tt.fv, ProvidedFlags: map[string]bool{}}
			for _, f := range tt.provided {
				ctx.ProvidedFlags[f] = true
			}
			got, err := recommendationIgnoreBody(ctx)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestRecommendationPreferenceBody(t *testing.T) {
	body := map[string]any{
		"childRecommendation": true,
		"appliedRecommendationPresets": map[string]any{
			"WORKLOAD":     map[string]any{"uuid": "p1", "name": "Default"},
			"NODE_POOL":    "p2",
			"ECS_SERVICE":  map[string]any{"uuid": "p3"},
			"EC2_INSTANCE": map[string]any{"name": "no id"},
		},
	}
	got, err := recommendationPreferenceBody(nil, body)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"childRecommendation":   true,
		"recommendationPresets": map[string]any{"WORKLOAD": "p1", "NODE_POOL": "p2", "ECS_SERVICE": "p3"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
	if _, err := recommendationPreferenceBody(nil, []any{}); err == nil {
		t.Error("want an error for a non-object body")
	}
}

func TestParseCloudAccounts(t *testing.T) {
	got, err := parseCloudAccounts([]string{"111=prod", "222"})
	if err != nil {
		t.Fatal(err)
	}
	want := []map[string]string{{"id": "111", "name": "prod"}, {"id": "222", "name": "222"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	for _, bad := range [][]string{nil, {"=name"}} {
		if _, err := parseCloudAccounts(bad); err == nil {
			t.Errorf("want an error for %v", bad)
		}
	}
}
