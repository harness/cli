package har

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harness/cli/modules/har/pkg/har/genapi/ar_v3"
	"github.com/harness/cli/modules/har/pkg/har/migrate/types"
)

const mavenRegistriesJSON = `{"items":[{"id":"11111111-1111-1111-1111-111111111111","name":"mvn","packageType":"MAVEN"}],"hasMore":false}`

func fastV3PageBackoff(t *testing.T) {
	t.Helper()
	old := v3PageBackoff
	v3PageBackoff = []time.Duration{0, 0}
	t.Cleanup(func() { v3PageBackoff = old })
}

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

	idx, ok, err := c.buildMavenIndexV3(context.Background(), "acc/org/proj/mvn")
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
	if _, ok, err := c.buildMavenIndexV3(context.Background(), "acc/mvn"); ok || err != nil {
		t.Fatalf("ok=%v err=%v, want the caller to index it", ok, err)
	}
}

func TestBuildMavenIndexV3FailsWhenAPageKeepsFailing(t *testing.T) {
	fastV3PageBackoff(t)
	var pageRequests atomic.Int32
	c := v3TestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/registries" {
			fmt.Fprint(w, mavenRegistriesJSON)
			return
		}
		pageRequests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{}`)
	})
	_, _, err := c.buildMavenIndexV3(context.Background(), "acc/mvn")
	if !errors.Is(err, types.ErrRetriesExhausted) {
		t.Fatalf("err = %v, want a failed page to fail the index, marked as already retried", err)
	}
	if got, want := pageRequests.Load(), int32(1+len(v3PageBackoff)); got != want {
		t.Errorf("page requests = %d, want %d", got, want)
	}
}

func TestBuildMavenIndexV3RetriesOnlyTheFailedPage(t *testing.T) {
	fastV3PageBackoff(t)
	var mu sync.Mutex
	requests := map[string]int{}
	c := v3TestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/registries" {
			fmt.Fprint(w, mavenRegistriesJSON)
			return
		}
		page := r.URL.Query().Get("page")
		mu.Lock()
		requests[page]++
		n := requests[page]
		mu.Unlock()
		if page == "1" && n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{}`)
			return
		}
		var p int
		fmt.Sscan(page, &p)
		json.NewEncoder(w).Encode(map[string]any{
			"items":   []map[string]string{{"path": fmt.Sprintf("/org/a/1.0/a-%d.jar", p)}},
			"hasMore": p < 2,
		})
	})

	idx, ok, err := c.buildMavenIndexV3(context.Background(), "acc/mvn")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if _, _, files := idx.Stats(); files != 3 {
		t.Errorf("indexed %d files, want 3", files)
	}
	for page, want := range map[string]int{"0": 1, "1": 2, "2": 1} {
		if requests[page] != want {
			t.Errorf("page %s requested %d times, want %d", page, requests[page], want)
		}
	}
}

