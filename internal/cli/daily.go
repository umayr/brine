package cli

// The commands of daily operation that are not about jobs and data.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// finding is one thing that needs a person, as the API answers it.
type finding struct {
	Word   string `json:"word"`
	Reason string `json:"reason"`
	About  struct {
		Name     string `json:"name"`
		HostName string `json:"host_name"`
		Stack    string `json:"stack"`
		Service  string `json:"service"`
		Job      string `json:"job"`
	} `json:"about"`
	Since  *time.Time `json:"since"`
	Hidden bool       `json:"hidden"`
}

func (f finding) on() string {
	on := f.About.Stack
	if on == "" {
		on = f.About.Name
		if f.About.HostName != "" && f.About.HostName != f.About.Name {
			on += " on " + f.About.HostName
		}
	}
	if f.About.Service != "" {
		on += " " + f.About.Service
	}
	if f.About.Job != "" {
		on += " job " + f.About.Job
	}
	return on
}

func findingRows(all []finding) [][]string {
	rows := [][]string{{"WHAT", "ON", "SINCE", "REASON"}}
	for _, f := range all {
		word := f.Word
		if f.Hidden {
			word += " (hidden)"
		}
		rows = append(rows, []string{word, f.on(), shownAt(f.Since), f.Reason})
	}
	return rows
}

func attention(ctx context.Context, c *call) (int, error) {
	var raw json.RawMessage
	if err := c.get(ctx, "/api/attention", &raw); err != nil {
		return 0, reading(err)
	}
	var got struct {
		Findings  []finding `json:"findings"`
		Others    []finding `json:"others"`
		NotJudged []struct {
			Source   string `json:"source"`
			HostName string `json:"host_name"`
			Why      string `json:"why"`
		} `json:"not_judged"`
	}
	if json.Unmarshal(raw, &got) != nil || got.Findings == nil {
		return 0, &failure{exitFailed, c.host + " gave an answer that is not Brine's"}
	}
	// What the account may not see is as it should be. As in the browser, a disk
	// or job runs not sampled yet are no alarm; what failed to be read, and
	// containers, stacks or deploys not read, may hide something.
	var unread []string
	closed, blind := false, false
	for _, n := range got.NotJudged {
		if strings.HasPrefix(n.Why, "not visible to ") {
			closed = true
			continue
		}
		what := strings.ReplaceAll(n.Source, "_", " ")
		if n.HostName != "" {
			what += " on " + n.HostName
		}
		unread = append(unread, what+" ("+n.Why+")")
		blind = blind || n.Why != "not read" || slices.Contains([]string{"containers", "stacks", "deploys"}, n.Source)
	}
	code := exitDone
	switch {
	case len(got.Findings) > 0:
		code = exitAttention
	case blind:
		code = exitUnknown
	}
	c.print(raw, func(w io.Writer) {
		switch {
		case len(got.Findings) > 0:
			table(w, findingRows(got.Findings))
		case blind:
			fmt.Fprintln(w, "Nothing found, but not everything could be read.")
		default:
			fmt.Fprintln(w, "Nothing needs attention.")
		}
		if len(got.Others) > 0 {
			fmt.Fprintln(w, "\nIn no stack:")
			table(w, findingRows(got.Others))
		}
		if len(unread) > 0 {
			fmt.Fprintln(w, safe("Not read: "+strings.Join(unread, ", ")))
		}
		if closed {
			fmt.Fprintln(w, "Not all of Brine is shown to this token.")
		}
	})
	return code, nil
}

// requests are the stack's last requests, newest first, as the API answers them
// and as they are read.
func (c *call) requests(ctx context.Context) (json.RawMessage, []request, error) {
	var raw json.RawMessage
	if err := c.get(ctx, c.path("/requests"), &raw); err != nil {
		return nil, nil, reading(err)
	}
	var sent []request
	if json.Unmarshal(raw, &sent) != nil {
		return nil, nil, &failure{exitFailed, c.host + " gave an answer that is not Brine's"}
	}
	return raw, sent, nil
}

func short(id string) string { return id[:min(len(id), 8)] }

