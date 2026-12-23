package cloudkv

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetAndPut(t *testing.T) {
	values := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Error("missing token")
		}
		if r.Method == http.MethodPut {
			body, _ := io.ReadAll(r.Body)
			values[r.URL.EscapedPath()] = string(body)
			return
		}
		value, ok := values[r.URL.EscapedPath()]
		switch {
		case r.URL.Path == "/broken":
			w.WriteHeader(500)
		case r.URL.Path == "/namespace":
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"errors":[{"code":10013,"message":"namespace not found"}]}`)
		case !ok:
			w.WriteHeader(404)
		default:
			_, _ = io.WriteString(w, value)
		}
	}))
	defer server.Close()
	c := New("account", "namespace", "token")
	c.base = server.URL + "/"
	ctx := context.Background()
	if got, err := c.Get(ctx, "ops/memory"); got != nil || err != nil {
		t.Fatalf("missing key: %q %v", got, err)
	}
	if err := c.Put(ctx, "ops/memory", []byte("[]")); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Get(ctx, "ops/memory"); string(got) != "[]" || err != nil {
		t.Fatalf("%q %v", got, err)
	}
	if values["/ops%2Fmemory"] != "[]" {
		t.Fatalf("key is not one path segment: %v", values)
	}
	// Neither failure may look like an empty store.
	for _, key := range []string{"broken", "namespace"} {
		if _, err := c.Get(ctx, key); err == nil {
			t.Fatalf("%s: want error", key)
		}
	}
}
