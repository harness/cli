// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

func TestMergeVibeConfigPreservesReplacementBlocks(t *testing.T) {
	stored := &vibeWorkloadConfig{
		Env:            "default",
		AppConfigs:     map[string]any{"hpa": map[string]any{"maxReplicas": 3}},
		RuntimeConfigs: map[string]any{"KEEP": "stored", "CHANGE": "old"},
		RuntimeSecrets: map[string]any{"VIBE_SAT_SECRET": "vibe_sat", "KEEP_SECRET": "shared_secret"},
		Revision:       4,
	}
	merged := mergeVibeConfig(stored, vibeConfigChanges{envVars: map[string]string{"CHANGE": "new", "ADDED": "yes"}})
	if !reflect.DeepEqual(merged.AppConfigs, stored.AppConfigs) || !reflect.DeepEqual(merged.RuntimeSecrets, stored.RuntimeSecrets) {
		t.Fatalf("unmodified blocks were dropped: %+v", merged)
	}
	wantRuntime := map[string]any{"KEEP": "stored", "CHANGE": "new", "ADDED": "yes"}
	if !reflect.DeepEqual(merged.RuntimeConfigs, wantRuntime) {
		t.Fatalf("runtimeConfigs = %#v, want %#v", merged.RuntimeConfigs, wantRuntime)
	}
	body, err := json.Marshal(vibeConfigRequest(stored.Revision, merged))
	if err != nil {
		t.Fatal(err)
	}
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"revision", "appConfigs", "runtimeConfigs", "runtimeSecrets"} {
		if _, found := request[key]; !found {
			t.Errorf("replacement request is missing %q: %s", key, body)
		}
	}
}

func TestMergeVibeConfigUnset(t *testing.T) {
	for _, test := range []struct {
		name   string
		env    string
		stored map[string]any
		want   map[string]any
	}{
		{name: "default deletes", env: "default", stored: map[string]any{"REMOVE": "yes", "KEEP": "yes"}, want: map[string]any{"KEEP": "yes"}},
		{name: "default absent is no-op", env: "default", stored: map[string]any{"KEEP": "yes"}, want: map[string]any{"KEEP": "yes"}},
		{name: "preview stores null", env: "preview", stored: map[string]any{}, want: map[string]any{"REMOVE": nil}},
		{name: "production stores null", env: "production", stored: map[string]any{"REMOVE": "override"}, want: map[string]any{"REMOVE": nil}},
	} {
		t.Run(test.name, func(t *testing.T) {
			stored := &vibeWorkloadConfig{Env: test.env, RuntimeConfigs: test.stored, RuntimeSecrets: map[string]any{"REMOVE": "secret_ref"}}
			merged := mergeVibeConfig(stored, vibeConfigChanges{unsets: []string{"REMOVE"}})
			if !reflect.DeepEqual(merged.RuntimeConfigs, test.want) {
				t.Fatalf("runtimeConfigs = %#v, want %#v", merged.RuntimeConfigs, test.want)
			}
			if got := merged.RuntimeSecrets["REMOVE"]; got != "secret_ref" {
				t.Fatalf("--unset changed runtimeSecrets: %#v", merged.RuntimeSecrets)
			}
		})
	}
}

func TestMergeVibeConfigPrecedence(t *testing.T) {
	stored := &vibeWorkloadConfig{
		Env:            "production",
		AppConfigs:     map[string]any{"replicas": 1},
		RuntimeConfigs: map[string]any{"VALUE": "stored", "STORED_ONLY": "kept"},
		RuntimeSecrets: map[string]any{"TOKEN": "stored_secret"},
	}
	file := &vibeConfigBlocks{
		AppConfigs:     map[string]any{"replicas": 2},
		RuntimeConfigs: map[string]any{"VALUE": "file", "FILE_ONLY": "kept"},
		RuntimeSecrets: map[string]any{"TOKEN": "file_secret"},
	}
	merged := mergeVibeConfig(stored, vibeConfigChanges{
		file: file, envVars: map[string]string{"VALUE": "flag"}, secrets: map[string]string{"TOKEN": "flag_secret"},
	})
	if merged.AppConfigs["replicas"] != 2 || merged.RuntimeConfigs["VALUE"] != "flag" || merged.RuntimeSecrets["TOKEN"] != "flag_secret" {
		t.Fatalf("precedence was not stored < file < flags: %+v", merged)
	}
	if merged.RuntimeConfigs["STORED_ONLY"] != "kept" || merged.RuntimeConfigs["FILE_ONLY"] != "kept" {
		t.Fatalf("merge dropped unmodified keys: %#v", merged.RuntimeConfigs)
	}
}

