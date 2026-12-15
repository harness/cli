// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func registryJSON(name string) string {
	return fmt.Sprintf(`{"id":"11111111-1111-1111-1111-111111111111","name":%q,"packageType":"MAVEN","type":"VIRTUAL",`+
		`"url":"https://pkg.example/acc/%s","path":"acc/org/proj/%s","isPublic":false,"deletedAt":null}`, name, name, name)
}

func TestGetRegistryUsesTheV3ListAndMatchesTheExactName(t *testing.T) {
	var query string
	c := v3TestClient(t, func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		// The search is a substring match: the registry we want comes after a longer name.
		fmt.Fprintf(w, `{"items":[%s,%s],"hasMore":false,"page":0,"size":100}`,
			registryJSON("maven-releases-old"), registryJSON("maven-releases"))
	})

	info, err := c.getRegistry(t.Context(), "maven-releases")
	if err != nil {
		t.Fatal(err)
	}
	if info.Type != "VIRTUAL" || info.URL != "https://pkg.example/acc/maven-releases" ||
		info.Path != "acc/org/proj/maven-releases" {
		t.Errorf("info = %+v", info)
	}
	for _, want := range []string{"account_identifier=acc", "scope=descendants", "search_term=maven-releases"} {
		if !strings.Contains(query, want) {
			t.Errorf("query %q lacks %q", query, want)
		}
	}
}

func TestGetRegistryWalksPages(t *testing.T) {
	var pages []string
	c := v3TestClient(t, func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		pages = append(pages, page)
		if page == "0" {
			fmt.Fprintf(w, `{"items":[%s],"hasMore":true,"page":0,"size":100}`, registryJSON("other"))
			return
		}
		fmt.Fprintf(w, `{"items":[%s],"hasMore":false,"page":1,"size":100}`, registryJSON("maven-releases"))
	})
	if _, err := c.getRegistry(t.Context(), "maven-releases"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(pages, ",") != "0,1" {
		t.Errorf("pages = %v, want 0 then 1", pages)
	}
}

func TestGetRegistryNotFoundAndStatus(t *testing.T) {
	notFound := v3TestClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"items":[],"hasMore":false,"page":0,"size":100}`)
	})
	if _, err := notFound.getRegistry(t.Context(), "nope"); err == nil || !strings.Contains(err.Error(), "failed to find registry") {
		t.Errorf("err = %v, want a not-found error", err)
	}

	forbidden := v3TestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"code":"403","message":"forbidden"}`)
	})
	if _, err := forbidden.getRegistry(t.Context(), "maven-releases"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("err = %v, want one naming the 403 status", err)
	}
}
