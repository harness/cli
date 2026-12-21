package gitops

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/exprenv"
	"github.com/harness/cli/v3/pkg/spec"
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

func TestImportHistoryFetch(t *testing.T) {
	const rows = 12
	var content []string
	for i := range rows {
		content = append(content, fmt.Sprintf(`{"auditId":"ok%d"}`, i))
	}
	content = append(content, `{"auditId":"fails"}`, `{"auditId":"no-yaml"}`, `{"auditId":"bad-yaml"}`, `{"auditId":""}`, `{"other":1}`, `"not-a-row"`)
	listBody := `{"data":{"totalItems":99,"content":[` + strings.Join(content, ",") + `]}}`

	var inFlight, maxInFlight, yamlCalls atomic.Int32
	var mu sync.Mutex
	askedFor := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != importHistoryYamlPath {
			w.Write([]byte(listBody))
			return
		}
		yamlCalls.Add(1)
		now := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			prev := maxInFlight.Load()
			if now <= prev || maxInFlight.CompareAndSwap(prev, now) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		id := r.URL.Query().Get(importHistoryAuditIDQuery)
		mu.Lock()
		askedFor[id] = true
		mu.Unlock()
		switch id {
		case "fails":
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"message":"no audit access"}`))
		case "no-yaml":
			w.Write([]byte(`{"data":{"newYaml":""}}`))
		case "bad-yaml":
			w.Write(jsonOf(map[string]any{"data": map[string]any{"newYaml": "applicationCount: [oops"}}))
		default:
			w.Write(jsonOf(map[string]any{"data": map[string]any{"newYaml": "applicationCount: 3\nclusterCount: 1\n"}}))
		}
	}))
	defer srv.Close()

	ep := &spec.EndpointSpec{
		Method: "POST", Path: "/audit/api/audits/list", ItemsExpr: "it.data.content",
		Paging: &spec.PagingSpec{
			PagingStrategy: spec.PagingStrategyPageIndex, PageIndexParam: "pageIndex", PageSizeParam: "pageSize",
			PageSizeDefault: 20, PageSizeMax: 100, TotalExpr: "it.data.totalItems", Countable: true,
		},
	}
	fetch := func(count bool) (*cmdctx.PageResult, error) {
		ctx := newAgentCtx(map[string]any{}, srv.URL)
		ctx.PagingFlags.Count = count
		return importHistoryFetch(ctx, ep, 0, 20, nil)
	}

	var page *cmdctx.PageResult
	var err error
	warning := captureStderr(t, func() { page, err = fetch(false) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(warning, "Could not load the summary of 2 of 18 imports") || strings.Count(warning, "\n") != 1 {
		t.Errorf("warning = %q, want one line counting the 403 and the unparseable YAML but not the empty one", warning)
	}
	if len(page.Items) != len(content) {
		t.Fatalf("got %d items, want %d", len(page.Items), len(content))
	}
	for i, item := range page.Items {
		row, isRow := item.(map[string]any)
		if !isRow {
			continue
		}
		id, _ := row["auditId"].(string)
		summary, has := row["summary"].(map[string]any)
		switch {
		case strings.HasPrefix(id, "ok"):
			if !has || summary["applications"] != 3 || summary["clusters"] != 1 {
				t.Errorf("row %d (%s) summary = %v, want applications 3 and clusters 1", i, id, row["summary"])
			}
		case has:
			t.Errorf("row %d (%q) must have no summary, got %v", i, id, summary)
		}
	}
	if got, want := int(yamlCalls.Load()), rows+3; got != want {
		t.Errorf("audit yaml requests = %d, want %d (rows without an audit id or not a map are skipped)", got, want)
	}
	if askedFor[""] {
		t.Error("a row without an audit id must not be looked up")
	}
	if max := maxInFlight.Load(); max < 2 || max > importHistoryConcurrency {
		t.Errorf("max concurrent audit requests = %d, want between 2 and %d", max, importHistoryConcurrency)
	}

	yamlCalls.Store(0)
	if warning := captureStderr(t, func() {
		if _, err := fetch(true); err != nil {
			t.Error(err)
		}
	}); warning != "" {
		t.Errorf("--count printed %q, want nothing", warning)
	}
	if yamlCalls.Load() != 0 {
		t.Errorf("--count made %d audit yaml requests, want 0", yamlCalls.Load())
	}
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = orig }()
	fn()
	w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

func TestImportHistorySummaryColumns(t *testing.T) {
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
	var columns []spec.FieldDef
	for _, c := range doc.Commands {
		if c.Command == "list gitops_agent:import_history" {
			columns = c.Endpoint.FieldsExtra
		}
	}
	exprByID := map[string]string{}
	for _, f := range columns {
		exprByID[f.ID] = f.Expr
	}
	summaryColumns := []string{"applications", "clusters", "repositories", "services", "environments", "cluster_links"}

	for name, row := range map[string]map[string]any{
		"row whose summary could not be loaded": {"auditId": "a1"},
		"row with an empty summary":             {"summary": map[string]any{}},
	} {
		t.Run(name, func(t *testing.T) {
			for _, id := range summaryColumns {
				env := exprenv.BaseFuncs(false)
				env["it"] = row
				got, err := exprenv.EvalExprAnyErr(env, exprByID[id])
				if err != nil || got != "-" {
					t.Errorf("%s = %v, %v; want \"-\"", id, got, err)
				}
			}
		})
	}

	env := exprenv.BaseFuncs(false)
	env["it"] = map[string]any{"summary": map[string]any{"applications": 7, "clusterLinks": "2 success"}}
	if got, err := exprenv.EvalExprAnyErr(env, exprByID["applications"]); err != nil || got != 7 {
		t.Errorf("applications = %v, %v; want 7", got, err)
	}
	if got, err := exprenv.EvalExprAnyErr(env, exprByID["cluster_links"]); err != nil || got != "2 success" {
		t.Errorf("cluster_links = %v, %v; want \"2 success\"", got, err)
	}
}