func TestMergeVibeConfigDeepMergesAppConfigs(t *testing.T) {
	stored := &vibeWorkloadConfig{
		Env: "default",
		AppConfigs: map[string]any{
			"hpa": map[string]any{
				"enabled": true, "minReplicas": json.Number("1"), "maxReplicas": json.Number("3"), "removeMe": "stored",
			},
			"resources": map[string]any{
				"limits":      map[string]any{"cpu": "1", "memory": "1Gi"},
				"requests":    []any{"old", "values"},
				"mapToScalar": map[string]any{"nested": "stored"},
				"scalarToMap": "stored",
			},
		},
		RuntimeConfigs: map[string]any{},
		RuntimeSecrets: map[string]any{},
	}
	file := &vibeConfigBlocks{AppConfigs: map[string]any{
		"hpa": map[string]any{"maxReplicas": json.Number("5"), "removeMe": nil},
		"resources": map[string]any{
			"limits":      map[string]any{"cpu": "2"},
			"requests":    []any{"new"},
			"mapToScalar": "file",
			"scalarToMap": map[string]any{"nested": "file", "dropped": nil},
		},
		"workloads": map[string]any{"dropFromNewObject": nil, "added": true},
	}}
	merged := mergeVibeConfig(stored, vibeConfigChanges{file: file})
	want := map[string]any{
		"hpa": map[string]any{"enabled": true, "minReplicas": json.Number("1"), "maxReplicas": json.Number("5")},
		"resources": map[string]any{
			"limits":      map[string]any{"cpu": "2", "memory": "1Gi"},
			"requests":    []any{"new"},
			"mapToScalar": "file",
			"scalarToMap": map[string]any{"nested": "file"},
		},
		"workloads": map[string]any{"added": true},
	}
	if !reflect.DeepEqual(merged.AppConfigs, want) {
		t.Fatalf("appConfigs = %#v, want %#v", merged.AppConfigs, want)
	}
}

func TestReplaceVibeWorkloadConfigPreservesJSONNumbers(t *testing.T) {
	for _, test := range []struct {
		name       string
		appConfigs string
		want       []string
	}{
		{name: "ordinary integer", appConfigs: `{"replicas":3}`, want: []string{`"replicas":3`}},
		{name: "integer above float64 exact range", appConfigs: `{"replicas":9007199254740993}`, want: []string{`"replicas":9007199254740993`}},
		{
			name:       "large and negative nested integers",
			appConfigs: `{"hpa":{"large":9007199254740994,"negative":-9007199254740995},"resources":{"limits":{"maximum":9223372036854775807,"minimum":-9223372036854775808}}}`,
			want: []string{
				`"large":9007199254740994`, `"negative":-9007199254740995`,
				`"maximum":9223372036854775807`, `"minimum":-9223372036854775808`,
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var putBody []byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method {
				case http.MethodGet:
					_, _ = w.Write([]byte(`{"env":"default","revision":7,"appConfigs":` + test.appConfigs + `,"runtimeConfigs":{"KEEP":"stored"},"runtimeSecrets":{}}`))
				case http.MethodPut:
					var err error
					putBody, err = io.ReadAll(r.Body)
					if err != nil {
						t.Errorf("read PUT: %v", err)
					}
					_, _ = w.Write([]byte(`{"env":"default","revision":8}`))
				default:
					t.Errorf("method = %s", r.Method)
				}
			}))
			t.Cleanup(server.Close)
			_, err := replaceVibeWorkloadConfig(deployTestContext(server.URL), "/config/default", vibeConfigChanges{
				envVars: map[string]string{"UNRELATED": "changed"},
			}, &bytes.Buffer{})
			if err != nil {
				t.Fatalf("replace: %v", err)
			}
			for _, literal := range test.want {
				if !bytes.Contains(putBody, []byte(literal)) {
					t.Errorf("PUT does not contain exact literal %s: %s", literal, putBody)
				}
			}
			var request map[string]any
			decoder := json.NewDecoder(bytes.NewReader(putBody))
			decoder.UseNumber()
			if err := decoder.Decode(&request); err != nil {
				t.Fatalf("PUT is not valid JSON: %v", err)
			}
			runtime := request["runtimeConfigs"].(map[string]any)
			if runtime["KEEP"] != "stored" || runtime["UNRELATED"] != "changed" {
				t.Fatalf("unrelated update changed runtime configs incorrectly: %#v", runtime)
			}
		})
	}
}

func TestRenderVibeappConfigYAMLPreservesNumbers(t *testing.T) {
	outputPath := filepath.Join(t.TempDir(), "config.yaml")
	ctx := deployTestContext("http://unused.invalid")
	ctx.FormatFlags = cmdctx.FormatFlags{Format: "yaml", OutFile: outputPath}
	result := vibeWorkloadConfig{
		Env: "default", AppConfigs: map[string]any{"replicas": json.Number("9007199254740993")},
		RuntimeConfigs: map[string]any{}, RuntimeSecrets: map[string]any{},
	}
	if err := renderVibeappConfigs(ctx, result); err != nil {
		t.Fatalf("render YAML: %v", err)
	}
	data, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "replicas: 9007199254740993\n") {
		t.Fatalf("YAML number was not preserved:\n%s", data)
	}
}

