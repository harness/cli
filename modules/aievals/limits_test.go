// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"fmt"
	"testing"
)

func TestDefaultLimits(t *testing.T) {
	limits := DefaultLimits()
	for _, test := range []struct {
		name string
		got  int64
		want int64
	}{
		{"members", int64(limits.Members), 256},
		{"member bytes", limits.MemberBytes, 10 * 1024 * 1024},
		{"compressed bytes", limits.Compressed, 10 * 1024 * 1024},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.got != test.want {
				t.Fatalf("DefaultLimits() %s = %d, want %d", test.name, test.got, test.want)
			}
		})
	}
}

func TestCheckClientLimits(t *testing.T) {
	for _, config := range []struct {
		name      string
		limits    Limits
		effective Limits
	}{
		{"defaults", DefaultLimits(), Limits{MaxMembers, MaxMemberBytes, MaxCompressedBytes}},
		{"zero fallback", Limits{}, Limits{MaxMembers, MaxMemberBytes, MaxCompressedBytes}},
		{"member override", Limits{Members: 10}, Limits{10, MaxMemberBytes, MaxCompressedBytes}},
		{"per-file override", Limits{MemberBytes: 20}, Limits{MaxMembers, 20, MaxCompressedBytes}},
		{"compressed override", Limits{Compressed: 30}, Limits{MaxMembers, MaxMemberBytes, 30}},
		{"negative fallback", Limits{Members: -1, MemberBytes: -1, Compressed: -1}, Limits{MaxMembers, MaxMemberBytes, MaxCompressedBytes}},
		{"mixed overrides", Limits{Members: -1, MemberBytes: 20, Compressed: 30}, Limits{MaxMembers, 20, 30}},
		{"all overrides", Limits{Members: 10, MemberBytes: 20, Compressed: 30}, Limits{10, 20, 30}},
	} {
		t.Run(config.name, func(t *testing.T) {
			for _, test := range []struct {
				name       string
				members    int
				sizes      []int64
				compressed int
				want       string
			}{
				{name: "member count at limit", members: config.effective.Members},
				{name: "member count one past", members: config.effective.Members + 1,
					want: fmt.Sprintf("archive exceeds the file count limit (%d)", config.effective.Members)},
				{name: "per-file at limit", members: 2, sizes: []int64{config.effective.MemberBytes / 2, config.effective.MemberBytes}},
				{name: "per-file one past", members: 2, sizes: []int64{config.effective.MemberBytes / 2, config.effective.MemberBytes + 1},
					want: fmt.Sprintf("archive member exceeds the per-file limit (%d bytes)", config.effective.MemberBytes)},
				{name: "compressed at limit", compressed: int(config.effective.Compressed)},
				{name: "compressed one past", compressed: int(config.effective.Compressed) + 1,
					want: fmt.Sprintf("compressed archive exceeds the archive limit (%d bytes)", config.effective.Compressed)},
			} {
				t.Run(test.name, func(t *testing.T) {
					err := CheckClientLimits(config.limits, test.members, test.sizes, test.compressed)
					if test.want == "" {
						if err != nil {
							t.Fatalf("CheckClientLimits() error = %v", err)
						}
						return
					}
					if err == nil || err.Error() != test.want {
						t.Fatalf("CheckClientLimits() error = %v, want %q", err, test.want)
					}
				})
			}
		})
	}
}
