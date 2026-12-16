// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/config"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/registry"
)

const (
	fakePAT      = "pat.acct.tokenid.secret"
	fakeSSOToken = "e30.eyJleHAiOjQxMDI0NDQ4MDB9.sig"
	fakePkgHost  = "https://pkg.example.test"
)

// workflowCapture records the workflows a module registers; any other registrar call panics.
type workflowCapture struct {
	registry.ModuleRegistrar
	workflows map[string]registry.WorkflowFn
}

func (c *workflowCapture) RegisterWorkflow(id string, fn registry.WorkflowFn) {
	c.workflows[id] = fn
}

func registeredWorkflow(t *testing.T, id string) registry.WorkflowFn {
	t.Helper()
	c := &workflowCapture{workflows: map[string]registry.WorkflowFn{}}
	ModuleInit(c)
	fn, ok := c.workflows[id]
	if !ok {
		t.Fatalf("workflow %q is not registered", id)
	}
	return fn
}

// isolateAuthEnv points HOME and the CLI home at empty temp dirs and clears every
// auth env var, so auth.Load sees only what the test sets up. It returns HOME.
func isolateAuthEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(hbase.EnvCLIHome, t.TempDir())
	for _, key := range []string{
		hbase.EnvAPIKey, hbase.EnvProfile, hbase.EnvAPIURL, hbase.EnvRegistryURL,
		hbase.EnvAccount, hbase.EnvOrg, hbase.EnvProject,
	} {
		t.Setenv(key, "")
	}
	return home
}

func saveDefaultProfile(t *testing.T, p *config.Profile) {
	t.Helper()
	if p.APIUrl == "" {
		p.APIUrl = hbase.DefaultAPIURL
	}
	p.AccountID, p.OrgID, p.ProjectID = "acct", "org", "proj"
	if err := config.SaveConfig(&config.Config{Profiles: map[string]*config.Profile{"default": p}}); err != nil {
		t.Fatal(err)
	}
}

