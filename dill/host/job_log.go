package host

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/secretfiles"
)

// A run ends when its request, and so the values that must not leave in its
// log, are long gone. What is kept until then says where to find them again:
// in the container's own settings and in the secret files.

const (
	jobLogLines   = 5000
	jobLogTimeout = 30 * time.Second
)

// jobHidden says where the values are that a run's log must not keep. It never
// holds one, or a digest of one.
type jobHidden struct {
	Variables []string    `json:"variables,omitempty"` // those the recipe set
	Places    []jobPlace  `json:"places,omitempty"`
	Secrets   []jobSecret `json:"secrets,omitempty"`
	// Unread says that the container or a secret file could not be read, so where
	// the values are is not known.
	Unread bool `json:"unread,omitempty"`
}

// jobPlace is where a known value stands in a variable of the container, or else
// in an argument of its command.
type jobPlace struct {
	Variable string `json:"variable,omitempty"`
	Argument int    `json:"argument,omitempty"`
	From     int    `json:"from"`
	To       int    `json:"to"`
}

type jobSecret struct {
	Name string `json:"name"`
	UID  int64  `json:"uid,omitempty"`
	GID  int64  `json:"gid,omitempty"`
	Mode int64  `json:"mode"`
	// Stamp tells the file from one that takes its place: a job keeps the one it
	// started with.
	Stamp string `json:"stamp"`
}

// hiddenValues is taken while the request still knows the values.
func (a *applyRun) hiddenValues(ctx context.Context, p core.PreparedJob) jobHidden {
	job := a.ev.cfg.Jobs[p.Name]
	out := jobHidden{}
	for _, name := range slices.Sorted(maps.Keys(job.Environment)) {
		// An engine may leave out an empty one, which hides nothing.
		if job.Environment[name] != "" {
			out.Variables = append(out.Variables, name)
		}
	}
	// As the files were resolved: a secret has one grant across the stack.
	for _, need := range secretfiles.Requirements(a.ev.cfg) {
		if slices.ContainsFunc(job.Secrets, func(g config.SecretGrant) bool { return g.Name == need.Name }) {
			stamp, err := a.h.secrets.Stamp(a.stack, need.Name)
			if err != nil {
				out.Unread = true
			}
			out.Secrets = append(out.Secrets, jobSecret{need.Name, need.Grant.UID, need.Grant.GID, need.Grant.Mode, stamp})
		}
	}
	state, err := readWithin(ctx, func(ctx context.Context) (orchestrator.JobState, error) {
		return a.engine.InspectJob(ctx, p.Container)
	})
	if err != nil {
		out.Unread = true
		return out
	}
	out.Places = placesOf(state, a.ev.values)
	return out
}

// placesOf is where the values stand in the container's environment and command.
func placesOf(state orchestrator.JobState, values []string) []jobPlace {
	var out []jobPlace
	find := func(variable string, argument int, text string) {
		for _, value := range values {
			for from := 0; value != ""; {
				i := strings.Index(text[from:], value)
				if i < 0 {
					break
				}
				out = append(out, jobPlace{variable, argument, from + i, from + i + len(value)})
				from += i + 1
			}
		}
	}
	for _, entry := range state.Env {
		name, value, _ := strings.Cut(entry, "=")
		find(name, 0, value)
	}
	for i, argument := range state.Command {
		find("", i, argument)
	}
	slices.SortFunc(out, func(a, b jobPlace) int {
		return cmp.Or(cmp.Compare(a.Variable, b.Variable), cmp.Compare(a.Argument, b.Argument), cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To))
	})
	return slices.Compact(out)
}

// knownValues reads the values again from where they were. It reports false when
// one is not there to read, since it could then not be found in the output.
func (h *Host) knownValues(stack string, hidden jobHidden, state orchestrator.JobState) ([]string, bool) {
	if hidden.Unread {
		return nil, false
	}
	env := map[string]string{}
	for _, entry := range state.Env {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	found := map[string]string{}
	for _, name := range hidden.Variables {
		value, ok := env[name]
		if !ok {
			return nil, false
		}
		found["variable "+name] = value
	}
	for i, place := range hidden.Places {
		text, ok := env[place.Variable]
		if place.Variable == "" {
			if ok = place.Argument >= 0 && place.Argument < len(state.Command); ok {
				text = state.Command[place.Argument]
			}
		}
		if !ok || place.From < 0 || place.To < place.From || place.To > len(text) {
			return nil, false
		}
		found["place "+strconv.Itoa(i)] = text[place.From:place.To]
	}
	for _, secret := range hidden.Secrets {
		data, _, err := h.secrets.Read(stack, secret.Name, secretfiles.Grant{UID: secret.UID, GID: secret.GID, Mode: secret.Mode})
		if err != nil {
			return nil, false
		}
		// Read after the content, it also tells of a change in between.
		if stamp, err := h.secrets.Stamp(stack, secret.Name); err != nil || stamp != secret.Stamp {
			return nil, false
		}
		found["secret "+secret.Name] = string(data)
	}
	values := config.KnownValues(found, nil)
	// One that contains another goes whole.
	slices.SortStableFunc(values, func(a, b string) int { return len(b) - len(a) })
	return values, true
}

// keepRunLog keeps what the run's container wrote, in all of its attempts. An
// error is an engine that does not answer, or a caller that left.
func (h *Host) keepRunLog(ctx context.Context, engine orchestrator.Engine, engineID, stack string, run jobRunEntry) (JobLogState, error) {
	read, cancel := context.WithTimeout(ctx, jobLogTimeout)
	defer cancel()
	wrote := &tailWriter{limit: coordination.MaxJobLog}
	// One line more than is kept, to tell that there were more.
	logErr := engine.Logs(read, run.Container, orchestrator.LogOptions{Tail: jobLogLines + 1}, wrote)
	// Read after the log, this also tells an engine that is gone from a log that
	// cannot be read.
	state, err := readWithin(ctx, func(ctx context.Context) (orchestrator.JobState, error) {
		return engine.InspectJob(ctx, run.Container)
	})
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case errors.Is(err, orchestrator.ErrNotFound):
		return JobLogUnavailable, nil
	case err != nil:
		return "", err
	}
	values, whole := h.knownValues(stack, run.jobHidden, state)
	// keepJobLog drops the first line of a cut log.
	wrote.cut = wrote.cut || bytes.Count(wrote.data, []byte("\n")) > jobLogLines
	return h.keepJobLog(engineID, stack, run.ID, wrote, values, whole && logErr == nil), nil
}
