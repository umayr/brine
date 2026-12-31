package server

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/testutil"
)

// A body no page or API call needs is not read to its end, whoever sends it.
func TestRequestBodiesAreBounded(t *testing.T) {
	t.Parallel()
	a := testutil.Auth(t, auth.Config{User: "admin", Password: "synthetic-password", APIToken: "synthetic-token"})
	s := newServer(t, Deps{Auth: a})
	huge := strings.Repeat("a", maxRequestBody)
	for name, tc := range map[string]struct{ path, kind, body string }{
		"API JSON": {"/api/stacks", "application/json", `{"name":"` + huge + `"}`},
		"sign-in":  {"/login", "application/x-www-form-urlencoded", "user=admin&password=synthetic-password&pad=" + huge[:1<<20]},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.kind)
			if tc.path != "/login" {
				r.Header.Set("Authorization", "Bearer synthetic-token")
			}
			w := httptest.NewRecorder()
			s.router.ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status %d", w.Code)
			}
		})
	}
}

// Connections past the limit wait until one closes.
func TestOpenConnectionsAreBounded(t *testing.T) {
	defer func(n int) { maxConnections = n }(maxConnections)
	maxConnections = 1
	l, err := listen("127.0.0.1:0", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for range 2 {
		c, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	first, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan net.Conn, 1)
	go func() {
		if c, err := l.Accept(); err == nil {
			accepted <- c
		}
	}()
	select {
	case <-accepted:
		t.Fatal("a second connection was accepted")
	case <-time.After(200 * time.Millisecond):
	}
	_ = first.Close()
	select {
	case c := <-accepted:
		_ = c.Close()
	case <-time.After(10 * time.Second):
		t.Fatal("the waiting connection was never accepted")
	}
}

// Only a push holds a limit of its own; a path that only ends or starts like one
// is bounded as any other.
func TestOnlyAPushIsNotBounded(t *testing.T) {
	t.Parallel()
	var read error
	h := boundBodies(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, read = io.Copy(io.Discard, r.Body)
	}))
	for path, bounded := range map[string]bool{
		"/git/local/app.git/git-receive-pack": false,
		"/git/local/app.git/git-upload-pack":  true,
		"/git/../api/git-receive-pack":        true,
		"/api/stacks/git-receive-pack":        true,
	} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat("a", maxRequestBody+1)))
		r.URL.Path, r.ContentLength = path, -1
		h.ServeHTTP(httptest.NewRecorder(), r)
		if (read != nil) != bounded {
			t.Errorf("%s: %v", path, read)
		}
	}
}
