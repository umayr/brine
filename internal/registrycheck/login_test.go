package registrycheck_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/registrycheck"
)

const testPassword = "recognisable-7c21"

func bearer(realm string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer pass" {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm=%q,service="test"`, realm))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.Contains(r.URL.Path, "/forbidden/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		manifest(w, r)
	}
}

func manifest(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
	w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("a", 64))
	w.Header().Set("Content-Length", "2")
}

// What host.LoginGuard finds has a test there. This is what Test and the checks
// make of it.
func TestLogin(t *testing.T) {
	const at = "registry.example.com"
	tokens := func(w http.ResponseWriter, r *http.Request) {
		if _, password, _ := r.BasicAuth(); password != testPassword {
			http.Error(w, "wrong: "+password, http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"token":"pass"}`)
	}
	broken := func(w http.ResponseWriter, _ *http.Request) { http.Error(w, testPassword, http.StatusBadGateway) }
	for name, c := range map[string]struct {
		registry         http.HandlerFunc
		password, image  string
		try, head, alone error // alone is a check without the login
	}{
		"works":             {bearer("https://auth.example.net/token"), testPassword, "/app:1", nil, nil, registrycheck.ErrLogin},
		"refused":           {bearer("https://auth.example.net/token"), "wrong", "/app:1", host.ErrLoginRefused, host.ErrLoginRefused, registrycheck.ErrLogin},
		"no access":         {bearer("https://auth.example.net/token"), testPassword, "/forbidden/app:1", nil, registrycheck.ErrNoAccess, registrycheck.ErrLogin},
		"tokens over http":  {bearer("http://auth.example.net/token"), testPassword, "/app:1", host.ErrLoginTokens, host.ErrLoginTokens, registrycheck.ErrNoAnswer},
		"private tokens":    {bearer("https://192.168.1.5/token"), testPassword, "/app:1", host.ErrLoginPrivate, host.ErrLoginPrivate, host.ErrLoginPrivate},
		"asks for no login": {manifest, testPassword, "/app:1", registrycheck.ErrNotAsked, nil, nil},
		"broken":            {broken, testPassword, "/app:1", registrycheck.ErrNoAnswer, registrycheck.ErrNoAnswer, registrycheck.ErrNoAnswer},
		"silent":            {nil, testPassword, "/app:1", registrycheck.ErrNoAnswer, registrycheck.ErrNoAnswer, registrycheck.ErrNoAnswer},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DOCKER_CONFIG", t.TempDir())
			hosttest.Network(t, map[string]http.HandlerFunc{"https://" + at: c.registry, "https://auth.example.net": tokens})
			login := registrycheck.Login{Username: "reader", Password: c.password}
			if err := registrycheck.TryLogin(context.Background(), at, login); err != c.try {
				t.Error("tried: ", err)
			}
			if _, err := registrycheck.Head(context.Background(), at+c.image, &login); err != c.head {
				t.Error("checked: ", err)
			}
			if _, err := registrycheck.Head(context.Background(), at+c.image, nil); err != c.alone {
				t.Error("checked without: ", err)
			}
		})
	}
}
