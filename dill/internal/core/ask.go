package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Before a container is stopped, the jobs of its service's canStop hook are
// asked whether it may be. Asking changes nothing of the stack: a job that runs
// in a service is an exec, and one with an image gets a container of its own,
// which is removed once it has ended.

const (
	// yesLasts is how long a yes is taken for one.
	yesLasts = 10 * time.Second
	// maxSaidRunes bounds what a job is quoted with.
	maxSaidRunes = 200
	// lookLimit bounds finding out who is asked.
	lookLimit = time.Minute
)

// Asked is a service that is asked before its container is stopped, and the
// jobs that are asked.
type Asked struct {
	Service string
	Jobs    []string
}

// NotNow is a service that is not to be stopped now.
type NotNow struct {
	Service, Job string
	// CheckFailed says that the job could not be asked or did not answer in
	// time, rather than that it said "not now".
	CheckFailed bool
	// Said is the last line the job printed, or else why there is none.
	Said string
}

// NotNowError declines a request that would stop services which said no.
type NotNowError struct{ Services []NotNow }

// Error is one line.
func (e *NotNowError) Error() string {
	var all []string
	for _, n := range e.Services {
		answer := "says not now"
		if n.CheckFailed {
			answer = "check failed"
		}
		all = append(all, fmt.Sprintf("service %q: job %q %s: %s", n.Service, n.Job, answer, n.Said))
	}
	return strings.Join(all, "; ")
}

// Asker asks the canStop jobs of services before their containers are stopped.
// The caller holds the stack's lock.
type Asker struct {
	Engine orchestrator.Engine
	Stack  string
	// Config is the recipe of the request, which says who is asked. Nil asks
	// nothing.
	Config *Config
	// Anyway names services that are not asked.
	Anyway []string
	// Hidden is what is left out of what a job says.
	Hidden Hiding

	yes map[string]time.Time // by container ID
}

type hooked struct {
	service, id string
	paused      bool
}

