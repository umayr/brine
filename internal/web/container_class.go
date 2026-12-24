package web

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/umayr/brine/internal/engine"
)

// containerClassification is the one reading of a container's reported state that
// every page uses: the list badge, the filter chips, the detail header and the
// dashboard attention queue. The raw Status text is always shown beside it and is
// never rewritten.
type containerClassification struct {
	Class string // running unhealthy restarting failed paused stopped completed unknown
	Group string // running problems stopped unknown (the list filter chips)
	Tone  string // ui/state tone: ok warn err unknown neutral
	Label string
	// ExitCode is set only when the engine's status text reported one.
	ExitCode *int
}

// Problem reports whether the container needs an operator's attention.
func (c containerClassification) Problem() bool { return c.Group == "problems" }

var exitCodePattern = regexp.MustCompile(`\((-?\d+)\)`)

// exitCode reads the code from a Docker-style status such as "Exited (137) 3 minutes ago".
// It reports false when the text carries none, so a missing code is never read as 0.
func exitCode(status string) (int, bool) {
	m := exitCodePattern.FindStringSubmatch(status)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func classifyContainer(c engine.ContainerInfo) containerClassification {
	if engine.SetAside(c) {
		return containerClassification{Class: "aside", Group: "stopped", Tone: "warn", Label: "Set aside by update"}
	}
	switch c.State {
	case "running":
		if c.HealthStatus != nil && *c.HealthStatus == "unhealthy" {
			return containerClassification{Class: "unhealthy", Group: "problems", Tone: "warn", Label: "Unhealthy"}
		}
		return containerClassification{Class: "running", Group: "running", Tone: "ok", Label: "Running"}
	case "restarting":
		return containerClassification{Class: "restarting", Group: "problems", Tone: "warn", Label: "Restarting"}
	case "dead":
		return containerClassification{Class: "failed", Group: "problems", Tone: "err", Label: "Dead"}
	case "paused":
		return containerClassification{Class: "paused", Group: "stopped", Tone: "warn", Label: "Paused"}
	case "created":
		return containerClassification{Class: "stopped", Group: "stopped", Tone: "neutral", Label: "Created"}
	case "exited":
		code, ok := exitCode(c.Status)
		switch {
		case !ok:
			return containerClassification{Class: "unknown", Group: "unknown", Tone: "unknown", Label: "Exited, code unknown"}
		case code != 0:
			return containerClassification{Class: "failed", Group: "problems", Tone: "err", Label: "Exited", ExitCode: &code}
		case c.Stack == "":
			// An unmanaged container that exited 0 may be a finished one-off job.
			return containerClassification{Class: "completed", Group: "stopped", Tone: "neutral", Label: "Completed", ExitCode: &code}
		}
		return containerClassification{Class: "stopped", Group: "stopped", Tone: "neutral", Label: "Stopped", ExitCode: &code}
	}
	label := "Unknown"
	if c.State != "" && c.State != "unknown" && c.State != "unreachable" {
		label = capitalize(c.State)
	}
	return containerClassification{Class: "unknown", Group: "unknown", Tone: "unknown", Label: label}
}

// containerHealth describes the health check without turning "not reported" into "healthy".
func containerHealth(c engine.ContainerInfo) string {
	switch {
	case c.HealthStatus != nil:
		return *c.HealthStatus
	case c.HealthConfigured != nil && !*c.HealthConfigured:
		return "No health check"
	}
	return "Not reported"
}

// problemsFirst orders a copy of the list so containers that need attention come
// first; engine order is kept within each rank.
func problemsFirst(list []engine.ContainerInfo) []engine.ContainerInfo {
	out := append([]engine.ContainerInfo(nil), list...)
	sort.SliceStable(out, func(i, j int) bool {
		return classifyContainer(out[i]).Problem() && !classifyContainer(out[j]).Problem()
	})
	return out
}

// restartCount formats a restart count. Nil (not reported) is "", never "0".
func restartCount(n *uint64) string {
	if n == nil {
		return ""
	}
	return strconv.FormatUint(*n, 10)
}

// Mark is the state's ui/mark kind. A paused container was paused on purpose.
func (c containerClassification) Mark() string {
	if c.Class == "paused" {
		return "off"
	}
	return markKind(c.Tone)
}
