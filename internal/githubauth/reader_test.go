package githubauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestReaderCount(t *testing.T) {
	a := testApp(t)
	tokens := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/orgs/wafflestudio/installation":
			fmt.Fprint(w, `{"id":42,"account":{"login":"wafflestudio"}}`)
		case "/app/installations/42/access_tokens":
			tokens++
			var body struct{ Permissions map[string]string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Permissions) != 3 {
				t.Errorf("permissions: %v %v", body, err)
			}
			for _, key := range []string{"contents", "metadata", "pull_requests"} {
				if body.Permissions[key] != "read" {
					t.Errorf("unexpected permissions: %v", body)
				}
			}
			fmt.Fprintf(w, `{"token":"reader","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "/repos/wafflestudio/dicoco/commits":
			q := r.URL.Query()
			if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer reader" || q.Get("per_page") != "1" || q.Get("author") != "someone" || q.Get("since") != "2026-01-04T15:00:00Z" {
				t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			}
			w.Header().Set("Link", `<https://api.github.com/repos/wafflestudio/dicoco/commits?page=2>; rel="next", <https://api.github.com/repos/wafflestudio/dicoco/commits?per_page=1&page=121>; rel="last"`)
			fmt.Fprint(w, "[{}]")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	a.baseURL = server.URL
	reader := a.Reader()
	for range 2 {
		got, err := reader.Read(context.Background(), Query{Repo: "dicoco", Resource: "commit_count", Author: "someone", Since: "2026-01-05T00:00:00+09:00"})
		if err != nil || got != "commit_count=121" {
			t.Fatalf("%q %v", got, err)
		}
	}
	if tokens != 1 {
		t.Errorf("issued %d tokens", tokens)
	}
}

func TestReaderScope(t *testing.T) {
	for _, repo := range []string{"", ".", "..", "a/b", "a?x=1", "%2f", "https://example.org"} {
		if _, err := (Query{Resource: "commits", Repo: repo}).endpoint(); err == nil {
			t.Errorf("accepted %q", repo)
		}
	}
	path, err := (Query{Resource: "pulls", Repo: "dicoco", State: "closed"}).endpoint()
	if err != nil || !strings.Contains(path, "/repos/wafflestudio/dicoco/pulls?per_page=20&state=closed") {
		t.Errorf("%q %v", path, err)
	}
	for _, n := range []int{0, 1} {
		if got, err := count("", n); err != nil || got != n {
			t.Errorf("got %d %v", got, err)
		}
	}
	if _, err := count(`<https://api.github.com/?page=2>; rel="next"`, 1); err == nil {
		t.Error("reported partial count")
	}
}
