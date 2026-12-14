// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package httpclient

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/hlog"
)

func TestQuietProxyLogging(t *testing.T) {
	logPath := os.Getenv("SYNTHETIC_PROXY_LOG")
	if logPath == "" {
		logPath = filepath.Join(t.TempDir(), "proxy.log")
		cmd := exec.Command(os.Args[0], "-test.run=^TestQuietProxyLogging$")
		cmd.Env = append(os.Environ(), "SYNTHETIC_PROXY_LOG="+logPath)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("proxy logging subprocess failed: %v: %s", err, output)
		}
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "quiet-proxy.example") || !strings.Contains(string(data), "logged-proxy.example") {
			t.Fatalf("unexpected proxy log: %s", data)
		}
		return
	}
	hlog.SetDebugFile(logPath)
	u, _ := url.Parse("https://api.example")
	for _, tc := range []struct {
		host string
		log  bool
	}{{"quiet-proxy.example", false}, {"logged-proxy.example", true}} {
		t.Setenv("HTTPS_PROXY", "http://"+tc.host)
		if err := checkProxyEnvWithLogging(u, tc.log); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCheckProxyEnv(t *testing.T) {
	const secret = "p%LKsecret"
	tests := []struct {
		name    string
		env     map[string]string
		target  string
		wantErr string
	}{
		{"valid URL", map[string]string{"HTTPS_PROXY": "http://u:pw@proxy.example:8080"}, "https://api.example", ""},
		{"bare host:port", map[string]string{"HTTPS_PROXY": "proxy.example:8080"}, "https://api.example", ""},
		{"invalid escape", map[string]string{"HTTPS_PROXY": "http://u:" + secret + "@proxy.example:8080"}, "https://api.example", "HTTPS_PROXY"},
		{"bad port", map[string]string{"HTTPS_PROXY": "http://u:" + secret + "@proxy.example:port"}, "https://api.example", "HTTPS_PROXY"},
		{"unset", nil, "https://api.example", ""},
		{"lowercase fallback", map[string]string{"https_proxy": "http://u:" + secret + "@proxy.example:8080"}, "https://api.example", "https_proxy"},
		{"http ignores https var", map[string]string{"HTTPS_PROXY": "http://u:" + secret + "@proxy.example:8080"}, "http://api.example", ""},
		{"localhost exempt", map[string]string{"HTTPS_PROXY": "http://u:" + secret + "@proxy.example:8080"}, "https://localhost:8080", ""},
		{"loopback IP exempt", map[string]string{"HTTPS_PROXY": "http://u:" + secret + "@proxy.example:8080"}, "https://127.0.0.1", ""},
		{"http uses http var", map[string]string{"HTTP_PROXY": "http://u:" + secret + "@proxy.example:8080"}, "http://api.example", "HTTP_PROXY"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
				t.Setenv(k, "")
			}
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			u, _ := url.Parse(tt.target)
			err := checkProxyEnvWithLogging(u, true)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("got %v, want error containing %q", err, tt.wantErr)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaks password: %v", err)
			}
		})
	}
}
