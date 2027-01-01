package agents

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/store"
)

// What a person whose line lets them propose does with a stack's files. Only
// pages call it, after [auth.ProposingPerson] has said who they are; it is off
// for no switch of the agents'. It covers the files of a workspace stack and
// nothing else: not its variables, its main file or a new stack. A person's
// files are checked as an agent's are, and are never planned: a plan of files
// nobody accepted shows what the host would read.

var (
	// ErrNoLevel is the answer once the person's line is gone, or they are
	// disabled.
	ErrNoLevel  = &Problem{409, "they no longer have Propose for this stack; discard the proposal"}
	ErrNotYours = &Problem{403, "you no longer have Propose for this stack"}
	// ErrAccessUnread answers the author and the owner while it cannot be told
	// which of the two above holds.
	ErrAccessUnread  = &Problem{503, "access cannot be read right now, so nothing was changed"}
	ErrPersonGit     = &Problem{409, "this stack's files come from Git, so a change belongs in its repository"}
	ErrFilesChanged  = &Problem{409, "the stack's files changed since you opened them; reload the page"}
	ErrNothing       = &Problem{409, "nothing is changed"}
	ErrNoProposal    = &Problem{404, "there is nothing to take back; it may have been accepted or discarded"}
	errChecking      = &Problem{429, "a check of yours is already running; wait for its answer"}
	errTooOften      = &Problem{429, "too many requests; wait a moment"}
	errOneLine       = &Problem{400, "the note is one line"}
	errPersonDrafted = &Problem{503, "the proposal cannot be read or saved right now"}
)

// Source is a workspace stack's files as they are.
type Source struct {
	Entrypoint string
	Files      map[string]string
	// Digest names these files. A change made from them says it.
	Digest string
}

// Change is what a person sends: the text of the files they give another text,
// and of new ones.
type Change struct {
	Files map[string]string
	Note  string
	// Base is the Digest of the files it was written from.
	Base string
}

// PersonSource reads the files that a person's change is written over.
func (s *Service) PersonSource(ctx context.Context, id store.StackID) (Source, error) {
	unlock, err := s.locked(ctx, id)
	if err != nil {
		return Source{}, err
	}
	defer unlock()
	_, out, err := s.personSource(id)
	return out, err
}

// personSource is PersonSource for one who holds the stack.
func (s *Service) personSource(id store.StackID) (*store.Stack, Source, error) {
	st, err := s.Stacks.Get(id)
	if errors.Is(err, store.ErrStackNotFound) {
		return nil, Source{}, ErrNoStack
	}
	if err != nil {
		return nil, Source{}, errUnavailable
	}
	if st.Git != nil {
		return nil, Source{}, ErrPersonGit
	}
	files, err := s.source(st)
	if err != nil {
		return nil, Source{}, err
	}
	entrypoint := st.EffectiveEntrypoint()
	return st, Source{entrypoint, files, drafts.SourceDigest(entrypoint, files)}, nil
}

// personChange lays what was sent over the stack's files. The caller holds the
// stack. A file sent with the text it has is left out, whatever the line ends.
func (s *Service) personChange(id store.StackID, handle string, in Change) (proposal, error) {
	note := strings.TrimSpace(in.Note)
	if strings.ContainsAny(note, "\r\n") {
		return proposal{}, errOneLine
	}
	st, now, err := s.personSource(id)
	if err != nil {
		return proposal{}, err
	}
	if in.Base != now.Digest {
		return proposal{}, ErrFilesChanged
	}
	lf := func(text string) string { return strings.ReplaceAll(text, "\r\n", "\n") }
	changed := map[string]string{}
	for name, text := range in.Files {
		old, was := now.Files[name]
		text = lf(text)
		if was && lf(old) == text {
			continue
		}
		if strings.Contains(old, "\r\n") {
			text = strings.ReplaceAll(text, "\n", "\r\n")
		}
		changed[name] = text
	}
	if len(changed) == 0 {
		return proposal{}, ErrNothing
	}
	d := drafts.Draft{Stack: st.Name, StackID: st.ID, Host: st.Host, Made: Identity(st), Base: now.Digest,
		Files: changed, Note: note, Author: handle, AuthorID: handle, Maker: handle}
	if err := d.Check(); err != nil {
		return proposal{}, personProblem(err)
	}
	return proposal{Draft: d, stack: st, entrypoint: now.Entrypoint, source: now.Files}, nil
}

