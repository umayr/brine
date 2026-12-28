package web

import (
	"strconv"
	"unicode"
	"unicode/utf8"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
)

// containerClassification is the one reading of a container's reported state that
// every page uses: the list badge, the filter chips, the detail header and the
// dashboard attention queue. The raw Status text is always shown beside it and is
// never rewritten.
type containerClassification struct {
	Class string // see deploys.ContainerClass
	Group string // running problems stopped unknown (the list filter chips)
	Tone  string // ui/state tone: ok warn err unknown neutral
	Label string
	// ExitCode is set only when the engine's status text reported one.
	ExitCode *int
}

// Problem reports whether the container needs an operator's attention.
func (c containerClassification) Problem() bool { return c.Group == "problems" }

func capitalize(s string) string {
	if s == "" {
		return s
	}
	first, size := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(first)) + s[size:]
}

// containerClasses is how each class stands on a page. Its label is
// deploys.ClassWord, unless classifyContainer says more.
var containerClasses = map[string]containerClassification{
	"running":    {Group: "running", Tone: "ok"},
	"unhealthy":  {Group: "problems", Tone: "warn"},
	"restarting": {Group: "problems", Tone: "warn"},
	"waiting":    {Group: "problems", Tone: "warn"},
	"failed":     {Group: "problems", Tone: "err"},
	"killed":     {Group: "problems", Tone: "err"},
	"aside":      {Group: "stopped", Tone: "warn"},
	"paused":     {Group: "stopped", Tone: "warn"},
	"stopped":    {Group: "stopped", Tone: "neutral"},
	"completed":  {Group: "stopped", Tone: "neutral"},
	"unknown":    {Group: "unknown", Tone: "unknown"},
}

func classifyContainer(c engine.ContainerInfo) containerClassification {
	class, code := deploys.ContainerClass(c)
	out := containerClasses[class]
	out.Class, out.ExitCode = class, code
	out.Label = capitalize(deploys.ClassWord(class))
	switch {
	case class == "aside":
		out.Label = "Set aside by update"
	case class == "failed" && c.State == "dead":
		out.Label = "Dead"
	case class == "stopped" && c.State == "created":
		out.Label = "Created"
	case class == "unknown" && c.State == "exited":
		out.Label = "Exited, code unknown"
	case class == "unknown" && c.State != "" && c.State != "unreachable":
		out.Label = capitalize(c.State)
	}
	return out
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
