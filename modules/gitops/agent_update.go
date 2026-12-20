// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

const agentUpdateWorkflowID = "gitops_agent_update"

func executeGitopsAgentUpdate(ctx *cmdctx.Ctx) error {
	if file := cmdctx.GetString(ctx.FlagValues, "file"); file != "" {
		if len(ctx.MutationFlags) > 0 {
			return errors.New("-f cannot be combined with --set or --del")
		}
		ops, err := agentUpdateFileMutations(ctx, file)
		if err != nil {
			return err
		}
		ctx.MutationFlags = ops
		ctx.FlagValues["file"] = ""
	}
	cs := ctx.Resolver.GetSpec("update", "gitops_agent")
	if cs == nil || cs.Endpoint == nil {
		return errors.New("no spec found for update gitops_agent")
	}
	_, err := ctx.Resolver.RunEndpoint(ctx, cs.Endpoint)
	return err
}

// agentUpdateFileMutations turns the file into --set operations: the agent is
// updated by a get-then-put, and only description and tags are changeable.
func agentUpdateFileMutations(ctx *cmdctx.Ctx, file string) ([]cmdctx.FieldMutation, error) {
	raw, err := cmdctx.SlurpInputFile(ctx.FlagValues)
	if err != nil {
		return nil, err
	}
	js, _, err := cmdctx.NormalizeFileBody(raw, "application/json", file)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(js), &doc); err != nil {
		return nil, fmt.Errorf("-f must be a YAML or JSON object: %w", err)
	}
	var ops []cmdctx.FieldMutation
	for _, key := range []string{"description", "tags"} {
		v, ok := doc[key]
		delete(doc, key)
		if !ok {
			continue
		}
		switch key {
		case "description":
			s, isStr := v.(string)
			if !isStr {
				return nil, errors.New("-f: description must be a string")
			}
			ops = append(ops, setOp("description", s))
		case "tags":
			tags, isMap := v.(map[string]any)
			if !isMap {
				return nil, errors.New("-f: tags must be a map of string values")
			}
			for _, k := range sortedKeys(tags) {
				s, isStr := tags[k].(string)
				if !isStr {
					return nil, fmt.Errorf("-f: tag %q must be a string", k)
				}
				ops = append(ops, setOp("tags."+k, s))
			}
		}
	}
	if len(doc) > 0 {
		return nil, fmt.Errorf("-f for update only accepts description and tags (got: %v); the other agent settings are fixed at create", sortedKeys(doc))
	}
	if len(ops) == 0 {
		return nil, errors.New("-f has nothing to update: give description and/or tags")
	}
	return ops, nil
}

func setOp(key, value string) cmdctx.FieldMutation {
	return cmdctx.FieldMutation{Kind: cmdctx.MutationSet, Raw: key + "=" + value, Key: key, Value: value, HasValue: true}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
