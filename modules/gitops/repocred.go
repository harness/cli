// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"fmt"
	"sort"
	"strings"

	"github.com/harness/cli/v3/pkg/cmdctx"
)

const repoCredUpdateMaskFnID = "gitops_repocred_update_mask"

// repoCredUpdateMask sets updateMask.paths to the API paths of the fields changed by --set/--del,
// so the server applies only those instead of the whole round-tripped credential.
func repoCredUpdateMask(ctx *cmdctx.Ctx, body any) (any, error) {
	m, ok := body.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("repository credential update body is %T, want an object", body)
	}
	paths := mutatedAPIPaths(ctx)
	if len(paths) == 0 {
		return nil, fmt.Errorf("nothing to update: pass --set or --del with a settable field")
	}
	m["updateMask"] = map[string]any{"paths": paths}
	return m, nil
}

func mutatedAPIPaths(ctx *cmdctx.Ctx) []string {
	apiPath := map[string]string{}
	if ctx.Resolver != nil {
		if noun := ctx.Resolver.GetNoun(ctx.Noun); noun != nil {
			for _, f := range noun.Fields {
				if f.MutablePath != "" {
					apiPath[f.ID] = f.MutablePath
				}
			}
		}
	}

	var keys []string
	if ctx.MutationOrderCaptured {
		for _, op := range ctx.MutationFlags {
			keys = append(keys, op.Key)
		}
	} else {
		for k := range ctx.SetArgs {
			keys = append(keys, k)
		}
		keys = append(keys, ctx.DelArgs...)
	}

	seen := map[string]bool{}
	paths := []string{}
	for _, k := range keys {
		fieldID, _, _ := strings.Cut(k, ".")
		if p, ok := apiPath[fieldID]; ok && !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	return paths
}