// may is whether the person may propose for the stack now. Where that cannot be
// told it is ErrAccessUnread, and where nothing tells it, no.
func (s *Service) may(handle string, id store.StackID, made time.Time) (bool, error) {
	if s.MayPropose == nil {
		return false, nil
	}
	may, err := s.MayPropose(handle, id, made)
	if err != nil {
		return false, ErrAccessUnread
	}
	return may, nil
}

// still is nil while the person may propose for the stack of d.
func (s *Service) still(handle string, id store.StackID, made time.Time) func() error {
	return func() error {
		may, err := s.may(handle, id, made)
		if err == nil && !may {
			return ErrNotYours
		}
		return err
	}
}

// stillMay is nil for a token's draft, and for a person's while its author may
// propose. It is ErrNoLevel once they may not.
func (s *Service) stillMay(d drafts.Draft) error {
	handle, person := d.Person()
	if !person {
		return nil
	}
	made, err := time.Parse(time.RFC3339Nano, d.Made)
	if err != nil {
		return ErrNoLevel
	}
	may, err := s.may(handle, d.StackID, made)
	if err == nil && !may {
		return ErrNoLevel
	}
	return err
}

// ProposeChange keeps the person's change as their one draft for the stack. It
// saves nothing to the stack, which is held until the draft is kept, so that an
// accept of their earlier draft is all before or all after this.
func (s *Service) ProposeChange(ctx context.Context, handle string, id store.StackID, in Change) (drafts.Draft, error) {
	if s.limits.call(handle) != nil {
		return drafts.Draft{}, errTooOften
	}
	unlock, err := s.locked(ctx, id)
	if err != nil {
		return drafts.Draft{}, err
	}
	defer unlock()
	got, err := s.personChange(id, handle, in)
	if err != nil {
		return drafts.Draft{}, err
	}
	saved, err := s.Drafts.Propose(got.Draft, s.still(handle, id, got.stack.CreatedAt))
	if err != nil {
		return drafts.Draft{}, personProblem(err)
	}
	return saved, nil
}

// CheckChange evaluates a change without keeping it, as an agent's check does
// for a token that may not read variables' values.
func (s *Service) CheckChange(ctx context.Context, handle string, id store.StackID, in Change) (*CheckAnswer, error) {
	release, err := s.limits.heavy(handle)
	if errors.Is(err, ErrBusyAgent) {
		return nil, errChecking
	}
	if err != nil {
		return nil, errTooOften
	}
	defer release()
	unlock, err := s.locked(ctx, id)
	if err != nil {
		return nil, err
	}
	got, err := s.personChange(id, handle, in)
	unlock()
	if err != nil {
		return nil, err
	}
	leave, err := s.turn.enter(ctx, false)
	if err != nil {
		return nil, err
	}
	defer leave()
	// Asked after the wait: a line may be gone by now.
	if err := s.still(handle, id, got.stack.CreatedAt)(); err != nil {
		return nil, err
	}
	c, err := s.check(ctx, got, false)
	if err != nil {
		return nil, err
	}
	return checkAnswer(c), nil
}

// OwnDraft is the person's open draft for this very stack, or nil.
func (s *Service) OwnDraft(handle string, st *store.Stack) (*drafts.Draft, error) {
	live, _, err := s.Drafts.List()
	if err != nil {
		return nil, errPersonDrafted
	}
	for _, d := range live {
		if who, person := d.Person(); person && who == handle && d.StackID == st.ID && d.Made == Identity(st) {
			return &d, nil
		}
	}
	return nil, nil
}

// WithdrawChange removes the person's own draft for the stack made then.
func (s *Service) WithdrawChange(handle string, id store.StackID, made time.Time) error {
	if s.limits.call(handle) != nil {
		return errTooOften
	}
	err := s.Drafts.Withdraw(handle, id, s.still(handle, id, made))
	if errors.Is(err, drafts.ErrNotFound) {
		return ErrNoProposal
	}
	if err != nil {
		return personProblem(err)
	}
	return nil
}

func personProblem(err error) error {
	var input *drafts.InputError
	var p *Problem
	switch {
	case errors.As(err, &p):
		return p
	case errors.As(err, &input):
		return &Problem{400, input.Why}
	case errors.Is(err, drafts.ErrFull):
		return &Problem{409, "too many changes are waiting; an owner has to look at them first"}
	}
	return errPersonDrafted
}
