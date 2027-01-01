package cli

// A stack's jobs, and its data: what backs it up and what was saved.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// run of a job, as the host recorded it.
type jobRun struct {
	ID      string     `json:"id"`
	State   string     `json:"state"`
	Reason  string     `json:"reason,omitempty"`
	Detail  string     `json:"detail,omitempty"`
	Asked   *time.Time `json:"asked,omitempty"`
	Started *time.Time `json:"started,omitempty"`
	Ended   *time.Time `json:"ended,omitempty"`
}

// over reports whether the run has a state that does not change.
func (r jobRun) over() bool {
	return slices.Contains([]string{"succeeded", "failed", "stopped", "unknown"}, r.State)
}

// word is a state in the browser's one word for it.
func word(state string) string {
	if state == "" {
		return state
	}
	return strings.ToUpper(state[:1]) + state[1:]
}

type pause struct {
	By string `json:"by"`
}

type hostJobs struct {
	Known bool `json:"known"`
	Jobs  []struct {
		Name    string     `json:"name"`
		Removed bool       `json:"removed"`
		Current *jobRun    `json:"current"`
		Last    *jobRun    `json:"last"`
		Next    *time.Time `json:"next"`
		Paused  *pause     `json:"paused"`
	} `json:"jobs"`
	Saves []struct {
		Service string `json:"service"`
		Last    *struct {
			Outcome string    `json:"outcome"`
			Asked   time.Time `json:"asked"`
		} `json:"last"`
		Next   *time.Time `json:"next"`
		Paused *pause     `json:"paused"`
	} `json:"saves"`
}

func nextAt(next *time.Time, paused *pause) string {
	if paused != nil {
		return "Paused"
	}
	return shownAt(next)
}

func jobs(ctx context.Context, c *call) (int, error) {
	var raw json.RawMessage
	if err := c.get(ctx, c.path("/jobs"), &raw); err != nil {
		return 0, reading(err)
	}
	var got hostJobs
	if json.Unmarshal(raw, &got) != nil {
		return 0, &failure{exitFailed, c.host + " gave an answer that is not Brine's"}
	}
	c.print(raw, func(w io.Writer) {
		switch {
		case !got.Known:
			fmt.Fprintln(w, "No deploy of this stack is recorded, so its jobs are not known.")
			return
		case len(got.Jobs) == 0:
			fmt.Fprintln(w, "No jobs.")
		default:
			rows := [][]string{{"JOB", "STATE", "LAST RUN", "NEXT"}}
			for _, j := range got.Jobs {
				name, state, at := j.Name, "Never run", ""
				if j.Removed {
					name += " (removed)"
				}
				r := j.Current
				if r == nil {
					r = j.Last
				}
				if r != nil {
					state = word(r.State)
					for _, t := range []*time.Time{r.Ended, r.Started, r.Asked} {
						if at == "" {
							at = shownAt(t)
						}
					}
				}
				rows = append(rows, []string{name, state, at, nextAt(j.Next, j.Paused)})
			}
			table(w, rows)
		}
		if len(got.Saves) > 0 {
			fmt.Fprintln(w, "\nData saves:")
			rows := [][]string{{"SERVICE", "STATE", "LAST SAVE", "NEXT"}}
			for _, s := range got.Saves {
				state, at := "Never saved", ""
				if s.Last != nil {
					state, at = word(s.Last.Outcome), shownAt(&s.Last.Asked)
				}
				rows = append(rows, []string{s.Service, state, at, nextAt(s.Next, s.Paused)})
			}
			table(w, rows)
		}
	})
	return exitDone, nil
}

func (c *call) jobPath(job, rest string) string {
	return c.path("/jobs/" + url.PathEscape(job) + rest)
}

// jobRuns are a job's runs, newest first.
func (c *call) jobRuns(ctx context.Context, job string) ([]jobRun, error) {
	var out []jobRun
	err := c.get(ctx, c.jobPath(job, "/runs"), &out)
	return out, err
}

func (c *call) jobNamed() error {
	if c.job = c.args[0]; !jobName.MatchString(c.job) {
		c.job = ""
		return wrongUse("%q is not a job's name; brinectl jobs lists them", c.args[0])
	}
	return nil
}

func runJob(ctx context.Context, c *call) (int, error) {
	if err := c.jobNamed(); err != nil {
		return 0, err
	}
	var started struct {
		Run   string `json:"run"`
		State string `json:"state"`
	}
	if _, err := c.whole(ctx, http.MethodPost, c.jobPath(c.job, "/run"), nil, &started); err != nil {
		return 0, c.changing(err)
	}
	if !runID.MatchString(started.Run) {
		return 0, c.unknown(c.host + " did not say which run was started")
	}
	c.jobRun = started.Run
	now := jobRun{ID: started.Run, State: started.State}
	// "unknown" here is a run that could not be read just now, not its end.
	if !c.wait && (!now.over() || now.State == "unknown") {
		c.ended(change{Outcome: "sent"})
		return exitDone, nil
	}
	return c.followRun(ctx, now)
}

// followRun reads the run of c.job until it has ended, and reports that.
func (c *call) followRun(ctx context.Context, now jobRun) (int, error) {
	if !now.over() || now.State == "unknown" {
		if err := c.watch(ctx, func(ctx context.Context) (bool, string, error) {
			runs, err := c.jobRuns(ctx, c.job)
			i := slices.IndexFunc(runs, func(r jobRun) bool { return r.ID == c.jobRun })
			if i < 0 {
				return false, "the run is not listed", err
			}
			now = runs[i]
			return now.over(), "the run is " + now.State, err
		}); err != nil {
			return 0, err
		}
	}
	out := change{Outcome: "unknown", Reason: now.Reason}
	switch now.State {
	case "succeeded":
		out.Outcome = "success"
	case "failed":
		out.Outcome = "failure"
	case "stopped":
		out.Outcome = "failure"
		if out.Reason == "" {
			out.Reason = "stopped"
		}
	}
	out.Note = now.Detail
	return c.outcome(out)
}