func history(ctx context.Context, c *call) (int, error) {
	raw, sent, err := c.requests(ctx)
	if err != nil {
		return 0, err
	}
	doc := struct {
		Stack    string          `json:"stack"`
		Requests json.RawMessage `json:"requests"`
	}{c.stack, raw}
	c.print(doc, func(w io.Writer) {
		if len(sent) == 0 {
			fmt.Fprintln(w, "No requests.")
			return
		}
		rows := [][]string{{"SENT", "WHAT", "STATE", "BY", "REQUEST", "REASON"}}
		for _, r := range sent {
			rows = append(rows, []string{shownAt(r.SentAt), actionWord(r.Action), stateWord(r), actor(r.Actor), short(r.ID), reasonWords(r.Reason)})
		}
		table(w, rows)
	})
	return exitDone, nil
}

// keepsVersion are the actions after which the version that runs is the one that
// ran before.
var keepsVersion = []string{"job", "job_start", "save", "start", "stop", "restart"}

func isDeploy(r request) bool { return r.Action == "up" || r.Action == "update" }

func succeeded(r request) bool { return r.State == "ended" && r.Outcome == "success" }

// earlierDeploy is what going back goes to: the deploy that --to names, or the
// successful one before the one that runs. The list does not say what a failed
// request left, so after one it is for the person to name.
func (c *call) earlierDeploy(sent []request) (request, error) {
	if c.to != "" {
		var found []request
		for _, r := range sent {
			if strings.HasPrefix(r.ID, c.to) {
				found = append(found, r)
			}
		}
		switch {
		case len(found) > 1:
			return request{}, &failure{exitRefused, "more than one request begins with " + c.to + "; give more of it. Nothing was done"}
		case len(found) == 1 && (!isDeploy(found[0]) || !succeeded(found[0])):
			return request{}, &failure{exitRefused, c.to + " is not a deploy that succeeded. Nothing was done"}
		case len(found) == 1:
			return found[0], nil
		case requestID.MatchString(c.to): // older than the list; Brine judges it
			return request{ID: c.to}, nil
		}
		return request{}, &failure{exitRefused, fmt.Sprintf("none of the last requests of %s begins with %s. Nothing was done", c.stack, c.to)}
	}
	runs := false
	for _, r := range sent {
		if slices.Contains(keepsVersion, r.Action) {
			continue
		}
		switch {
		case !runs && !(isDeploy(r) && succeeded(r)):
			return request{}, &failure{exitRefused, fmt.Sprintf("the last %s did not succeed or removed the containers, so what runs now cannot be told. Name the deploy with --to; brinectl history %s lists them. Nothing was done", actionWord(r.Action), c.stack)}
		case !runs:
			runs = true
		case isDeploy(r) && succeeded(r):
			return r, nil
		}
	}
	return request{}, &failure{exitRefused, c.stack + " has no earlier deploy to go back to among its last requests. Nothing was done"}
}

func goBack(ctx context.Context, c *call) (int, error) {
	if c.to != "" && (len(c.to) < 8 || !runID.MatchString(c.to)) {
		return 0, wrongUse("--to takes a request as brinectl history shows it, 8 letters or more")
	}
	if !c.yes && (!c.Terminal || c.json) {
		return 0, &failure{exitRefused, "goback asks before it does anything, and cannot ask here; add --yes. Nothing was done"}
	}
	_, sent, err := c.requests(ctx)
	if err != nil {
		return 0, err
	}
	to, err := c.earlierDeploy(sent)
	if err != nil {
		return 0, err
	}
	if !c.json {
		what := "request " + short(to.ID)
		if to.SentAt != nil {
			what = fmt.Sprintf("the deploy of %s by %s (%s)", shownAt(to.SentAt), actor(to.Actor), what)
		}
		fmt.Fprintln(c.Out, safe(c.stack+": go back to "+what+"."))
		fmt.Fprintln(c.Out, "Containers and configuration are restored, not data, with the variables and secrets as they are now.")
		fmt.Fprintln(c.Out, "Git auto-deploy, where it is on, is paused.")
	}
	if !c.yes {
		fmt.Fprint(c.Err, "Go back? [y/N] ")
		answer, err := c.line(ctx)
		if err != nil || !strings.EqualFold(answer, "y") && !strings.EqualFold(answer, "yes") {
			return 0, &failure{exitRefused, "not confirmed. Nothing was done"}
		}
	}
	data, err := c.whole(ctx, http.MethodPost, c.path("/goback"), map[string]string{"request": to.ID}, nil)
	if err != nil {
		return 0, c.changing(err)
	}
	return c.told(data)
}

