package agents

import (
	"cmp"
	"context"
	"errors"
	"log"
	"maps"
	"slices"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/history"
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
	// Marks are the lines to look at in the files the draft changes, and
	// NotGiven the names of variables it reads that the stack's saved files do
	// not. Both come from the text alone, whatever checking the draft finds.
	Marks    []drafts.Mark
	NotGiven []string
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
	// The digest is of the draft as it was saved, so a rename is no change of it.
	digest := d.Digest()
	d = s.Named(d)
	out := &Review{Draft: d, Digest: digest}
	got, err := s.open(ctx, d)
	out.Blocked, out.Entrypoint, out.Before, out.After = err, got.entrypoint, got.source, got.files()
	var changed []string
	for name, text := range out.After {
		if old, was := out.Before[name]; !was || old != text {
			changed = append(changed, name)
		}
	}
	out.Marks = drafts.Marks(out.After, changed)
	saved := drafts.Reads(out.Before)
	out.NotGiven = shortNames(slices.DeleteFunc(drafts.Reads(out.After), func(name string) bool { return slices.Contains(saved, name) }))
	return out, nil
}

// Findings are what checking and planning a draft say, for a person.
type Findings struct {
	host.Validation
	NotSet []string
	// Asks are what the draft asks of the host that the stack's files do not
	// yet. Compared is false when those could not be evaluated, or an agent wrote
	// them and no person has deployed them, and Asks is then everything the draft
	// asks for.
	Asks     []host.Need
	Compared bool
	// Logins names, for each image in Asks that a deploy would pull with a saved
	// login, its registry. LoginsErr is why that is not known. No agent is told.
	Logins    map[string]string
	LoginsErr error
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
	d = s.Named(d)
	got, err := s.open(ctx, d)
	if err != nil {
		return nil, err
	}
	leave, err := s.turn.enter(ctx, true)
	if err != nil {
		return nil, err
	}
	defer leave()
	c, err := s.check(ctx, got, true)
	if err != nil {
		return nil, err
	}
	out := &Findings{Validation: c.Validation, NotSet: c.notSet}
	if !c.Valid {
		return out, nil
	}
	out.Asks, out.Compared = c.Needs, d.New
	// Nothing evaluates files that an agent wrote and no person has deployed.
	if held, err := s.Stacks.AgentUnseen(d.StackID); !d.New && err == nil && !held {
		saved := got
		saved.Draft.Files = nil
		if now, err := s.check(ctx, saved, true); err == nil && now.Valid {
			out.Compared = true
			out.Asks = slices.DeleteFunc(slices.Clone(c.Needs), func(n host.Need) bool { return slices.Contains(now.Needs, n) })
		}
	}
	out.Plan, out.PlanErr = s.plan(ctx, got, c.given)
	var images []string
	for _, n := range out.Asks {
		if n.Kind == host.NeedImage {
			images = append(images, n.Value)
		}
	}
	if hosts, where, err := s.deploy(cmp.Or(got.stack, &store.Stack{Name: got.Stack, Host: got.Host})); err == nil && len(images) > 0 {
		out.Logins, out.LoginsErr = hosts.LoginRegistries(ctx, where, images)
	}
	return out, nil
}

// PlanProblem is why a draft was not planned, for a person.
func PlanProblem(err error) (why, detail string) {
	why, detail = refusal(err)
	if refused, ok := errors.AsType[*hostdeploy.Refused](err); ok {
		return "the host refused the plan", refused.Refusal.GetDetail()
	}
	return why, detail
}

