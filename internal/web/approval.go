package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// Needs a second person: the owner's setting of a stack, and how a plan that
// waits for one is shown. Who may apply is hostdeploy's to decide.

// approvalView is what a plan's review says where a second person is needed.
type approvalView struct {
	// PlannedBy is who made the plan, in words, and By as auth.Who names
	// them, which discarding it sends back.
	PlannedBy, By string
	Planned       time.Time
	// Others are the other people's plans that also wait.
	Others []otherPlan
	// ChangedBy is who changed what an automatic plan reads, in words.
	ChangedBy string
	// Git says the stack's commits have authors nobody here checks.
	Git bool
	// Backup is the job that may run without a second person once this is
	// deployed.
	Backup string
	// Why says why this account cannot approve it, and is empty when it can.
	Why string
}

func personName(who string) string {
	switch who {
	case "":
		return "not recorded"
	case auth.LocalOwner:
		return "the local owner"
	case hostdeploy.AutomaticPlanner:
		return "an automatic deploy"
	}
	if token, ok := strings.CutPrefix(who, "token:"); ok {
		return "the token " + token
	}
	return strings.TrimPrefix(who, "sso:")
}

type otherPlan struct {
	ID, PlannedBy string
	Planned       time.Time
}

// plannerName is who made rec, and that no person did where a token did.
func plannerName(rec *hostdeploy.Record) string {
	if rec.ByToken {
		return personName(rec.PlannedBy) + " with a token"
	}
	return personName(rec.PlannedBy)
}

// approvalOf is nil where rec needs no second person.
func (h *deployPages) approvalOf(ctx context.Context, rec *hostdeploy.Record) *approvalView {
	stack, err := h.Stacks.Get(rec.StackID)
	if err != nil || stack.Approval == nil || !rec.NeedsSecondPerson() {
		return nil
	}
	_, err = h.Deploys.Requests.MayApply(ctx, rec)
	// With the setting off, only a plan from before has anything to say.
	if !stack.Approval.Required && err == nil {
		return nil
	}
	v := &approvalView{PlannedBy: plannerName(rec), By: rec.PlannedBy, Planned: rec.CreatedAt}
	// Unread, none is named; the stack page says its records cannot be read.
	others, _ := h.Deploys.Requests.WaitingPlans(rec.StackID)
	for _, o := range others {
		if o.RequestID != rec.RequestID && !o.Expired(time.Now()) {
			v.Others = append(v.Others, otherPlan{ID: o.RequestID, PlannedBy: plannerName(o), Planned: o.CreatedAt})
		}
	}
	if rec.PlannedBy == hostdeploy.AutomaticPlanner || rec.ByToken {
		names := make([]string, len(rec.ChangedBy))
		for i, who := range rec.ChangedBy {
			names[i] = personName(who)
		}
		v.ChangedBy, v.Git = cmp.Or(strings.Join(names, ", "), "not recorded"), stack.Git != nil
	}
	v.Backup = rec.BackupJob
	if err != nil {
		v.Why = approvalWhy(err)
	}
	return v
}

// approvalWhy is one of hostdeploy's refusals, as a sentence.
func approvalWhy(err error) string {
	return sentence(strings.TrimPrefix(err.Error(), hostdeploy.ErrNeedsApproval.Error()+": ")) + "."
}

// waitingView is the stack page's word of a plan that waits.
type waitingView struct {
	Expired bool
}

func (h *deployPages) waitingOf(stack store.StackID) *waitingView {
	rec, err := h.Deploys.Requests.Waiting(stack)
	if err != nil || rec == nil {
		return nil
	}
	return &waitingView{Expired: rec.Expired(time.Now())}
}

// waitingPlan is one of Needs attention's plans that wait.
type waitingPlan struct {
	Stack, PlannedBy string
	At               time.Time
	Expired          bool
}

// waitingPlans are the waiting plans of stacks. A person's expired plan is
// left to its stack's page; an automatic one stays, as nothing else would say
// that its commit was never deployed.
func (h *deployPages) waitingPlans(stacks []*store.Stack, now time.Time) (out []waitingPlan) {
	for _, s := range stacks {
		if s.Approval == nil || !s.Approval.Required {
			continue
		}
		rec, err := h.Deploys.Requests.Waiting(s.ID)
		if err != nil {
			continue // the records' own item says they cannot be read
		}
		if rec == nil || (rec.Expired(now) && rec.PlannedBy != hostdeploy.AutomaticPlanner) {
			continue
		}
		out = append(out, waitingPlan{Stack: s.Name, PlannedBy: plannerName(rec), At: rec.CreatedAt, Expired: rec.Expired(now)})
	}
	return out
}

// hostWaiting shows the review of a plan that waits, to whoever may apply: the
// newest, or the one the request names.
func (h *deployPages) hostWaiting(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	all, err := h.Deploys.Requests.WaitingPlans(stack.ID)
	if err != nil {
		h.hostNotice(w, r, h.stackMessage(stack, err))
		return
	}
	var rec *hostdeploy.Record
	id := r.URL.Query().Get("request")
	for _, one := range all {
		if id == "" || one.RequestID == id {
			rec = one
			break
		}
	}
	if rec == nil {
		h.hostNotice(w, r, hostNoticeData{Tone: "warn", Title: "No plan is waiting", Text: "It was applied, discarded or replaced. Reload to see the stack as it is."})
		return
	}
	d, err := reviewView(r.Context(), h.Handler, rec)
	if err != nil {
		h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "The plan cannot be shown", Text: "It is stored but cannot be read back."})
		return
	}
	d.PauseAutoDeploy = (d.GoBack != "" || d.Data.Restoring) && h.Deploys.AutoDeploys(stack)
	h.render(w, "host-review", d)
}

// stackApproval turns Needs a second person on or off. Turning it off asks what
// making a token asks.
func (h *deployPages) stackApproval(required bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
			http.Error(w, "Only an owner, signed in with a browser session, can change this.", http.StatusForbidden)
			return
		}
		name := chi.URLParam(r, "name")
		id, ok := h.stackAt(w, name)
		if !ok {
			return
		}
		unlock, admitted := h.admitStack(w, r, id)
		if !admitted {
			return
		}
		defer unlock()
		r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
		if r.ParseForm() != nil {
			http.Error(w, "Invalid form data. Nothing was saved.", http.StatusBadRequest)
			return
		}
		if !required {
			if err := h.Auth.Confirm(r, r.PostFormValue("password")); err != nil {
				http.Error(w, sentence(err.Error())+". Nothing was changed.", tokenStatus(err))
				return
			}
		}
		if err := h.Stacks.SetApproval(id, required, auth.Identity(r)); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, store.ErrStackNotFound) {
				status = http.StatusNotFound
			}
			http.Error(w, "The setting could not be saved.", status)
			return
		}
		w.Header().Set("HX-Refresh", "true")
		w.WriteHeader(http.StatusNoContent)
	}
}
