package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type routine struct {
	ID       string        `json:"id"`
	Name     string        `json:"name"`
	Steps    []routineStep `json:"steps"`
	Schedule *schedule     `json:"schedule,omitempty"`
	Runs     []routineRun  `json:"runs,omitempty"` // newest first
	FromFile bool          `json:"from_file,omitempty"`
}

type schedule struct {
	At   string `json:"at"`
	Zone string `json:"zone"`
	Day  string `json:"day,omitempty"`
}

type routineStep struct {
	Action    string   `json:"action"`
	On        []string `json:"on"`
	OnFailure string   `json:"on_failure"`
}

type routineRun struct {
	ID       string          `json:"id"`
	State    string          `json:"state"`
	Question routineQuestion `json:"question,omitzero"`
	Items    []routineItem   `json:"items"`
}

// routineQuestion is what a run that is asking waits for.
type routineQuestion struct {
	Number int `json:"number"`
	Item   int `json:"item"`
}

type routineItem struct {
	Step      int      `json:"step"`
	Action    string   `json:"action"`
	Stack     string   `json:"stack"`
	Host      string   `json:"host,omitempty"`
	Job       string   `json:"job,omitempty"`
	State     string   `json:"state"`
	Reason    string   `json:"reason,omitempty"`
	Words     string   `json:"words,omitempty"`
	Changes   []string `json:"changes,omitempty"`
	RequestID string   `json:"request_id,omitempty"`
}

func (c *call) routines(ctx context.Context) ([]routine, error) {
	var read struct {
		Routines []routine `json:"routines"`
	}
	if err := c.get(ctx, "/api/routines", &read); err != nil {
		return nil, reading(err)
	}
	return read.Routines, nil
}

func listRoutines(ctx context.Context, c *call) (int, error) {
	all, err := c.routines(ctx)
	if err != nil {
		return 0, err
	}
	rows := [][]string{{"NAME", "WHEN", "STEPS", "LAST"}}
	for i := range all {
		r := &all[i]
		when, last := "", "never"
		if s := r.Schedule; s != nil {
			when = cmp.Or(s.Day, "daily") + " " + s.At + " " + s.Zone
		}
		if len(r.Runs) > 0 {
			// As the pages say it.
			if last = r.Runs[0].State; last == "asking" {
				last = "waiting"
			}
			r.Runs = r.Runs[:1]
		}
		var steps []string
		for _, step := range r.Steps {
			steps = append(steps, step.Action+" "+strings.Join(step.On, " "))
		}
		rows = append(rows, []string{r.Name, when, strings.Join(steps, ", "), last})
	}
	c.print(map[string]any{"routines": append([]routine{}, all...)}, func(w io.Writer) { table(w, rows) })
	return exitDone, nil
}

// runRoutine plans a routine, shows the plan, asks, starts it and follows it to
// its end.
func runRoutine(ctx context.Context, c *call) (int, error) {
	if !c.yes && (!c.Terminal || c.json) {
		return 0, &failure{exitRefused, "run asks before it starts, and cannot ask here; add --yes. " + nothingDone}
	}
	all, err := c.routines(ctx)
	if err != nil {
		return 0, err
	}
	name := c.args[0]
	path, _, err := c.routine(all, name)
	if err != nil {
		return 0, err
	}
	var sent struct {
		Run string `json:"run"`
	}
	if _, err := c.whole(ctx, http.MethodPost, path+"/plan", nil, &sent); err != nil {
		return 0, reading(err)
	}
	var run routineRun
	if err := c.watch(ctx, c.until(path, sent.Run, "planning", &run)); err != nil {
		var f *failure
		if errors.As(err, &f) {
			// A plan changes nothing.
			return 0, &failure{exitFailed, "the routine was not planned. " + nothingDone}
		}
		return 0, err
	}
	if !c.json {
		writeRun(c.Out, run)
	}
	if run.State != "planned" {
		c.printRun(name, run, nil)
		if !c.json {
			why := "Not everything could be planned. "
			if run.State == "stopped" {
				why = "The run was stopped. "
			}
			fmt.Fprintln(c.Out, why+nothingDone+".")
		}
		return exitRefused, nil
	}
	if !c.yes {
		fmt.Fprint(c.Err, "Run? [y/N] ")
		answer, err := c.line(ctx)
		if err != nil || !strings.EqualFold(answer, "y") && !strings.EqualFold(answer, "yes") {
			return 0, &failure{exitRefused, "not confirmed. " + nothingDone}
		}
	}
	if _, err := c.whole(ctx, http.MethodPost, path+"/start", map[string]string{"run": sent.Run}, nil); err != nil {
		return 0, c.changing(err)
	}
	return c.followRoutine(ctx, path, sent.Run, name)
}

