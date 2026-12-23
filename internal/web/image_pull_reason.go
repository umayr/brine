package web

import "strings"

// pullReasons are what the engines say of a pull that failed, and Brine's words
// for it. The engine's own text is not shown: it can quote addresses and
// configuration. The first match wins.
var pullReasons = []struct {
	said []string
	why  string
}{
	{[]string{"cannot connect to the docker daemon"}, "The container engine is not answering."},
	{[]string{"no such host", "dial tcp", "connection refused", "i/o timeout", "handshake timeout", "network is unreachable", "x509:", "certificate"}, "The engine could not reach the registry."},
	{[]string{"toomanyrequests", "rate limit"}, "The registry's rate limit was reached."},
	{[]string{"denied", "unauthorized", "authentication required", "403 (forbidden)"}, "The registry refused access: it may need a login, or the name is wrong."},
	{[]string{"manifest unknown", "not found"}, "The registry has no image by that name and tag."},
	{[]string{"invalid reference format"}, "That is not a valid image reference."},
}

// pullReason says why a pull failed, or "" if what the engine said is not known.
func pullReason(said string) string {
	said = strings.ToLower(said)
	for _, r := range pullReasons {
		for _, s := range r.said {
			if strings.Contains(said, s) {
				return r.why
			}
		}
	}
	return ""
}
