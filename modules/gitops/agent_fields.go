// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"fmt"
	"strings"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/spec"
)

var (
	openshiftFieldType = cmdctx.FieldTypeHandler{Mutate: mutateOpenshift}
	drTypeFieldType    = cmdctx.FieldTypeHandler{Mutate: mutateDRType}
)

func mutateOpenshift(_ spec.FieldDef, _ any, op cmdctx.FieldMutation) (any, bool, error) {
	if op.Kind != cmdctx.MutationSet {
		return nil, false, fmt.Errorf("--%s %s: openshift only supports --set", op.Kind, op.Key)
	}
	switch op.Value {
	case "true":
		return "OPENSHIFT", true, nil
	case "false":
		return "UNSET", true, nil
	}
	return nil, false, fmt.Errorf("--set %s: expected true or false, got %q", op.Key, op.Value)
}

func mutateDRType(_ spec.FieldDef, _ any, op cmdctx.FieldMutation) (any, bool, error) {
	if op.Kind != cmdctx.MutationSet {
		return nil, false, fmt.Errorf("--%s %s: dr_type only supports --set", op.Kind, op.Key)
	}
	v := strings.ToUpper(op.Value)
	if v != "PRIMARY" && v != "SECONDARY" {
		return nil, false, fmt.Errorf("--set %s: expected primary or secondary, got %q", op.Key, op.Value)
	}
	return v, true, nil
}
