package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

// The types below are both what is read from the API and what --json prints, so
// their names are documented and stay.

type stack struct {
	Name       string `json:"name"`
	Source     string `json:"source,omitempty"` // workspace or git
	Host       string `json:"host,omitempty"`   // as the stack's address names it
	Unreadable bool   `json:"unreadable,omitempty"`
}

type container struct {
	Name    string `json:"name"`
	Service string `json:"service,omitempty"`
	Image   string `json:"image"`
	State   string `json:"state"`
	Status  string `json:"status"`
	Health  string `json:"health_status,omitempty"`
}

type request struct {
	ID      string     `json:"id"`
	Action  string     `json:"action"`
	Actor   string     `json:"actor,omitempty"`
	State   string     `json:"state"`
	Outcome string     `json:"outcome,omitempty"`
	Reason  string     `json:"reason,omitempty"`
	SentAt  *time.Time `json:"sent_at,omitempty"`
	details
}

type details struct {
	Note      string   `json:"note,omitempty"`
	Jobs      []string `json:"jobs,omitempty"`
	Snapshots []string `json:"snapshots,omitempty"`
	Checks    []check  `json:"checks,omitempty"`
	Output    []string `json:"output,omitempty"`
	Asked     []notNow `json:"asked,omitempty"`
}

// notNow is a service that said not now.
type notNow struct {
	Service     string `json:"service"`
	Job         string `json:"job"`
	CheckFailed bool   `json:"check_failed"`
	Said        string `json:"said"`
}

// line is what the service said. It is a container's own text, so it is shown
// through safe.
func (n notNow) line() string {
	switch {
	case n.CheckFailed:
		return n.Service + ": check failed"
	case n.Said == "":
		return n.Service + ": not now"
	}
	return n.Service + ": " + n.Said
}

type check struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Kind   string `json:"kind,omitempty"`
	Name   string `json:"name,omitempty"`
	Detail string `json:"detail,omitempty"`
	Remedy string `json:"remedy,omitempty"`
}

// change is how a command that changes something ended, and how any failed.
type change struct {
	Stack     string `json:"stack,omitempty"`
	Action    string `json:"action"`
	Job       string `json:"job,omitempty"`
	Run       string `json:"run,omitempty"`
	RequestID string `json:"request_id,omitempty"`
	// Outcome is success, up_to_date, sent, failure, refused, unknown or
	// wrong_use.
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
	Error   string `json:"error,omitempty"`
	details
}

type planned struct {
	Stack     string        `json:"stack"`
	RequestID string        `json:"request_id,omitempty"`
	UpToDate  bool          `json:"up_to_date"`
	Rollback  bool          `json:"rollback"`
	Changes   []plannedItem `json:"changes"`
	Jobs      []string      `json:"jobs,omitempty"`
	AsksFirst []string      `json:"asks_first,omitempty"`
	Snapshots []string      `json:"snapshots,omitempty"`
	Checks    []check       `json:"checks,omitempty"`
}

type plannedItem struct {
	Action  string  `json:"action"`
	Kind    string  `json:"kind"`
	Name    string  `json:"name"`
	Service string  `json:"service,omitempty"`
	Fields  []field `json:"fields,omitempty"`
}

type field struct {
	Name   string `json:"name"`
	Before string `json:"before"`
	After  string `json:"after"`
	// Redacted means that the value changes and is not shown.
	Redacted bool `json:"redacted,omitempty"`
}

// listStacks are the stacks the token reads.
func (c *call) listStacks(ctx context.Context) ([]stack, error) {
	var all []struct {
		stack
		Git *struct{} `json:"git"`
	}
	if err := c.get(ctx, "/api/stacks", &all); err != nil {
		return nil, reading(err)
	}
	out := []stack{}
	for _, s := range all {
		if !s.Unreadable {
			s.Source = "workspace"
			if s.Git != nil {
				s.Source = "git"
			}
		}
		out = append(out, s.stack)
	}
	return out, nil
}

