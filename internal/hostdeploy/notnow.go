package hostdeploy

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/store"
)

// NotNow is a service that said it may not be stopped.
type NotNow struct {
	Service     string `json:"service"`
	Job         string `json:"job"`
	CheckFailed bool   `json:"check_failed"`
	// Said is the line the job printed: a container's own text. It goes in no
	// error, log or audit entry.
	Said string `json:"said"`
	// Failed is set where it is the beforeStop job that failed, not the app
	// that said no.
	Failed bool `json:"failed,omitempty"`
}

// Words are the one line a service's no is shown as.
func (n NotNow) Words() string {
	switch {
	case n.Failed:
		return n.Job + " failed"
	case n.CheckFailed:
		return "check failed"
	case n.Said == "":
		return "not now"
	}
	return n.Said
}

// NotNowTitle says who said no: "game says not now", "3 apps say not now",
// "game's check failed" or, of a beforeStop job, "save-world failed".
func NotNowTitle(asked []NotNow) string {
	switch {
	case len(asked) == 0:
		return "Not now"
	case !slices.ContainsFunc(asked, func(n NotNow) bool { return !n.Failed }):
		return asked[0].Job + " failed"
	case len(asked) > 1:
		return strconv.Itoa(len(asked)) + " apps say not now"
	case asked[0].CheckFailed:
		return asked[0].Service + "'s check failed"
	}
	return asked[0].Service + " says not now"
}

// NotNowSaid is what each service said, for a page: "game: playing ranked".
func NotNowSaid(asked []NotNow) string {
	var out []string
	for _, n := range asked {
		if n.Failed {
			out = append(out, n.Words())
		} else {
			out = append(out, n.Service+": "+n.Words())
		}
	}
	return strings.Join(out, ", ")
}

// NotNowNames are the services of asked, as StopAnyway names them.
func NotNowNames(asked []NotNow) []string {
	var out []string
	for _, n := range asked {
		out = append(out, n.Service)
	}
	return out
}

// NotNow are the services that had Dill decline r, as far as the host said.
func (r *Record) NotNow() []NotNow {
	var out []NotNow
	for _, n := range ResultOf(r).GetNotNow() {
		out = append(out, NotNow{Service: n.GetService(), Job: n.GetJob(), CheckFailed: n.GetCheckFailed(), Said: n.GetSaid()})
	}
	return out
}

// NotNowDeclined is the refusal of a request Dill declined over a service's no,
// or nil. It names those the request already went ahead over too, so that going
// ahead again names them all.
func (r *Record) NotNowDeclined() *HeldError {
	if r == nil || r.Outcome != OutcomeDeclined || r.Reason != host.ReasonNotNow {
		return nil
	}
	asked := append(r.NotNow(), r.Anyway...)
	slices.SortFunc(asked, func(a, b NotNow) int { return strings.Compare(a.Service, b.Service) })
	return &HeldError{NotNow: true, Asked: asked}
}

// saidNo are the services that said no to a request on host and have not agreed
// to one since, from records newest first. A failed beforeStop job is not a no:
// see hookFailed.
func saidNo(records []*Record, on string) []NotNow {
	var out []NotNow
	seen := map[string]bool{}
	for _, r := range records {
		if r.Host != on || r.State == StateReviewed {
			continue
		}
		for _, n := range append(r.NotNow(), r.Anyway...) {
			if !n.Failed && !seen[n.Service] {
				seen[n.Service], out = true, append(out, n)
			}
		}
		if r.Outcome != OutcomeSucceeded || r.Unasked {
			continue
		}
		if plan, err := PlanOf(r); err == nil {
			for _, a := range plan.GetAsks() {
				seen[a.GetService()] = true
			}
		}
	}
	return out
}

// NotNowStanding is the newest request of automatic work on host that was told
// not now, where nothing has gone ahead since, or nil: records are newest first.
// Its NotNowSince is when that work was first told no.
func NotNowStanding(records []*Record, on string) *Record {
	var newer []*Record
	for _, r := range records {
		if r.Host != on || r.State == StateReviewed {
			continue
		}
		if no := r.NotNowDeclined(); no != nil && r.PlannedBy == AutomaticPlanner {
			if slices.ContainsFunc(newer, func(o *Record) bool { return o.goesPast(no.Asked) }) {
				return nil
			}
			return r
		}
		newer = append(newer, r)
	}
	return nil
}

// EndNotNow ends the "not now" that stands over the stack's automatic work on
// host, as a person cancelled what waited. A later no counts from its own time.
func (s *Service) EndNotNow(ctx context.Context, stack store.StackID, host string) error {
	unlock, err := s.lockCtx(ctx, stack)
	if err != nil {
		return err
	}
	defer unlock()
	records, err := s.Store.List(stack)
	if err != nil {
		return err
	}
	standing := NotNowStanding(records, host)
	if standing == nil {
		return nil
	}
	rec, err := s.Store.Load(stack, standing.RequestID)
	if err != nil {
		return err
	}
	rec.NotNowSince = time.Time{}
	return s.Store.Save(rec)
}

