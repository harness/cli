package har

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/harness/cli/modules/har/pkg/har/genapi/ar_v3"
	"github.com/harness/cli/modules/har/pkg/har/migrate/types"
)

func v3TestClient(t *testing.T, handler http.HandlerFunc) *client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	v3, err := ar_v3.NewClientWithResponses(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return &client{v3Client: v3, accountID: "acc"}
}

func TestBuildMavenIndexV3ReadsEveryPageAndMatchesPaths(t *testing.T) {
	const total, pageSize = 250, 100
	c := v3TestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/registries":
			fmt.Fprint(w, `{"items":[{"id":"11111111-1111-1111-1111-111111111111","name":"mvn","packageType":"MAVEN"}],"hasMore":false}`)
		case "/files":
			var page int
			fmt.Sscan(r.URL.Query().Get("page"), &page)
			var items []map[string]string
			for i := page * pageSize; i < min(total, (page+1)*pageSize); i++ {
				items = append(items, map[string]string{"path": fmt.Sprintf("/Org/Acme/a/1.0/a-%d.jar", i)})
			}
			json.NewEncoder(w).Encode(map[string]any{"items": items, "hasMore": (page+1)*pageSize < total, "page": page})
		}
	})

	idx, ok, err := c.buildMavenIndexV3(context.Background(), "acc/org/proj/mvn", 2)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if _, _, files := idx.Stats(); files != total {
		t.Fatalf("indexed %d files, want %d", files, total)
	}
	for _, uri := range []string{"org/acme/a/1.0/a-0.jar", "/org/acme/a/1.0/a-249.jar"} {
		if !idx.HasFile("", "", uri, types.MAVEN) {
			t.Errorf("%s not found", uri)
		}
	}
	if idx.HasFile("", "", "org/acme/a/1.0/a-250.jar", types.MAVEN) {
		t.Error("file that is not in the registry was found")
	}
}

func TestBuildMavenIndexV3LeavesOtherRegistriesToTheCaller(t *testing.T) {
	c := v3TestClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"items":[{"id":"11111111-1111-1111-1111-111111111111","name":"mvn","packageType":"DOCKER"}],"hasMore":false}`)
	})
	if _, ok, err := c.buildMavenIndexV3(context.Background(), "acc/mvn", 2); ok || err != nil {
		t.Fatalf("ok=%v err=%v, want the caller to index it", ok, err)
	}
}

func TestBuildMavenIndexV3FailsWhenAPageFails(t *testing.T) {
	c := v3TestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/registries" {
			fmt.Fprint(w, `{"items":[{"id":"11111111-1111-1111-1111-111111111111","name":"mvn","packageType":"MAVEN"}],"hasMore":false}`)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	})
	if _, _, err := c.buildMavenIndexV3(context.Background(), "acc/mvn", 2); err == nil {
		t.Fatal("a failed page must fail the index, not leave files out of it")
	}
}