// ref is the stack as commands name it. The host of one that cannot be read may
// not be known.
func (s stack) ref() string {
	if s.Host == "" {
		return s.Name
	}
	return s.Host + "/" + s.Name
}

func stacks(ctx context.Context, c *call) (int, error) {
	out, err := c.listStacks(ctx)
	if err != nil {
		return 0, err
	}
	c.print(map[string]any{"stacks": out}, func(w io.Writer) {
		rows := [][]string{{"STACK", "SOURCE"}}
		for _, s := range out {
			source := map[string]string{"workspace": "Workspace", "git": "Git"}[s.Source]
			if s.Unreadable {
				source = "Unreadable"
			}
			rows = append(rows, []string{s.ref(), source})
		}
		table(w, rows)
	})
	return exitDone, nil
}

func (c *call) path(rest string) string { return "/api/stacks/" + c.stack + rest }

func (c *call) containers(ctx context.Context) ([]container, error) {
	out := []container{}
	err := c.get(ctx, c.path("/containers"), &out)
	return out, err
}

func status(ctx context.Context, c *call) (int, error) {
	var sent []request
	if err := c.get(ctx, c.path("/requests"), &sent); err != nil {
		return 0, reading(err)
	}
	doc := struct {
		Stack      string      `json:"stack"`
		Containers []container `json:"containers"` // null: they could not be read
		Error      string      `json:"error,omitempty"`
		Last       *request    `json:"last_request"`
	}{Stack: c.stack}
	if len(sent) > 0 {
		doc.Last = &sent[0]
	}
	// The host may be away while Brine still knows the last request.
	code := exitDone
	var err error
	if doc.Containers, err = c.containers(ctx); err != nil {
		code, doc.Containers, doc.Error = exitFailed, nil, "the containers could not be read: "+err.Error()
	}
	c.print(doc, func(w io.Writer) {
		if doc.Last != nil {
			fmt.Fprintln(w, "Last request:", describe(*doc.Last))
		} else {
			fmt.Fprintln(w, "Last request: none")
		}
		switch {
		case doc.Error != "":
			fmt.Fprintln(c.Err, "error:", safe(doc.Error))
		case len(doc.Containers) == 0:
			fmt.Fprintln(w, "No containers.")
		default:
			fmt.Fprintln(w)
			rows := [][]string{{"CONTAINER", "SERVICE", "STATE", "STATUS", "IMAGE"}}
			for _, x := range doc.Containers {
				state := x.State
				if x.Health != "" {
					state += ", " + x.Health
				}
				rows = append(rows, []string{x.Name, x.Service, state, x.Status, x.Image})
			}
			table(w, rows)
		}
	})
	return code, nil
}

// stateWord is how a request stands, in the browser's one word for it.
func stateWord(r request) string {
	switch r.State {
	case "running":
		return "Running"
	case "unconfirmed":
		return "Unknown"
	case "planned":
		return "Not sent"
	case "ended":
		switch r.Outcome {
		case "success":
			return "Succeeded"
		case "failure":
			return "Failed"
		}
		return "Unknown"
	}
	return r.State
}

// actionWord names a request's action as the browser does.
func actionWord(action string) string {
	switch action {
	case "up":
		return "deploy"
	case "job_start":
		return "job"
	}
	return action
}

func actor(by string) string { return strings.TrimPrefix(by, "api: ") }

// shownAt is a time as it is written for people, "" for none.
func shownAt(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04")
}

var reasonCode = regexp.MustCompile(`^[a-z0-9]+(_[a-z0-9]+)+$`)

// reasonWords is a reason for people: a code with spaces. The browser's words
// for it are the server's, which this program does not link. What is already in
// words stays as it is.
func reasonWords(reason string) string {
	if reasonCode.MatchString(reason) {
		return strings.ReplaceAll(reason, "_", " ")
	}
	return reason
}

