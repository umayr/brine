//go:build linux || darwin

package host_test

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/umayr/brine/dill/host"
)

// web stands for the network: a handler for each "scheme://host". It notes
// where the password arrives.
type web struct {
	sites map[string]http.HandlerFunc
	mu    sync.Mutex
	asked map[string]int
	saw   []string
}

func newWeb(t *testing.T, sites map[string]http.HandlerFunc) *web {
	w := &web{sites: sites, asked: map[string]int{}}
	before := remote.DefaultTransport
	remote.DefaultTransport = w
	t.Cleanup(func() { remote.DefaultTransport = before })
	return w
}

func (w *web) RoundTrip(r *http.Request) (*http.Response, error) {
	at := r.URL.Scheme + "://" + r.URL.Host
	w.mu.Lock()
	w.asked[r.URL.Host]++
	if _, password, _ := r.BasicAuth(); password != "" {
		w.saw = append(w.saw, at)
	}
	w.mu.Unlock()
	site := w.sites[at]
	if site == nil {
		return nil, errors.New("connection refused")
	}
	if site := w.sites["untrusted "+at]; site != nil {
		return nil, &tls.CertificateVerificationError{Err: errors.New("unknown authority")}
	}
	answer := httptest.NewRecorder()
	site(answer, r)
	out := answer.Result()
	out.Request = r
	return out, nil
}

func manifest(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
	w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("a", 64))
	w.Header().Set("Content-Length", "2")
}

