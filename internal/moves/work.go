package moves

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
)

const (
	// What passes by itself is tried again after firstPause, and then less and
	// less often. A host that is away costs a look at Brine's own list.
	firstPause = 2 * time.Second
	lastPause  = 30 * time.Second
	// quiet is how long a host may be away before a person is told.
	quiet = 10 * time.Minute
	// maxTries is how often one copy is begun before a person is asked.
	maxTries = 5
)

// start has a worker go on with the stack's move, if there is something to do
// and none yet. The caller holds s.mu.
func (s *Service) start(stack string) {
	if s.life.Err() != nil || !s.all[stack].works() || s.working[stack] != nil {
		return
	}
	s.working[stack] = func() {}
	s.live[stack] = &Live{}
	s.wg.Go(func() { s.run(stack) })
}

// run works through the steps until the move has ended or waits for a person.
func (s *Service) run(stack string) {
	pause := firstPause
	var since time.Time // the first of the failures without a success between
	told := false
	for {
		s.mu.Lock()
		if s.life.Err() != nil || !s.all[stack].works() {
			delete(s.working, stack)
			delete(s.live, stack)
			s.mu.Unlock()
			return
		}
		m := s.all[stack].clone()
		ctx, interrupt := context.WithCancel(s.life)
		s.working[stack] = interrupt
		behind := s.behind(&m)
		s.live[stack].Behind = behind
		changed := s.changed
		s.mu.Unlock()
		if behind != "" {
			select {
			case <-changed:
			case <-ctx.Done():
			}
			interrupt()
			continue
		}
		err := s.step(ctx, m)
		interrupted := ctx.Err() != nil
		interrupt()
		if err != nil && !interrupted && !errors.Is(err, errChanged) && !passing(err) {
			why := m.reasonOf(err)
			// Not saved is not stopped, and passes like any other trouble.
			if err = s.advance(m, func(m *Move) { s.halt(m, why) }); err == nil {
				s.tell(m, why)
				continue
			}
		}
		switch {
		case err == nil:
			pause, since, told = firstPause, time.Time{}, false
			s.well(stack)
			s.tell(m, nil)
			continue
		case interrupted, errors.Is(err, errChanged):
			continue // the record says what is next
		default:
			changed := s.trouble(stack, m.trouble(err))
			if now := s.now(); since.IsZero() {
				since = now
			} else if m.Active() && !told && now.Sub(since) > quiet {
				told = true
				s.tell(m, &Reason{Code: "no_progress", Detail: m.trouble(err) + ", and the move cannot go on until that is over"})
			}
			select {
			case <-time.After(pause):
			case <-s.life.Done():
			case <-changed:
			}
			pause = min(2*pause, lastPause)
		}
	}
}

// trouble shows why the step is tried again. What it returns is closed at the
// next change of any move.
func (s *Service) trouble(stack, words string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	*s.live[stack] = Live{Trouble: words}
	return s.changed
}

// well takes that back.
func (s *Service) well(stack string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.live[stack]; l != nil {
		l.Trouble = ""
	}
}

// halt stops m for why: before the down nothing has changed, so it is over.
func (s *Service) halt(m *Move, why *Reason) {
	m.Why = why
	for i := range m.Items {
		if why.Code == "copy_differs" && m.Items[i].State == "written" {
			m.Items[i].State = "waiting" // the new host has thrown it away
		}
	}
	if m.State == Moving && !reached(*m, Down) {
		m.State, m.Ended = Refused, s.now().UTC()
	}
}

// tell reports the step that m was at, once it is over.
func (s *Service) tell(m Move, why *Reason) {
	step := m.Step
	switch m.State {
	case Cancelling:
		step = "cancel"
	case Cancelled:
		step = "clean_up"
	case Moving:
		s.mu.Lock()
		now := s.all[m.Stack]
		same := now != nil && now.ID == m.ID && now.State == m.State && now.Step == m.Step
		s.mu.Unlock()
		if same && why == nil { // one more item copied
			return
		}
	}
	s.work.Tell(m, step, why)
}