func describe(r request) string {
	words := []string{actionWord(r.Action), r.ID, stateWord(r)}
	if r.Reason != "" {
		words = append(words, "("+reasonWords(r.Reason)+")")
	}
	if r.SentAt != nil {
		words = append(words, "sent", shownAt(r.SentAt))
	}
	if r.Actor != "" {
		words = append(words, "by", actor(r.Actor))
	}
	return safe(strings.Join(words, " "))
}

// readPlan is a plan as the API answers it.
type readPlan struct {
	RequestID string `json:"request_id"`
	UpToDate  bool   `json:"up_to_date"`
	Rollback  bool   `json:"rollback"`
	Plan      struct {
		Changes []struct {
			Verb     string   `json:"verb"`
			Resource resource `json:"resource"`
			Fields   []field  `json:"fields"`
		} `json:"changes"`
		Jobs []struct {
			Job    string `json:"job"`
			Change string `json:"change"`
		} `json:"jobs"`
		Hooks []struct {
			Phase string `json:"phase"`
			Job   string `json:"job"`
		} `json:"hooks"`
		Asks []struct {
			Service string   `json:"service"`
			Jobs    []string `json:"jobs"`
		} `json:"asks"`
		Snapshots []struct {
			Service string `json:"service"`
			Action  string `json:"action"`
			Detail  string `json:"detail"`
		} `json:"snapshots"`
		Checks struct {
			Items []struct {
				check
				Resource resource `json:"resource"`
			} `json:"items"`
		} `json:"checks"`
	} `json:"plan"`
}

type resource struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Service string `json:"service"`
}

// jobActions are the changes of a job as the actions they come to.
var jobActions = map[string]string{"added": "add", "changed": "change", "removed": "remove"}

func (p readPlan) of(stack string) planned {
	out := planned{Stack: stack, RequestID: p.RequestID, UpToDate: p.UpToDate, Rollback: p.Rollback, Changes: []plannedItem{}}
	for _, x := range p.Plan.Changes {
		if x.Verb != "none" {
			for i, f := range x.Fields {
				if f.Redacted {
					x.Fields[i] = field{Name: f.Name, Redacted: true}
				}
			}
			out.Changes = append(out.Changes, plannedItem{Action: x.Verb, Kind: x.Resource.Kind, Name: x.Resource.Name, Service: x.Resource.Service, Fields: x.Fields})
		}
	}
	for _, x := range p.Plan.Jobs {
		out.Changes = append(out.Changes, plannedItem{Action: jobActions[x.Change], Kind: "job", Name: x.Job})
	}
	for _, x := range p.Plan.Hooks {
		out.Jobs = append(out.Jobs, x.Phase+": "+x.Job)
	}
	for _, x := range p.Plan.Asks {
		out.AsksFirst = append(out.AsksFirst, x.Service+" asks first: "+strings.Join(x.Jobs, ", "))
	}
	for _, x := range p.Plan.Snapshots {
		out.Snapshots = append(out.Snapshots, strings.TrimSuffix(x.Action+" "+x.Service+": "+x.Detail, ": "))
	}
	for _, x := range p.Plan.Checks.Items {
		if x.Status != "pass" {
			x.check.Kind, x.check.Name = x.Resource.Kind, x.Resource.Name
			out.Checks = append(out.Checks, x.check)
		}
	}
	return out
}

func (p planned) write(w io.Writer) {
	for _, x := range p.Changes {
		fmt.Fprintln(w, safe(x.Action+" "+x.Kind+" "+x.Name))
		for _, f := range x.Fields {
			if f.Redacted {
				fmt.Fprintf(w, "    %s: changes (not shown)\n", safe(f.Name))
			} else {
				fmt.Fprintf(w, "    %s: %s -> %s\n", safe(f.Name), shownValue(f.Before), shownValue(f.After))
			}
		}
	}
	for _, x := range p.Jobs {
		fmt.Fprintln(w, "run job", safe(x))
	}
	for _, x := range p.AsksFirst {
		fmt.Fprintln(w, safe(x))
	}
	for _, x := range p.Snapshots {
		fmt.Fprintln(w, "snapshot:", safe(x))
	}
	writeChecks(w, p.Checks)
}