// Accept saves a draft as the stack's source, as if by had typed it, and removes
// the draft. digest is that of what they reviewed. It is refused when the draft
// or the stack's files changed since. saved is called while the stack is still
// held. Nothing is deployed.
func (s *Service) Accept(ctx context.Context, id, digest, by string, saved func(stack store.StackID)) error {
	d, err := s.Drafts.Get(id)
	if err != nil {
		return err
	}
	if !d.New {
		// The stack's lock comes before the drafts' own, here and everywhere.
		// A new stack has none yet: the store gives its name out once.
		unlock, err := s.locked(ctx, d.StackID)
		if err != nil {
			return err
		}
		defer unlock()
		if hosts := s.Deploy(); hosts != nil {
			if err := hosts.NotMoving(ctx, d.StackID); err != nil {
				return &Problem{409, err.Error()}
			}
		}
	}
	return s.Drafts.Accept(id, digest, func(d drafts.Draft) error {
		d = s.Named(d)
		if err := s.stillMay(d); err != nil {
			return err
		}
		var err error
		if d.New {
			err = s.create(ctx, &d, by)
		} else {
			err = s.replace(ctx, d, by)
		}
		if err == nil {
			saved(d.StackID)
		}
		return err
	})
}

var errNotSaved = &Problem{500, "the draft could not be saved, so nothing changed"}

// recordAuthors names whoever accepts a draft and its maker, who is the person
// who proposed it or made the token that wrote it, as authors of the change.
// Neither is the second person who approves an automatic plan of it, or a
// token's. A plan that a person made is another's to apply, an author's too:
// what is refused of it is applying their own plan.
func (s *Service) recordAuthors(d drafts.Draft, by string) error {
	return errors.Join(s.Stacks.RecordChange(d.StackID, by), s.Stacks.RecordChange(d.StackID, d.Maker))
}

func (s *Service) create(ctx context.Context, d *drafts.Draft, by string) error {
	if err := s.nameFree(d.Host, d.Stack); err != nil {
		return err
	}
	made, err := s.Stacks.CreateAgentFiles(d.Host, d.Stack, drafts.Entrypoint, d.Files)
	if err != nil {
		return &Problem{409, "the stack could not be made: " + err.Error()}
	}
	d.StackID = made.ID
	if s.recordAuthors(*d, by) != nil {
		if s.Stacks.Delete(d.StackID) != nil {
			return &Problem{500, "the stack was made, but who made it could not be saved"}
		}
		return errNotSaved
	}
	s.Versions.Saved(ctx, d.StackID, by, history.Agent)
	return nil
}

func (s *Service) replace(ctx context.Context, d drafts.Draft, by string) error {
	st, source, err := s.current(d.StackID, d.Made)
	if err != nil {
		return err
	}
	entrypoint := st.EffectiveEntrypoint()
	if drafts.SourceDigest(entrypoint, source) != d.Base {
		return ErrSourceChanged
	}
	// Before and after, as every save does: see web's changing. The mark comes
	// first, so that these files are never there without it.
	before, err := s.Stacks.SourceDigest(d.StackID)
	if err != nil {
		return errNotSaved
	}
	// A person's proposal is held from automation as an agent's draft is, and is
	// theirs in History, accepted by whoever that was.
	mark, version := s.Stacks.MarkAgentSource, history.Version{By: by, How: history.Agent}
	if author, person := d.Person(); person {
		mark, version = s.Stacks.MarkProposed, history.Version{By: author, How: history.Proposed, AcceptedBy: by}
	}
	record := func() error {
		return errors.Join(mark(d.StackID, before), s.recordAuthors(d, by))
	}
	if record() != nil {
		return errNotSaved
	}
	s.Versions.Saved(ctx, d.StackID, "", history.Outside)
	defer func() { s.Versions.SavedAs(ctx, d.StackID, version) }()
	maps.Copy(source, d.Files)
	switch err := s.Stacks.ReplaceFiles(d.StackID, entrypoint, source); {
	case errors.Is(err, store.ErrPartlyReplaced):
		return &Problem{500, "the draft was only partly saved: look at the stack's files before you plan them"}
	case err != nil:
		return &Problem{409, "the draft could not be saved, so nothing changed: " + err.Error()}
	}
	if record() != nil {
		log.Print("Who changed a stack could not be saved again after a draft was accepted")
	}
	return nil
}
