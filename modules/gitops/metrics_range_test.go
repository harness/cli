// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"strings"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

func TestMetricsRangeParams(t *testing.T) {
	cases := []struct {
		name, start, end, wantErr string
	}{
		{"valid", "2026-11-18T00:00:00Z", "2026-11-18T06:00:00Z", ""},
		{"exactly 14 days", "2026-11-01T00:00:00Z", "2026-11-15T00:00:00Z", ""},
		{"start after end", "2026-11-18T06:00:00Z", "2026-11-18T00:00:00Z", "after"},
		{"over 14 days", "2026-11-01T00:00:00Z", "2026-11-15T00:00:01Z", "14 days"},
		{"bad format", "yesterday", "2026-11-18T00:00:00Z", "RFC3339"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := &cmdctx.Ctx{FlagValues: map[string]any{"start-time": c.start, "end-time": c.end}}
			got, err := metricsRangeParams(ctx)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got["startTime"] != c.start || got["endTime"] != c.end {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestMetricsReportRange(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name               string
		flags              map[string]any
		wantStart, wantEnd string
		wantErr            string
	}{
		{name: "default 24h", flags: nil, wantStart: "2026-12-16T12:00:00Z", wantEnd: "2026-12-17T12:00:00Z"},
		{name: "last 30m", flags: map[string]any{"last": "30m"}, wantStart: "2026-12-17T11:30:00Z", wantEnd: "2026-12-17T12:00:00Z"},
		{name: "exactly 14 days", flags: map[string]any{"last": "336h"}, wantStart: "2026-12-03T12:00:00Z", wantEnd: "2026-12-17T12:00:00Z"},
		{name: "explicit", flags: map[string]any{"start-time": "2026-12-17T01:00:00Z", "end-time": "2026-12-17T02:00:00Z"}, wantStart: "2026-12-17T01:00:00Z", wantEnd: "2026-12-17T02:00:00Z"},
		{name: "over 14 days", flags: map[string]any{"last": "337h"}, wantErr: "14 days"},
		{name: "zero", flags: map[string]any{"last": "0s"}, wantErr: "positive duration"},
		{name: "negative", flags: map[string]any{"last": "-1h"}, wantErr: "positive duration"},
		{name: "invalid", flags: map[string]any{"last": "15d"}, wantErr: "positive duration"},
		{name: "conflicting", flags: map[string]any{"last": "1h", "start-time": "2026-12-17T01:00:00Z", "end-time": "2026-12-17T02:00:00Z"}, wantErr: "cannot be combined"},
		{name: "incomplete explicit", flags: map[string]any{"start-time": "2026-12-17T01:00:00Z"}, wantErr: "given together"},
		{name: "inverted explicit", flags: map[string]any{"start-time": "2026-12-17T02:00:00Z", "end-time": "2026-12-17T01:00:00Z"}, wantErr: "after"},
		{name: "only end-time", flags: map[string]any{"end-time": "2026-12-17T02:00:00Z"}, wantErr: "given together"},
		{name: "bad start format", flags: map[string]any{"start-time": "2026-12-17", "end-time": "2026-12-17T02:00:00Z"}, wantErr: "RFC3339"},
		{name: "bad end format", flags: map[string]any{"start-time": "2026-12-17T01:00:00Z", "end-time": "tomorrow"}, wantErr: "RFC3339"},
		{name: "explicit exactly 14 days", flags: map[string]any{"start-time": "2026-12-01T00:00:00Z", "end-time": "2026-12-15T00:00:00Z"}, wantStart: "2026-12-01T00:00:00Z", wantEnd: "2026-12-15T00:00:00Z"},
		{name: "explicit over 14 days", flags: map[string]any{"start-time": "2026-12-01T00:00:00Z", "end-time": "2026-12-15T00:00:01Z"}, wantErr: "14 days"},
		{name: "explicit empty range", flags: map[string]any{"start-time": "2026-12-17T01:00:00Z", "end-time": "2026-12-17T01:00:00Z"}, wantStart: "2026-12-17T01:00:00Z", wantEnd: "2026-12-17T01:00:00Z"},
		{name: "explicit with offset is returned in UTC", flags: map[string]any{"start-time": "2026-12-17T06:30:00+05:30", "end-time": "2026-12-17T08:30:00+05:30"}, wantStart: "2026-12-17T01:00:00Z", wantEnd: "2026-12-17T03:00:00Z"},
		{name: "fractional last", flags: map[string]any{"last": "90m"}, wantStart: "2026-12-17T10:30:00Z", wantEnd: "2026-12-17T12:00:00Z"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &cmdctx.Ctx{FlagValues: tt.flags}
			start, end, err := metricsReportRange(ctx, now)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if start.Location() != time.UTC || end.Location() != time.UTC {
				t.Errorf("range must be in UTC, got %s and %s", start.Location(), end.Location())
			}
			if got := start.Format(time.RFC3339); got != tt.wantStart {
				t.Errorf("start = %s, want %s", got, tt.wantStart)
			}
			if got := end.Format(time.RFC3339); got != tt.wantEnd {
				t.Errorf("end = %s, want %s", got, tt.wantEnd)
			}
		})
	}
}
