// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package fme

import (
	"encoding/json"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

const (
	validateSegmentDefinitionID = "validate_segment_definition"
	segmentTypeRuleBased        = "RULE_BASED"
)

// ruleBasedOnlyFields are the PATCH fields the server only applies to RULE_BASED segments.
var ruleBasedOnlyFields = []string{"rules", "excludedKeys", "excludedSegments"}

// validateSegmentDefinition rejects writes the server would silently ignore (fields that
// do not apply to the segment type, or flag edits next to -f, which sends the file as the
// whole body). It does not run on the --set/--add/--del update path, which skips validators.
func validateSegmentDefinition(ctx *cmdctx.Ctx, req cmdctx.EndpointRequest) error {
	fields, err := bodyFields(req.Body)
	if err != nil {
		return err
	}
	if ctx != nil && cmdctx.GetString(ctx.FlagValues, "file") != "" {
		for _, flag := range []string{"title", "comment", "description"} {
			if cmdctx.GetString(ctx.FlagValues, flag) != "" {
				return fmt.Errorf("--%s cannot be combined with -f: put %q in the file instead", flag, flag)
			}
		}
		if len(ctx.MutationFlags) > 0 {
			return fmt.Errorf("--set, --add and --del cannot be combined with -f: put the changes in the file instead")
		}
	}

	ruleBased := strings.EqualFold(req.QueryParams["segment_type"], segmentTypeRuleBased)
	if ruleBased {
		if _, ok := fields["description"]; ok {
			return fmt.Errorf("a RULE_BASED segment has no description: remove it, or drop --segment-type to write a STANDARD segment")
		}
		if req.Method == "POST" {
			for _, name := range ruleBasedOnlyFields {
				if _, ok := fields[name]; ok {
					return fmt.Errorf("%q is not accepted on create: create the segment, then update it", name)
				}
			}
		}
		return nil
	}
	for _, name := range ruleBasedOnlyFields {
		if _, ok := fields[name]; !ok {
			continue
		}
		if req.Method == "POST" {
			return fmt.Errorf("%q is not accepted on create: create the segment, then update it", name)
		}
		return fmt.Errorf("%q only applies to RULE_BASED segments: add --segment-type RULE_BASED", name)
	}
	return nil
}

// bodyFields returns the top-level keys of a request body, which is a map on the
// flag-built path and the raw JSON or YAML text on the -f path.
func bodyFields(body any) (map[string]any, error) {
	switch b := body.(type) {
	case nil:
		return nil, nil
	case map[string]any:
		return b, nil
	case string:
		// JSON first: the YAML scanner rejects valid JSON such as UTF-16 surrogate escapes.
		var fields map[string]any
		if json.Unmarshal([]byte(b), &fields) == nil {
			return fields, nil
		}
		if err := yaml.Unmarshal([]byte(b), &fields); err != nil {
			return nil, fmt.Errorf("could not parse the -f body: %w", err)
		}
		return fields, nil
	default:
		return nil, nil
	}
}
