package agents

import (
	"context"
	"errors"
	"log"
	"maps"
	"slices"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// What a person does with a draft. Only pages for a signed-in owner call this;
// no token reaches it.

// Review is a draft as a person sees it.
type Review struct {
	drafts.Draft
	Digest     string
	Entrypoint string
	// Before and After are the stack's files now and once accepted.
	Before, After map[string]string
	// Blocked is why it cannot be accepted, or nil. Before is then what could be
	// read, which may be nothing.
	Blocked error
}

// Review reads a draft and the source it would change.
func (s *Service) Review(ctx context.Context, id string) (*Review, error) {
	d, err := s.Drafts.Get(id)
	if err != nil {
		return nil, err
	}
	out := &Review{Draft: d, Digest: d.Digest()}
	got, err := s.open(ctx, d)
	out.Blocked, out.Entrypoint, out.Before, out.After = err, got.entrypoint, got.source, got.files()
	return out, nil
}

// Findings are what checking and planning a draft say, for a person.
type Findings struct {
	host.Validation
	NotGiven, NotSet []string
	// Asks are what the draft asks of the host that the stack's files do not
	// yet. Compared is false when those could not be evaluated, and Asks is
	// then everything the draft asks for.
	Asks     []host.Need
	Compared bool
	// Unclear are the places in the draft that do not say what they read, and
	// that the stack's files do not have.
	Unclear []drafts.Unclear
	// Plan is nil when the host planned nothing, and PlanErr is then why, unless
	// the recipe is not valid.
	Plan    *agentapi.DeployPlan
	PlanErr error
}

// Findings checks and plans a draft with the variables' own values. digest is
// that of what the person sees; it is refused when the draft is another one by
// now.
func (s *Service) Findings(ctx context.Context, id, digest string) (*Findings, error) {
	d, err := s.Drafts.Get(id)
	if err != nil {
		return nil, err
	}
	if d.Digest() != digest {
		return nil, drafts.ErrChanged
	}
	got, err := s.open(ctx, d)
	if err != nil {
		return nil, err
	}
	leave, err := s.people.enter(ctx)
	if err != nil {
		return nil, err
	}
	defer leave()
	c, err := s.check(ctx, got, true)
	if err != nil {
		return nil, err
	}
	out := &Findings{Validation: c.Validation, NotGiven: c.notGiven, NotSet: c.notSet, Unclear: drafts.Unclears(got.files())}
	for _, u := range drafts.Unclears(got.source) {
		if i := slices.Index(out.Unclear, u); i >= 0 {
			out.Unclear = slices.Delete(out.Unclear, i, i+1)
		}
	}
	if !c.Valid {
		return out, nil
	}
	out.Asks, out.Compared = c.Needs, d.New
	if !d.New {
		saved := got
		saved.Draft.Files = nil
		if now, err := s.check(ctx, saved, true); err == nil && now.Valid {
			out.Compared = true
			out.Asks = slices.DeleteFunc(slices.Clone(c.Needs), func(n host.Need) bool { return slices.Contains(now.Needs, n) })
		}
	}
	out.Plan, out.PlanErr = s.plan(ctx, got, c.given)
	return out, nil
}

// PlanProblem is why a draft was not planned, for a person.
func PlanProblem(err error) (why, detail string) {
	why, detail = refusal(err)
	var refused *hostdeploy.Refused
	if errors.As(err, &refused) {
		return "the host refused the plan", refused.Refusal.GetDetail()
	}
	return why, detail
}

// Accept saves a draft as the stack's source, as if by had typed it, and removes
// the draft. digest is that of what they reviewed. It is refused when the draft
// or the stack's files changed since. saved is called while the stack is still
// held. Nothing is deployed.
func (s *Service) Accept(ctx context.Context, id, digest, by string, saved func(stack string)) error {
	d, err := s.Drafts.Get(id)
	if err != nil {
		return err
	}
	// The stack's lock comes before the drafts' own, here and everywhere.
	unlock, err := s.locked(ctx, d.Stack)
	if err != nil {
		return err
	}
	defer unlock()
	return s.Drafts.Accept(id, digest, func(d drafts.Draft) error {
		var err error
		if d.New {
			err = s.create(d, by)
		} else {
			err = s.replace(d, by)
		}
		if err == nil {
			saved(d.Stack)
		}
		return err
	})
}

var errNotSaved = &Problem{500, "the draft could not be saved, so nothing changed"}

// recordAuthors names whoever accepts a draft and whoever made the token that
// wrote it as authors of the change, so that neither is the second person who
// approves deploying it.
func (s *Service) recordAuthors(d drafts.Draft, by string) error {
	return errors.Join(s.Stacks.RecordChange(d.Stack, by), s.Stacks.RecordChange(d.Stack, d.Maker))
}

func (s *Service) create(d drafts.Draft, by string) error {
	if err := s.nameFree(d.Stack); err != nil {
		return err
	}
	creator, ok := s.Stacks.(store.FilesCreator)
	if !ok {
		return errNotSaved
	}
	if _, err := creator.CreateFiles(d.Stack, drafts.Entrypoint, d.Files); err != nil {
		return &Problem{409, "the stack could not be made: " + err.Error()}
	}
	if s.recordAuthors(d, by) != nil {
		if s.Stacks.Delete(d.Stack) != nil {
			return &Problem{500, "the stack was made, but who made it could not be saved"}
		}
		return errNotSaved
	}
	return nil
}

func (s *Service) replace(d drafts.Draft, by string) error {
	st, source, err := s.current(d.Stack, d.Made)
	if err != nil {
		return err
	}
	entrypoint := st.EffectiveEntrypoint()
	if drafts.SourceDigest(entrypoint, source) != d.Base {
		return ErrSourceChanged
	}
	// Before and after, as every save does: see web's changing.
	if s.recordAuthors(d, by) != nil {
		return errNotSaved
	}
	// The entrypoint last, so that it never names a file that is not there yet.
	names := slices.Sorted(maps.Keys(d.Files))
	if i := slices.Index(names, entrypoint); i >= 0 {
		names = append(slices.Delete(names, i, i+1), entrypoint)
	}
	for i, name := range names {
		err := s.Stacks.WriteFile(d.Stack, name, d.Files[name])
		if err == nil {
			continue
		}
		for _, written := range slices.Backward(names[:i+1]) {
			if s.restore(d.Stack, written, source) != nil {
				return &Problem{500, "the draft was only partly saved: look at the stack's files before you plan them"}
			}
		}
		return &Problem{409, name + " could not be saved, so nothing changed: " + err.Error()}
	}
	if s.recordAuthors(d, by) != nil {
		log.Print("Who changed a stack could not be saved again after a draft was accepted")
	}
	return nil
}

// restore puts one file back as it was in source.
func (s *Service) restore(stack, name string, source map[string]string) error {
	text, was := source[name]
	now, err := s.Stacks.ReadSourceFile(stack, name)
	switch {
	case err == nil && was && now == text, err != nil && !was:
		return nil // it was not written
	case !was:
		return s.Stacks.DeleteFile(stack, name)
	case store.IsBinary([]byte(text)):
		if files, ok := s.Stacks.(store.BinaryFiles); ok {
			return files.WriteFileBytes(stack, name, []byte(text))
		}
		return errNotSaved
	}
	return s.Stacks.WriteFile(stack, name, text)
}
