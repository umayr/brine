package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// storedSnapshots says whether the host has a stored snapshot of the stack on
// record.
func storedSnapshots(held hostStack, stack string) (bool, error) {
	if held.state == nil {
		return false, nil
	}
	data, err := held.state.ReadSnapshots(held.engineID, stack)
	if err != nil || data == nil {
		return false, err
	}
	var file struct {
		Records []host.SnapshotRecord `json:"records"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return false, fmt.Errorf("the snapshot records cannot be read: %w", err)
	}
	return slices.ContainsFunc(file.Records, func(r host.SnapshotRecord) bool { return r.State != host.SnapshotRemoved }), nil
}

// ownedSummary is what a teardown will do to the stack's networks and volumes,
// each by its exact name.
func ownedSummary(owned []orchestrator.Owned) []string {
	var out []string
	for _, o := range owned {
		switch {
		case o.Keep != "":
			out = append(out, fmt.Sprintf("keep %s %s: %s", o.Kind, o.Name, o.Keep))
		case o.Kind == "volume":
			line := fmt.Sprintf("DELETE volume %s and its data, which cannot be undone", o.Name)
			if o.Note != "" {
				line += " (" + o.Note + ")"
			}
			out = append(out, line)
		default:
			out = append(out, "remove network "+o.Name)
		}
	}
	return out
}

// printedRemoval makes the changes of a removal and prints each. A teardown that
// deletes volumes where the engine has a state folder records its networks and
// volumes in the journal there, before and after each.
type printedRemoval struct {
	opts    commandOptions
	stack   string
	journal *coordination.State
	request coordination.RequestRecord
}

func (p *printedRemoval) print(name, text string) {
	if !p.opts.Quiet {
		printProgress(name, text)
	}
}

func (p *printedRemoval) Container(ctx context.Context, c orchestrator.LeavingContainer) error {
	name := strings.TrimPrefix(c.Name, p.stack+"_")
	p.print(name, "removing")
	err := c.Take(ctx)
	if errors.Is(err, orchestrator.ErrRunning) {
		p.print(name, err.Error())
	}
	return err
}

func (p *printedRemoval) Change(ctx context.Context, kind, name string, do func(context.Context) (string, error)) error {
	if kind == "image" {
		p.print(name, "removing image")
	}
	// Recorded as unknown before it is tried, so that a process that dies here
	// leaves no removed volume as not attempted.
	if err := p.note(kind, name, host.ResourceUnknown, ""); err != nil {
		return err
	}
	kept, err := do(ctx)
	if err != nil {
		outcome := "resource may be retained"
		if kind != "image" {
			outcome = "outcome unknown"
			p.print(name, kind+" unknown: "+err.Error())
		}
		return errors.Join(fmt.Errorf("remove %s %s (%s): %w", kind, name, outcome, err), p.note(kind, name, host.ResourceUnknown, err.Error()))
	}
	state, text := host.ResourceDone, kind+" removed"
	if kept != "" {
		state, text = host.ResourceKept, kind+" kept: "+kept
	}
	p.print(name, text)
	return p.note(kind, name, state, kept)
}

func (p *printedRemoval) Hold(kind, name string, why error) {
	p.print(name, kind+" kept: "+why.Error())
	// The request's end is recorded after it, and says if that fails.
	_ = p.note(kind, name, host.ResourceKept, why.Error())
}

// record starts the journal's record of the teardown. Nothing is removed that
// cannot be recorded.
func (p *printedRemoval) record(held hostStack, owned []orchestrator.Owned) error {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return err
	}
	p.journal = held.state
	p.request = coordination.RequestRecord{ID: hex.EncodeToString(id), Stack: p.stack, Engine: held.engineID, Action: string(host.Teardown), Phase: coordination.PhaseRunning}
	for _, o := range owned {
		r := coordination.RequestResource{Kind: o.Kind, Name: o.Name, Verb: "remove", State: string(host.ResourceNotAttempted)}
		if o.Keep != "" {
			r.Verb, r.State, r.Detail = "keep", string(host.ResourceKept), o.Keep
		}
		p.request.Resources = append(p.request.Resources, r)
	}
	if err := p.write(); err != nil {
		return err
	}
	if !p.opts.Quiet {
		fmt.Fprintf(hostLockOutput, "This teardown is recorded as request %s.\n", p.request.ID)
	}
	return nil
}

func (p *printedRemoval) write() error {
	if err := p.journal.Note(p.request); err != nil {
		return fmt.Errorf("record the teardown: %w", err)
	}
	return nil
}

func (p *printedRemoval) note(kind, name string, state host.ResourceState, detail string) error {
	i := slices.IndexFunc(p.request.Resources, func(r coordination.RequestResource) bool { return r.Kind == kind && r.Name == name })
	if i < 0 {
		return nil
	}
	p.request.Resources[i].State, p.request.Resources[i].Detail = string(state), detail
	return p.write()
}

// finish records how the teardown ended, if it is recorded.
func (p *printedRemoval) finish(err error) error {
	if p.journal == nil {
		return err
	}
	p.request.Phase, p.request.Outcome = coordination.PhaseFinished, coordination.OutcomeSucceeded
	if err != nil {
		p.request.Outcome = coordination.OutcomeFailed
	}
	if slices.ContainsFunc(p.request.Resources, func(r coordination.RequestResource) bool { return r.State == string(host.ResourceUnknown) }) {
		p.request.Outcome = coordination.OutcomeUnknown
	}
	return errors.Join(err, p.write())
}