func jobLog(ctx context.Context, c *call) (int, error) {
	if err := c.jobNamed(); err != nil {
		return 0, err
	}
	// Failing to read says nothing of the job, so c.job is not left for look.
	job := c.job
	if len(c.args) > 1 {
		if c.jobRun = c.args[1]; !runID.MatchString(c.jobRun) {
			return 0, wrongUse("%q is not a run's ID", c.jobRun)
		}
	} else {
		runs, err := c.jobRuns(ctx, job)
		if err != nil {
			return 0, reading(err)
		}
		if len(runs) == 0 {
			return 0, &failure{exitRefused, fmt.Sprintf("job %s of %s has no run", job, c.stack)}
		}
		if c.jobRun = runs[0].ID; !runID.MatchString(c.jobRun) {
			return 0, &failure{exitFailed, c.host + " gave an answer that is not Brine's"}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	resp, err := c.do(ctx, http.MethodGet, c.jobPath(job, "/runs/"+c.jobRun+"/log"), nil)
	if err != nil {
		return 0, reading(err)
	}
	defer resp.Body.Close()
	text, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil || len(text) > maxAnswer {
		return 0, &failure{exitFailed, "the log could not be read to its end"}
	}
	doc := struct {
		Stack string `json:"stack"`
		Job   string `json:"job"`
		Run   string `json:"run"`
		// Cut says that only the end of the log is kept.
		Cut bool   `json:"cut"`
		Log string `json:"log"`
	}{c.stack, job, c.jobRun, resp.Header.Get("Brine-Log") == "cut", string(text)}
	c.print(doc, func(w io.Writer) {
		if doc.Cut {
			fmt.Fprintln(c.Err, "Only the end of the log is kept.")
		}
		for line := range strings.Lines(doc.Log) {
			fmt.Fprintln(w, safe(strings.TrimSuffix(line, "\n")))
		}
	})
	return exitDone, nil
}

// backup does what the Backups tab's Back up now does: it runs the backup job
// that was chosen, or else saves the stack's data.
func backup(ctx context.Context, c *call) (int, error) {
	var chosen struct {
		Job string `json:"backup_job"`
	}
	if err := c.get(ctx, c.path("/backup"), &chosen); err != nil {
		return 0, reading(err)
	}
	// The runs there are, so that the one started here is told from them.
	before := map[string]bool{}
	if chosen.Job != "" {
		runs, err := c.jobRuns(ctx, chosen.Job)
		if err != nil {
			return 0, reading(err)
		}
		for _, r := range runs {
			before[r.ID] = true
		}
	}
	var started struct {
		Job       string `json:"backup_job"`
		RequestID string `json:"request_id"`
	}
	if _, err := c.whole(ctx, http.MethodPost, c.path("/backup"), c.body(nil), &started); err != nil {
		return 0, c.changing(err)
	}
	switch {
	case requestID.MatchString(started.RequestID):
		c.id = started.RequestID
		if !c.wait {
			c.ended(change{Outcome: "sent"})
			return exitDone, nil
		}
		return c.followRequest(ctx, request{})
	case !jobName.MatchString(started.Job):
		return 0, c.unknown(c.host + " did not say what was started")
	}
	c.job = started.Job
	if !c.wait {
		c.ended(change{Outcome: "sent"})
		return exitDone, nil
	}
	if started.Job != chosen.Job {
		return 0, c.unknown("another backup job was chosen meanwhile")
	}
	var now jobRun
	if err := c.watch(ctx, func(ctx context.Context) (bool, string, error) {
		runs, err := c.jobRuns(ctx, c.job)
		i := slices.IndexFunc(runs, func(r jobRun) bool { return !before[r.ID] })
		if i < 0 {
			return false, "the run is not listed", err
		}
		now, c.jobRun = runs[i], runs[i].ID
		return true, "", err
	}); err != nil {
		return 0, err
	}
	return c.followRun(ctx, now)
}

func snapshots(ctx context.Context, c *call) (int, error) {
	var raw json.RawMessage
	if err := c.get(ctx, c.path("/snapshots"), &raw); err != nil {
		return 0, reading(err)
	}
	var got []struct {
		ID           string     `json:"id"`
		Service      string     `json:"service"`
		State        string     `json:"state"`
		Kind         string     `json:"kind"`
		Created      *time.Time `json:"created"`
		ImageMissing bool       `json:"image_missing"`
	}
	if json.Unmarshal(raw, &got) != nil {
		return 0, &failure{exitFailed, c.host + " gave an answer that is not Brine's"}
	}
	c.print(map[string]any{"stack": c.stack, "snapshots": raw}, func(w io.Writer) {
		if len(got) == 0 {
			fmt.Fprintln(w, "No saved data.")
			return
		}
		rows := [][]string{{"CREATED", "SERVICE", "KIND", "STATE", "SNAPSHOT"}}
		for _, s := range got {
			state := s.State
			if s.ImageMissing {
				state += ", its image is gone"
			}
			rows = append(rows, []string{shownAt(s.Created), s.Service, s.Kind, state, s.ID})
		}
		table(w, rows)
	})
	return exitDone, nil
}
