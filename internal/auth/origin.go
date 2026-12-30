package auth

import (
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// refuseOtherSite answers 403, and reports true, for a form that a page of
// another site sent. It guards the posts that need no session and so carry no
// CSRF token. A browser says so in Sec-Fetch-Site, which it leaves out over
// plain HTTP; there its Origin has to be this Brine's. A request with neither
// comes from a script and is let through.
func (a *Authenticator) refuseOtherSite(w http.ResponseWriter, r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		if !strings.EqualFold(site, "cross-site") {
			return false
		}
	} else if origins := r.Header.Values("Origin"); len(origins) == 0 || len(origins) == 1 && a.ownOrigin(r, origins[0]) {
		return false
	}
	http.Error(w, "This sign-in came from another address. Open Brine at its own address; a proxy in front of it has to pass the Host header.", http.StatusForbidden)
	return true
}

// ownOrigin reports whether origin names an address of this Brine: the one the
// request is for, --public-url, or the one a trusted proxy says it was asked
// for. The scheme is not compared, as a proxy may end TLS, nor is the port,
// which some proxies leave out: Sec-Fetch-Site allows another port as well.
func (a *Authenticator) ownOrigin(r *http.Request, origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	own := append([]string{r.Host}, forwardedHosts(r)...)
	if a.public != nil {
		own = append(own, a.public.Host)
	}
	want := hostName(u.Host)
	return slices.ContainsFunc(own, func(host string) bool { return hostName(host) == want })
}

// hostName is address without its port, in one spelling to compare with another.
func hostName(address string) string {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = strings.Trim(address, "[]")
	}
	return strings.ToLower(host)
}
