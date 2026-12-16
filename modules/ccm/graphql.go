// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package ccm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/exprenv"
	"github.com/harness/cli/v3/pkg/format"
	"github.com/harness/cli/v3/pkg/registry"
)

const (
	graphqlBodyFnID   = "ccm_graphql_body"
	graphqlGuardID    = "ccm_graphql_query_only"
	graphqlWorkflowID = "ccm_graphql"
	graphqlPath       = "/ccm/api/graphql"
	graphqlQueryFlag  = "query"
	graphqlFileFlag   = "query-file"
	graphqlVarsFlag   = "variables"
	graphqlOpFlag     = "operation-name"
)

// rawQuery returns the GraphQL document from --query or --query-file.
func rawQuery(ctx *cmdctx.Ctx) (string, error) {
	q := cmdctx.GetString(ctx.FlagValues, graphqlQueryFlag)
	path := cmdctx.GetString(ctx.FlagValues, graphqlFileFlag)
	switch {
	case q != "" && path != "":
		return "", errors.New("--query and --query-file cannot be combined")
	case q != "":
		return q, nil
	case path != "":
		b, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("reading --query-file: %w", err)
		}
		return string(b), nil
	}
	return "", errors.New("one of --query or --query-file is required")
}

func graphqlBody(ctx *cmdctx.Ctx) (any, error) {
	q, err := rawQuery(ctx)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"query": q}
	if op := cmdctx.GetString(ctx.FlagValues, graphqlOpFlag); op != "" {
		body["operationName"] = op
	}
	if raw := cmdctx.GetString(ctx.FlagValues, graphqlVarsFlag); raw != "" {
		var vars map[string]any
		if err := json.Unmarshal([]byte(raw), &vars); err != nil {
			return nil, fmt.Errorf("--variables must be a JSON object: %w", err)
		}
		body["variables"] = vars
	}
	return body, nil
}

// graphqlQueryOnly rejects documents that define a mutation or subscription.
func graphqlQueryOnly(ctx *cmdctx.Ctx, _ cmdctx.EndpointRequest) error {
	q, err := rawQuery(ctx)
	if err != nil {
		return err
	}
	if kw := writeOperation(q); kw != "" {
		return fmt.Errorf("ccm_graphql runs queries only; the document defines a %s", kw)
	}
	return nil
}

// writeOperation returns "mutation" or "subscription" when a top-level operation of that kind
// is defined. Comments, string literals and anything nested in braces or parentheses are skipped,
// so a query that merely mentions the word is not rejected.
func writeOperation(doc string) string {
	depth := 0
	for i := 0; i < len(doc); {
		c := doc[i]
		switch {
		case c == '#':
			for i < len(doc) && doc[i] != '\n' {
				i++
			}
		case strings.HasPrefix(doc[i:], `"""`):
			end := strings.Index(doc[i+3:], `"""`)
			if end < 0 {
				return ""
			}
			i += 3 + end + 3
		case c == '"':
			i++
			for i < len(doc) && doc[i] != '"' {
				if doc[i] == '\\' {
					i++
				}
				i++
			}
			i++
		case c == '{' || c == '(' || c == '[':
			depth++
			i++
		case c == '}' || c == ')' || c == ']':
			depth--
			i++
		case isNameStart(c):
			start := i
			for i < len(doc) && isNameChar(doc[i]) {
				i++
			}
			if depth == 0 {
				if w := doc[start:i]; w == "mutation" || w == "subscription" {
					return w
				}
			}
		default:
			i++
		}
	}
	return ""
}

func isNameStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isNameChar(c byte) bool { return isNameStart(c) || (c >= '0' && c <= '9') }

// graphqlErrors turns the "errors" array GraphQL returns with HTTP 200 into a Go error.
func graphqlErrors(resp any) error {
	m, ok := resp.(map[string]any)
	if !ok {
		return nil
	}
	errs, _ := m["errors"].([]any)
	if len(errs) == 0 {
		return nil
	}
	msgs := make([]string, 0, len(errs))
	for _, e := range errs {
		if em, ok := e.(map[string]any); ok {
			if msg, _ := em["message"].(string); msg != "" {
				msgs = append(msgs, msg)
				continue
			}
		}
		msgs = append(msgs, fmt.Sprint(e))
	}
	return fmt.Errorf("GraphQL error: %s", strings.Join(msgs, "; "))
}

// runGraphQL calls the command's endpoint itself because the framework's list_transform_fn is
// skipped for --format json, which would let a GraphQL error through with exit 0. shape maps the
// response's data object to what gets printed.
func runGraphQL(ctx *cmdctx.Ctx, verb, noun string, shape func(data map[string]any) any) error {
	cs := ctx.Resolver.GetSpec(verb, noun)
	if cs == nil || cs.Endpoint == nil {
		return fmt.Errorf("%s %s command spec not found", verb, noun)
	}
	resp, err := registry.CallEndpoint(ctx, cs.Endpoint)
	if err != nil {
		return err
	}
	if err := graphqlErrors(resp); err != nil {
		return err
	}
	m, _ := resp.(map[string]any)
	data, _ := m["data"].(map[string]any)
	var out any = data
	if shape != nil {
		out = shape(data)
	}
	return format.FormatSingleOutput(ctx.FormatFlags, ctx.IsPty, out, "", "", nil, nil, exprenv.Make(ctx))
}

func graphqlWorkflow(ctx *cmdctx.Ctx) error {
	return runGraphQL(ctx, "execute", "ccm_graphql", nil)
}
