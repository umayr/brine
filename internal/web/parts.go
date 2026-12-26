package web

import (
	"fmt"
	"html"
	"html/template"
	"regexp"
	"slices"
	"strings"
)

// The building blocks of the pages: marks, pips, meters and alerts. Their
// templates are in templates/ui.

// markKind is the mark of a state's tone; a mark's own name passes through.
// A tone that is not known is never shown as fine.
func markKind(tone string) string {
	switch tone {
	case "ok", "off", "wrong", "waiting", "unknown", "reading", "running", "done":
		return tone
	case "success":
		return "ok"
	case "neutral":
		return "off"
	case "err", "error", "warn", "warning":
		return "wrong"
	case "info", "run":
		return "waiting"
	}
	return "unknown"
}

// levelName is what a notice's mark is called.
func levelName(level string) string {
	switch level {
	case "wrong":
		return "Wrong"
	case "waiting":
		return "Waiting"
	case "reading":
		return "Reading"
	case "running":
		return "Working"
	case "done":
		return "Done"
	}
	return "Not known"
}

// pip is one container: State is run, stop, err (crashed), warn (unhealthy),
// stale (last reported) or unknown, and Name is used in the sentence.
type pip struct{ State, Name string }

type pipsView struct {
	Shown []pip
	More  int
	Label string
}

const pipLimit = 8

// pipRank orders pips from the worst to the running.
func pipRank(state string) int {
	switch state {
	case "err":
		return 0
	case "warn":
		return 1
	case "stop":
		return 3
	case "run":
		return 4
	}
	return 2
}

func pips(list []pip) pipsView {
	if len(list) < 2 {
		return pipsView{}
	}
	// What does not run stands first, so that the cut never hides it behind
	// what does.
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(a, b pip) int { return pipRank(a.State) - pipRank(b.State) })
	v := pipsView{Shown: slices.Clone(list[:min(len(list), pipLimit)]), More: max(len(list)-pipLimit, 0)}
	for i, p := range v.Shown {
		if p.State != "run" && p.State != "stop" && p.State != "err" && p.State != "warn" {
			v.Shown[i].State = "stale" // a state nobody knows never looks like running
		}
	}
	var running, stopped, stale, unknown int
	var wrong []string
	for _, p := range list {
		switch p.State {
		case "run":
			running++
		case "stop":
			stopped++
		case "err":
			wrong = append(wrong, p.Name+" crashed")
		case "warn":
			wrong = append(wrong, p.Name+" unhealthy")
		case "unknown":
			unknown++
		default:
			stale++
		}
	}
	n := len(list)
	switch {
	case running == n && n == 2:
		v.Label = "2 containers, both running"
	case running == n:
		v.Label = fmt.Sprintf("%d containers, all running", n)
	case stale == n:
		v.Label = fmt.Sprintf("%d containers, last reported", n)
	default:
		var parts []string
		if running > 0 {
			parts = append(parts, fmt.Sprintf("%d running", running))
		}
		if stopped > 0 {
			parts = append(parts, fmt.Sprintf("%d stopped", stopped))
		}
		if stale > 0 {
			parts = append(parts, fmt.Sprintf("%d last reported", stale))
		}
		if unknown > 0 {
			parts = append(parts, fmt.Sprintf("%d not known", unknown))
		}
		v.Label = fmt.Sprintf("%d containers: %s", n, strings.Join(append(parts, wrong...), ", "))
	}
	return v
}

type meterView struct {
	Width        float64
	Label, Value string
	Hot, Stale   bool
}

func meter(percent float64, label, value string, stale bool) meterView {
	return meterView{Width: min(max(percent, 2), 100), Label: label, Value: value, Hot: percent >= 90, Stale: stale}
}

// alertAction is one button of an alert. Aria says more than Label when a
// screen reader needs it.
type alertAction struct {
	Label, Href, Aria string
	// Plan opens the stack and plans it.
	Plan bool
}

// partID is the ID of a part that opens in place, from the words it belongs to, so
// that it is the same each time live updates draw it.
func partID(words ...any) string {
	words = slices.DeleteFunc(words, func(word any) bool { return word == nil })
	return strings.Trim(notID.ReplaceAllString(strings.ToLower(fmt.Sprintln(words...)), "-"), "-")
}

var notID = regexp.MustCompile(`[^a-z0-9]+`)

var attrName = regexp.MustCompile(`^(data-[a-z0-9-]+|aria-[a-z]+|id|tabindex|hidden|autofocus)$`)

// attr writes the attributes a page's scripts and tests find an element by,
// from name and value pairs. Other names are an error.
func attr(pairs ...any) (template.HTMLAttr, error) {
	if len(pairs)%2 != 0 {
		return "", fmt.Errorf("attr: odd number of arguments (%d)", len(pairs))
	}
	out := make([]string, 0, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		name, ok := pairs[i].(string)
		if !ok || !attrName.MatchString(name) {
			return "", fmt.Errorf("attr: name %v is not allowed", pairs[i])
		}
		out = append(out, name+`="`+html.EscapeString(fmt.Sprint(pairs[i+1]))+`"`)
	}
	return template.HTMLAttr(strings.Join(out, " ")), nil
}

// noticeLevel is the alert level of an outcome told by its tone and title. One
// that says it is not known is never shown as merely wrong or waiting.
func noticeLevel(tone, title string) string {
	lower := strings.ToLower(title)
	switch {
	case tone == "unknown" || strings.Contains(lower, "unknown") || strings.Contains(lower, "not known") || strings.Contains(lower, "not confirmed") || strings.Contains(lower, "unavailable") || strings.Contains(lower, "not answer") || strings.Contains(lower, "not connected") || strings.Contains(lower, "disconnected"):
		return "unknown"
	case tone == "info" || tone == "ok":
		return "waiting"
	}
	return "wrong"
}

// hostMark is the mark of a host's state: an agent that only reads is something
// to wait on, not a fault.
func hostMark(tone, label string) string {
	if label == "Read-only" {
		return "waiting"
	}
	return markKind(tone)
}

// autoTone is the tone of an automatic deploy that did not succeed.
func autoTone(state string) string {
	switch state {
	case "failed":
		return "err"
	case "unknown":
		return "unknown"
	}
	return "warn"
}
