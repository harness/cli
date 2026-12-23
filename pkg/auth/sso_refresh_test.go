// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/config"
	"github.com/harness/cli/v3/pkg/hbase"
)

func TestCheckAndUpdateAccessTokenRefreshesOnceAcrossCallers(t *testing.T) {
	t.Setenv(hbase.EnvCLIHome, t.TempDir())
	jwt := func(ttl time.Duration) string {
		return "e30." + base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, time.Now().Add(ttl).Unix())) + ".sig"
	}
	type grant struct {
		Access  string `json:"access_token"`
		Renewal string `json:"refresh_token"`
	}
	stale, renewed := grant{jwt(-time.Minute), jwt(time.Hour)}, grant{jwt(2 * time.Hour), jwt(3 * time.Hour)}

	var refreshes atomic.Int32
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/exchange" {
			_ = json.NewEncoder(w).Encode(AuthServerMeta{AuthorizationEndpoint: server.URL, TokenEndpoint: server.URL + "/exchange"})
			return
		}
		// Refresh tokens are single-use, as with rotating identity providers.
		if refreshes.Add(1) > 1 {
			http.Error(w, "invalid_grant", http.StatusBadRequest)
			return
		}
		time.Sleep(50 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(renewed)
	}))
	defer server.Close()
	t.Setenv(hbase.EnvSSOAuthServerURL, server.URL)
	if err := config.SaveConfig(&config.Config{Profiles: map[string]*config.Profile{"work": {AuthType: AuthTypeSSO}}}); err != nil {
		t.Fatal(err)
	}
	if err := SetSSOCredentials("work", stale.Access, stale.Renewal); err != nil {
		t.Fatal(err)
	}

	// Every caller loads the expired credentials before any of them refreshes.
	callers := make([]*ResolvedAuth, 5)
	for i := range callers {
		r, err := Load("work")
		if err != nil {
			t.Fatal(err)
		}
		callers[i] = r
	}
	var wg sync.WaitGroup
	for _, r := range callers {
		wg.Go(func() {
			if err := CheckAndUpdateAccessToken(r, time.Now()); err != nil || r.SSOToken != renewed.Access {
				t.Errorf("error = %v, refreshed = %t", err, r.SSOToken == renewed.Access)
			}
		})
	}
	wg.Wait()
	if got := refreshes.Load(); got != 1 {
		t.Fatalf("token refreshes = %d, want 1", got)
	}
}