// routine is the path of the routine of the name, and the routine.
func (c *call) routine(all []routine, name string) (string, routine, error) {
	i := slices.IndexFunc(all, func(r routine) bool { return r.Name == name })
	if i < 0 {
		return "", routine{}, &failure{exitRefused, fmt.Sprintf("there is no routine %q; brinectl routines lists them", name)}
	}
	if !runID.MatchString(all[i].ID) {
		return "", routine{}, &failure{exitFailed, c.host + " gave a routine without an ID"}
	}
	return "/api/routines/" + all[i].ID, all[i], nil
}

// until reads the run into run until it is no longer in the given state.
func (c *call) until(path, id, state string, run *routineRun) func(context.Context) (bool, string, error) {
	return func(ctx context.Context) (bool, string, error) {
		var read routine
		if err := c.get(ctx, path, &read); err != nil {
			return false, "", err
		}
		i := slices.IndexFunc(read.Runs, func(r routineRun) bool { return r.ID == id })
		if i < 0 {
			return false, "", errors.New("the run is not listed")
		}
		*run = read.Runs[i]
		return run.State != state, "it is " + run.State, nil
	}
}

// followRoutine watches a run that was sent until it ends or asks.
func (c *call) followRoutine(ctx context.Context, path, id, name string) (int, error) {
	var run routineRun
	if err := c.watch(ctx, c.until(path, id, "running", &run)); err != nil {
		return 0, err
	}
	c.printRun(name, run, func(w io.Writer) {
		fmt.Fprintln(w)
		writeRun(w, run)
		if run.State != "asking" {
			fmt.Fprintln(w, safe(name+": "+run.State))
			return
		}
		fmt.Fprintln(w, safe(name+": waiting. Answer with: brinectl answer "+shellWord(name)+" again|skip|stop"))
	})
	return runExit(run), nil
}

// shellWord is s as one word of a command.
func shellWord(s string) string {
	if strings.ContainsFunc(s, func(r rune) bool { return !(r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)) }) {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return s
}

// answerRoutine answers the run of a routine that waits, and follows it.
func answerRoutine(ctx context.Context, c *call) (int, error) {
	name, answer := c.args[0], c.args[1]
	if answer != "again" && answer != "skip" && answer != "stop" {
		return 0, &failure{exitUse, "answer again, skip or stop"}
	}
	all, err := c.routines(ctx)
	if err != nil {
		return 0, err
	}
	path, found, err := c.routine(all, name)
	if err != nil {
		return 0, err
	}
	i := slices.IndexFunc(found.Runs, func(r routineRun) bool { return r.State == "asking" })
	if i < 0 || !runID.MatchString(found.Runs[i].ID) {
		return 0, &failure{exitRefused, name + " waits for no answer. " + nothingDone}
	}
	run := found.Runs[i]
	in := map[string]any{"question": run.Question.Number, "item": run.Question.Item, "answer": answer}
	if _, err := c.whole(ctx, http.MethodPost, path+"/runs/"+run.ID+"/answer", in, nil); err != nil {
		return 0, c.changing(err)
	}
	return c.followRoutine(ctx, path, run.ID, name)
}

// printRun writes the run with --json, and else what text writes.
func (c *call) printRun(name string, run routineRun, text func(io.Writer)) {
	if text == nil {
		text = func(io.Writer) {}
	}
	c.print(map[string]any{"routine": name, "run": run}, text)
}

// runExit is the exit code of a run that ended or asks.
func runExit(run routineRun) int {
	switch run.State {
	case "done":
		return exitDone
	case "asking":
		return exitAttention
	}
	has := func(states ...string) bool {
		return slices.ContainsFunc(run.Items, func(it routineItem) bool { return slices.Contains(states, it.State) })
	}
	switch {
	case has("unknown", "running"):
		return exitUnknown
	case has("failed"):
		return exitFailed
	case has("refused", "waiting"):
		return exitRefused
	}
	return exitFailed
}

func writeRun(w io.Writer, run routineRun) {
	rows := [][]string{{"STEP", "ACTION", "STACK", "STATE", "DETAIL"}}
	for _, it := range run.Items {
		at := cmp.Or(it.Host, "local") + "/" + it.Stack
		if it.Job != "" && it.Action == "job" {
			at += "/" + it.Job
		}
		detail := cmp.Or(it.Words, reasonWords(it.Reason), strings.Join(it.Changes, ", "))
		rows = append(rows, []string{strconv.Itoa(it.Step + 1), it.Action, at, strings.ReplaceAll(it.State, "_", " "), detail})
	}
	table(w, rows)
}