func TestRenderVibeappConfigTextOmitsEmptyMetadata(t *testing.T) {
	outputPath := filepath.Join(t.TempDir(), "config.txt")
	ctx := deployTestContext("http://unused.invalid")
	ctx.FormatFlags = cmdctx.FormatFlags{Format: "text", OutFile: outputPath}
	configs := []vibeWorkloadConfig{
		{Env: "default", AppConfigs: map[string]any{}, RuntimeConfigs: map[string]any{}, RuntimeSecrets: map[string]any{}, UpdatedAt: "updated", UpdatedBy: "system"},
		{Env: "preview", AppConfigs: map[string]any{}, RuntimeConfigs: map[string]any{}, RuntimeSecrets: map[string]any{}},
		{Env: "production", AppConfigs: map[string]any{}, RuntimeConfigs: map[string]any{"INHERIT": nil}, RuntimeSecrets: map[string]any{}},
	}
	if err := renderVibeappConfigs(ctx, configs); err != nil {
		t.Fatalf("render text: %v", err)
	}
	data, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	output := string(data)
	for _, expected := range []string{"updatedAt: updated", "updatedBy: system", "appConfigs: {}", "runtimeConfigs: {}", "INHERIT: null"} {
		if !strings.Contains(output, expected) {
			t.Errorf("output missing %q:\n%s", expected, output)
		}
	}
	for _, absent := range []string{"updatedAt: \"\"", "updatedBy: \"\""} {
		if strings.Contains(output, absent) {
			t.Errorf("output contains blank metadata %q:\n%s", absent, output)
		}
	}
	if strings.Count(output, "updatedBy:") != 1 || strings.Count(output, "updatedAt:") != 1 {
		t.Errorf("empty environment metadata was not omitted:\n%s", output)
	}
	for _, unwanted := range []string{"map[", "<nil>", ": \"\"", ": ''"} {
		if strings.Contains(output, unwanted) {
			t.Errorf("output contains invalid human-readable value %q:\n%s", unwanted, output)
		}
	}
}

func TestReplaceVibeWorkloadConfigRetriesStaleVersion(t *testing.T) {
	t.Run("retry merges onto new state", func(t *testing.T) {
		getCalls, putCalls := 0, 0
		var secondPut map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet:
				getCalls++
				runtime := map[string]any{"KEEP": "first-read"}
				revision := 1
				if getCalls == 2 {
					runtime["KEEP"] = "second-read"
					runtime["CONCURRENT"] = "kept"
					revision = 2
				}
				writeDeployTestJSON(t, w, http.StatusOK, map[string]any{
					"env": "default", "revision": revision, "appConfigs": map[string]any{"hpa": map[string]any{"enabled": true}},
					"runtimeConfigs": runtime, "runtimeSecrets": map[string]any{"VIBE_SAT_SECRET": "vibe_sat"},
				})
			case http.MethodPut:
				putCalls++
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode PUT: %v", err)
				}
				if putCalls == 1 {
					writeDeployTestError(t, w, http.StatusConflict, "stale_version", "revision changed")
					return
				}
				secondPut = body
				writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"env": "default", "revision": 3})
			default:
				t.Errorf("method = %s", r.Method)
			}
		}))
		t.Cleanup(server.Close)
		var out bytes.Buffer
		_, err := replaceVibeWorkloadConfig(deployTestContext(server.URL), "/config/default", vibeConfigChanges{envVars: map[string]string{"FLAG": "value"}}, &out)
		if err != nil {
			t.Fatalf("replace: %v", err)
		}
		if getCalls != 2 || putCalls != 2 {
			t.Fatalf("GET calls = %d, PUT calls = %d; want 2 each", getCalls, putCalls)
		}
		if secondPut["revision"] != float64(2) {
			t.Fatalf("retry revision = %v, want 2", secondPut["revision"])
		}
		runtime := secondPut["runtimeConfigs"].(map[string]any)
		if runtime["KEEP"] != "second-read" || runtime["CONCURRENT"] != "kept" || runtime["FLAG"] != "value" {
			t.Fatalf("retry did not re-merge on new state: %#v", runtime)
		}
		secrets := secondPut["runtimeSecrets"].(map[string]any)
		if secrets["VIBE_SAT_SECRET"] != "vibe_sat" {
			t.Fatalf("server-added secret was dropped: %#v", secrets)
		}
		if _, found := secondPut["appConfigs"]; !found {
			t.Fatal("retry dropped appConfigs")
		}
		if !strings.Contains(out.String(), "revision 3") || !strings.Contains(out.String(), "not applied yet") {
			t.Fatalf("success output:\n%s", out.String())
		}
	})

	t.Run("second stale is an error", func(t *testing.T) {
		getCalls, putCalls := 0, 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				getCalls++
				writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"env": "preview", "revision": getCalls})
				return
			}
			putCalls++
			writeDeployTestError(t, w, http.StatusConflict, "stale_version", "revision changed")
		}))
		t.Cleanup(server.Close)
		_, err := replaceVibeWorkloadConfig(deployTestContext(server.URL), "/config/preview", vibeConfigChanges{}, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "stale_version") || getCalls != 2 || putCalls != 2 {
			t.Fatalf("err = %v, GET = %d, PUT = %d; want second stale error after two attempts", err, getCalls, putCalls)
		}
	})
}

