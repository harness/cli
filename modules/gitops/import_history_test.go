package gitops

import (
	"reflect"
	"testing"

	"github.com/harness/cli/v3/pkg/exprenv"
	"github.com/harness/cli/v3/pkg/spec"
	"go.yaml.in/yaml/v3"
)

func TestImportHistoryAuditFilter(t *testing.T) {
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
	var body map[string]string
	for _, c := range doc.Commands {
		if c.Command == "list gitops_agent:import_history" {
			body = c.Endpoint.BodyParams
		}
	}
	if body == nil {
		t.Fatal("list gitops_agent:import_history not found")
	}

	tests := []struct {
		level         string
		wantResource  string
		wantScopeOrg  any
		wantScopeProj any
	}{
		{"account", "account.a1", nil, nil},
		{"org", "org.a1", "o1", nil},
		{"project", "a1", "o1", "p1"},
	}
	for _, tt := range tests {
		t.Run(tt.level, func(t *testing.T) {
			env := exprenv.BaseFuncs(false)
			env["ctx"] = map[string]any{"level": tt.level, "parentId": "a1"}
			env["auth"] = map[string]any{"account": "acc", "org": "o1", "project": "p1"}

			resources, err := exprenv.EvalExprAnyErr(env, body["resources"])
			if err != nil {
				t.Fatal(err)
			}
			got := resources.([]any)[0].(map[string]any)
			if got["type"] != "GITOPS_AGENT" || got["identifier"] != tt.wantResource {
				t.Errorf("resources = %v, want identifier %q", got, tt.wantResource)
			}

			scopes, err := exprenv.EvalExprAnyErr(env, body["scopes"])
			if err != nil {
				t.Fatal(err)
			}
			scope := scopes.([]any)[0].(map[string]any)
			if scope["accountIdentifier"] != "acc" || scope["orgIdentifier"] != tt.wantScopeOrg || scope["projectIdentifier"] != tt.wantScopeProj {
				t.Errorf("scope = %v, want org %v project %v", scope, tt.wantScopeOrg, tt.wantScopeProj)
			}
		})
	}
}

func TestImportSummary(t *testing.T) {
	rich := `
applicationCount: 7
clusterCount: 2
repositoryCount: 1
reconcileAppResponse:
  autoCreateResults:
    services: {success: 7, failed: 0}
    environments: {success: 7}
    clusterLinks: {success: 4, failed: 3}
`
	tests := []struct {
		name string
		yaml string
		want map[string]any
	}{
		{"full import", rich, map[string]any{
			"applications": 7, "clusters": 2, "repositories": 1,
			"services": "7 success", "environments": "7 success", "clusterLinks": "4 success, 3 failure",
		}},
		{"only failures", "reconcileAppResponse:\n  autoCreateResults:\n    services: {failed: 3}\n", map[string]any{"services": "3 failure"}},
		{"only application count", "applicationCount: 1\nimportRequestId: x\n", map[string]any{"applications": 1}},
		{"explicit zero is kept", "applicationCount: 0\n", map[string]any{"applications": 0}},
		{"nothing recorded", "importRequestId: x\n", map[string]any{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := importSummary(tc.yaml)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
	if _, err := importSummary("applicationCount: [1"); err == nil {
		t.Fatal("expected a parse error")
	}
}
