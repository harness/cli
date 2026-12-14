// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/config"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/registry"
	"github.com/harness/cli/v3/pkg/spec"
	"github.com/harness/cli/v3/pkg/specloader"
	"github.com/spf13/cobra"
)

func TestMetricAndSetAcceptNestedJudgeConfiguration(t *testing.T) {
	t.Setenv(hbase.EnvCLIHome, t.TempDir())
	t.Setenv(hbase.EnvProfile, "")
	t.Setenv("HARNESS_TELEMETRY_DISABLED", "1")
	var mu sync.Mutex
	var received []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode request: %v", err)
			}
			mu.Lock()
			received = append(received, body)
			mu.Unlock()
		}
		_, _ = io.WriteString(w, `{"id":"test"}`)
	}))
	defer server.Close()
	if err := config.SaveConfig(&config.Config{Profiles: map[string]*config.Profile{
		"test": {APIUrl: server.URL, AccountID: "account", OrgID: "org", ProjectID: "project"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := auth.SetCredential("test", strings.Join([]string{"pat", "account", "fixture", "fixture"}, ".")); err != nil {
		t.Fatal(err)
	}
	data, err := spec.Read("aievals.spec.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ verb, noun, body string }{
		{"create", "eval_metric", `{"name":"quality","type":"llm","config":{"llm_config":{"connector_ref":"account.gateway","model":"provider/model"}}}`},
		{"create", "eval_metric_set", `{"name":"quality","judge_llm_config":{"connector_ref":"account.gateway","model":"provider/model"}}`},
		{"update", "eval_metric", `{"config":{"llm_config":{"connector_ref":"account.gateway","model":"provider/model"}}}`},
		{"update", "eval_metric_set", `{"judge_llm_config":{"connector_ref":"account.gateway","model":"provider/model"}}`},
	} {
		var want map[string]any
		if err := json.Unmarshal([]byte(tc.body), &want); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), "body.json")
		if err := os.WriteFile(file, []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		reg := registry.New()
		if _, err := specloader.LoadSpecBytes(reg, "aievals.spec.yaml", data, true); err != nil {
			t.Fatal(err)
		}
		ModuleInit(reg.Module("aievals"))
		root := &cobra.Command{Use: "harness", SilenceErrors: true, SilenceUsage: true}
		root.PersistentFlags().Float64("timeout", 0, "")
		reg.AttachGlobalAuthFlags(root)
		root.AddCommand(reg.BuildCommands()...)
		args := []string{tc.verb, tc.noun}
		if tc.verb == "update" {
			args = append(args, "test-id")
		}
		root.SetArgs(append(args, "--profile", "test", "-f", file, "--format", "json"))
		mu.Lock()
		before := len(received)
		mu.Unlock()
		if err := root.Execute(); err != nil {
			t.Fatalf("%s %s: %v", tc.verb, tc.noun, err)
		}
		mu.Lock()
		requests := append([]map[string]any(nil), received...)
		mu.Unlock()
		if len(requests) != before+1 || !reflect.DeepEqual(requests[len(requests)-1], want) {
			t.Fatalf("%s %s: unexpected request %#v", tc.verb, tc.noun, requests)
		}
	}
}