func TestUpdateVibeappConfigApply(t *testing.T) {
	for _, test := range []struct {
		name           string
		live           bool
		apply          bool
		preview        bool
		deployConflict string
		wantErr        string
		wantOutput     []string
		wantPuts       int
		wantVersions   int
		wantDeploys    int
		wantFollows    int
	}{
		{
			name: "message names the live version", live: true, wantPuts: 1, wantVersions: 1,
			wantOutput: []string{"revision 2", "not applied yet", "harness execute vibeapp_version:deploy app/live-version", "redeploy does not start a new run or apply config"},
		},
		{
			name: "message explains no live version", wantPuts: 1, wantVersions: 1,
			wantOutput: []string{"No version is live", "harness execute vibeapp:deploy app"},
		},
		{
			name: "apply deploys the live version and follows", live: true, apply: true,
			wantPuts: 1, wantVersions: 1, wantDeploys: 1, wantFollows: 1, wantOutput: []string{"revision 2"},
		},
		{
			name: "apply deploy_in_progress fails after saving without retry", live: true, apply: true, deployConflict: "deploy_in_progress",
			wantErr: "deploy_in_progress", wantPuts: 1, wantVersions: 1, wantDeploys: 1, wantOutput: []string{"revision 2"},
		},
		{
			name: "apply generic conflict fails after saving without retry", live: true, apply: true, deployConflict: "conflict",
			wantErr: "conflict", wantPuts: 1, wantVersions: 1, wantDeploys: 1, wantOutput: []string{"revision 2"},
		},
		{
			name: "apply without a live version errors after saving", apply: true,
			wantErr: "no live version", wantPuts: 1, wantVersions: 1, wantOutput: []string{"revision 2"},
		},
		{
			name: "apply preview does not store or deploy", live: true, apply: true, preview: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := spacePath("space") + "/apps/app"
			puts, versions, deploys, follows := 0, 0, 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == base+"/workloads":
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"content": []any{map[string]any{"id": "workload"}}})
				case r.Method == http.MethodGet && r.URL.Path == base+"/workloads/workload/config/production":
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{
						"env": "production", "revision": 1, "appConfigs": map[string]any{}, "runtimeConfigs": map[string]any{}, "runtimeSecrets": map[string]any{},
					})
				case r.Method == http.MethodPut && r.URL.Path == base+"/workloads/workload/config/production":
					puts++
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"env": "production", "revision": 2})
				case r.Method == http.MethodGet && r.URL.Path == base+"/versions":
					versions++
					content := []any{map[string]any{"id": "newest-not-live", "live": false}}
					if test.live {
						content = append(content, map[string]any{"id": "live-version", "live": true})
					}
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"content": content})
				case r.Method == http.MethodPost && r.URL.Path == base+"/deployments":
					deploys++
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["workloadVersionId"] != "live-version" {
						t.Errorf("deployment body=%v err=%v", body, err)
					}
					if test.deployConflict != "" {
						writeDeployTestError(t, w, http.StatusConflict, test.deployConflict, "request rejected")
						return
					}
					writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "new-deployment"})
				case r.Method == http.MethodGet && r.URL.Path == base+"/deployments/new-deployment/status":
					follows++
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"status": "SUCCESS", "productionUrl": "https://app.example.invalid"})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					writeDeployTestError(t, w, http.StatusNotFound, "not_found", "unexpected")
				}
			}))
			t.Cleanup(server.Close)
			ctx := deployTestContext(server.URL)
			ctx.Id = "app"
			ctx.FlagValues["env"] = "production"
			ctx.FlagValues["env-var"] = []string{"A=b"}
			ctx.FlagValues["apply"] = test.apply
			ctx.FlagValues["no-follow"] = false
			ctx.FlagValues["wait"] = false
			var out bytes.Buffer
			if test.preview {
				ctx.RequestPreview = &bytes.Buffer{}
			}
			err := updateVibeappConfig(ctx, &out)
			if test.preview {
				if !errors.Is(err, client.ErrRequestPreviewed) {
					t.Fatalf("preview error = %v", err)
				}
			} else {
				if test.wantErr == "" && err != nil {
					t.Fatalf("update: %v", err)
				}
				if test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
					t.Fatalf("error = %v, want %q", err, test.wantErr)
				}
			}
			if puts != test.wantPuts || versions != test.wantVersions || deploys != test.wantDeploys || follows != test.wantFollows {
				t.Fatalf("PUT=%d versions=%d deploys=%d follows=%d; want %d, %d, %d, %d", puts, versions, deploys, follows, test.wantPuts, test.wantVersions, test.wantDeploys, test.wantFollows)
			}
			for _, want := range test.wantOutput {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output = %q, want %q", out.String(), want)
				}
			}
		})
	}
}

