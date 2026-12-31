package web

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
)

// takeOverOffer is what a review, or a refusal, says of containers Dill did not
// make that hold the stack's services.
type takeOverOffer struct {
	// Of is the Compose project the containers are of, or the stack.
	Of         string
	Containers []*agentapi.HeldContainer
	// IDs are those to take over, as the plan form's field. Chosen says the
	// plan does, and Refused that one of them cannot be.
	IDs             string
	Chosen, Refused bool
}

func offerTakeOver(ctx context.Context, stack string, held []*agentapi.HeldContainer, chosen bool) *takeOverOffer {
	if len(held) == 0 {
		return nil
	}
	o := &takeOverOffer{Containers: held, Chosen: chosen}
	var ids, projects []string
	for _, c := range held {
		ids = append(ids, c.GetId())
		if p := c.GetProject(); p != "" && !slices.Contains(projects, p) {
			projects = append(projects, p)
		}
		o.Refused = o.Refused || c.GetRefused() != ""
	}
	o.IDs, o.Of = strings.Join(ids, ","), stack
	// Whoever may not take over is told what is in the way, with no choice.
	o.Refused = o.Refused || !auth.MayTakeOver(ctx)
	if len(projects) == 1 {
		o.Of = projects[0]
	}
	return o
}

// keptView is Overview's line about the containers a take-over left stopped.
type keptView struct {
	Ref, HostName string // Ref is the stack's "host/name"
	Containers    []*agentapi.KeptContainer
	// CanRemove is an owner's. Unread says why there is no list, and Failed why
	// a removal did not remove all.
	CanRemove      bool
	Unread, Failed string
}

func (h *deployPages) hostKept(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	h.writeKept(w, r, stack, "")
}

func (h *deployPages) writeKept(w http.ResponseWriter, r *http.Request, stack *store.Stack, failed string) {
	host, deploys := h.Deploys.Host(stack)
	if !deploys {
		return
	}
	view := keptView{Ref: h.at(stack), HostName: h.hostName(host), CanRemove: mayOf(r).CanOwn(), Failed: failed}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	var err error
	if view.Containers, err = h.Deploys.Requests.KeptContainers(ctx, stack.Name, host); err != nil {
		n := h.hostMessage(r.Context(), err)
		view.Unread = n.Title + ". " + n.Text
	} else if len(view.Containers) == 0 && failed == "" {
		return
	}
	h.render(w, "host-kept", view)
}

func (h *deployPages) hostRemoveKept(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, true)
	if !ok {
		return
	}
	if !mayOf(r).CanOwn() {
		http.Error(w, "Only an owner removes kept containers", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil || len(r.PostForm["id"]) == 0 {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}
	host, deploys := h.Deploys.Host(stack)
	if !deploys {
		http.Error(w, "This stack deploys locally. Nothing was removed.", http.StatusConflict)
		return
	}
	var failed string
	if _, err := h.Deploys.Requests.RemoveKept(r.Context(), stack.Name, host, r.PostForm["id"]); err != nil {
		n := h.hostMessage(r.Context(), err)
		failed = n.Title + ". " + cmp.Or(n.Detail, n.Text)
	}
	h.writeKept(w, r, stack, failed)
}
