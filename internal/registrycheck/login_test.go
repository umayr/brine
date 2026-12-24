package registrycheck

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

const testPassword = "recognisable-7c21"

// server is a synthetic host that notes every Authorization header it gets.
type server struct {
	host string
	mu   sync.Mutex
	got  []string
}

func newServer(t *testing.T, serve http.HandlerFunc) *server {
	t.Helper()
	s := &server{}
	inner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sent := r.Header.Get("Authorization"); sent != "" {
			s.mu.Lock()
			s.got = append(s.got, sent)
			s.mu.Unlock()
		}
		serve(w, r)
	}))
	t.Cleanup(inner.Close)
	s.host = strings.Replace(strings.TrimPrefix(inner.URL, "http://"), "127.0.0.1", "localhost", 1)
	return s
}

func (s *server) sawPassword() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Contains(strings.Join(s.got, "\n"), base64.StdEncoding.EncodeToString([]byte("reader:"+testPassword)))
}

func tokens(w http.ResponseWriter, r *http.Request) {
	if _, password, _ := r.BasicAuth(); password != testPassword {
		http.Error(w, "wrong: "+password, http.StatusUnauthorized)
		return
	}
	fmt.Fprint(w, `{"token":"pass"}`)
}

// bearer is a registry that takes the token of the service at realm.
func bearer(realm string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer pass" {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="http://%s/token",service="test"`, realm))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.Contains(r.URL.Path, "/forbidden/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("a", 64))
		w.Header().Set("Content-Length", "2")
	}
}

func basic(w http.ResponseWriter, r *http.Request) {
	if _, password, _ := r.BasicAuth(); password != testPassword {
		w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
		w.WriteHeader(http.StatusUnauthorized)
	}
}

func TestLoginGoesToItsRegistryAndTheTokenServiceThatNames(t *testing.T) {
	ctx := context.Background()
	good, bad := Login{"reader", testPassword}, Login{"reader", "wrong"}
	service := newServer(t, tokens)
	for name, registry := range map[string]*server{"bearer": newServer(t, bearer(service.host)), "basic": newServer(t, basic)} {
		if err := TryLogin(ctx, registry.host, good); err != nil {
			t.Errorf("%s: a good login: %v", name, err)
		}
		if err := TryLogin(ctx, registry.host, bad); err != ErrRefused {
			t.Errorf("%s: a wrong login: %v", name, err)
		}
	}
	if !service.sawPassword() {
		t.Error("the token service never got the login")
	}
	registry := newServer(t, bearer(service.host))
	if d, err := Head(ctx, registry.host+"/app:1", &good); err != nil || d == "" {
		t.Error(d, err)
	}
	if _, err := Head(ctx, registry.host+"/app:1", &bad); err != ErrRefused {
		t.Error("a check with a wrong login: ", err)
	}
	if _, err := Head(ctx, registry.host+"/forbidden/app:1", &good); err != ErrNoAccess {
		t.Error("a check without access: ", err)
	}
	if registry.sawPassword() {
		t.Error("a registry with a token service got the login itself")
	}
}

func TestLoginIsNotSentAfterARedirect(t *testing.T) {
	ctx, login := context.Background(), Login{"reader", testPassword}
	service := newServer(t, tokens)
	for name, elsewhere := range map[string]*server{"bearer": newServer(t, bearer(service.host)), "basic": newServer(t, basic)} {
		registry := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://"+elsewhere.host+r.URL.Path, http.StatusTemporaryRedirect)
		})
		if err := TryLogin(ctx, registry.host, login); err == nil || err == ErrRefused {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := Head(ctx, registry.host+"/app:1", &login); err == nil {
			t.Errorf("%s: a check went through", name)
		}
		if elsewhere.sawPassword() || service.sawPassword() {
			t.Errorf("%s: the login went to another host", name)
		}
	}
	// The token service itself redirects.
	elsewhere := newServer(t, tokens)
	moved := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://"+elsewhere.host+"/token", http.StatusTemporaryRedirect)
	})
	if err := TryLogin(ctx, newServer(t, bearer(moved.host)).host, login); err == nil {
		t.Error("signed in through a redirected token service")
	}
	if elsewhere.sawPassword() {
		t.Error("the login followed the token service's redirect")
	}
}

func TestTryLoginSaysWhenNothingWasTried(t *testing.T) {
	login := Login{"reader", testPassword}
	open := newServer(t, func(http.ResponseWriter, *http.Request) {})
	if err := TryLogin(context.Background(), open.host, login); err != ErrNotAsked {
		t.Error(err)
	}
	if err := TryLogin(context.Background(), "localhost:1", login); !errors.Is(err, ErrNoAnswer) {
		t.Error(err)
	}
	broken := newServer(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, testPassword, http.StatusBadGateway) })
	if err := TryLogin(context.Background(), broken.host, login); err != ErrNoAnswer {
		t.Error(err)
	}
}

func TestLoginNeedsHTTPS(t *testing.T) {
	g := newGuard("registry.example.com")
	g.tokens["https://auth.example.com"] = true
	for address, want := range map[string]bool{
		"https://registry.example.com/v2/":     true,
		"https://auth.example.com/token":       true,
		"http://registry.example.com/v2/":      false,
		"http://auth.example.com/token":        false,
		"https://cdn.registry.example.com/v2/": false,
		"https://registry.example.com:8443/":   false,
	} {
		u, _ := url.Parse(address)
		if g.may(u) != want {
			t.Error(address)
		}
	}
}