func TestUpdateVibeappConfigJSON(t *testing.T) {
	tests := []struct {
		name       string
		live       bool
		apply      bool
		noFollow   bool
		wait       bool
		preview    bool
		status     string
		wantErr    string
		wantPuts   int
		wantDeploy int
		wantFollow int
	}{
		{name: "saved live config", live: true, wantPuts: 1},
		{name: "saved config without live version", wantPuts: 1},
		{name: "apply no follow", live: true, apply: true, noFollow: true, wantPuts: 1, wantDeploy: 1},
		{name: "apply success", live: true, apply: true, wait: true, status: "SUCCESS", wantPuts: 1, wantDeploy: 1, wantFollow: 1},
		{name: "apply failure", live: true, apply: true, status: "FAILED", wantErr: "deployment new-deployment failed", wantPuts: 1, wantDeploy: 1, wantFollow: 1},
		{name: "apply without live version", apply: true, wantErr: "no live version", wantPuts: 1},
		{name: "apply preview", live: true, apply: true, preview: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			base := spacePath("space") + "/apps/app"
			puts, versions, deploys, follows := 0, 0, 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == base+"/workloads":
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"content": []any{map[string]any{"id": "workload"}}})
				case r.Method == http.MethodGet && r.URL.Path == base+"/workloads/workload/config/production":
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{
						"env": "production", "revision": 1, "appConfigs": map[string]any{"hpa": map[string]any{"enabled": true}},
						"runtimeConfigs": map[string]any{"KEEP": "stored"}, "runtimeSecrets": map[string]any{"TOKEN": "project_secret"},
					})
				case r.Method == http.MethodPut && r.URL.Path == base+"/workloads/workload/config/production":
					puts++
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{
						"env": "production", "revision": 2, "appConfigs": map[string]any{"replicas": 2},
						"runtimeConfigs": map[string]any{"A": "b", "KEEP": "stored"}, "runtimeSecrets": map[string]any{"TOKEN": "project_secret"},
						"secretValue": "must-not-be-printed",
					})
				case r.Method == http.MethodGet && r.URL.Path == base+"/versions":
					versions++
					content := []any{}
					if test.live {
						content = append(content, map[string]any{"id": "live-version", "live": true})
					}
					writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"content": content})
				case r.Method == http.MethodPost && r.URL.Path == base+"/deployments":
					deploys++
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["workloadVersionId"] != "live-version" {
						t.Errorf("deployment body=%v err=%v", body, err)
					}
					writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "new-deployment"})
				case r.Method == http.MethodGet && r.URL.Path == base+"/deployments/new-deployment/status":
					follows++
					response := map[string]any{"status": test.status, "stages": []any{map[string]any{"key": "PUBLISH", "status": test.status}}}
					switch test.status {
					case "SUCCESS":
						response["productionUrl"] = "https://app.example.invalid"
					case "FAILED":
						response["failure"] = map[string]any{"shortSummary": "publish failed"}
					}
					writeDeployTestJSON(t, w, http.StatusOK, response)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					writeDeployTestError(t, w, http.StatusNotFound, "not_found", "unexpected")
				}
			}))
			t.Cleanup(server.Close)
			ctx := deployTestContext(server.URL)
			ctx.Id = "app"
			ctx.FlagValues["env"] = "production"
			ctx.FlagValues["env-var"] = []string{"A=b"}
			ctx.FlagValues["apply"] = test.apply
			ctx.FlagValues["no-follow"] = test.noFollow
			ctx.FlagValues["wait"] = test.wait
			ctx.FormatFlags.Format = "json"
			var out bytes.Buffer
			if test.preview {
				ctx.RequestPreview = &bytes.Buffer{}
			}
			err := updateVibeappConfig(ctx, &out)
			if test.preview {
				if !errors.Is(err, client.ErrRequestPreviewed) || out.Len() != 0 {
					t.Fatalf("preview error=%v output=%q", err, out.String())
				}
			} else {
				if test.wantErr == "" && err != nil {
					t.Fatalf("update: %v; output=%s", err, out.String())
				}
				if test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
					t.Fatalf("error=%v, want %q", err, test.wantErr)
				}
				result := decodeDeployTestJSON(t, out.String())
				requireDeployTestJSONString(t, result, "appId", "app")
				requireDeployTestJSONString(t, result, "env", "production")
				if result["revision"] != float64(2) || result["applyRequested"] != test.apply {
					t.Errorf("revision=%#v applyRequested=%#v", result["revision"], result["applyRequested"])
				}
				appConfigs, ok := result["appConfigs"].(map[string]any)
				if !ok || appConfigs["replicas"] != float64(2) {
					t.Errorf("appConfigs=%#v", result["appConfigs"])
				}
				runtimeConfigs, ok := result["runtimeConfigs"].(map[string]any)
				if !ok || runtimeConfigs["A"] != "b" || runtimeConfigs["KEEP"] != "stored" {
					t.Errorf("runtimeConfigs=%#v", result["runtimeConfigs"])
				}
				runtimeSecrets, ok := result["runtimeSecrets"].(map[string]any)
				if !ok || runtimeSecrets["TOKEN"] != "project_secret" || strings.Contains(out.String(), "must-not-be-printed") || strings.Contains(out.String(), "secretValue") {
					t.Errorf("runtimeSecrets=%#v output=%s", result["runtimeSecrets"], out.String())
				}
				wantApplyCommand := "harness execute vibeapp:deploy app"
				if test.live {
					wantApplyCommand = "harness execute vibeapp_version:deploy app/live-version"
					requireDeployTestJSONString(t, result, "liveVersionId", "live-version")
				}
				requireDeployTestJSONString(t, result, "applyCommand", wantApplyCommand)
				message, _ := result["message"].(string)
				if test.apply && test.live {
					if !strings.Contains(message, "applying saved config") {
						t.Errorf("message=%q", message)
					}
				} else if !strings.Contains(message, "not applied yet") {
					t.Errorf("message=%q", message)
				}
				deployment, hasDeployment := result["deployment"].(map[string]any)
				if test.apply && test.live {
					if !hasDeployment {
						t.Fatalf("deployment missing: %s", out.String())
					}
					for key, want := range map[string]string{"owner": "deployment", "appId": "app", "runId": "new-deployment"} {
						requireDeployTestJSONString(t, deployment, key, want)
					}
					if deployment["started"] != true || deployment["existingRun"] != false {
						t.Errorf("deployment start markers=%#v", deployment)
					}
					if test.noFollow {
						requireDeployTestJSONString(t, deployment, "followCommand", "harness get vibeapp_deployment:log app/new-deployment --follow")
						requireDeployTestJSONString(t, deployment, "status", "")
					} else {
						requireDeployTestJSONString(t, deployment, "status", test.status)
						if stages, ok := deployment["stages"].([]any); !ok || len(stages) != 1 {
							t.Errorf("deployment stages=%#v", deployment["stages"])
						}
					}
					if test.status == "SUCCESS" {
						requireDeployTestJSONString(t, deployment, "productionUrl", "https://app.example.invalid")
					}
					if test.status == "FAILED" {
						failure, ok := deployment["failure"].(map[string]any)
						if !ok || failure["shortSummary"] != "publish failed" {
							t.Errorf("deployment failure=%#v", deployment["failure"])
						}
					}
				} else if hasDeployment {
					t.Errorf("unexpected deployment=%#v", deployment)
				}
			}
			wantVersions := 1
			if test.preview {
				wantVersions = 0
			}
			if puts != test.wantPuts || versions != wantVersions || deploys != test.wantDeploy || follows != test.wantFollow {
				t.Fatalf("PUT=%d versions=%d deploys=%d follows=%d", puts, versions, deploys, follows)
			}
		})
	}
}