func TestBuildMavenIndexV3DoesNotRetryPermanentStatus(t *testing.T) {
	fastV3PageBackoff(t)
	var pageRequests atomic.Int32
	c := v3TestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/registries" {
			fmt.Fprint(w, mavenRegistriesJSON)
			return
		}
		pageRequests.Add(1)
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{}`)
	})
	_, _, err := c.buildMavenIndexV3(context.Background(), "acc/mvn")
	var statusErr *types.StatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusForbidden {
		t.Fatalf("err = %v, want the 403 status error", err)
	}
	if errors.Is(err, types.ErrRetriesExhausted) {
		t.Error("a 403 was never retried, so it must not be marked as exhausted")
	}
	if got := pageRequests.Load(); got != 1 {
		t.Errorf("page requests = %d, want 1", got)
	}
}

func TestBuildMavenIndexV3FollowsCursorsWithoutPage(t *testing.T) {
	const total, pageSize = 250, 100
	var mu sync.Mutex
	var seenPageWithCursor bool
	var firstHadPage bool
	n := 0
	c := v3TestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/registries" {
			fmt.Fprint(w, mavenRegistriesJSON)
			return
		}
		q := r.URL.Query()
		var start int
		fmt.Sscan(strings.TrimPrefix(q.Get("cursor"), "c"), &start)
		mu.Lock()
		if n == 0 {
			firstHadPage = q.Get("page") == "0"
		}
		if q.Get("cursor") != "" && q.Has("page") {
			seenPageWithCursor = true
		}
		n++
		mu.Unlock()
		var items []map[string]string
		for i := start; i < min(total, start+pageSize); i++ {
			items = append(items, map[string]string{"path": fmt.Sprintf("/org/a/1.0/a-%d.jar", i)})
		}
		resp := map[string]any{"items": items, "hasMore": start+pageSize < total}
		if start+pageSize < total {
			resp["nextCursor"] = fmt.Sprintf("c%d", start+pageSize)
		}
		json.NewEncoder(w).Encode(resp)
	})

	idx, ok, err := c.buildMavenIndexV3(context.Background(), "acc/mvn")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if _, _, files := idx.Stats(); files != total {
		t.Errorf("indexed %d files, want %d", files, total)
	}
	if n != 3 {
		t.Errorf("file requests = %d, want 3", n)
	}
	if !firstHadPage {
		t.Error("first request should send page=0")
	}
	if seenPageWithCursor {
		t.Error("a cursor request must not also send page")
	}
}

func TestBuildMavenIndexV3FailsWhenCursorWalkLosesTheCursor(t *testing.T) {
	c := v3TestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/registries" {
			fmt.Fprint(w, mavenRegistriesJSON)
			return
		}
		if r.URL.Query().Get("cursor") == "" {
			json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]string{{"path": "/org/a/1.0/a-0.jar"}}, "hasMore": true, "nextCursor": "c1",
			})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"items": []map[string]string{}, "hasMore": true})
	})
	if _, _, err := c.buildMavenIndexV3(context.Background(), "acc/mvn"); err == nil {
		t.Fatal("expected an error: hasMore after a cursor page without nextCursor must not loop or fall back")
	}
}

// stalledWalk serves /files through page and counts the file requests, so a test can assert the walk
// stopped at the first response that proves it is not advancing, not a few requests later.
func stalledWalk(t *testing.T, page func(n int, r *http.Request) map[string]any) (calls int, err error) {
	t.Helper()
	var files atomic.Int32
	c := v3TestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/registries" {
			fmt.Fprint(w, mavenRegistriesJSON)
			return
		}
		n := int(files.Add(1)) - 1
		if n > 100 {
			t.Fatalf("file request %d: the walk never stopped", n)
		}
		json.NewEncoder(w).Encode(page(n, r))
	})
	_, _, err = c.buildMavenIndexV3(context.Background(), "acc/mvn")
	return int(files.Load()), err
}

func TestBuildMavenIndexV3FailsWhenCursorRepeats(t *testing.T) {
	for name, tc := range map[string]struct {
		cursors []string
		calls   int
	}{
		// The repeat is detected on the response that carries it, so requests == len(cursors).
		"same cursor again": {[]string{"c1", "c1"}, 2},
		"cycle":             {[]string{"c1", "c2", "c1"}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			calls, err := stalledWalk(t, func(n int, _ *http.Request) map[string]any {
				return map[string]any{
					"items":      []map[string]string{{"path": fmt.Sprintf("/org/a/1.0/a-%d.jar", n)}},
					"hasMore":    true,
					"nextCursor": tc.cursors[min(n, len(tc.cursors)-1)],
				}
			})
			if !errors.Is(err, errListingStalled) {
				t.Fatalf("err = %v, want errListingStalled", err)
			}
			if calls != tc.calls {
				t.Errorf("file requests = %d, want %d", calls, tc.calls)
			}
		})
	}
}

func TestBuildMavenIndexV3FailsWhenServerIgnoresPageNumber(t *testing.T) {
	// No cursors and every page identical: an older server that ignores `page`.
	calls, err := stalledWalk(t, func(int, *http.Request) map[string]any {
		return map[string]any{"items": []map[string]string{{"path": "/org/a/1.0/a.jar"}}, "hasMore": true}
	})
	if !errors.Is(err, errListingStalled) {
		t.Fatalf("err = %v, want errListingStalled", err)
	}
	if calls != 2 {
		t.Errorf("file requests = %d, want 2: the second identical page proves it", calls)
	}
}

func TestBuildMavenIndexV3FailsOnEndlessEmptyPages(t *testing.T) {
	calls, err := stalledWalk(t, func(n int, _ *http.Request) map[string]any {
		return map[string]any{"items": []map[string]string{}, "hasMore": true, "nextCursor": fmt.Sprintf("c%d", n)}
	})
	if !errors.Is(err, errListingStalled) {
		t.Fatalf("err = %v, want errListingStalled", err)
	}
	if want := maxEmptyFilePages + 1; calls != want {
		t.Errorf("file requests = %d, want %d", calls, want)
	}
}
