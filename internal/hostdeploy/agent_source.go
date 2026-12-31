package hostdeploy

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

// While an agent's source is held, only a signed-in person's own Plan or Apply
// evaluates it with variables. Whatever else asks for it is refused, or goes
// without evaluating it. An apply of theirs that succeeds ends the hold.
//
// A stack whose repository was given another address, branch or folder is held in
// the same way, and so is one whose files were restored or whose proposal was
// accepted: ErrMovedSource, ErrRestoredSource and ErrProposedSource are
// ErrAgentSource.

// These are ErrAgentSource for a stack that is not held for an agent's draft.
var (
	ErrMovedSource    error = alsoError{Named("repository_moved", NewNotSent("this stack's repository has another address, branch or folder, and nobody has applied a plan of the stack since; open the stack and press Plan")), ErrAgentSource}
	ErrRestoredSource error = alsoError{Named("source_restored", NewNotSent("an earlier version of this stack's files was restored, and nobody has applied a plan of it yet; open the stack and press Plan")), ErrAgentSource}
	ErrProposedSource error = alsoError{Named("source_proposed", NewNotSent("a proposed change to this stack's files was accepted, and nobody has applied a plan of it yet; open the stack and press Plan")), ErrAgentSource}
)

var (
	// ErrAgentSource refuses automation, runs and tokens. Nothing was sent.
	ErrAgentSource = Named("agent_source_not_planned", NewNotSent("an agent wrote this stack's source, and nobody has applied a plan of it yet; open the stack and press Plan"))
	// ErrAgentSourceUnknown refuses them while the mark cannot be read.
	ErrAgentSourceUnknown = Named("agent_source_unknown", NewNotSent("whether an agent wrote this stack's source cannot be read, so nothing deploys it on its own"))
)

// sourceHolds are the refusals while a stack's source is held from automation,
// the last while that cannot be told. All before ErrAgentSource are that too, so
// they stand before it.
var sourceHolds = []error{ErrMovedSource, ErrRestoredSource, ErrProposedSource, ErrAgentSource, ErrAgentSourceUnknown}

// SourceHolds are the reason codes of the holds. Whatever says why something did
// not run has words for each of them.
func SourceHolds() (codes []string) {
	for _, held := range sourceHolds {
		codes = append(codes, WordOf(held, false))
	}
	return codes
}

// SourceHold reports one of [SourceHolds].
func SourceHold(code string) bool { return slices.Contains(SourceHolds(), code) }

// AgentSources is what the service asks of the stack store.
type AgentSources interface {
	AgentUnseen(stack store.StackID) (bool, error)
	SourceMoved(stack store.StackID) (bool, error)
	SourceRestored(stack store.StackID) (bool, error)
	SourceProposed(stack store.StackID) (bool, error)
	AgentSourceSeen(stack store.StackID, through time.Time) error
}

// AgentSourceHeld is ErrAgentSource for a stack whose source an agent wrote and
// nobody has applied a plan of, and ErrAgentSourceUnknown when that cannot be
// told.
func (s *Service) AgentSourceHeld(stack store.StackID) error {
	unseen, err := s.Agents.AgentUnseen(stack)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", ErrAgentSourceUnknown, err)
	case unseen:
		if moved, _ := s.Agents.SourceMoved(stack); moved {
			return ErrMovedSource
		}
		if restored, _ := s.Agents.SourceRestored(stack); restored {
			return ErrRestoredSource
		}
		if proposed, _ := s.Agents.SourceProposed(stack); proposed {
			return ErrProposedSource
		}
		return ErrAgentSource
	}
	return nil
}

// HeldReason is the reason code of either refusal, or of one over a move, and its
// words, or "" for another error.
func HeldReason(err error) (code, words string) {
	for _, held := range append(slices.Clip(sourceHolds), ErrStackMoving, ErrMoveUnread) {
		if errors.Is(err, held) {
			return WordOf(held, false), held.Error()
		}
	}
	return "", ""
}

func isHeld(err error) bool {
	return errors.Is(err, ErrAgentSource) || errors.Is(err, ErrAgentSourceUnknown)
}

// mayEvaluate refuses in while its stack is held, unless a person pressed Plan.
func (s *Service) mayEvaluate(ctx context.Context, in PlanInput) error {
	if in.Seen && personHere(ctx) {
		return nil
	}
	return s.AgentSourceHeld(in.Stack)
}

// deletes reports a down of all of the stack whose name a person typed to
// delete it.
func (in *PlanInput) deletes(action Action) bool {
	return action == ActionDown && !in.scoped() && in.Confirm != "" && in.Confirm == in.name
}

// byLabels reports a request that may go by the stack's labels while its source
// is held, which evaluates nothing: a person's stop or removal of all of it, and
// its deletion.
func (in *PlanInput) byLabels(ctx context.Context) bool {
	return !NeedsProject(in.Action) && in.Action != ActionRecover && !in.scoped() && (personHere(ctx) || in.deletes(in.Action))
}

// agentSource refuses to send rec without a person who saw it. seen is
// ApplyInput.Seen.
func (s *Service) agentSource(ctx context.Context, rec *Record, seen bool) error {
	// Neither a recover, a run of what is deployed nor one by the stack's labels
	// has anything of the source.
	if rec.ActionName() == ActionRecover || rec.RunsDeployed() || rec.Fallback != "" || (seen && personHere(ctx)) {
		return nil
	}
	held := s.AgentSourceHeld(rec.StackID)
	if held == nil && rec.AgentSource {
		return ErrAgentSource
	}
	return held
}

// heldRequirements are the secret files the stack's held source asks for, as far
// as Confined can tell. A typed value has to be on the host before a person can
// plan the stack at all.
func (s *Service) heldRequirements(ctx context.Context, stack store.StackID, held error) ([]secretfiles.Requirement, error) {
	if s.Confined == nil {
		return nil, held
	}
	return s.Confined(ctx, stack)
}

// personHere reports a person who is signed in, not a token of theirs.
func personHere(ctx context.Context) bool {
	_, token, ok := auth.Who(ctx)
	return ok && !token
}

// settleAgentSource ends the hold once a person's apply of all of the stack's
// own source has succeeded, however late that was learned, if the stack still has
// that source. Whatever was changed since, nobody has planned.
func (s *Service) settleAgentSource(r *Record) {
	if r.ArchiveDigest == "" || !r.AppliedByPerson || !deployedAll(r) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), PlanAnswerTimeout)
	defer cancel()
	if err := s.stillItsFiles(ctx, r); err != nil {
		if !errors.Is(err, ErrFilesChanged) {
			log.Print("Whether a stack still has the source a person deployed could not be read; if an agent wrote it, it is still not deployed on its own")
		}
		return
	}
	if err := s.Agents.AgentSourceSeen(r.StackID, r.ReadAt); err != nil {
		log.Print("That a person deployed an agent's source could not be saved; the stack is still not deployed on its own")
	}
}