func TestParseVibeSecretFlag(t *testing.T) {
	for _, reference := range []string{"project_secret", "org.shared_secret", "account.shared_secret", "_private1"} {
		key, got, err := parseVibeSecretFlag("API_KEY=" + reference)
		if err != nil || key != "API_KEY" || got != reference {
			t.Errorf("reference %q: key = %q, got = %q, err = %v", reference, key, got, err)
		}
	}
	for _, reference := range []string{"has space", strings.Repeat("x", 129), "value=with-equals", "org..bad", "hyphen-not-allowed", "1starts_with_number"} {
		t.Run(reference, func(t *testing.T) {
			_, _, err := parseVibeSecretFlag("API_KEY=" + reference)
			if err == nil {
				t.Fatal("expected invalid secret reference")
			}
			if strings.Contains(err.Error(), reference) {
				t.Fatalf("error exposes the provided value: %v", err)
			}
		})
	}
}

func TestParseVibeRuntimeConfigFlag(t *testing.T) {
	for _, test := range []struct {
		raw, key, value string
	}{
		{raw: "LOG_LEVEL=info", key: "LOG_LEVEL", value: "info"},
		{raw: "EMPTY=", key: "EMPTY", value: ""},
		{raw: "EQUALS=left=middle=right", key: "EQUALS", value: "left=middle=right"},
	} {
		key, value, err := parseVibeRuntimeConfigFlag(test.raw)
		if err != nil || key != test.key || value != test.value {
			t.Errorf("%q: key = %q, value = %q, err = %v", test.raw, key, value, err)
		}
	}
	for _, raw := range []string{"MISSING_EQUALS", "=value"} {
		if _, _, err := parseVibeRuntimeConfigFlag(raw); err == nil {
			t.Errorf("%q was accepted", raw)
		}
	}
}