// goesPast reports that the no of asked no longer stands after r: a person went
// ahead, the services went along, or the recipe asks nobody any more.
func (r *Record) goesPast(asked []NotNow) bool {
	if len(r.Anyway) > 0 {
		return r.Outcome != OutcomeDeclined
	}
	if r.Outcome != OutcomeSucceeded || r.Unasked || IsJob(r.ActionName()) {
		return false
	}
	plan, err := PlanOf(r)
	if err != nil {
		return false
	}
	if IsDeploy(r.ActionName()) && len(plan.GetAsksFirst()) == 0 {
		return true
	}
	if len(asked) == 0 {
		return len(plan.GetAsks()) > 0
	}
	return slices.ContainsFunc(asked, func(n NotNow) bool {
		return slices.ContainsFunc(plan.GetAsks(), func(a *agentapi.PlannedAsk) bool { return a.GetService() == n.Service }) ||
			slices.ContainsFunc(plan.GetChanges(), func(c *agentapi.PlannedChange) bool {
				verb := host.Verb(c.GetVerb())
				return c.GetResource().GetService() == n.Service && verb != host.VerbNone && verb != host.VerbKeep
			})
	})
}

// notNowSince is since when the automatic work that r is of has been told no.
func (s *Service) notNowSince(r *Record) time.Time {
	since := r.CreatedAt
	if r.SentAt != nil {
		since = *r.SentAt
	}
	// Records that cannot be read say nothing of an earlier no.
	all, err := s.Store.List(r.StackID)
	if err != nil {
		return since
	}
	all = slices.DeleteFunc(slices.Clone(all), func(o *Record) bool { return o.RequestID == r.RequestID })
	if first := NotNowStanding(all, r.Host); first != nil && !first.NotNowSince.IsZero() {
		return first.NotNowSince
	}
	return since
}

// goingAnyway is what each service to stop anyway said. One that has not said no
// is refused, as what nobody was told is not agreed to.
func (s *Service) goingAnyway(rec *Record, names []string) ([]NotNow, error) {
	if len(names) == 0 {
		return nil, nil
	}
	records, err := s.Store.List(rec.StackID)
	if err != nil {
		return nil, err
	}
	said := saidNo(records, rec.Host)
	// What a beforeStop job failed for is gone past only by the same request,
	// sent next.
	if last := lastSent(records, rec.Host); last != nil && last.sameRequest(rec) {
		said = append(last.hookFailed(), said...)
	}
	var out []NotNow
	for _, name := range names {
		i := slices.IndexFunc(said, func(n NotNow) bool { return n.Service == name })
		if i < 0 {
			return nil, &HeldError{NotNow: true, Asked: said, Gone: true}
		}
		out = append(out, said[i])
	}
	return out, nil
}

// ErrPlanChanged means a plan of the same request would now be another.
var ErrPlanChanged = Named(string(host.ReasonReviewChanged), NewNotSent("the plan has changed since the review"))

// MayGoAnyway reports that a person can send a request like r again with
// services to stop anyway.
func (r *Record) MayGoAnyway() bool {
	return r.NotNowDeclined() != nil || r.FailedBeforeStop() != nil
}

// Again makes of a request that was declined over a "not now", or that a
// beforeStop job ended, a review like it, to send with services to stop
// anyway, as a request ID is sent once. A plan that would now be another is not
// to be sent.
func (s *Service) Again(ctx context.Context, stack store.StackID, id string, vars map[string]string) (*Record, error) {
	unlock, err := s.lockCtx(ctx, stack)
	if err != nil {
		return nil, err
	}
	defer unlock()
	old, err := s.loadSent(ctx, stack, id)
	if err != nil {
		return nil, err
	}
	if !old.MayGoAnyway() {
		return nil, ErrNotReviewed
	}
	client, _, err := s.describe(ctx, old.Host)
	if err != nil {
		return nil, err
	}
	req, err := s.Request(old, vars)
	if err != nil {
		return nil, err
	}
	reviewed, err := PlanOf(old)
	if err != nil {
		return nil, ErrUnreadable
	}
	plan, err := s.plan(ctx, client, req)
	if err != nil {
		return nil, err
	}
	if plan.GetDigest() != reviewed.GetDigest() {
		return nil, ErrPlanChanged
	}
	again := reviewedAgain(old)
	// It is newer than the request that was told no.
	again.CreatedAt = s.Store.now().UTC()
	return again, s.Store.Save(again)
}

type anywayKey struct{}

// AgreedAnyway carries the services a person agreed to stop, though they said
// not now, with their request to the Apply it leads to. Nothing that works by
// itself calls it.
func AgreedAnyway(ctx context.Context, services []string) context.Context {
	return context.WithValue(ctx, anywayKey{}, services)
}

// anywayOf is named, or what ctx carries where named says nothing.
func anywayOf(ctx context.Context, named []string) []string {
	if services, ok := ctx.Value(anywayKey{}).([]string); ok && named == nil {
		return services
	}
	return named
}
