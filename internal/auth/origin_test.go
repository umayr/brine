package auth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

type originCase struct {
	host      string   // the request's Host
	public    string   // --public-url
	peer      string   // who connects; 10.0.0.0/8 are trusted proxies
	forwarded []string // X-Forwarded-Host
	site      string   // Sec-Fetch-Site
	origin    []string
	refused   bool
}

func originCases() map[string]originCase {
	const nas, other = "nas:8080", "https://other.example"
	from := func(o ...string) []string { return o }
	ok := func(host, origin string) originCase { return originCase{host: host, origin: from(origin)} }
	no := func(host string, origin ...string) originCase {
		return originCase{host: host, origin: origin, refused: true}
	}
	return map[string]originCase{
		"neither header":                   {host: nas},
		"same origin says the browser":     {host: nas, site: "same-origin", origin: from(other)},
		"same site says the browser":       {host: nas, site: "same-site", origin: from(other)},
		"typed by the person":              {host: nas, site: "none"},
		"cross-site says the browser":      {host: nas, site: "Cross-Site", origin: from("http://nas:8080"), refused: true},
		"cross-site without an origin":     {host: nas, site: "cross-site", refused: true},
		"the request's host":               ok(nas, "http://nas:8080"),
		"another case":                     ok("NAS:8080", "http://nas:8080"),
		"another scheme":                   ok(nas, "https://nas:8080"),
		"another host":                     no(nas, other),
		"another port":                     ok(nas, "http://nas:9000"),
		"a port the proxy leaves out":      ok("nas", "http://nas:8080"),
		"a longer name":                    no("nas", "http://nas.other.example"),
		"null":                             no(nas, "null"),
		"empty":                            no(nas, ""),
		"no scheme":                        no(nas, "nas:8080"),
		"another kind of scheme":           no(nas, "ftp://nas:8080"),
		"a path":                           no(nas, "http://nas:8080/login"),
		"a name before the host":           no(nas, "http://someone@nas:8080"),
		"two origins":                      no(nas, "http://nas:8080", "http://nas:8080"),
		"port 80 left out by the browser":  ok("nas:80", "http://nas"),
		"port 443 left out by the browser": ok("nas:443", "https://nas"),
		"port 443 written by the proxy":    ok("nas:443", "http://nas"),
		"a default port written in Origin": ok("nas", "http://nas:80"),
		"IPv6":                             ok("[fd00::a]:8080", "http://[FD00::A]:8080"),
		"IPv6 on the default port":         ok("[::1]", "http://[::1]"),
		"IPv6 with the default port":       ok("[::1]:80", "http://[::1]"),
		"another IPv6 address":             no("[fd00::a]:8080", "http://[fd00::b]:8080"),
		"another IPv6 port":                ok("[fd00::a]:8080", "http://[fd00::a]:9000"),
		"the public address":               {host: nas, public: "https://brine.example", origin: from("https://Brine.example:443")},
		"the request's, with a public one": {host: nas, public: "https://brine.example", origin: from("http://nas:8080")},
		"neither of them":                  {host: nas, public: "https://brine.example", origin: from(other), refused: true},
		"a trusted proxy's host":           {host: nas, peer: "10.0.0.1", forwarded: from("brine.example"), origin: from("https://brine.example")},
		"behind two proxies":               {host: nas, peer: "10.0.0.1", forwarded: from("brine.example, inner:8080"), origin: from("https://brine.example")},
		"a trusted proxy's second header":  {host: nas, peer: "10.0.0.1", forwarded: from("inner", "[fd00::a]:443"), origin: from("https://[fd00::a]")},
		"not the host the proxy names":     {host: nas, peer: "10.0.0.1", forwarded: from("brine.example"), origin: from(other), refused: true},
		"the request's through a proxy":    {host: nas, peer: "10.0.0.1", forwarded: from("brine.example"), origin: from("http://nas:8080")},
		"a host from no trusted proxy":     {host: nas, forwarded: from("brine.example"), origin: from("https://brine.example"), refused: true},
		"a trusted proxy that names none":  {host: nas, peer: "10.0.0.1", origin: from("https://brine.example"), refused: true},
	}
}

// postForm sends c's post of a sign-in form through a trusted proxy's handling.
func postForm(t *testing.T, a *Authenticator, handler http.HandlerFunc, path, peer string, c originCase, fields url.Values) *http.Response {
	t.Helper()
	a.public = nil
	if c.public != "" {
		if err := a.SetPublicURL(c.public); err != nil {
			t.Fatal(err)
		}
	}
	proxy, err := ParseProxy("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(fields.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Host, r.RemoteAddr = c.host, peer+":1"
	for _, host := range c.forwarded {
		r.Header.Add("X-Forwarded-Host", host)
	}
	if c.site != "" {
		r.Header.Set("Sec-Fetch-Site", c.site)
	}
	for _, o := range c.origin {
		r.Header.Add("Origin", o)
	}
	w := httptest.NewRecorder()
	TrustProxies([]netip.Prefix{proxy}, handler).ServeHTTP(w, r)
	return w.Result()
}

func TestSignInFormsTakeTheirOwnOrigin(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{})
	n := 0
	for name, c := range originCases() {
		n++
		peer := c.peer
		if peer == "" {
			peer = fmt.Sprintf("192.0.2.%d", n)
		}
		password := postForm(t, a, a.HandleLogin, "/login", peer, c, url.Values{"user": {"admin"}, "password": {"secret"}})
		// With no sign-in waiting, a post that is let in goes back to the start.
		factor := postForm(t, a, a.HandleSignInFactor, factorSignInPath, peer, c, url.Values{"code": {"123456"}})
		if c.refused {
			if password.StatusCode != http.StatusForbidden || len(password.Cookies()) != 0 {
				t.Errorf("%s: password form answered %d", name, password.StatusCode)
			}
			if factor.StatusCode != http.StatusForbidden || len(factor.Cookies()) != 0 {
				t.Errorf("%s: second factor form answered %d", name, factor.StatusCode)
			}
			continue
		}
		if password.StatusCode != http.StatusSeeOther || cookieOf(password, SessionCookie) == nil {
			t.Errorf("%s: password form answered %d", name, password.StatusCode)
		}
		if factor.StatusCode != http.StatusSeeOther || factor.Header.Get("Location") != "/login?again" {
			t.Errorf("%s: second factor form answered %d", name, factor.StatusCode)
		}
	}
}

// A refused post spends nothing of the sign-in budget.
func TestAnotherOriginSpendsNoAttempt(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{})
	fields := url.Values{"user": {"admin"}, "password": {"secret"}}
	refused := originCase{host: "nas", origin: []string{"http://other.example"}}
	for range maxAttempts + 1 {
		if res := postForm(t, a, a.HandleLogin, "/login", "192.0.2.1", refused, fields); res.StatusCode != http.StatusForbidden {
			t.Fatal("status", res.StatusCode)
		}
	}
	if res := postForm(t, a, a.HandleLogin, "/login", "192.0.2.1", originCase{host: "nas"}, fields); cookieOf(res, SessionCookie) == nil {
		t.Fatal("status", res.StatusCode)
	}
}

func TestTheSignInPageLetsItsFormSendItsOrigin(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{})
	w := httptest.NewRecorder()
	w.Header().Set("Referrer-Policy", "no-referrer")
	a.renderLogin(w, httptest.NewRequest(http.MethodGet, "/login", nil), "", http.StatusOK)
	if got := w.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatal(got)
	}
}