func TestReadVibeConfigFile(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "config.yaml")
	yamlConfig := "default:\n  runtimeConfigs:\n    FORMAT: yaml\npreview:\n  appConfigs:\n    replicas: 2\n    hpa:\n      large: 9007199254740993\n      negative: -9007199254740995\n"
	if err := os.WriteFile(yamlPath, []byte(yamlConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	configs, err := readVibeConfigFile(yamlPath)
	if err != nil || configs["default"].RuntimeConfigs["FORMAT"] != "yaml" || configs["preview"].AppConfigs["replicas"] != json.Number("2") {
		t.Fatalf("YAML configs = %+v, err = %v", configs, err)
	}
	hpa := configs["preview"].AppConfigs["hpa"].(map[string]any)
	if hpa["large"] != json.Number("9007199254740993") || hpa["negative"] != json.Number("-9007199254740995") {
		t.Fatalf("YAML integers were not preserved: %#v", hpa)
	}

	jsonPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(jsonPath, []byte(`{"production":{"runtimeSecrets":{"TOKEN":"org.shared"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	configs, err = readVibeConfigFile(jsonPath)
	if err != nil || configs["production"].RuntimeSecrets["TOKEN"] != "org.shared" {
		t.Fatalf("JSON configs = %+v, err = %v", configs, err)
	}

	unknownPath := filepath.Join(dir, "unknown.yaml")
	if err := os.WriteFile(unknownPath, []byte("staging:\n  runtimeConfigs: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readVibeConfigFile(unknownPath); err == nil || !strings.Contains(err.Error(), "unknown environment") {
		t.Fatalf("unknown environment error = %v", err)
	}
	ctx := deployTestContext("http://unused.invalid")
	ctx.FlagValues["config-file"] = yamlPath
	ctx.FlagValues["env"] = "production"
	if _, err := readVibeUpdateChanges(ctx); err == nil || !strings.Contains(err.Error(), `no "production" block`) {
		t.Fatalf("missing selected block error = %v", err)
	}
}

func TestReadVibeConfigFileRejectsUnknownBlockKeys(t *testing.T) {
	dir := t.TempDir()
	for _, test := range []struct {
		name    string
		file    string
		content string
		want    string
	}{
		{name: "default YAML", file: "default.yaml", content: "default:\n  swaroop: true\n", want: "default.swaroop"},
		{name: "preview YAML", file: "preview.yaml", content: "preview:\n  swaroop: true\n", want: "preview.swaroop"},
		{name: "production YAML", file: "production.yaml", content: "production:\n  swaroop: true\n", want: "production.swaroop"},
		{name: "default JSON", file: "default.json", content: `{"default":{"swaroop":true}}`, want: "default.swaroop"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(dir, test.file)
			if err := os.WriteFile(path, []byte(test.content), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := readVibeConfigFile(path)
			if err == nil || !strings.Contains(err.Error(), test.want+" is unknown") || !strings.Contains(err.Error(), "appConfigs, runtimeConfigs, or runtimeSecrets") {
				t.Fatalf("error = %v, want unknown %s", err, test.want)
			}
		})
	}
}

func TestUpdateVibeappConfigRejectsUnknownBlockKeysBeforeRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("default:\n  swaroop: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	}))
	t.Cleanup(server.Close)
	ctx := deployTestContext(server.URL)
	ctx.Id = "app"
	ctx.FlagValues["env"] = "default"
	ctx.FlagValues["config-file"] = path
	ctx.FlagValues["apply"] = true
	err := updateVibeappConfig(ctx, &bytes.Buffer{})
	if requests != 0 || err == nil || !strings.Contains(err.Error(), "default.swaroop is unknown") {
		t.Fatalf("requests=%d err=%v", requests, err)
	}
}

func TestReadVibeConfigFileKeepsNumberLiterals(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"yaml": "default:\n  appConfigs:\n    hpa:\n      fraction: 0.30000000000000004441\n      huge: 18446744073709551617\n      negative: -12.5e3\n      quoted: \"0012\"\n    replicas: 3\n",
		"json": `{"default":{"appConfigs":{"hpa":{"fraction":0.30000000000000004441,"huge":18446744073709551617,"negative":-12.5e3,"quoted":"0012"},"replicas":3}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, "config."+name)
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			configs, err := readVibeConfigFile(path)
			if err != nil {
				t.Fatalf("readVibeConfigFile: %v", err)
			}
			body, err := json.Marshal(configs["default"].AppConfigs)
			if err != nil {
				t.Fatal(err)
			}
			for _, literal := range []string{`"fraction":0.30000000000000004441`, `"huge":18446744073709551617`, `"negative":-12.5e3`, `"quoted":"0012"`, `"replicas":3`} {
				if !strings.Contains(string(body), literal) {
					t.Errorf("serialized appConfigs %s missing %s", body, literal)
				}
			}
		})
	}
	for _, bad := range []string{"0x1F", "1_000", ".inf", "+5"} {
		path := filepath.Join(dir, "bad.yaml")
		if err := os.WriteFile(path, []byte("default:\n  appConfigs:\n    replicas: "+bad+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readVibeConfigFile(path); err == nil || !strings.Contains(err.Error(), "plain decimal") {
			t.Errorf("number %s: err = %v, want plain-decimal error", bad, err)
		}
	}
}

func TestPrimaryVibeWorkload(t *testing.T) {
	for _, test := range []struct {
		name    string
		content []any
		wantID  string
		wantErr string
	}{
		{name: "one workload", content: []any{map[string]any{"id": "workload"}}, wantID: "workload"},
		{name: "not onboarded", wantErr: "no primary workload"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != spacePath("space")+"/apps/app/workloads" {
					t.Errorf("path = %s", r.URL.Path)
				}
				writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"content": test.content})
			}))
			t.Cleanup(server.Close)
			id, err := primaryVibeWorkload(deployTestContext(server.URL), "space", "app")
			if id != test.wantID {
				t.Fatalf("id = %q, want %q", id, test.wantID)
			}
			if test.wantErr == "" && err != nil {
				t.Fatalf("err = %v", err)
			}
			if test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("err = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func TestDeployConfigFlags(t *testing.T) {
	t.Run("first onboarding sends configs", func(t *testing.T) {
		deployTestRepo(t)
		uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
		t.Cleanup(uploadServer.Close)
		var onboardingBody map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case spacePath("space") + "/apps":
				app := deployTestApp("app", "source", "PENDING_ONBOARDING")
				app["source"] = map[string]any{"id": "source", "versions": []any{deployTestVersion("v1", vibeUpload{URL: uploadServer.URL})}}
				writeDeployTestJSON(t, w, http.StatusCreated, app)
			case spacePath("space") + "/apps/app/onboardings":
				if err := json.NewDecoder(r.Body).Decode(&onboardingBody); err != nil {
					t.Errorf("decode onboarding: %v", err)
				}
				writeDeployTestJSON(t, w, http.StatusAccepted, map[string]any{"id": "onboarding"})
			default:
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
		}))
		t.Cleanup(server.Close)
		ctx := deployTestContext(server.URL)
		ctx.FlagValues["env-var"] = []string{"LOG_LEVEL=info"}
		ctx.FlagValues["secret"] = []string{"DB_URL=project_secret"}
		if err := vibeappDeploy(ctx, vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}}); err != nil {
			t.Fatalf("deploy: %v", err)
		}
		configs := onboardingBody["configs"].(map[string]any)
		base := configs["default"].(map[string]any)
		runtime := base["runtimeConfigs"].(map[string]any)
		secrets := base["runtimeSecrets"].(map[string]any)
		if runtime["LOG_LEVEL"] != "info" || secrets["DB_URL"] != "project_secret" {
			t.Fatalf("onboarding configs = %#v", configs)
		}
	})

	t.Run("unknown config key rejects before upload", func(t *testing.T) {
		root := deployTestRepo(t)
		path := filepath.Join(root, "unknown.yaml")
		if err := os.WriteFile(path, []byte("default:\n  swaroop: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		uploadCalls, writeCalls := 0, 0
		uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			uploadCalls++
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(uploadServer.Close)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				writeCalls++
			}
			writeDeployTestJSON(t, w, http.StatusOK, map[string]any{})
		}))
		t.Cleanup(server.Close)
		ctx := deployTestContext(server.URL)
		ctx.FlagValues["config-file"] = path
		err := vibeappDeploy(ctx, vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}})
		if uploadCalls != 0 || writeCalls != 0 || err == nil || !strings.Contains(err.Error(), "default.swaroop is unknown") {
			t.Fatalf("uploads=%d writes=%d err=%v", uploadCalls, writeCalls, err)
		}
	})

	t.Run("existing app rejects before upload", func(t *testing.T) {
		root := deployTestRepo(t)
		existingDeployTestApp(t, root)
		uploadCalls, writeCalls := 0, 0
		uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			uploadCalls++
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(uploadServer.Close)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				writeCalls++
			}
			writeDeployTestJSON(t, w, http.StatusOK, deployTestApp("app", "source", "ACTIVE"))
		}))
		t.Cleanup(server.Close)
		ctx := deployTestContext(server.URL)
		ctx.FlagValues["env-var"] = []string{"LOG_LEVEL=info"}
		err := vibeappDeploy(ctx, vibeappDeployOptions{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}})
		if err == nil || !strings.Contains(err.Error(), "update vibeapp_config") {
			t.Fatalf("err = %v, want update command pointer", err)
		}
		if uploadCalls != 0 || writeCalls != 0 {
			t.Fatalf("upload calls = %d, API write calls = %d; want zero", uploadCalls, writeCalls)
		}
	})
}

