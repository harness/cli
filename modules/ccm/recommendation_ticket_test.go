// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import (
	"reflect"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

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
			name: "create without --field still sends empty fields",
			fv:   map[string]any{"resource-type": "WORKLOAD", "project-key": "OPS", "issue-type": "Task", "field": []string(nil)},
			want: map[string]any{
				"recommendationId": "rec1", "resourceType": "WORKLOAD", "projectKey": "OPS", "issueType": "Task",
				"fields": map[string]string{},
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
		{name: "unknown resource type", fv: map[string]any{"resource-type": "VM"}, wantErr: true},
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