// behind is the stack of a move that began before m and has a host of it.
// A host takes part in one move at a time. The caller holds s.mu.
func (s *Service) behind(m *Move) string {
	if m.State != Moving && m.State != Returning {
		return ""
	}
	first := ""
	var at time.Time
	for stack, o := range s.all {
		if stack == m.Stack || !o.Active() || !o.Turn.Before(m.Turn) && (!o.Turn.Equal(m.Turn) || stack > m.Stack) {
			continue
		}
		shared := o.From.ID == m.From.ID || o.From.ID == m.To.ID || o.To.ID == m.From.ID || o.To.ID == m.To.ID
		if shared && (first == "" || o.Turn.Before(at)) {
			first, at = stack, o.Turn
		}
	}
	return first
}

// step does what is next of m and saves it.
func (s *Service) step(ctx context.Context, m Move) error {
	switch m.State {
	case Cancelling:
		return s.cancel(ctx, m)
	case Cancelled:
		return s.cleanUp(ctx, m)
	}
	switch m.Step {
	case Survey:
		return s.survey(ctx, m)
	case Check:
		return s.check(ctx, m)
	case Down:
		return s.down(ctx, m, m.From, func(m *Move) { m.Step, m.DownAt = Mark, s.now().UTC() })
	case Mark:
		return s.mark(ctx, m)
	case Copy:
		return s.copyItem(ctx, m)
	case Switch:
		return s.target(ctx, m, m.To, func(m *Move) { m.Step = Finish })
	case Finish:
		return s.finish(ctx, m)
	case BackDown:
		return s.backDown(ctx, m)
	case BackMark:
		return s.backMark(ctx, m)
	case BackSwitch:
		return s.target(ctx, m, m.From, func(m *Move) { m.Step = BackOpen })
	case BackOpen:
		if err := s.unmark(ctx, m.From.ID, m.Stack, m.ID); err != nil {
			return err
		}
		return s.advance(m, func(m *Move) { m.State, m.Ended = Returned, s.now().UTC() })
	case BackUndo:
		if err := s.unmark(ctx, m.To.ID, m.Stack, m.BackID); err != nil {
			return err
		}
		return s.advance(m, func(m *Move) { m.State, m.Step, m.Ended = Done, Finish, s.now().UTC() })
	}
	return &Reason{Code: "step_unknown", Detail: "a newer Brine wrote this record: it is at the step " + m.Step}
}

// survey reads the old host again, with the stack held: what would be copied
// must be what the person was shown.
func (s *Service) survey(ctx context.Context, m Move) error {
	survey, err := s.work.Survey(ctx, m, func(i *agentapi.MoveItem) { s.measuring(m.Stack, i) })
	if err != nil {
		return on(m.From.ID, err)
	}
	items := itemsOf(survey)
	if err := stopped(reasons(survey.GetReasons(), m.From)); err != nil {
		return err
	}
	if !slices.EqualFunc(items, m.Items, func(a, b Item) bool { return a.key() == b.key() }) {
		return &Reason{Code: "review_changed", Detail: "what the move would copy has changed since the review", Remedy: "review the move again"}
	}
	data, err := protojson.Marshal(survey)
	if err != nil {
		return err
	}
	return s.advance(m, func(m *Move) { m.Step, m.Items, m.Survey = Check, items, data })
}

func (s *Service) check(ctx context.Context, m Move) error {
	var survey agentapi.MoveSurvey
	if err := protojson.Unmarshal(m.Survey, &survey); err != nil {
		return &Reason{Code: "record_unreadable", Detail: "the record of what is to be copied cannot be read"}
	}
	target, err := s.work.Check(ctx, m, &survey)
	if err != nil {
		return on(m.To.ID, err)
	}
	if err := stopped(reasons(target.GetReasons(), m.To)); err != nil {
		return err
	}
	return s.advance(m, func(m *Move) { m.Step = Down })
}

// stopped is the first reason that is no warning, or nil.
func stopped(all []Reason) error {
	for _, r := range all {
		if !r.Warning {
			return &r
		}
	}
	return nil
}