func TestVibeConfigErrorHints(t *testing.T) {
	for _, code := range []string{"stale_version", "secret_not_found", "invalid_runtime_secret", "invalid_runtime_config", "invalid_app_config", "invalid_environment"} {
		t.Run(code, func(t *testing.T) {
			hint := apiErrorHints[code]
			if hint == "" {
				t.Fatal("missing hint")
			}
			body := `{"status":400,"code":` + strconv.Quote(code) + `,"message":"invalid","type":"ERROR"}`
			err := decodeVibeError(&client.APIError{Status: http.StatusBadRequest, Body: []byte(body)})
			if !strings.Contains(err.Error(), "hint: "+hint) {
				t.Fatalf("error = %v, want hint %q", err, hint)
			}
			if code == "invalid_app_config" && !strings.Contains(hint, "vibeapp:scale") {
				t.Fatalf("app config hint does not mention scale: %q", hint)
			}
		})
	}
}

func TestGetVibeappConfigAllEnvironments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := spacePath("space") + "/apps/app"
		if r.URL.Path == base+"/workloads" {
			writeDeployTestJSON(t, w, http.StatusOK, map[string]any{"content": []any{map[string]any{"id": "workload"}}})
			return
		}
		for revision, env := range vibeEnvironments {
			if r.URL.Path == base+"/workloads/workload/config/"+env {
				writeDeployTestJSON(t, w, http.StatusOK, map[string]any{
					"env": env, "revision": revision + 1, "updatedBy": "tester", "updatedAt": "2026-01-02T03:04:05Z",
					"appConfigs": map[string]any{}, "runtimeConfigs": map[string]any{"LOG_LEVEL": "info"},
					"runtimeSecrets": map[string]any{"API_KEY": "org.shared_secret"}, "secretValue": "must-not-be-printed",
				})
				return
			}
		}
		t.Errorf("unexpected path %s", r.URL.Path)
		writeDeployTestError(t, w, http.StatusNotFound, "not_found", "unexpected")
	}))
	t.Cleanup(server.Close)
	outputPath := filepath.Join(t.TempDir(), "config.json")
	ctx := deployTestContext(server.URL)
	ctx.Id = "app"
	ctx.FlagValues["env"] = ""
	ctx.FormatFlags = cmdctx.FormatFlags{Format: "json", OutFile: outputPath}
	if err := getVibeappConfigWorkflow(ctx); err != nil {
		t.Fatalf("get config: %v", err)
	}
	data, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	var configs []vibeWorkloadConfig
	if err := json.Unmarshal(data, &configs); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, data)
	}
	if len(configs) != 3 {
		t.Fatalf("environments = %d, want 3\n%s", len(configs), data)
	}
	for i, env := range vibeEnvironments {
		if configs[i].Env != env || configs[i].Revision != int64(i+1) || configs[i].UpdatedBy != "tester" || configs[i].UpdatedAt == "" {
			t.Errorf("config %d = %+v", i, configs[i])
		}
		if configs[i].RuntimeSecrets["API_KEY"] != "org.shared_secret" {
			t.Errorf("secret reference = %#v", configs[i].RuntimeSecrets)
		}
	}
	if strings.Contains(string(data), "secretValue") || strings.Contains(string(data), "must-not-be-printed") {
		t.Fatalf("output contains a secret value field:\n%s", data)
	}
}