func shownValue(s string) string {
	if s == "" {
		return "(none)"
	}
	return safe(s)
}

func writeChecks(w io.Writer, checks []check) {
	for _, x := range checks {
		// A check of the whole plan is of nothing in particular.
		text := "check " + x.Status + ": " + x.Detail
		if of := strings.TrimSpace(x.Kind + " " + x.Name); of != "" {
			text = fmt.Sprintf("check %s: %s: %s", x.Status, of, x.Detail)
		}
		if x.Remedy != "" {
			text += " (" + x.Remedy + ")"
		}
		fmt.Fprintln(w, safe(text))
	}
}

func plan(ctx context.Context, c *call) (int, error) {
	var read readPlan
	if _, err := c.whole(ctx, http.MethodPost, c.path("/plan"), nil, &read); err != nil {
		return 0, planning(err)
	}
	out := read.of(c.stack)
	c.print(out, func(w io.Writer) {
		if out.UpToDate {
			fmt.Fprintf(w, "%s: nothing to change.\n", c.stack)
			return
		}
		out.write(w)
		if out.Rollback {
			fmt.Fprintln(w, "\nIf it fails, the previous containers are put back.")
		} else {
			fmt.Fprintln(w, "\nIf it fails, the previous containers are not put back.")
		}
		fmt.Fprintf(w, "Plan ID: %s\nApply it with: brinectl apply %s %s\n", safe(out.RequestID), c.stack, safe(out.RequestID))
	})
	if out.UpToDate {
		return exitNothing, nil
	}
	return exitDone, nil
}

// planning is the error of a plan. Without its answer nothing was deployed.
func planning(err error) error {
	var said *answerError
	if errors.As(err, &said) && said.brine && said.status == 503 {
		return &failure{exitRefused, said.text}
	}
	return reading(err)
}

func apply(ctx context.Context, c *call) (int, error) {
	if !requestID.MatchString(c.args[0]) {
		return 0, wrongUse("%q is not a plan's ID; brinectl plan %s prints one", c.args[0], c.stack)
	}
	return c.send(ctx, c.args[0])
}

func update(ctx context.Context, c *call) (int, error) {
	var read readPlan
	if _, err := c.whole(ctx, http.MethodPost, c.path("/update/pull"), map[string]bool{"rollback": !c.noRollback}, &read); err != nil {
		err = planning(err)
		if link := (*linkError)(nil); errors.As(err, &link) {
			return 0, &failure{exitFailed, link.text + ". Nothing was deployed, but newer images may have been pulled"}
		}
		return 0, err
	}
	if read.UpToDate {
		c.ended(change{Outcome: "up_to_date"})
		return exitDone, nil
	}
	if !c.json {
		read.of(c.stack).write(c.Out)
	}
	if !requestID.MatchString(read.RequestID) {
		return 0, &failure{exitFailed, c.host + " gave no plan to apply. Nothing was deployed"}
	}
	return c.send(ctx, read.RequestID)
}

// send applies a plan, once, and follows it.
func (c *call) send(ctx context.Context, id string) (int, error) {
	c.id = id
	var got request
	if _, err := c.whole(ctx, http.MethodPost, c.path("/apply"), c.body(map[string]any{"request": id}), &got); err != nil {
		return 0, c.changing(err)
	}
	if !c.wait {
		c.ended(change{Outcome: "sent"})
		return exitDone, nil
	}
	return c.followRequest(ctx, got)
}

// followRequest reads the request that was sent until it has ended.
func (c *call) followRequest(ctx context.Context, got request) (int, error) {
	if got.State != "ended" {
		if err := c.watch(ctx, func(ctx context.Context) (bool, string, error) {
			err := c.get(ctx, c.path("/requests/"+c.id), &got)
			note := ""
			if got.State == "unconfirmed" {
				note = "the host has not said what became of it"
			}
			return got.State == "ended", note, err
		}); err != nil {
			return 0, err
		}
	}
	return c.outcome(change{Outcome: got.Outcome, Reason: got.Reason, details: got.details})
}