// checked is what Brine last found of a stack's images.
type checked struct {
	Enabled  bool   `json:"enabled"`
	Known    bool   `json:"known"`
	Note     string `json:"note"`
	Services []struct {
		Service  string `json:"service"`
		Image    string `json:"image"`
		State    string `json:"state"`
		Reason   string `json:"reason"`
		Versions *struct {
			Newer []struct {
				Tag string `json:"tag"`
			} `json:"newer"`
		} `json:"versions"`
	} `json:"services"`
}

func updates(ctx context.Context, c *call) (int, error) {
	var all []string
	if c.stack != "" {
		all = []string{c.stack}
	} else {
		list, err := c.listStacks(ctx)
		if err != nil {
			return 0, err
		}
		for _, s := range list {
			// One that cannot be read is named, so that it is not taken for current.
			all = append(all, s.ref())
		}
	}
	type answer struct {
		Stack   string          `json:"stack"`
		Updates json.RawMessage `json:"updates,omitempty"`
		Error   string          `json:"error,omitempty"`
	}
	out := []answer{}
	rows := [][]string{{"STACK", "SERVICE", "IMAGE", "NEWER"}}
	var unknown []string
	code := exitDone
	for _, ref := range all {
		a := answer{Stack: ref}
		var got checked
		err := fmt.Errorf("the stack cannot be read")
		if isStack(ref) {
			if err = c.get(ctx, "/api/stacks/"+ref+"/updates", &a.Updates); err == nil && json.Unmarshal(a.Updates, &got) != nil {
				err = fmt.Errorf("the answer is not Brine's")
			}
		}
		switch {
		case err != nil && c.stack != "":
			return 0, reading(err)
		case err != nil:
			a.Updates, a.Error, code = nil, err.Error(), exitFailed
			unknown = append(unknown, ref+": "+err.Error())
		case got.Note != "":
			unknown = append(unknown, ref+": "+got.Note)
		case !got.Known && got.Enabled:
			unknown = append(unknown, ref+": not checked since the last deploy")
		case !got.Known:
			unknown = append(unknown, ref+": checks are off")
		}
		out = append(out, a)
		if !got.Known {
			continue
		}
		for _, s := range got.Services {
			var newer []string
			switch s.State {
			case "available":
				newer = append(newer, "newer image")
			case "pin_outdated":
				newer = append(newer, "newer than the pinned digest")
			case "cannot_tell":
				unknown = append(unknown, ref+" "+s.Service+": "+strings.ReplaceAll(s.Reason, "_", " "))
			}
			if s.Versions != nil && len(s.Versions.Newer) > 0 {
				var tags []string
				for _, n := range s.Versions.Newer {
					tags = append(tags, n.Tag)
				}
				newer = append(newer, "tag "+strings.Join(tags, ", "))
			}
			if len(newer) > 0 {
				rows = append(rows, []string{ref, s.Service, s.Image, strings.Join(newer, "; ")})
			}
		}
	}
	c.print(map[string]any{"stacks": out}, func(w io.Writer) {
		switch {
		case len(rows) > 1:
			table(w, rows)
		case len(unknown) > 0:
			fmt.Fprintln(w, "Nothing newer found, but not everything is known.")
		case len(all) == 0:
			fmt.Fprintln(w, "No stacks.")
		default:
			fmt.Fprintln(w, "Nothing newer.")
		}
		for _, line := range unknown {
			fmt.Fprintln(w, safe("Not known: "+line))
		}
	})
	return code, nil
}

func open(_ context.Context, c *call) (int, error) {
	address := c.base + "/stacks/" + c.stack
	c.print(map[string]string{"stack": c.stack, "url": address}, func(w io.Writer) {
		fmt.Fprintln(w, safe(address))
		if c.Browse != nil {
			if err := c.Browse(address); err != nil {
				fmt.Fprintln(c.Err, "The browser could not be opened:", safe(err.Error()))
			}
		}
	})
	return exitDone, nil
}
