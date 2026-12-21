package gitops

import (
	"encoding/json"
	"reflect"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/harness/cli/v3/pkg/exprenv"
	"github.com/harness/cli/v3/pkg/spec"
)

func TestListApplicationFilterBody(t *testing.T) {
	data, err := spec.Read("gitops.spec.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Commands []spec.CommandSpec `yaml:"commands"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	var filterExpr string
	for _, c := range doc.Commands {
		if c.Command == "list gitops_application" {
			filterExpr = c.Endpoint.BodyParams["filter"]
		}
	}
	if filterExpr == "" {
		t.Fatal("list gitops_application has no filter body param")
	}

	flags := func(m map[string]any) map[string]any {
		out := map[string]any{"agent": "", "health-status": []string{}, "sync-status": []string{}, "namespace": []string{}, "repo": []string{}}
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	tests := []struct {
		name  string
		flags map[string]any
		want  any
	}{
		{"no flags omits filter", flags(nil), nil},
		{"agent", flags(map[string]any{"agent": "account.a1"}), map[string]any{"agentIdentifier": map[string]any{"$in": []any{"account.a1"}}}},
		{"all filters", flags(map[string]any{
			"agent":         "a1",
			"health-status": []string{"Healthy", "Degraded"},
			"sync-status":   []string{"OutOfSync"},
			"namespace":     []string{"prod"},
			"repo":          []string{"https://example.com/r.git"},
		}), map[string]any{
			"agentIdentifier":                map[string]any{"$in": []any{"a1"}},
			"app.status.health.status":       map[string]any{"$in": []any{"Healthy", "Degraded"}},
			"app.status.sync.status":         map[string]any{"$in": []any{"OutOfSync"}},
			"app.spec.destination.namespace": map[string]any{"$in": []any{"prod"}},
			"app.spec.source.repourl":        map[string]any{"$in": []any{"https://example.com/r.git"}},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := exprenv.BaseFuncs(false)
			env["flags"] = tt.flags
			got, err := exprenv.EvalExprAnyErr(env, filterExpr)
			if err != nil {
				t.Fatal(err)
			}
			if !jsonEqual(t, got, tt.want) {
				t.Errorf("got %#v, want %#v", got, tt.want)
			}
		})
	}
}

func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	return reflect.DeepEqual(normalizeJSON(t, a), normalizeJSON(t, b))
}

func normalizeJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
