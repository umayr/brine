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

// runOutput is what a run's container has written, in all of its attempts, and
// the values to remove from it.
type runOutput struct {
	wrote  tailWriter
	values []string
	whole  bool // values are all that Dill knows of the run
	failed bool // the engine did not give the output
}

// readRunOutput reads it. An error is an engine that does not answer, a caller
// that left, or [orchestrator.ErrNotFound] for a container that is gone.
func (h *Host) readRunOutput(ctx context.Context, engine orchestrator.Engine, stack string, run jobRunEntry) (runOutput, error) {
	read, cancel := context.WithTimeout(ctx, jobLogTimeout)
	defer cancel()
	out := runOutput{wrote: tailWriter{limit: coordination.MaxJobLog}}
	// One line more than is kept, to tell that there were more.
	out.failed = engine.Logs(read, run.Container, orchestrator.LogOptions{Tail: jobLogLines + 1}, &out.wrote) != nil
	// Read after the log, this also tells an engine that is gone from a log that
	// cannot be read.
	state, err := readWithin(ctx, func(ctx context.Context) (orchestrator.JobState, error) {
		return engine.InspectJob(ctx, run.Container)
	})
	switch {
	case ctx.Err() != nil:
		return out, ctx.Err()
	case err != nil:
		return out, err
	}
	out.values, out.whole = h.knownValues(stack, run.jobHidden, state)
	return out, nil
}

// keepRunLog keeps what the run's container wrote. An error is an engine that
// does not answer, or a caller that left.
func (h *Host) keepRunLog(ctx context.Context, engine orchestrator.Engine, engineID, stack string, run jobRunEntry) (JobLogState, error) {
	out, err := h.readRunOutput(ctx, engine, stack, run)
	switch {
	case errors.Is(err, orchestrator.ErrNotFound):
		return JobLogUnavailable, nil
	case err != nil:
		return "", err
	}
	// redactedLog drops the first line of a cut log.
	out.wrote.cut = out.wrote.cut || bytes.Count(out.wrote.data, []byte("\n")) > jobLogLines
	return h.keepJobLog(engineID, stack, run.ID, &out.wrote, out.values, out.whole && !out.failed), nil
}

// redactedLog is the output as it may be shown: plain text without the values,
// at most as much as is kept of a run, and whether that is only its end. It
// reports false when all there is is a line that lost its start.
func redactedLog(wrote *tailWriter, values []string) (text string, short, ok bool) {
	text, short = plainText(wrote.data), wrote.cut
	if short {
		// Half a value would not be found: the line that lost its start goes.
		if _, text, ok = strings.Cut(text, "\n"); !ok {
			return "", true, false
		}
	}
	text = config.Redact(text, values)
	// Values shorter than what stands for them can make it longer.
	if over := len(text) + 1 - coordination.MaxJobLog; over > 0 {
		text, short = strings.ToValidUTF8(text[over:], ""), true
	}
	return text, short, true
}

// keepJobLog keeps what a run wrote, before the run is recorded as ended. whole
// says that values are all that Dill knows: without them nothing is kept, since
// one could then not be found in the output.
func (h *Host) keepJobLog(engineID, stack, run string, wrote *tailWriter, values []string, whole bool) JobLogState {
	if !whole {
		return JobLogUnavailable
	}
	text, short, ok := redactedLog(wrote, values)
	if !ok {
		return JobLogUnavailable
	}
	if h.state.WriteJobLog(engineID, stack, run, []byte(strings.TrimSuffix(text, "\n")+"\n")) != nil {
		return JobLogUnavailable
	}
	if short {
		return JobLogCut
	}
	return JobLogKept
}

// JobLog is what a run wrote, at most its last 256 KB, without the values Dill
// knows, as in every Detail. An app can print others, so it is for those who
// may read the stack's logs. The state is [JobLogKept], or [JobLogCut] when
// only the end is there.
//
// Of a run that has ended it is what was kept: the run's Log says whether there
// is anything, and without that the error is [ReasonNotFound]. Of one that has
// not ended and has had an attempt it is what its container has written so far,
// without a last line that is not finished. It is [ReasonLogUnavailable] when a
// value to remove cannot be read again, as of a secret file that was replaced,
// or the engine no longer has the output. Nothing is written.
func (h *Host) JobLog(ctx context.Context, stack, job, run string) (string, JobLogState, error) {
	engine, err := h.connect(ctx)
	if err != nil {
		return "", JobLogNone, planError(ctx, err, nil)
	}
	defer engine.Close()
	engineID, err := h.identify(ctx, engine)
	if err != nil {
		return "", JobLogNone, planError(ctx, err, nil)
	}
	file, err := h.readJobs(engineID, stack)
	if err != nil {
		return "", JobLogNone, err
	}
	found := file.entry(job, run)
	switch {
	case found == nil:
		return "", JobLogNone, &Error{Reason: ReasonNotFound}
	case !found.State.Ended() && found.Attempt > 0:
		return h.runningJobLog(ctx, engine, stack, *found)
	case found.Log != JobLogKept && found.Log != JobLogCut:
		return "", JobLogNone, &Error{Reason: ReasonNotFound}
	}
	data, err := h.state.ReadJobLog(engineID, stack, run)
	if err != nil {
		return "", JobLogNone, journalError(err)
	}
	if data == nil {
		return "", JobLogNone, &Error{Reason: ReasonNotFound}
	}
	// An empty output is kept as one byte, so that it is not taken for none.
	return strings.TrimSuffix(string(data), "\n"), found.Log, nil
}

// runningJobLog is what a run that has not ended has written so far.
func (h *Host) runningJobLog(ctx context.Context, engine orchestrator.Engine, stack string, run jobRunEntry) (string, JobLogState, error) {
	unavailable := func(why string) (string, JobLogState, error) {
		return "", JobLogNone, &Error{Reason: ReasonLogUnavailable, Detail: why}
	}
	out, err := h.readRunOutput(ctx, engine, stack, run)
	switch {
	case errors.Is(err, orchestrator.ErrNotFound):
		return unavailable("the run's container is gone")
	case err != nil:
		return "", JobLogNone, planError(ctx, err, nil)
	case !out.whole:
		return unavailable("a value to remove from it cannot be read again")
	case out.failed:
		return unavailable("the engine did not give the container's output")
	}
	data := out.wrote.data
	end := bytes.LastIndexByte(data, '\n') + 1
	// An unfinished line is one of those asked for too.
	lines := bytes.Count(data, []byte("\n"))
	if end < len(data) {
		lines++
	}
	out.wrote.cut = out.wrote.cut || lines > jobLogLines
	// Half a value would not be found: a line that is not finished is left out.
	out.wrote.data = data[:end]
	text, short, _ := redactedLog(&out.wrote, out.values)
	state := JobLogKept
	if short {
		state = JobLogCut
	}
	return strings.TrimSuffix(text, "\n"), state, nil
}
