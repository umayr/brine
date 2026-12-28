package web

import (
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
)

// addressLabel is the container label a recipe names a stack's address in.
const addressLabel = "brine.address"

// stackAddress is where a stack's apps are. URL is set for an address the
// recipe named and Brine could read, and for a stack without one whose single
// published port Brine can say the address of (seenFrom).
type stackAddress struct {
	URL, Text string // of a stack with one address
	Port      string // ":8201": no address, and this is the one published port
	// Only says where Port alone is reached: "only on this machine".
	Only string
	Apps []stackApp // of a stack with several addresses, by service name
	// bound is the host addresses Port is published on.
	bound []string
}

// stackApp is one address of a stack and the service that names it.
type stackApp struct{ Service, URL, Text string }

// Several is how many apps there are to choose from, "5 apps", or "".
func (a stackAddress) Several() string {
	if len(a.Apps) == 0 {
		return ""
	}
	return strconv.Itoa(len(a.Apps)) + " apps"
}

var hostNamePattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

// validHost is whether host is an IP address or a host name.
func validHost(host string) bool {
	return net.ParseIP(host) != nil || hostNamePattern.MatchString(host)
}

// parseAddress accepts an http or https URL, or a bare host name, which is
// opened over https. A URL with a user name or password is refused: it would
// put a secret on a page.
func parseAddress(value string) (stackAddress, bool) {
	if value == "" || len(value) > 2048 || strings.ContainsFunc(value, func(r rune) bool { return r == '\\' || unicode.IsSpace(r) || !unicode.IsPrint(r) }) {
		return stackAddress{}, false
	}
	if len(value) <= 253 && hostNamePattern.MatchString(value) {
		return stackAddress{URL: "https://" + value, Text: value}, true
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Opaque != "" {
		return stackAddress{}, false
	}
	if !validHost(u.Hostname()) {
		return stackAddress{}, false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return stackAddress{}, false
		}
	}
	return stackAddress{URL: u.String(), Text: strings.TrimSuffix(u.Host+u.EscapedPath(), "/")}, true
}

var publishedPort = regexp.MustCompile(`:(\d+)->\d+/tcp$`)

// addressOf is where a stack is: the addresses its brine.address labels name,
// each once, else its published TCP port when it has exactly one.
func addressOf(stack string, containers []engine.ContainerInfo) stackAddress {
	var apps []stackApp
	for _, c := range containers {
		if a, ok := parseAddress(c.Labels[addressLabel]); ok {
			apps = append(apps, stackApp{Service: deploys.ServiceOf(c, stack), URL: a.URL, Text: a.Text})
		}
	}
	slices.SortStableFunc(apps, func(a, b stackApp) int { return strings.Compare(a.Service, b.Service) })
	seen := map[string]bool{}
	apps = slices.DeleteFunc(apps, func(a stackApp) bool {
		again := seen[a.URL]
		seen[a.URL] = true
		return again
	})
	switch len(apps) {
	case 0:
		var ports []string
		for _, c := range containers {
			ports = append(ports, c.Ports...)
		}
		if published := publishedPorts(ports); len(published) == 1 {
			return stackAddress{Port: published[0], bound: boundOn(published[0], ports)}
		}
		return stackAddress{}
	case 1:
		return stackAddress{URL: apps[0].URL, Text: apps[0].Text}
	}
	return stackAddress{Apps: apps}
}

