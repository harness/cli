// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package gitops

import (
	"fmt"
	"os"
	"sync"
	"sync/atomic"

	"go.yaml.in/yaml/v3"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/console"
	"github.com/harness/cli/v3/pkg/endpoint"
	"github.com/harness/cli/v3/pkg/registry"
	"github.com/harness/cli/v3/pkg/spec"
)

const (
	importHistoryFetchFnID    = "import_history_fetch"
	importHistoryConcurrency  = 5
	importHistoryYamlPath     = "/audit/api/auditYaml"
	importHistoryAuditIDQuery = "auditId"
)

type importOutcome struct {
	Success *int `yaml:"success"`
	Failed  *int `yaml:"failed"`
}

type importAuditYaml struct {
	ApplicationCount *int `yaml:"applicationCount"`
	ClusterCount     *int `yaml:"clusterCount"`
	RepositoryCount  *int `yaml:"repositoryCount"`
	Reconcile        struct {
		AutoCreate struct {
			Services     *importOutcome `yaml:"services"`
			Environments *importOutcome `yaml:"environments"`
			ClusterLinks *importOutcome `yaml:"clusterLinks"`
		} `yaml:"autoCreateResults"`
	} `yaml:"reconcileAppResponse"`
}

// importSummary maps an import audit YAML to the display values of the
// summary columns. A count the server did not record is left out, so the
// column shows "-" instead of a misleading 0.
func importSummary(newYaml string) (map[string]any, error) {
	var doc importAuditYaml
	if err := yaml.Unmarshal([]byte(newYaml), &doc); err != nil {
		return nil, fmt.Errorf("parse import audit yaml: %w", err)
	}
	summary := map[string]any{}
	for key, count := range map[string]*int{
		"applications": doc.ApplicationCount,
		"clusters":     doc.ClusterCount,
		"repositories": doc.RepositoryCount,
	} {
		if count != nil {
			summary[key] = *count
		}
	}
	for key, outcome := range map[string]*importOutcome{
		"services":     doc.Reconcile.AutoCreate.Services,
		"environments": doc.Reconcile.AutoCreate.Environments,
		"clusterLinks": doc.Reconcile.AutoCreate.ClusterLinks,
	} {
		if outcome != nil && (outcome.Success != nil || outcome.Failed != nil) {
			summary[key] = outcomeText(derefInt(outcome.Success), derefInt(outcome.Failed))
		}
	}
	return summary, nil
}

func outcomeText(success, failed int) string {
	if failed == 0 {
		return fmt.Sprintf("%d success", success)
	}
	if success == 0 {
		return fmt.Sprintf("%d failure", failed)
	}
	return fmt.Sprintf("%d success, %d failure", success, failed)
}

func derefInt(n *int) int {
	if n == nil {
		return 0
	}
	return *n
}

func fetchImportSummary(ctx *cmdctx.Ctx, auditID string) (map[string]any, error) {
	ep := &spec.EndpointSpec{
		Path:        importHistoryYamlPath,
		QueryParams: map[string]string{importHistoryAuditIDQuery: fmt.Sprintf("%q", auditID)},
	}
	raw, err := registry.CallEndpoint(ctx, ep)
	if err != nil {
		return nil, err
	}
	resp, _ := raw.(map[string]any)
	data, _ := resp["data"].(map[string]any)
	newYaml, _ := data["newYaml"].(string)
	if newYaml == "" {
		return nil, nil
	}
	return importSummary(newYaml)
}

func importHistoryFetch(ctx *cmdctx.Ctx, ep *spec.EndpointSpec, wantStart, wantCount int, cursor any) (*cmdctx.PageResult, error) {
	page, err := endpoint.HTTPFetchFn(ctx, ep, wantStart, wantCount, cursor)
	if err != nil || ctx.PagingFlags.Count {
		return page, err
	}
	var wg sync.WaitGroup
	var failed atomic.Int32
	slots := make(chan struct{}, importHistoryConcurrency)
	for _, item := range page.Items {
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		auditID, _ := row["auditId"].(string)
		if auditID == "" {
			continue
		}
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			// CallEndpoint swaps ctx.Auth, so each goroutine needs its own Ctx.
			own := *ctx
			summary, err := fetchImportSummary(&own, auditID)
			if err != nil {
				failed.Add(1)
			}
			if summary != nil {
				row["summary"] = summary
			}
		}()
	}
	wg.Wait()
	if n := failed.Load(); n > 0 {
		msg := fmt.Sprintf("Could not load the summary of %d of %d imports; their counts show \"-\".", n, len(page.Items))
		fmt.Fprintln(os.Stderr, console.WithColor(console.ColorYellow, "⚠ "+msg))
	}
	return page, nil
}
