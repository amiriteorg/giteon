package forge

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Each new connection needs a port for a minute after its end, and a machine has about 28,000 of them.
func TestConnectionsAreKept(t *testing.T) {
	var opened atomic.Int64
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(time.Millisecond) // so that the questions overlap
		if strings.HasSuffix(r.URL.Path, "git-upload-pack") {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
			_, _ = io.WriteString(w, strings.Repeat("x", 100<<10))
			return
		}
		_, _ = io.WriteString(w, `{"id": 1, "login": "alice", "full_name": "alice/work", "description": "`+strings.Repeat("a", 100<<10)+`"}`)
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	server.Start()
	defer server.Close()
	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	c := New(address, address, "", "", "")
	const people, times = 40, 25
	var all sync.WaitGroup
	for range people {
		all.Go(func() {
			for range times {
				if _, err := c.User(t.Context(), "token"); err != nil {
					t.Error(err)
				}
				answer, err := c.Git(t.Context(), "token", Repository{FullName: "alice/work"}, GitRequest{Method: "POST", Path: "git-upload-pack", Body: strings.NewReader("want")})
				if err != nil {
					t.Error(err)
					continue
				}
				if _, err := io.Copy(io.Discard, answer.Body); err != nil {
					t.Error(err)
				}
				_ = answer.Body.Close()
			}
		})
	}
	all.Wait()
	if n := opened.Load(); n > 2*people {
		t.Errorf("%d connections for %d people with %d questions each", n, people, 2*times)
	}
}