// private wants the login itself, or with a realm a token from there. then
// answers what is asked with it.
func private(realm string, then http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, password, _ := r.BasicAuth()
		switch {
		case realm == "" && password != secretPassword:
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
		case realm != "" && r.Header.Get("Authorization") != "Bearer pass":
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm=%q,service="test"`, realm))
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path != "/v2/":
			then(w, r)
		}
	}
}

func tokens(w http.ResponseWriter, r *http.Request) {
	if _, password, _ := r.BasicAuth(); password != secretPassword {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	fmt.Fprint(w, `{"token":"pass"}`)
}

func to(address string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, address+r.URL.Path, http.StatusTemporaryRedirect)
	}
}

func TestCheckLogin(t *testing.T) {
	const reg, auth = "https://reg.example.com", "https://auth.example.net"
	type sites = map[string]http.HandlerFunc
	missing := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }
	for name, c := range map[string]struct {
		image string // of reg.example.com when empty
		sites sites
		want  error
		saw   string // where the password may arrive
	}{
		"basic":                         {"", sites{reg: private("", manifest)}, nil, reg},
		"token service":                 {"", sites{reg: private(auth+"/token", manifest), auth: tokens}, nil, auth},
		"no such image":                 {"", sites{reg: private("", missing)}, nil, reg},
		"open":                          {"", sites{reg: manifest}, nil, reg},
		"a store of files elsewhere":    {"", sites{reg: private("", to("https://files.example.net")), "https://files.example.net": manifest}, nil, reg},
		"refused":                       {"", sites{reg: private("", manifest)}, host.ErrLoginRefused, reg},
		"refused by the token service":  {"", sites{reg: private(auth+"/token", manifest), auth: tokens}, host.ErrLoginRefused, auth},
		"token service over http":       {"", sites{reg: private("http://auth.example.net/token", manifest), "http://auth.example.net": tokens}, host.ErrLoginTokens, ""},
		"token service at an address":   {"", sites{reg: private("https://192.168.1.5/token", manifest), "https://192.168.1.5": tokens}, host.ErrLoginPrivate, ""},
		"token service that sends on":   {"", sites{reg: private(auth+"/token", manifest), auth: to("https://auth.example.net:8443"), "https://auth.example.net:8443": tokens}, host.ErrLoginSentOn, auth},
		"token service that moved":      {"", sites{reg: private(auth+"/token", manifest), auth: to("https://evil.example.org"), "https://evil.example.org": tokens}, host.ErrLoginSentOn, auth},
		"sent on to http":               {"", sites{reg: private("", to("http://reg.example.com")), "http://reg.example.com": manifest}, host.ErrLoginSentOn, reg},
		"sent on to another port":       {"", sites{reg: private("", to("https://reg.example.com:8443")), "https://reg.example.com:8443": manifest}, host.ErrLoginSentOn, reg},
		"sent on to a host below":       {"", sites{reg: private("", to("https://cdn.reg.example.com")), "https://cdn.reg.example.com": manifest}, host.ErrLoginSentOn, reg},
		"another host names the tokens": {"", sites{reg: to("https://evil.example.org"), "https://evil.example.org": private(auth+"/token", manifest), auth: tokens}, host.ErrLoginSentOn, ""},
		"no HTTPS":                      {"localhost:5000/app:1", sites{"http://localhost:5000": private("", manifest)}, host.ErrLoginPlain, ""},
		"no HTTPS, and open":            {"localhost:5000/app:1", sites{"http://localhost:5000": manifest}, host.ErrLoginPlain, ""},
		"certificate":                   {"", sites{reg: manifest, "untrusted " + reg: manifest}, host.ErrLoginCertificate, ""},
		"silent":                        {"", sites{}, host.ErrLoginNoAnswer, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWeb(t, c.sites)
			image, password := c.image, secretPassword
			if image == "" {
				image = "reg.example.com/app:1"
			}
			if c.want == host.ErrLoginRefused {
				password = "wrong"
			}
			if err := host.CheckLogin(context.Background(), image, host.Login{Registry: "reg.example.com", Username: "reader", Password: password}); err != c.want {
				t.Error("got: ", err)
			}
			for _, at := range w.saw {
				if at != c.saw {
					t.Error("the password arrived at ", at)
				}
			}
			if c.want != nil && c.want != host.ErrLoginRefused && host.LoginBlock(c.want.Error()) != c.want {
				t.Error("LoginBlock does not know it")
			}
		})
	}
	if host.LoginBlock("anything "+secretPassword) != nil {
		t.Error("text of another machine is repeated")
	}
}

const twoOfOneRegistry = `amends "../dill.pkl"
engine = "docker"
services {
  ["web"] { image = "ghcr.io/acme/web:1"; restart = "no"; pullPolicy = "always" }
  ["api"] { image = "ghcr.io/acme/api:1"; restart = "no"; pullPolicy = "always" }
}
`

// The host asks a registry once in a deploy, and gives the engine no login that
// is refused or not safe there: nothing is pulled or changed.
func TestApplyAsksEachRegistryFirst(t *testing.T) {
	const auth = "https://auth.example.net"
	for name, c := range map[string]struct {
		realm, password, want string
		pulls                 int
	}{
		"works":      {auth + "/token", secretPassword, "", 2},
		"refused":    {auth + "/token", "wrong", "with the saved login for ghcr.io: the registry refused it", 0},
		"not safely": {"http://auth.example.net/token", secretPassword, "The login for ghcr.io was not sent: its token service uses http", 0},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWeb(t, map[string]http.HandlerFunc{"https://ghcr.io": private(c.realm, manifest), auth: tokens, "http://auth.example.net": tokens})
			r := newUpRig(t, twoOfOneRegistry, nil)
			pulls := 0
			r.engine.pulls = func(_, sent string) string {
				if raw, _ := base64.URLEncoding.DecodeString(sent); strings.Contains(string(raw), "reader") {
					pulls++
				}
				return ""
			}
			plan, err := r.plan()
			if err != nil {
				t.Fatal(err, detailOf(err))
			}
			res, err := r.h.Apply(context.Background(), host.ApplyRequest{RequestID: newID(), Request: r.request(), Digest: plan.Digest,
				Logins: []host.Login{{Registry: "ghcr.io", Username: "reader", Password: c.password}}}, nil)
			if !strings.Contains(detailOf(err), c.want) || (err == nil) != (c.want == "") || (c.want != "" && res.Outcome != host.OutcomeDeclined) {
				t.Error(res.Outcome, err, detailOf(err))
			}
			if pulls != c.pulls {
				t.Errorf("%d pulls with the login", pulls)
			}
			if n := w.asked["auth.example.net"]; n > 1 {
				t.Errorf("signed in %d times", n)
			}
		})
	}
}
