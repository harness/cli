// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package fme

import (
	"reflect"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/spec"
)

func TestMutateStringSet(t *testing.T) {
	op := func(kind cmdctx.MutationKind, raw string) cmdctx.FieldMutation {
		key, value, has := strings.Cut(raw, "=")
		return cmdctx.FieldMutation{Kind: kind, Raw: raw, Key: key, Value: value, HasValue: has}
	}
	tests := []struct {
		name    string
		current any
		op      cmdctx.FieldMutation
		want    any
		wantErr string
	}{
		{"add", []any{"a"}, op(cmdctx.MutationAdd, "excluded_keys.b"), []any{"a", "b"}, ""},
		{"add to nil", nil, op(cmdctx.MutationAdd, "excluded_keys.b"), []any{"b"}, ""},
		{"add existing is a no-op", []any{"a"}, op(cmdctx.MutationAdd, "excluded_keys.a"), []any{"a"}, ""},
		{"add member with equals", []any{"a"}, op(cmdctx.MutationAdd, "excluded_keys.dXNlcg=="), []any{"a", "dXNlcg=="}, ""},
		{"add member with dot", nil, op(cmdctx.MutationAdd, "excluded_keys.a.b@c.com"), []any{"a.b@c.com"}, ""},
		{"delete", []any{"a", "b"}, op(cmdctx.MutationDelete, "excluded_keys.a"), []any{"b"}, ""},
		{"delete member with equals", []any{"dXNlcg=="}, op(cmdctx.MutationDelete, "excluded_keys.dXNlcg=="), []any{}, ""},
		{"delete last member leaves empty list", []any{"a"}, op(cmdctx.MutationDelete, "excluded_keys.a"), []any{}, ""},
		{"missing member", nil, op(cmdctx.MutationAdd, "excluded_keys"), nil, "require a member"},
		{"unknown op", nil, cmdctx.FieldMutation{Kind: "bogus"}, nil, "unknown mutation"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, write, err := mutateStringSet(spec.FieldDef{}, tt.current, tt.op)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || !write {
				t.Fatalf("err = %v, write = %v", err, write)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %#v, want %#v", got, tt.want)
			}
		})
	}
}
