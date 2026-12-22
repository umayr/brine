package hosts

import (
	"fmt"
	"regexp"
	"strconv"
)

// MinAgentVersion is the oldest Brine release whose agent this Brine works
// with. Raise it in the release that changes the agent API in a way an older
// agent would answer wrongly or half answer. v0.15.0 is the first release with
// the agent's deploy calls, and the later additions to them are optional fields.
const MinAgentVersion = "v0.15.0"

var releaseTag = regexp.MustCompile(`^v([0-9]+)\.([0-9]+)\.([0-9]+)$`)

func parseRelease(v string) (n [3]int, ok bool) {
	m := releaseTag.FindStringSubmatch(v)
	if m == nil {
		return n, false
	}
	for i := range n {
		var err error
		if n[i], err = strconv.Atoi(m[i+1]); err != nil {
			return n, false
		}
	}
	return n, true
}

// IsRelease reports whether v names a release, which can be compared; a
// development build or an unsaid version cannot.
func IsRelease(v string) bool {
	_, ok := parseRelease(v)
	return ok
}

// refusedAgentVersion says why an agent that reports agent is too old for the
// Brine running as brine, or is empty. A version that is not a release (a
// development build, or one that did not say) is not judged: nothing can be
// compared.
func refusedAgentVersion(brine, agent string) string {
	have, ok := parseRelease(agent)
	if !ok {
		return ""
	}
	min, _ := parseRelease(MinAgentVersion)
	if !less(have, min) {
		return ""
	}
	return fmt.Sprintf("This host's agent runs Brine %s, but this Brine (%s) needs an agent of %s or later, so it cannot be used; upgrade the agent: replace its container with the image of this Brine version, with the same folders.", agent, brineLabel(brine), MinAgentVersion)
}

// OlderRelease reports whether both versions are releases and the agent's is
// the older one.
func OlderRelease(agent, brine string) bool {
	have, ok := parseRelease(agent)
	current, known := parseRelease(brine)
	return ok && known && less(have, current)
}

func brineLabel(v string) string {
	if v == "" {
		return "version unknown"
	}
	return v
}

func less(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}
