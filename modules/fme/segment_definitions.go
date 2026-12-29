// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package fme

import (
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

// validateSegmentDefinition rejects segment definition writes the server would
// silently ignore: v4 drops fields that do not apply to the segment type, so a
// STANDARD description sent to a RULE_BASED segment (or the reverse) looks like a
// success but changes nothing. It also rejects --title/--comment together with -f,
// because the -f path sends the file as the whole body and ignores them.
//
// It runs on the create and -f paths only. A --set/--add/--del update is built from
// a GET of the existing definition and does not pass through validators.
func validateSegmentDefinition(ctx *cmdctx.Ctx, req cmdctx.EndpointRequest) error {
	fields, err := bodyFields(req.Body)
	if err != nil {
		return err
	}
	if ctx != nil && cmdctx.GetString(ctx.FlagValues, "file") != "" {
		for _, flag := range []string{"title", "comment"} {
			if cmdctx.GetString(ctx.FlagValues, flag) != "" {
				return fmt.Errorf("--%s cannot be combined with -f: put %q in the file instead", flag, flag)
			}
		}
	}

	ruleBased := strings.EqualFold(req.QueryParams["segment_type"], segmentTypeRuleBased)
	if ruleBased {
		if _, ok := fields["description"]; ok {
			return fmt.Errorf("a RULE_BASED segment has no description: remove it, or drop --segment-type to write a STANDARD segment")
		}
		return nil
	}
	if req.Method != "PATCH" {
		return nil
	}
	for _, name := range ruleBasedOnlyFields {
		if _, ok := fields[name]; ok {
			return fmt.Errorf("%q only applies to RULE_BASED segments: add --segment-type RULE_BASED", name)
		}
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
		var fields map[string]any
		if err := yaml.Unmarshal([]byte(b), &fields); err != nil {
			return nil, fmt.Errorf("could not parse the -f body: %w", err)
		}
		return fields, nil
	default:
		return nil, nil
	}
}
