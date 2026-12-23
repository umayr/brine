package dill

import (
	"context"
	"errors"
	"sync"
	"time"
)

// LiveLimit is how long a check made while typing may take.
const LiveLimit = 5 * time.Second

// ErrSuperseded says that a newer draft took this one's turn, or that its
// request ended first.
var ErrSuperseded = errors.New("this check was replaced or stopped before it ran")

// Verdict is what a check made while typing knows. Only VerdictClean says that
// there is no problem.
type Verdict string

// The verdicts.
const (
	VerdictClean   Verdict = "clean"
	VerdictInvalid Verdict = "invalid"
	// VerdictNeedsNetwork: the recipe loads something that only Validate may
	// fetch.
	VerdictNeedsNetwork Verdict = "network"
	// VerdictUnchecked: the check could not run.
	VerdictUnchecked Verdict = "unchecked"
)

// Checked is the answer of a check made while typing.
type Checked struct {
	Verdict     Verdict
	Message     string
	Diagnostics []Diagnostic
	// Took is how long Dill worked, without the wait for its turn.
	Took time.Duration
}

// turns lets one check run at a time for the whole server, with one waiting:
// the newest, so that drafts nobody is looking at any more are never checked.
type turns struct {
	mu      sync.Mutex
	running chan struct{}
	replace context.CancelFunc // ends the wait of the one that is waiting
}

func (t *turns) take(ctx context.Context) (func(), error) {
	waiting, cancel := context.WithCancel(ctx)
	defer cancel()
	t.mu.Lock()
	if t.running == nil {
		t.running = make(chan struct{}, 1)
	}
	if t.replace != nil {
		t.replace()
	}
	t.replace = cancel
	running := t.running
	t.mu.Unlock()
	select {
	case running <- struct{}{}:
	case <-waiting.Done():
		return nil, ErrSuperseded
	}
	release := func() { <-running }
	if waiting.Err() != nil {
		release()
		return nil, ErrSuperseded
	}
	return release, nil
}

// CheckLive checks text in place of the copied recipe, without the network and
// within LiveLimit. Ending ctx stops it, Pkl included.
func (c *Copy) CheckLive(ctx context.Context, text string) (checked Checked, err error) {
	release, err := c.runner.live.take(ctx)
	if err != nil {
		return Checked{}, err
	}
	defer release()
	started := time.Now()
	defer func() { checked.Took = time.Since(started) }()
	limited, cancel := context.WithTimeout(ctx, LiveLimit)
	defer cancel()
	result, err := c.evaluate(limited, &text, true)
	switch {
	case ctx.Err() != nil:
		return Checked{}, ErrSuperseded
	case limited.Err() != nil:
		return Checked{Verdict: VerdictUnchecked, Message: "Dill did not answer within " + LiveLimit.String() + "."}, nil
	case err != nil:
		return Checked{Verdict: VerdictUnchecked, Message: err.Error()}, nil
	case result.NeedsNetwork:
		return Checked{Verdict: VerdictNeedsNetwork}, nil
	}
	if _, err = answer(result, c.folder); err == nil {
		return Checked{Verdict: VerdictClean}, nil
	}
	// A file that was left out can make a good recipe look bad.
	if c.partial {
		return Checked{Verdict: VerdictUnchecked, Message: "Not every file in the stack's folder can be copied for this check."}, nil
	}
	checked = Checked{Verdict: VerdictInvalid, Message: err.Error()}
	var evaluation *EvaluatorError
	if errors.As(err, &evaluation) {
		checked.Diagnostics = evaluation.Diagnostics
	}
	return checked, nil
}