func loadAuth(t *testing.T) *auth.ResolvedAuth {
	t.Helper()
	a, err := auth.Load("")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestConfigureRegistryCredentials(t *testing.T) {
	tools := []struct {
		name      string
		handlerID string
		tool      string
		confPath  string
		wantConf  string
	}{
		{"npm", configureRegistryNpmHandlerID, "npm", ".npmrc", ":_authToken=%s\n"},
		{"pip", configureRegistryPipHandlerID, "pip", filepath.Join(".config", "pip", "pip.conf"), "harness:%s@"},
		{"maven", configureRegistryMavenHandlerID, "Maven", filepath.Join(".m2", "settings.xml"), "<password>%s</password>"},
		{"nuget", configureRegistryNugetHandlerID, "NuGet",
			filepath.Join(".nuget", "NuGet", "NuGet.Config"), `key="ClearTextPassword" value="%s"`},
	}
	scenarios := []struct {
		name    string
		resolve func(t *testing.T) *auth.ResolvedAuth
		// wantErr is a format taking the tool name; empty means the command must succeed.
		wantErr   string
		wantToken string
	}{
		{
			name: "SSO profile is rejected",
			resolve: func(t *testing.T) *auth.ResolvedAuth {
				saveDefaultProfile(t, &config.Profile{AuthType: config.AuthTypeSSO, RegistryURL: fakePkgHost})
				if err := auth.SetSSOCredentials("default", fakeSSOToken, "fake-refresh-token"); err != nil {
					t.Fatal(err)
				}
				a := loadAuth(t)
				if a.AuthType != auth.AuthTypeSSO || a.PATToken != "" || a.SSOToken != fakeSSOToken {
					t.Fatalf("SSO profile resolved to AuthType=%q with PATToken set=%v", a.AuthType, a.PATToken != "")
				}
				return a
			},
			wantErr: "SSO profiles cannot be used to configure %s: the credential is written to a config file " +
				"and SSO tokens are short-lived; use a PAT or SAT profile (--profile <name>) or set HARNESS_API_KEY",
		},
		{
			name: "PAT profile writes its token",
			resolve: func(t *testing.T) *auth.ResolvedAuth {
				saveDefaultProfile(t, &config.Profile{RegistryURL: fakePkgHost})
				if err := auth.SetCredential("default", fakePAT); err != nil {
					t.Fatal(err)
				}
				return loadAuth(t)
			},
			wantToken: fakePAT,
		},
		{
			name: "HARNESS_API_KEY env var writes its token",
			resolve: func(t *testing.T) *auth.ResolvedAuth {
				t.Setenv(hbase.EnvAPIKey, "pat.acct.envtokenid.envsecret")
				a := loadAuth(t)
				if a.Source != auth.SourceEnv {
					t.Fatalf("Source = %q, want %q", a.Source, auth.SourceEnv)
				}
				return a
			},
			wantToken: "pat.acct.envtokenid.envsecret",
		},
		{
			name: "empty API token is rejected",
			resolve: func(t *testing.T) *auth.ResolvedAuth {
				return &auth.ResolvedAuth{
					AuthType: auth.AuthTypePAT, APIUrl: hbase.DefaultAPIURL, AccountID: "acct",
					RegistryURL: fakePkgHost,
				}
			},
			wantErr: "no API token to write into the %s config: run 'harness auth login' or set HARNESS_API_KEY",
		},
	}

	for _, tl := range tools {
		for _, sc := range scenarios {
			t.Run(tl.name+"/"+sc.name, func(t *testing.T) {
				home := isolateAuthEnv(t)
				ctx := &cmdctx.Ctx{
					Context:       context.Background(),
					Auth:          sc.resolve(t),
					Id:            "reg1",
					FlagValues:    map[string]any{"global": true},
					ProvidedFlags: map[string]bool{"global": true},
				}

				err := registeredWorkflow(t, tl.handlerID)(ctx)

				if sc.wantErr != "" {
					if want := fmt.Sprintf(sc.wantErr, tl.tool); err == nil || err.Error() != want {
						t.Fatalf("error = %v, want %q", err, want)
					}
					entries, readErr := os.ReadDir(home)
					if readErr != nil {
						t.Fatal(readErr)
					}
					if len(entries) != 0 {
						t.Fatalf("a rejected command wrote %d entries under HOME, want none", len(entries))
					}
					return
				}
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				data, readErr := os.ReadFile(filepath.Join(home, tl.confPath))
				if readErr != nil {
					t.Fatal(readErr)
				}
				if want := fmt.Sprintf(tl.wantConf, sc.wantToken); !strings.Contains(string(data), want) {
					t.Errorf("%s does not contain %q", tl.confPath, want)
				}
			})
		}
	}
}

func TestConfigureSSORejectedBeforePackageHostLookup(t *testing.T) {
	cases := []struct {
		name        string
		profile     config.Profile
		wantLookups int
		wantErr     bool
	}{
		{"SSO profile fails without a lookup", config.Profile{AuthType: config.AuthTypeSSO}, 0, true},
		{"PAT profile still resolves the host", config.Profile{}, 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateAuthEnv(t)
			lookups := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				lookups++
				_, _ = w.Write([]byte(`{"data":{"registryUrl":"` + fakePkgHost + `"}}`))
			}))
			t.Cleanup(srv.Close)

			p := tc.profile
			p.APIUrl = srv.URL
			saveDefaultProfile(t, &p)
			var err error
			if p.AuthType == config.AuthTypeSSO {
				err = auth.SetSSOCredentials("default", fakeSSOToken, "fake-refresh-token")
			} else {
				err = auth.SetCredential("default", fakePAT)
			}
			if err != nil {
				t.Fatal(err)
			}
			ctx := &cmdctx.Ctx{
				Context:       context.Background(),
				Auth:          loadAuth(t),
				Id:            "reg1",
				FlagValues:    map[string]any{"global": true},
				ProvidedFlags: map[string]bool{"global": true},
			}

			err = registeredWorkflow(t, configureRegistryNpmHandlerID)(ctx)

			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want error %v", err, tc.wantErr)
			}
			if lookups != tc.wantLookups {
				t.Errorf("package host lookups = %d, want %d", lookups, tc.wantLookups)
			}
		})
	}
}