// watch reads with read until that says the end is known. Only reads: a Brine
// that cannot be reached is asked again, ever less often, until the time is up.
func (c *call) watch(ctx context.Context, read func(context.Context) (ended bool, note string, err error)) error {
	pause, last := time.Second, ""
	for {
		select {
		case <-ctx.Done():
			why := "the time is up"
			if errors.Is(ctx.Err(), context.Canceled) {
				why = "interrupted"
			}
			if last != "" {
				why += "; " + last
			}
			return c.unknown(why)
		case <-time.After(pause):
		}
		ended, note, err := read(ctx)
		var said *answerError
		switch {
		case err == nil && ended:
			return nil
		case err == nil:
			last, pause = note, min(pause*3/2, 5*time.Second)
		case errors.As(err, &said) && said.status/100 == 4 && said.status != http.StatusTooManyRequests:
			return c.unknown(said.text)
		default:
			last, pause = err.Error(), min(pause*2, 30*time.Second)
		}
	}
}

// outcome reports a request that ended.
func (c *call) outcome(out change) (int, error) {
	code := exitUnknown
	switch out.Outcome {
	case "success":
		code = exitDone
	case "failure":
		code = exitFailed
	default:
		out.Outcome = "unknown"
	}
	c.ended(out)
	return code, nil
}

func (c *call) ended(out change) {
	out.Stack, out.Action, out.RequestID, out.Job, out.Run = c.stack, c.verb, c.id, c.job, c.jobRun
	c.print(out, func(w io.Writer) {
		for _, lines := range [][]string{out.Jobs, out.Snapshots, out.Output} {
			for _, line := range lines {
				fmt.Fprintln(w, safe(line))
			}
		}
		writeChecks(w, out.Checks)
		for _, app := range out.Asked {
			fmt.Fprintln(w, safe(app.line()))
		}
		if out.Note != "" {
			fmt.Fprintln(w, safe(out.Note))
		}
		text := c.stack + ": "
		switch out.Outcome {
		case "success":
			text += c.what() + " succeeded"
		case "up_to_date":
			text += "already up to date"
		case "sent":
			text += c.what() + " sent"
			if out.Run != "" {
				text += ", run " + out.Run
			}
			text += ". Look with: " + c.look()
		case "failure":
			text += c.what() + " failed"
		default:
			text += "whether the " + c.what() + " was done is unknown. Look with: " + c.look()
		}
		if out.Reason != "" {
			text += " (" + reasonWords(out.Reason) + ")"
		}
		fmt.Fprintln(w, safe(text))
	})
}

// lifecycle is restart, stop and start, which the API answers when they ended.
func lifecycle(ctx context.Context, c *call) (int, error) {
	data, err := c.whole(ctx, http.MethodPost, c.path("/"+c.verb), c.body(nil), nil)
	if err != nil {
		return 0, c.changing(err)
	}
	return c.told(data)
}

// told reads the answer of a request that Brine answers once it has ended.
func (c *call) told(data []byte) (int, error) {
	var out change
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if id, ok := strings.CutPrefix(line, "[brine] request "); ok {
			c.id = id
		} else if text, ok := strings.CutPrefix(line, "[brine] check "); ok {
			var x check
			if json.Unmarshal([]byte(text), &x) == nil {
				out.Checks = append(out.Checks, x)
			}
		} else if text, ok := strings.CutPrefix(line, "[brine] output "); ok {
			out.Output = append(out.Output, text)
		} else if text, ok := strings.CutPrefix(line, "[brine] "); ok {
			out.Note = strings.TrimSpace(out.Note + " " + text)
		} else if strings.HasPrefix(line, "[brine:done]") {
			out.Outcome = "success"
		} else if text, ok := strings.CutPrefix(line, "[brine:error] "+c.verb+" failed: "); ok {
			out.Outcome, out.Reason = "failure", text
		} else if text, ok := strings.CutPrefix(line, "[brine:unknown] "+c.verb+" outcome unknown: "); ok {
			out.Outcome, out.Reason = "unknown", text
		}
	}
	if out.Outcome == "" {
		return 0, c.unknown("the answer ended early")
	}
	return c.outcome(out)
}