// running are those of the containers, by name or ID, that run or are paused
// and whose service has a hook of that phase, canStop or beforeStop, in the
// order of the services. One that is restarting, as a stopped Podman one with a
// restart pending, is between two crashes: nobody uses it. A container that is
// not a service's of Dill has no label to say whose it is, and is passed over.
func running(ctx context.Context, engine orchestrator.Engine, cfg *Config, containers []string, phase string) ([]hooked, error) {
	if cfg == nil || !cfg.HasHook(phase) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, lookLimit)
	defer cancel()
	var out []hooked
	seen := map[string]bool{}
	for _, name := range containers {
		live, err := engine.InspectConfig(ctx, name)
		if errors.Is(err, orchestrator.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		service := live.SystemLabels["dill.service"]
		if len(cfg.HookJobs(service, phase)) == 0 || seen[live.ID] {
			continue
		}
		seen[live.ID] = true
		status, err := engine.ServiceStatus(ctx, live.ID)
		if errors.Is(err, orchestrator.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if status == nil || status.State == "" {
			return nil, errors.New("the engine gave no state of " + name)
		}
		if status.State != "running" && status.State != "paused" {
			continue
		}
		out = append(out, hooked{service, live.ID, status.State == "paused"})
	}
	slices.SortStableFunc(out, func(x, y hooked) int { return strings.Compare(x.service, y.service) })
	return out, nil
}

// Asked lists who [Asker.Ask] would ask. It runs nothing.
func (a *Asker) Asked(ctx context.Context, containers []string) ([]Asked, error) {
	up, err := running(ctx, a.Engine, a.Config, containers, "canStop")
	var out []Asked
	for _, r := range up {
		if !slices.Contains(a.Anyway, r.service) {
			out = append(out, Asked{r.service, slices.Clone(a.Config.CanStop(r.service))})
		}
	}
	return out, err
}

// Ask asks every service of these containers, which a request is about to stop,
// replace, restart or remove, unless it said yes just now. Each is asked its
// jobs in order up to the first no. When any says no the error is a
// [*NotNowError] with all that did.
func (a *Asker) Ask(ctx context.Context, containers []string) error {
	up, err := running(ctx, a.Engine, a.Config, containers, "canStop")
	if err != nil {
		return err
	}
	var no []NotNow
	answers := map[string]*NotNow{} // by job; nil is yes
	for _, r := range up {
		if slices.Contains(a.Anyway, r.service) || time.Since(a.yes[r.id]) < yesLasts {
			continue
		}
		var refused *NotNow
		for _, job := range a.Config.CanStop(r.service) {
			answer, asked := answers[job]
			switch {
			case r.paused:
				answer = a.failed("the service is paused")
			case !asked:
				answer = a.ask(ctx, job)
				answers[job] = answer
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if answer != nil {
				n := *answer
				n.Service, n.Job = r.service, job
				refused = &n
				break
			}
		}
		if refused != nil {
			no = append(no, *refused)
			continue
		}
		if a.yes == nil {
			a.yes = map[string]time.Time{}
		}
		a.yes[r.id] = time.Now()
	}
	if len(no) > 0 {
		return &NotNowError{no}
	}
	return nil
}

// ask runs one job and returns nil for a yes.
func (a *Asker) ask(ctx context.Context, name string) *NotNow {
	if j := a.Config.Jobs[name]; j.RunIn != "" {
		return a.exec(ctx, j)
	}
	return a.run(ctx, name)
}

func canStopLimit(j *config.Job) time.Duration { return jobLimit(j, config.CanStopTimeout) }

func jobLimit(j *config.Job, without config.GracePeriod) time.Duration {
	if j.Timeout != nil {
		without = *j.Timeout
	}
	return time.Duration(without) * time.Second
}

// execJob runs a job with runIn in the container of its service that is there
// now.
func execJob(ctx context.Context, engine orchestrator.Engine, stack string, cfg *Config, j *config.Job, limit time.Duration) (orchestrator.ExecResult, error) {
	none := orchestrator.ExecResult{}
	bounded, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	id, err := serviceContainer(bounded, engine, stack, cfg, j.RunIn)
	if err != nil {
		return none, err
	}
	result, err := engine.Exec(bounded, id, j.Command, j.User)
	if err != nil && bounded.Err() != nil {
		late := fmt.Errorf("no answer within %s", limit)
		if errors.As(err, new(*orchestrator.UnendedError)) {
			late = &orchestrator.UnendedError{Err: late}
		}
		return none, late
	}
	return result, err
}

// serviceContainer is the ID of the container of a service, which is its by its
// labels: the one that runs, whatever the recipe names it now. The one of that
// name comes first, and is taken as it is where none runs.
func serviceContainer(ctx context.Context, engine orchestrator.Engine, stack string, cfg *Config, service string) (string, error) {
	named := cfg.Services[service].EffectiveContainerName(stack, service)
	others, err := engine.ListStack(ctx, stack)
	if err != nil {
		return "", err
	}
	slices.Sort(others)
	var there string // the named one, if it does not run
	var foreign error
	for _, name := range append([]string{named}, others...) {
		live, err := engine.InspectConfig(ctx, name)
		if errors.Is(err, orchestrator.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", err
		}
		if err := orchestrator.CheckOwnership(name, stack, service, live); err != nil {
			if name == named {
				foreign = err
			}
			continue
		}
		status, err := engine.ServiceStatus(ctx, live.ID)
		if errors.Is(err, orchestrator.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", err
		}
		if status != nil && status.State == "running" {
			return live.ID, nil
		}
		if name == named {
			there = live.ID
		}
	}
	switch {
	case there != "":
		return there, nil
	case foreign != nil:
		return "", foreign
	}
	return "", fmt.Errorf("service %q has no container", service)
}

// exec asks a job that runs in a service.
func (a *Asker) exec(ctx context.Context, j *config.Job) *NotNow {
	result, err := execJob(ctx, a.Engine, a.Stack, a.Config, j, canStopLimit(j))
	switch {
	case err != nil:
		return a.failed(err.Error())
	case result.ExitCode == 0:
		return nil
	}
	return a.refusal(result.ExitCode, result.Output, result.Cut)
}

// run asks a job with an image, which runs as a check does.
func (a *Asker) run(ctx context.Context, name string) *NotNow {
	cfg := *a.Config
	cfg.Jobs = maps.Clone(cfg.Jobs)
	for n := range cfg.Asked() {
		if j := *cfg.Jobs[n]; j.RunIn == "" && j.Timeout == nil {
			timeout := config.CanStopTimeout
			j.Timeout, cfg.Jobs[n] = &timeout, &j
		}
	}
	// A job that reads no secret runs where the files of others were not read.
	if cfg.Files == nil {
		cfg.Files = &config.SecretFiles{Unread: true}
	}
	r, err := readyJobs(ctx, a.Engine, a.Stack, &cfg, []string{name}, "", false)
	if err == nil {
		r.checking = true
		defer a.clear(ctx, r)
		err = r.run(ctx, []string{name})
	}
	var exit *jobExit
	switch {
	case err == nil:
		return nil
	case !errors.As(err, &exit):
		return a.failed(err.Error())
	case exit.timedOut:
		return a.failed(fmt.Sprintf("no answer within %s", canStopLimit(cfg.Jobs[name])))
	}
	out := &orchestrator.Tail{}
	// Without its output it is still a no.
	_ = a.Engine.Logs(ctx, exit.id, orchestrator.LogOptions{Tail: 100}, out)
	output, cut := out.End()
	return a.refusal(exit.code, output, cut)
}

// clear removes the containers that asking made, of those that have ended. One
// whose end is not known stays.
func (a *Asker) clear(ctx context.Context, r *jobRun) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), jobStopTimeout)
	defer cancel()
	for _, id := range r.made {
		state, err := a.Engine.InspectJob(ctx, id)
		if err == nil && (state.Exited || state.Created) {
			// Not forced: the engine refuses one that has been started again.
			_ = a.Engine.RemoveJob(ctx, id)
		}
	}
}

