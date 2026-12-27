package web

import (
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/umayr/brine/internal/engine"
)

// addressLabel is the container label a recipe names a stack's address in.
const addressLabel = "brine.address"

// stackAddress is where a stack's app is. URL is set only for an address the
// recipe named and Brine could read; a published port is text, never a link,
// as nothing says a web page answers there.
type stackAddress struct {
	URL, Text string
	Port      string // ":8201", or "" when URL is set or nothing is published
}

var hostNamePattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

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
	host := u.Hostname()
	if net.ParseIP(host) == nil && !hostNamePattern.MatchString(host) {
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

// addressOf is a stack's address: the first usable brine.address label, else
// the first published TCP port. containers are in a stable order.
func addressOf(containers []engine.ContainerInfo) stackAddress {
	for _, c := range containers {
		if a, ok := parseAddress(c.Labels[addressLabel]); ok {
			return a
		}
	}
	for _, c := range containers {
		best := 0
		for _, p := range c.Ports {
			if m := publishedPort.FindStringSubmatch(p); m != nil {
				if n, err := strconv.Atoi(m[1]); err == nil && (best == 0 || n < best) {
					best = n
				}
			}
		}
		if best != 0 {
			return stackAddress{Port: ":" + strconv.Itoa(best)}
		}
	}
	return stackAddress{}
}

// mainContainer is the one whose image says a stack's version: the one the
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