type run struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Action   string     `json:"action"`
	Stacks   []string   `json:"stacks"`
	Schedule *schedule  `json:"schedule,omitempty"`
	Last     *execution `json:"last,omitempty"`
}

type schedule struct {
	At   string `json:"at"`
	Zone string `json:"zone"`
}

type execution struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	Reason    string    `json:"reason,omitempty"`
	Scheduled bool      `json:"scheduled,omitempty"`
	At        time.Time `json:"at"`
	Ended     time.Time `json:"ended,omitzero"`
	Steps     []step    `json:"steps"`
}

type step struct {
	Stack     string `json:"stack"`
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

type readRun struct {
	run
	Stacks []struct {
		Stack string `json:"stack"`
	} `json:"stacks"`
	Executions []execution `json:"executions"` // newest first
}

func (r readRun) shown() run {
	out := r.run
	out.Stacks = []string{}
	for _, s := range r.Stacks {
		out.Stacks = append(out.Stacks, s.Stack)
	}
	if len(r.Executions) > 0 {
		out.Last = &r.Executions[0]
	}
	return out
}

func (r run) last() string {
	if r.Last == nil {
		return "never"
	}
	return r.Last.State + " " + r.Last.At.Local().Format(time.DateTime)
}

// savedRuns lists the saved runs, or shows the one that is named.
func savedRuns(ctx context.Context, c *call) (int, error) {
	if len(c.args) == 1 {
		return showRun(ctx, c)
	}
	return listRuns(ctx, c)
}

func listRuns(ctx context.Context, c *call) (int, error) {
	var read struct {
		Runs []readRun `json:"runs"`
	}
	if err := c.get(ctx, "/api/runs", &read); err != nil {
		return 0, reading(err)
	}
	out := []run{}
	rows := [][]string{{"ID", "NAME", "ACTION", "STACKS", "LAST"}}
	for _, one := range read.Runs {
		r := one.shown()
		out = append(out, r)
		rows = append(rows, []string{r.ID, r.Name, r.Action, strings.Join(r.Stacks, ", "), r.last()})
	}
	c.print(map[string]any{"runs": out}, func(w io.Writer) { table(w, rows) })
	return exitDone, nil
}

func showRun(ctx context.Context, c *call) (int, error) {
	if !runID.MatchString(c.args[0]) {
		return 0, wrongUse("%q is not a run's ID; brinectl runs lists them", c.args[0])
	}
	var read readRun
	if err := c.get(ctx, "/api/runs/"+c.args[0], &read); err != nil {
		return 0, reading(err)
	}
	r := read.shown()
	c.print(r, func(w io.Writer) {
		fmt.Fprintln(w, safe(r.Name+": "+r.Action+" "+strings.Join(r.Stacks, ", ")))
		if r.Schedule != nil {
			fmt.Fprintln(w, safe("Every day at "+r.Schedule.At+" "+r.Schedule.Zone))
		}
		fmt.Fprintln(w, "Last:", safe(r.last()))
		if r.Last != nil {
			rows := [][]string{{"STACK", "STATE", "REASON", "REQUEST"}}
			for _, s := range r.Last.Steps {
				rows = append(rows, []string{s.Stack, s.State, reasonWords(s.Reason), s.RequestID})
			}
			fmt.Fprintln(w)
			table(w, rows)
		}
	})
	return exitDone, nil
}

// table writes rows in columns, each cell made safe.
func table(w io.Writer, rows [][]string) {
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, row := range rows {
		row = slices.Clone(row)
		for i := range row {
			if row[i] = safe(row[i]); row[i] == "" {
				row[i] = "-"
			}
		}
		fmt.Fprintln(t, strings.Join(row, "\t"))
	}
	_ = t.Flush()
}