// refusal is the no of a command that ended with this code.
func (a *Asker) refusal(code int, output []byte, cut bool) *NotNow {
	said := a.Hidden.said(a.Stack, a.Config, output, cut)
	if said == "" {
		said = fmt.Sprintf("exit %d with no output", code)
	}
	// 126 and 127 are of a command that could not run, and below 0 the engine
	// lost how it ended.
	return &NotNow{CheckFailed: code == 126 || code == 127 || code < 0, Said: said}
}

func (a *Asker) failed(why string) *NotNow {
	return &NotNow{CheckFailed: true, Said: a.Hidden.reason(a.Stack, a.Config, why)}
}

// lastLine is the last line of the output that is not blank, fit to be shown:
// it is untrusted, and may hold a hidden value.
func lastLine(output []byte, cut bool, hidden []string) string {
	text := string(output)
	if cut {
		// The first line is only its end, which may be that of a hidden value.
		_, rest, _ := strings.Cut(text, "\n")
		if strings.TrimSpace(rest) == "" {
			return "(a line too long to show)"
		}
		text = rest
	}
	// Hidden before and after: a value can have what is removed, or be split by it.
	text = config.Redact(printable(config.Redact(text, hidden)), hidden)
	lines := strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' })
	for _, line := range slices.Backward(lines) {
		if line = strings.TrimSpace(line); line != "" {
			if r := []rune(line); len(r) > maxSaidRunes {
				line = string(r[:maxSaidRunes])
			}
			return line
		}
	}
	return ""
}

// printable is text without control characters but the ends of lines, and
// without what is not UTF-8.
func printable(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r':
			return r
		case r == '\t':
			return ' '
		case r == unicode.ReplacementChar || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r):
			return -1
		}
		return r
	}, text)
}
