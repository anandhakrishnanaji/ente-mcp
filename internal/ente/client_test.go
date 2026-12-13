package ente

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestContentLegacyFallbackRetryAndRedirect(t *testing.T) {
	var leaked atomic.Bool
	var flaky atomic.Int32
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Auth-Token") != "" {
			leaked.Store(true)
		}
		w.Write([]byte("STORE"))
	}))
	defer store.Close()
	museum := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files/thumbnail/v3/1": // old museum: no v3
			http.NotFound(w, r)
		case "/files/preview/1":
			if r.URL.Query().Get("token") != "tok" {
				w.WriteHeader(401)
				return
			}
			w.Write([]byte("LEGACY"))
		case "/files/download/v3/2":
			w.Write([]byte(`{"url":"` + "http://" + r.Host + `/flaky"}`))
		case "/flaky":
			if flaky.Add(1) <= 2 {
				w.WriteHeader(503)
				return
			}
			w.Write([]byte("AFTER-RETRY"))
		case "/files/download/v3/3": // redirect chain leaving museum's host
			w.Write([]byte(`{"url":"` + "http://" + r.Host + `/redirect"}`))
		case "/redirect":
			http.Redirect(w, r, store.URL+"/obj", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer museum.Close()

	c := New(museum.URL)
	c.token, c.retry = "tok", time.Millisecond
	read := func(kind string, id int64) string {
		body, err := c.openContent(context.Background(), kind, id)
		if err != nil {
			t.Fatalf("%s %d: %v", kind, id, err)
		}
		defer body.Close()
		b, _ := io.ReadAll(body)
		return string(b)
	}
	if got := read("thumbnail", 1); got != "LEGACY" {
		t.Errorf("legacy fallback: %q", got)
	}
	if got := read("file", 2); got != "AFTER-RETRY" || flaky.Load() != 3 {
		t.Errorf("retry: %q after %d tries", got, flaky.Load())
	}
	// The museum-issued redirect is fetched with auth=false, so no token at all;
	// also check dropTokenOffHost on an authed request.
	if got := read("file", 3); got != "STORE" {
		t.Errorf("redirect: %q", got)
	}
	req, _ := http.NewRequest("GET", museum.URL+"/redirect", nil)
	req.Header.Set("X-Auth-Token", "tok")
	resp, err := c.dl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if leaked.Load() {
		t.Error("auth token followed a redirect to another host")
	}
	if New("").API() != HostedAPI {
		t.Error("empty API should default to hosted Ente")
	}
}
