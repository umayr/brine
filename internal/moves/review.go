package moves

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// reviewLasts is how long a move can be started from its review. The hosts are
// asked again when it starts.
const reviewLasts = time.Hour

// Review is what a person reads before a move. It is kept in memory only, since
// it has changed nothing.
type Review struct {
	ID   string
	At   time.Time
	Move Move // as it would start
	// Reasons are those of Brine and both hosts, with the warnings.
	Reasons []Reason
	// Measuring is what the old host reads just now.
	Measuring string
	// Least and Most are how long the copy may take. Both are zero when a size is
	// not known.
	Least, Most time.Duration

	done bool
	stop context.CancelFunc
}

// Ready reports whether the review is complete.
func (r *Review) Ready() bool { return r.done }

// Refused reports whether something stands against the move.
func (r *Review) Refused() bool { return stopped(r.Reasons) != nil }

// StartReview asks both hosts about moving the stack, in the place of an earlier
// review. m names the stack, its hosts and the person.
func (s *Service) StartReview(m Move) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.free(store.TmpName(m.Stack)); err != nil {
		return err
	}
	if old := s.reviews[store.TmpName(m.Stack)]; old != nil {
		old.stop()
	}
	for stack, r := range s.reviews {
		if s.now().Sub(r.At) > reviewLasts {
			r.stop()
			delete(s.reviews, stack)
		}
	}
	m.ID = newID()
	ctx, stop := context.WithTimeout(s.life, reviewLasts)
	r := &Review{ID: m.ID, At: s.now().UTC(), Move: m, stop: stop}
	s.reviews[store.TmpName(m.Stack)] = r
	s.wg.Go(func() {
		defer stop()
		s.review(ctx, r)
	})
	return nil
}

func (s *Service) review(ctx context.Context, r *Review) {
	m := r.Move
	found, asked := s.work.Against(ctx, m)
	if asked {
		survey, err := s.work.Survey(ctx, m, func(i *agentapi.MoveItem) {
			s.mu.Lock()
			defer s.mu.Unlock()
			r.Measuring = i.GetName()
		})
		if err != nil {
			found = append(found, from(m.From, err))
		} else {
			m.Items = itemsOf(survey)
			found = append(found, reasons(survey.GetReasons(), m.From)...)
			target, err := s.work.Check(ctx, m, survey)
			if err != nil {
				found = append(found, from(m.To, err))
			} else {
				found = append(found, reasons(target.GetReasons(), m.To)...)
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r.Move, r.Reasons, r.Measuring, r.done = m, found, "", true
	r.Least, r.Most = estimate(m.Items)
}

// from is an error in asking h, as a reason, in the host's own words if it has
// any.
func from(h Host, err error) Reason {
	why := *reasonOf(err)
	if passing(err) {
		said := ""
		if errors.As(err, new(*hostdeploy.Refused)) {
			said = why.Detail
		}
		why = Reason{Code: "host_unavailable", Detail: cmp.Or(said, trouble("it", err)), Remedy: "review the move again once it answers"}
	}
	why.Host, why.Warning = h.Name, false
	return why
}

// ReviewOf is the stack's review, if it is recent.
func (s *Service) ReviewOf(stack store.StackID, identity string) (Review, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.reviews[store.TmpName(stack)]
	if r == nil || r.Move.Identity != identity || s.now().Sub(r.At) > reviewLasts {
		return Review{}, false
	}
	return *r, true
}

func itemsOf(survey *agentapi.MoveSurvey) []Item {
	var out []Item
	for _, i := range survey.GetItems() {
		out = append(out, Item{Kind: i.GetKind(), Name: i.GetName(), Size: i.SizeBytes, Files: i.FileCount})
	}
	return out
}

// reasons are a host's, with the warnings last.
func reasons(in []*agentapi.MoveReason, h Host) (out []Reason) {
	var warnings []Reason
	for _, r := range in {
		why := Reason{Code: r.GetCode(), Warning: r.GetWarning(), Host: h.Name, Kind: r.GetResource().GetKind(), Name: r.GetResource().GetName(), Detail: r.GetDetail(), Remedy: r.GetRemedy()}
		if why.Warning {
			warnings = append(warnings, why)
		} else {
			out = append(out, why)
		}
	}
	return append(out, warnings...)
}

// estimate is how long the copies take: at best at the speed of a gigabit link,
// read back as fast; at worst over a slow disk with many small files, as was
// measured for the design (#508). Zero is unknown.
func estimate(items []Item) (least, most time.Duration) {
	var size, files float64
	for _, i := range items {
		if i.Size == nil || i.Files == nil {
			return 0, 0
		}
		size += float64(*i.Size) / 1e6
		files += float64(*i.Files)
	}
	seconds := func(n float64) time.Duration { return time.Duration(n * float64(time.Second)) }
	return seconds(size/110*2 + 1), seconds(size/25 + size/53 + files/750 + 1)
}