// down takes the stack down on host with an ordinary request, whose ID is saved
// before it is sent, and goes on once that has succeeded.
func (s *Service) down(ctx context.Context, m Move, host Host, next func(*Move)) error {
	if m.Request != "" {
		s.well(m.Stack)
		rec, err := s.work.Settled(ctx, m.Stack, m.Request)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, hostdeploy.ErrNotFound), err == nil && (rec.State == hostdeploy.StateReviewed || rec.Fenced):
			// Saved and never sent, or it never arrived and no longer can.
		case err != nil:
			return err
		case rec.Outcome == hostdeploy.OutcomeSucceeded:
			return s.advance(m, func(m *Move) { m.Request = ""; next(m) })
		case rec.Unresolved():
			return &Reason{Code: "down_unknown", Host: host.Name, Detail: "whether the stack is down there is not known",
				Remedy: "open the stack's History, see what became of the down and acknowledge it, then go on here: Brine takes the stack down again"}
		default:
			return &Reason{Code: "down_failed", Host: host.Name, Detail: "the down did not succeed: " + string(rec.Outcome) + ", " + string(rec.Reason),
				Remedy: "see the stack's History for why"}
		}
	}
	if err := s.work.Down(ctx, m, host.ID, func(request string) error {
		return s.advance(m, func(m *Move) { m.Request = request })
	}); err != nil {
		return on(host.ID, err)
	}
	return errChanged // the next round follows the request
}

// mark marks both hosts, the old one first, so that neither starts the stack.
func (s *Service) mark(ctx context.Context, m Move) error {
	from, to, err := s.marks(ctx, m)
	if err != nil {
		return err
	}
	if done, err := s.finished(m, from, to); done {
		return err
	}
	items, err := m.items()
	if err != nil {
		return err
	}
	// Both calls are short and are not interrupted: a cancel comes after them.
	ctx = context.WithoutCancel(ctx)
	for _, mark := range []struct {
		on, other Host
		role      agentapi.MoveRole
	}{{m.From, m.To, agentapi.MoveRole_MOVE_ROLE_SOURCE}, {m.To, m.From, agentapi.MoveRole_MOVE_ROLE_TARGET}} {
		if _, err := s.markOn(ctx, mark.on.ID, &agentapi.MarkMoveRequest{Stack: m.Stack, MoveId: m.ID, Role: mark.role, Items: items, OtherHost: called(mark.other)}); err != nil {
			return err
		}
	}
	return s.advance(m, func(m *Move) { m.Step = Copy })
}

// finished goes on with a move that the new host has finished: only Brine asks
// for that, after the switch, so this record is an older one, of a backup.
func (s *Service) finished(m Move, from, to *agentapi.MoveState) (bool, error) {
	if to.GetState() != "finished" && to.GetState() != "finishing" {
		return false, nil
	}
	if from.GetState() != "marked" {
		return true, disagree(m)
	}
	return true, s.advance(m, func(m *Move) { m.Step = Switch })
}

func disagree(m Move) error {
	return &Reason{Code: "marks_disagree", Detail: "the hosts do not both have this move on record as unfinished", Remedy: "cancel the move and look at the stack on " + m.From.Name + " and " + m.To.Name}
}

// copyItem copies one item, or compares one that is written. It goes by what the new
// host has.
func (s *Service) copyItem(ctx context.Context, m Move) error {
	from, to, err := s.marks(ctx, m)
	if err != nil {
		return err
	}
	if done, err := s.finished(m, from, to); done {
		return err
	}
	if from.GetState() != "marked" || to.GetState() != "marked" || len(to.GetItems()) != len(m.Items) {
		return disagree(m)
	}
	next := -1
	states := make([]string, len(m.Items))
	for i, item := range to.GetItems() {
		if item.GetItem().GetKind()+" "+item.GetItem().GetName() != m.Items[i].key() {
			return disagree(m)
		}
		if states[i] = item.GetState(); next < 0 && states[i] != "verified" {
			next = i
		}
	}
	if next < 0 {
		return s.advance(m, func(m *Move) {
			for i := range m.Items {
				m.Items[i].State = states[i]
			}
			m.Step = Switch
		})
	}
	item := m.Items[next]
	if item.Tries >= maxTries {
		return &Reason{Code: "copy_interrupted", Kind: item.Kind, Name: item.Name, Detail: fmt.Sprintf("its copy was cut short %d times", item.Tries), Remedy: "see that both hosts stay connected, then go on"}
	}
	compare := states[next] == "written"
	if err := s.advance(m, func(m *Move) {
		for i := range m.Items {
			m.Items[i].State = states[i]
		}
		if !compare {
			m.Items[next].State = "writing"
			m.Items[next].Tries++
		}
	}); err != nil {
		return err
	}
	ref := &agentapi.MoveItemRef{Stack: m.Stack, MoveId: m.ID, Kind: item.Kind, Name: item.Name}
	target, err := s.work.Client(m.To.ID)
	if err != nil {
		return on(m.To.ID, err)
	}
	if compare {
		return on(m.To.ID, verify(ctx, target, ref, s.progress(m.Stack, item, true)))
	}
	source, err := s.work.Client(m.From.ID)
	if err != nil {
		return on(m.From.ID, err)
	}
	return on(m.To.ID, transfer(ctx, m.From.ID, source, target, ref, s.progress(m.Stack, item, false)))
}

