package web

import (
	"cmp"
	"net/http"
	"slices"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/groups"
)

// Foundations are the stacks that start first, stop and update last, in their
// order. An owner's browser session sets them; the API reads and writes them as
// the groups API does.

type foundationMember struct {
	groups.Member
	First, Last bool
}

type foundationsView struct {
	Stacks []foundationMember
	// Others are the stacks that can be added.
	Others []stackLink
	// FromFile says the settings file names the foundations.
	FromFile bool
	// Unreadable says the saved foundations cannot be read.
	Unreadable   bool
	Error, Saved string
}

func (h *updatePages) foundationsOf() foundationsView {
	v := foundationsView{Unreadable: true}
	all, err := h.Groups.Foundations()
	if err != nil {
		return v
	}
	v.Unreadable, v.FromFile = false, h.Groups.FoundationsFromFile()
	if list, err := h.Stacks.List(); err == nil {
		for _, st := range list {
			v.Others = append(v.Others, h.link(st))
		}
		slices.SortFunc(v.Others, func(a, b stackLink) int {
			return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.At, b.At))
		})
	}
	for n, m := range all {
		v.Stacks = append(v.Stacks, foundationMember{Member: m, First: n == 0, Last: n == len(all)-1})
		v.Others = slices.DeleteFunc(v.Others, func(s stackLink) bool { return s.At == m.At })
	}
	return v
}

func (h *updatePages) foundationChange(w http.ResponseWriter, r *http.Request) (*http.Request, func(), bool) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case !auth.CookieAuthenticated(r) || !auth.IsOwner(r):
		http.Error(w, "Only an owner signed in with a browser session changes foundations.", http.StatusForbidden)
	default:
		ctx, release, ok := h.Auth.SubmissionLease(r)
		if ok {
			return r.WithContext(ctx), release, true
		}
		http.Error(w, "Browser session changed; sign in again", http.StatusForbidden)
	}
	return r, nil, false
}

func (h *updatePages) renderFoundations(w http.ResponseWriter, r *http.Request, err error) {
	v := h.foundationsOf()
	if err != nil {
		audit.Failed(w)
		v.Error = sentence(err.Error()) + ". Nothing was changed."
	} else {
		v.Saved = "Saved."
	}
	h.render(w, "foundations", v)
}

func (h *updatePages) foundationsSave(w http.ResponseWriter, r *http.Request) {
	r, release, ok := h.foundationChange(w, r)
	if !ok {
		return
	}
	defer release()
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid form data. Nothing was changed.", http.StatusBadRequest)
		return
	}
	old, err := h.Groups.Foundations()
	var members []groups.Member
	if err == nil {
		members, err = h.groups.members(r.PostForm["stack"], old)
	}
	if err == nil {
		err = h.Groups.SaveFoundations(members)
	}
	h.renderFoundations(w, r, err)
}

// foundationsMove moves a foundation one place up or down.
func (h *updatePages) foundationsMove(w http.ResponseWriter, r *http.Request) {
	r, release, ok := h.foundationChange(w, r)
	if !ok {
		return
	}
	defer release()
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid form data. Nothing was changed.", http.StatusBadRequest)
		return
	}
	all, err := h.Groups.Foundations()
	if err == nil {
		i := slices.IndexFunc(all, func(m groups.Member) bool { return m.Value() == r.PostFormValue("stack") })
		j := i + map[string]int{"up": -1, "down": 1}[r.PostFormValue("to")]
		switch {
		case i < 0 || j < 0 || j >= len(all) || i == j:
			err = groups.Invalid("The stack cannot be moved there")
		default:
			all[i], all[j] = all[j], all[i]
			err = h.Groups.SaveFoundations(all)
		}
	}
	h.renderFoundations(w, r, err)
}

func foundationStacks(all []groups.Member) []string {
	out := []string{}
	for _, m := range all {
		out = append(out, m.Value())
	}
	return out
}

func (h *updatePages) foundationsAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet {
		if !auth.Authenticated(r) || !auth.IsAccount(r) {
			http.Error(w, "Authentication is required", http.StatusUnauthorized)
			return
		}
		all, err := h.Groups.Foundations()
		if err != nil {
			groupError(w, err)
			return
		}
		hooksReply(w, http.StatusOK, map[string]any{"stacks": foundationStacks(all)})
		return
	}
	r, release, ok := h.foundationChange(w, r)
	if !ok {
		return
	}
	defer release()
	var in struct {
		Stacks []string `json:"stacks"`
	}
	if !hooksDecode(w, r, &in) {
		return
	}
	old, err := h.Groups.Foundations()
	var members []groups.Member
	if err == nil {
		members, err = h.groups.members(in.Stacks, old)
	}
	if err == nil {
		err = h.Groups.SaveFoundations(members)
	}
	if err != nil {
		groupError(w, err)
		return
	}
	all, err := h.Groups.Foundations()
	if err != nil {
		groupError(w, err)
		return
	}
	hooksReply(w, http.StatusOK, map[string]any{"stacks": foundationStacks(all)})
}
