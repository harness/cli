// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package fme

import (
	"fmt"
	"strings"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/spec"
)

// stringSetFieldType is core's "set" for a list of free-form strings, except that a
// member may contain "=". Core splits --add operands at the first "=" and rejects the
// rest, which turns away keys such as padded Base64 values. Here the member is taken
// from the raw operand instead.
var stringSetFieldType = cmdctx.FieldTypeHandler{
	Mutate: mutateStringSet,
}

func mutateStringSet(_ spec.FieldDef, current any, op cmdctx.FieldMutation) (any, bool, error) {
	if op.Kind != cmdctx.MutationSet && op.Kind != cmdctx.MutationAdd && op.Kind != cmdctx.MutationDelete {
		return nil, false, fmt.Errorf("unknown mutation operation %q", op.Kind)
	}
	selector := op.Key
	if op.Kind != cmdctx.MutationSet {
		selector = op.Raw
	}
	_, member, found := strings.Cut(selector, ".")
	if !found || member == "" {
		return nil, false, fmt.Errorf("--%s %s: set fields require a member (e.g. --%s excluded_keys.user-1)", op.Kind, op.Key, op.Kind)
	}

	items, _ := current.([]any)
	next := make([]any, 0, len(items)+1)
	present := false
	for _, item := range items {
		if s, _ := item.(string); s == member {
			present = true
			if op.Kind == cmdctx.MutationDelete {
				continue
			}
		}
		next = append(next, item)
	}
	if op.Kind != cmdctx.MutationDelete && !present {
		next = append(next, member)
	}
	return next, true, nil
}