// target writes the stack's new target, once.
func (s *Service) target(ctx context.Context, m Move, host Host, next func(*Move)) error {
	at, err := s.work.Target(m.Stack)
	if err != nil {
		return err
	}
	if at != host.ID {
		if err := s.work.SetTarget(ctx, m, host.ID); err != nil {
			return err
		}
	}
	return s.advance(m, next)
}

func (s *Service) finish(ctx context.Context, m Move) error {
	ctx, cancel := context.WithTimeout(ctx, agentapi.MoveStall)
	defer cancel()
	c, err := s.work.Client(m.To.ID)
	if err != nil {
		return on(m.To.ID, err)
	}
	answer, err := c.FinishMove(ctx, &agentapi.FinishMoveRequest{Stack: m.Stack, MoveId: m.ID})
	if err != nil {
		return on(m.To.ID, err)
	}
	if _, err := stateOf(answer.GetAnswer(), m.ID, "finished"); err != nil {
		return on(m.To.ID, err)
	}
	return s.advance(m, func(m *Move) { m.State, m.Finished, m.Ended = Done, true, s.now().UTC() })
}

// cancel lets the old host start the stack again. The new host is asked first:
// a move it has finished, which only an older record can not know, would then
// run twice. Its copies are deleted afterwards, however long it stays away.
func (s *Service) cancel(ctx context.Context, m Move) error {
	if !m.Unasked {
		to, err := s.status(ctx, m.To.ID, m.Stack, m.ID)
		if err != nil {
			return err
		}
		if to.GetState() == "finished" || to.GetState() == "finishing" {
			return s.advance(m, func(m *Move) { m.State, m.Step = Moving, Switch })
		}
	}
	if err := s.unmark(ctx, m.From.ID, m.Stack, m.ID); err != nil {
		return err
	}
	return s.advance(m, func(m *Move) { m.State, m.Left, m.Ended = Cancelled, true, s.now().UTC() })
}

func (s *Service) cleanUp(ctx context.Context, m Move) error {
	if err := s.unmark(ctx, m.To.ID, m.Stack, m.ID); err != nil && !errors.Is(err, hosts.ErrNotFound) {
		return err
	}
	return s.advance(m, func(m *Move) { m.Left = false })
}

// backDown sees that nothing of the stack runs on the new host. If the move was
// never finished there, its copies are deleted: the old host has all of the data.
func (s *Service) backDown(ctx context.Context, m Move) error {
	to, err := s.status(ctx, m.To.ID, m.Stack, m.ID, m.BackID)
	if err != nil {
		return err
	}
	if !m.Finished && to.GetState() != "finished" && to.GetState() != "finishing" {
		if err := s.unmark(ctx, m.To.ID, m.Stack, m.ID); err != nil {
			return err
		}
		return s.advance(m, func(m *Move) { m.Step = BackSwitch })
	}
	if m.Request == "" {
		// The mark is refused while there is a container, so a stack that was not
		// started there needs no down.
		err := s.backMark(ctx, m)
		if err == nil || errors.Is(err, errChanged) || passing(err) {
			return err
		}
	}
	return s.down(ctx, m, m.To, func(m *Move) { m.Step = BackMark })
}

// backMark leaves a mark on the new host, which tells whoever runs dill by hand
// there where the stack went.
func (s *Service) backMark(ctx context.Context, m Move) error {
	if _, err := s.markOn(ctx, m.To.ID, &agentapi.MarkMoveRequest{Stack: m.Stack, MoveId: m.BackID, Role: agentapi.MoveRole_MOVE_ROLE_SOURCE, OtherHost: called(m.From)}); err != nil {
		return err
	}
	return s.advance(m, func(m *Move) { m.Step = BackSwitch })
}
