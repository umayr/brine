package web

import (
	"fmt"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/agentapi"
)

// progressWords are how a step on a resource reads while it runs and when done.
var progressWords = map[string][2]string{
	"create":    {"Creating", "Created"},
	"recreate":  {"Recreating", "Recreated"},
	"start":     {"Starting", "Started"},
	"stop":      {"Stopping", "Stopped"},
	"restart":   {"Restarting", "Restarted"},
	"remove":    {"Removing", "Removed"},
	"run":       {"Running", "Ran"},
	"keep":      {"Keeping", "Kept"},
	"pull":      {"Pulling", "Pulled"},
	"update":    {"Updating", "Updated"},
	"save":      {"Saving data of", "Saved data of"},
	"restore":   {"Restoring", "Restored"},
	"take_over": {"Taking over", "Taken over"},
}

// progress turns a run's events into the lines of the page. It holds back the
// text of errors: the result says them, and only what it leaves out is added at
// the end.
type progress struct {
	errors []heldError
	// starts is a job_start, whose jobs are started and not waited for.
	starts bool
}

type heldError struct{ line, text string }

// line is what an event adds to the page, or "" for one that only records.
func (p *progress) line(e *agentapi.DeployEvent) string {
	r := e.GetResource()
	text := strings.ReplaceAll(e.GetDetail(), "\n", " ")
	// The snapshot of a service goes by the service's name.
	name := r.GetKind() + " " + r.GetName()
	if r.GetKind() == "snapshot" {
		name = "snapshot of " + r.GetService()
		if e.GetVerb() == "save" {
			name = r.GetService()
		}
	}
	words, known := progressWords[e.GetVerb()]
	if p.starts && r.GetKind() == "job" && e.GetVerb() == "run" {
		words = progressWords["start"]
	}
	switch e.GetKind() {
	case "operation_started":
		return ""
	case "operation_finished":
		p.hold("", e.GetDetail())
		return ""
	case "resource_waiting":
		if r != nil {
			return "Waiting for " + name
		}
		// Of no resource: what the whole request waits for.
		return text
	case "resource_started":
		if r != nil && known {
			return words[0] + " " + name
		}
	case "resource_progress":
		if r != nil && known {
			return strings.TrimSuffix(words[0]+" "+name+": "+text, ": ")
		}
	case "resource_finished":
		// Text here says why it ended some other way, such as being kept.
		if r != nil && text != "" {
			return sentence(name) + ": " + text
		}
		if r != nil && known {
			return words[1] + " " + name
		}
	case "resource_failed":
		if r != nil && known {
			line := words[0] + " " + name + " failed"
			p.hold(line, e.GetDetail())
			return line
		}
	}
	return eventLine(e)
}

func (p *progress) hold(line, text string) {
	if text != "" {
		p.errors = append(p.errors, heldError{line, text})
	}
}

// unsaid are the errors the result does not say, all of them when there is none.
func (p *progress) unsaid(result *agentapi.DeployResult) []string {
	said := []string{result.GetDetail()}
	for _, r := range result.GetResources() {
		said = append(said, r.GetDetail())
	}
	var out []string
	for _, e := range p.errors {
		if slices.ContainsFunc(said, func(s string) bool { return strings.Contains(s, e.text) }) {
			continue
		}
		text := strings.ReplaceAll(e.text, "\n", " ")
		if e.line != "" {
			text = e.line + ": " + text
		}
		if !slices.Contains(out, text) {
			out = append(out, text)
		}
	}
	return out
}

// eventLine is an event as it came, for one the page has no words for.
func eventLine(e *agentapi.DeployEvent) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d %s", e.GetSeq(), e.GetKind())
	if r := e.GetResource(); r != nil {
		fmt.Fprintf(&b, " %s/%s", r.GetKind(), r.GetName())
	}
	for _, s := range []string{e.GetVerb(), e.GetReason(), e.GetDetail()} {
		if s != "" {
			b.WriteString(" " + strings.ReplaceAll(s, "\n", " "))
		}
	}
	return b.String()
}
