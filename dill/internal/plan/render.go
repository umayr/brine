package plan

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
)

const (
	ansiReset  = "\033[0m"
	ansiGreen  = "\033[32m"
	ansiRed    = "\033[31m"
	ansiYellow = "\033[33m"
	ansiDim    = "\033[2m"
)

// Readable is the differences of a change as a person reads them. The two
// configuration hashes say only that something differs: beside a difference
// that says what, they are left out, and alone they are put in words. What the
// plan does is decided from the differences themselves, never from these.
func Readable(diffs []FieldDiff) []FieldDiff {
	at := slices.IndexFunc(diffs, func(d FieldDiff) bool { return d.Field == "config_hash" })
	if at < 0 {
		return diffs
	}
	if len(diffs) > 1 {
		return slices.Delete(slices.Clone(diffs), at, at+1)
	}
	return []FieldDiff{{Field: "configuration", Before: "as deployed", After: "changed in a setting this plan cannot name"}}
}

// Render writes the text plan and returns the first write error, if any.
// orphans are containers of omitted services that this plan leaves in place.
func Render(p *Plan, w io.Writer, orphans ...string) error {
	isTTY := isTerminal(w)
	output := &planTextWriter{dest: w}
	w = output

	colour := func(s, code string) string {
		if !isTTY {
			return s
		}
		return code + s + ansiReset
	}

	if p.Engine != "" {
		fmt.Fprintf(w, "Engine: %s (the recipe names none)\n", p.Engine)
	}
	for _, v := range p.Volumes {
		fmt.Fprintf(w, "%s volume %s\n", v.Action, v.Name)
	}
	for _, n := range p.Networks {
		fmt.Fprintf(w, "%s network %s\n", n.Action, n.Name)
	}
	var creates, recreates, restarts, removes, noops int

	for _, ch := range p.Changes {
		switch ch.Kind {
		case KindCreate:
			creates++
			fmt.Fprintf(w, "  %s %-20s will be created\n",
				colour("+", ansiGreen), ch.Service)
			for _, d := range ch.Diffs {
				renderDiff(w, d, 16, colour)
			}
		case KindRestart:
			restarts++
			fmt.Fprintf(w, "  ~ %-20s will be restarted\n", ch.Service)
			for _, d := range ch.Diffs {
				renderDiff(w, d, 16, colour)
			}
		case KindRecreate:
			recreates++
			fmt.Fprintf(w, "  %s %-20s will be recreated\n",
				colour("~", ansiYellow), ch.Service)
			fieldWidth := 16
			diffs := Readable(ch.Diffs)
			for _, d := range diffs {
				fieldWidth = max(fieldWidth, utf8.RuneCountInString(d.Field))
			}
			for _, d := range diffs {
				renderDiff(w, d, fieldWidth, colour)
			}
			for _, v := range ch.Kept {
				fmt.Fprintf(w, "      keeps data volume %s at %s\n", v.Name, v.Target)
			}
		case KindRemove:
			removes++
			fmt.Fprintf(w, "  %s %-20s will be removed\n",
				colour("-", ansiRed), ch.Service)
		case KindNoop:
			noops++
			fmt.Fprintf(w, "  %s %-20s no changes\n",
				colour("=", ansiDim), ch.Service)
		}
	}

	for _, name := range orphans {
		fmt.Fprintf(w, "  ? %-20s is not in the recipe and is kept; --prune would remove it\n", name)
	}

	for _, service := range p.Snapshots {
		fmt.Fprintf(w, "  snapshot: %s saves its data before it is replaced\n", service)
	}
	for _, step := range p.Hooks {
		note := ""
		if step.Manual {
			note = " (manual: requires a successful run)"
		}
		fmt.Fprintf(w, "  hook %s %s%s: %s\n", step.Phase, step.Job, note, strings.Join(step.Services, ", "))
	}
	for _, ask := range p.Asks {
		fmt.Fprintf(w, "  %s is asked before it stops: %s\n", ask.Service, strings.Join(ask.Jobs, ", "))
	}
	fmt.Fprintln(w)
	if restarts > 0 {
		fmt.Fprintf(w, "Restart: %d.\n", restarts)
	}
	fmt.Fprintf(w, "Plan: %d to create, %d to recreate, %d to remove, %d unchanged.\n",
		creates, recreates, removes, noops)
	return output.err
}

// Preserve the existing write sequence for callers that render a plan as
// best-effort output, while allowing read-only commands to report failure.
type planTextWriter struct {
	dest io.Writer
	err  error
}

func (w *planTextWriter) Write(p []byte) (int, error) {
	n, err := w.dest.Write(p)
	if w.err == nil {
		w.err = err
	}
	return n, err
}

func renderDiff(w io.Writer, d FieldDiff, fieldWidth int, colour func(string, string) string) {
	const indent = "        "
	field := fmt.Sprintf("%-*s", fieldWidth, d.Field)
	// Keep multiline values on their own diff row, without changing the plan.
	if strings.ContainsAny(d.Before, "\r\n") {
		d.Before = strconv.Quote(d.Before)
	}
	if strings.ContainsAny(d.After, "\r\n") {
		d.After = strconv.Quote(d.After)
	}

	switch {
	case d.Before == "" && d.After != "":
		// addition
		fmt.Fprintf(w, "%s%s %s\n", indent, colour("+", ansiGreen), field+" "+d.After)
	case d.Before != "" && d.After == "":
		// removal
		fmt.Fprintf(w, "%s%s %s\n", indent, colour("-", ansiRed), field+" "+d.Before)
	default:
		// change
		fmt.Fprintf(w, "%s  %s %s → %s\n", indent, field,
			colour(d.Before, ansiRed), colour(d.After, ansiGreen))
	}
}

// RenderJSON writes the plan as a JSON object with a "changes" array and a
// "summary" breakdown, suitable for machine consumption. orphans are as for
// Render.
func RenderJSON(p *Plan, w io.Writer, orphans ...string) error {
	type summary struct {
		Create   int `json:"create"`
		Recreate int `json:"recreate"`
		Restart  int `json:"restart,omitempty"`
		Remove   int `json:"remove"`
		Noop     int `json:"noop"`
	}
	type output struct {
		Engine    string          `json:"engine,omitempty"`
		Volumes   []VolumeAction  `json:"volumes,omitempty"`
		Networks  []NetworkAction `json:"networks,omitempty"`
		Hooks     []HookStep      `json:"hooks,omitempty"`
		Snapshots []string        `json:"snapshots,omitempty"`
		Asks      []Ask           `json:"asks,omitempty"`
		Changes   []Change        `json:"changes"`
		Summary   summary         `json:"summary"`
		Orphans   []string        `json:"orphans,omitempty"`
	}

	var s summary
	for _, ch := range p.Changes {
		switch ch.Kind {
		case KindCreate:
			s.Create++
		case KindRestart:
			s.Restart++
		case KindRecreate:
			s.Recreate++
		case KindRemove:
			s.Remove++
		case KindNoop:
			s.Noop++
		}
	}

	changes := append([]Change{}, p.Changes...)
	for i := range changes {
		if changes[i].Kind != KindRecreate {
			changes[i].Kept = nil
		}
	}

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(output{Engine: p.Engine, Volumes: p.Volumes, Networks: p.Networks, Changes: changes, Summary: s, Hooks: p.Hooks, Snapshots: p.Snapshots, Asks: p.Asks, Orphans: orphans})
}

func isTerminal(w io.Writer) bool {
	if f, ok := w.(*os.File); ok {
		return term.IsTerminal(int(f.Fd()))
	}
	return false
}
