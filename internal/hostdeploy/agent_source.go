package hostdeploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"time"

	"github.com/umayr/brine/internal/auth"
)

// Source an agent wrote is deployed only by a person who has its plan before
// them. Until one has applied it, whatever else would deploy the stack is
// refused, before anything of the source is evaluated.

var (
	// ErrAgentSource refuses automation, runs and tokens. Nothing was sent.
	ErrAgentSource = errors.New("an agent wrote this stack's source, and nobody has applied a plan of it yet; open the stack and press Plan")
	// ErrAgentSourceUnknown refuses them while the mark cannot be read.
	ErrAgentSourceUnknown = errors.New("whether an agent wrote this stack's source cannot be read, so nothing deploys it on its own")
)

// AgentSources is what the service asks of the stack store.
type AgentSources interface {
	AgentUnseen(stack string) (bool, error)
	AgentSourceSeen(stack string, through time.Time) error
}

// AgentSourceHeld is ErrAgentSource for a stack whose source an agent wrote and
// nobody has applied a plan of, and ErrAgentSourceUnknown when that cannot be
// told.
func (s *Service) AgentSourceHeld(stack string) error {
	if s.Agents == nil {
		return nil
	}
	unseen, err := s.Agents.AgentUnseen(stack)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", ErrAgentSourceUnknown, err)
	case unseen:
		return ErrAgentSource
	}
	return nil
}

// runsSource reports whether the action takes more from the stack's source than
// which containers are its own.
func runsSource(action string) bool { return action != ActionStop && action != ActionRecover }

// agentSource refuses to send rec without a person who saw it. seen is
// ApplyInput.Seen.
func (s *Service) agentSource(ctx context.Context, rec *Record, seen bool) error {
	// One by the stack's labels has nothing of the source.
	if !runsSource(rec.ActionName()) || rec.Fallback != "" || (seen && personHere(ctx)) {
		return nil
	}
	if rec.AgentSource {
		return ErrAgentSource
	}
	return s.AgentSourceHeld(rec.Stack)
}

// withoutSource makes in a request that cannot take the project, so that a down
// goes by the stack's labels.
func withoutSource(in *PlanInput) {
	in.Source.Archive = func() (io.ReadCloser, error) { return nil, ErrAgentSource }
}

// personHere reports a person who is signed in, not a token of theirs.
func personHere(ctx context.Context) bool {
	_, token, ok := auth.Who(ctx)
	return ok && !token
}

// agentSourceSeen ends the mark once a person applied rec, which deploys all of
// the stack's own source.
func (s *Service) agentSourceSeen(ctx context.Context, rec *Record, seen bool) {
	if s.Agents == nil || !seen || !personHere(ctx) || !IsDeploy(rec.ActionName()) || rec.GoBack != "" || rec.Base != "" || rec.ReadAt.IsZero() {
		return
	}
	if err := s.Agents.AgentSourceSeen(rec.Stack, rec.ReadAt); err != nil {
		log.Print("That a person applied a plan of an agent's source could not be saved; the stack is still not deployed on its own")
	}
}