// serviceNames is the names of the services of these containers, each once.
func serviceNames(stack string, containers []engine.ContainerInfo) []string {
	var names []string
	for _, c := range containers {
		names = append(names, deploys.ServiceOf(c, stack))
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// serviceAddress is what a service's own row says of where it is: the address
// its label names, else every TCP port it publishes.
func serviceAddress(label string, ports []string) stackAddress {
	if a, ok := parseAddress(label); ok {
		return a
	}
	return stackAddress{Port: strings.Join(publishedPorts(ports), " ")}
}

// publishedPorts is the host's TCP ports among these mappings, each once and in
// order: ":80", ":8201".
func publishedPorts(mappings []string) []string {
	var numbers []int
	for _, p := range mappings {
		if m := publishedPort.FindStringSubmatch(p); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil {
				numbers = append(numbers, n)
			}
		}
	}
	slices.Sort(numbers)
	var out []string
	for _, n := range slices.Compact(numbers) {
		out = append(out, ":"+strconv.Itoa(n))
	}
	return out
}

// boundOn is the host addresses these mappings publish port on: "0.0.0.0",
// "::", "127.0.0.1", or "" where the engine names none, which is every one.
func boundOn(port string, mappings []string) []string {
	var out []string
	for _, p := range mappings {
		if m := publishedPort.FindStringSubmatchIndex(p); m != nil && ":"+p[m[2]:m[3]] == port {
			out = append(out, p[:m[0]])
		}
	}
	return out
}

// seenFrom is a, with the published port of a stack without an address as the
// browser that sent r can use it: a link where Brine can know the app's
// address, and else text. own is whether the stack runs on Brine's own host,
// and host names the one it runs on.
func (a stackAddress) seenFrom(r *http.Request, own bool, host string) stackAddress {
	if a.Port == "" {
		return a
	}
	if at := openedAt(r); own && at != "" && direct(r) && slices.ContainsFunc(a.bound, func(b string) bool { return reaches(at, b) }) {
		u := url.URL{Scheme: "http", Host: net.JoinHostPort(at, strings.TrimPrefix(a.Port, ":"))}
		return stackAddress{URL: u.String(), Text: a.Port}
	}
	if !slices.ContainsFunc(a.bound, func(b string) bool { return !net.ParseIP(b).IsLoopback() }) {
		if own {
			host = "this machine"
		}
		a.Only = "only on " + host
	}
	return a
}

// openedAt is the host name or IP address the browser asked for, or "" for
// anything else: the header is the sender's to choose.
func openedAt(r *http.Request) string {
	u, err := url.Parse("//" + r.Host)
	// What is more than a host and a port does not come back whole.
	if err != nil || u.Host != r.Host || len(u.Hostname()) > 253 || !validHost(u.Hostname()) {
		return ""
	}
	return u.Hostname()
}

// direct is whether the browser reached Brine itself. The name a proxy was
// opened at is not the app's machine.
func direct(r *http.Request) bool {
	for name := range r.Header {
		if name == "Forwarded" || strings.HasPrefix(name, "X-Forwarded-") {
			return false
		}
	}
	return true
}

// reaches is whether a browser that opened Brine at the name or IP address at
// gets to a port of the same machine published on bound. A loopback address is
// reached only by one that opened Brine at it, or at localhost.
func reaches(at, bound string) bool {
	ip, on := net.ParseIP(at), net.ParseIP(bound)
	switch {
	case bound == "":
		return true
	case on.IsUnspecified():
		// Every address of one family.
		return ip == nil || (ip.To4() == nil) == (on.To4() == nil)
	case strings.EqualFold(at, "localhost"):
		return on.IsLoopback()
	}
	return ip != nil && ip.Equal(on)
}

// mainContainer is the one whose image says a stack's version: one an
// address is named on, else one that publishes a port, else the first.
func mainContainer(containers []engine.ContainerInfo) (engine.ContainerInfo, bool) {
	if len(containers) == 0 {
		return engine.ContainerInfo{}, false
	}
	for _, c := range containers {
		if _, ok := parseAddress(c.Labels[addressLabel]); ok {
			return c, true
		}
	}
	for _, c := range containers {
		if slices.ContainsFunc(c.Ports, publishedPort.MatchString) {
			return c, true
		}
	}
	return containers[0], true
}

// versionOf is the version a list gives a stack: the main container's tag, and
// none where its services have different tags, as one of them would stand for
// all.
func versionOf(containers []engine.ContainerInfo, main engine.ContainerInfo) string {
	version := imageTag(main.Image)
	if slices.ContainsFunc(containers, func(c engine.ContainerInfo) bool { return imageTag(c.Image) != version }) {
		return ""
	}
	return version
}

// imageTag is the tag an image reference names, or "" when it names none: a
// version is never made up.
func imageTag(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if strings.HasPrefix(ref, "sha256:") {
		return ""
	}
	i := strings.LastIndexByte(ref, ':')
	if i < 0 || strings.ContainsRune(ref[i:], '/') {
		return ""
	}
	return ref[i+1:]
}
