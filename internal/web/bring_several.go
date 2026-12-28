package web

import (
	"net/http"
	"net/url"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

// Bringing in several apps of a host at once. Both the review and the making
// read the host in one pass. Each stack is made on its own: one that fails
// leaves the others.

type bringSeveral struct {
	Error string
	Host  string
	Apps  []bringOne
	// Ready is how many can be made.
	Ready int
	Start *bringStartView
}

// bringOne is an app in the review of several.
type bringOne struct {
	bringApp
	// NameProblem is why the stack cannot have its name, which can be changed.
	NameProblem string
	// Alone is the page of this app only.
	Alone string
}

// Blocked is whether it is left out: Dill cannot do all it uses, or it cannot
// be read. On its own page it can be made all the same, or a part of it.
func (a bringOne) Blocked() bool { return a.Error != "" || len(a.Blockers) > 0 }

// bringAll is what became of the apps of a review.
type bringAll struct {
	Error string
	Made  []bringMade
	// Again reviews those that were not made once more.
	Again string
}

type bringMade struct {
	Project, Stack string
	// Href is the stack's editor, when it was made.
	Href string
	// Why is why it was not made, or what is left to do by hand.
	Why string
}

func bringPageLink(on string, projects ...string) string {
	return "/stacks/new?" + url.Values{"host": {on}, "project": projects}.Encode()
}

// bringSeveralRead reads the apps the form names. names holds the problem of
// each stack's name, or "".
func (h *bringPages) bringSeveralRead(w http.ResponseWriter, r *http.Request) (apps []dill.App, read []dill.Read, names []string, why string) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		return nil, nil, nil, "Invalid or oversized form data."
	}
	projects, wanted, on := r.PostForm["project"], r.PostForm["name"], r.PostForm.Get("host")
	if len(projects) != len(wanted) {
		return nil, nil, nil, "Invalid form data."
	}
	if !h.bringHost(on) {
		return nil, nil, nil, "That host is not paired."
	}
	ask := make([]dill.App, len(projects))
	seen := map[string]bool{}
	for i, project := range projects {
		name, problem := wanted[i], ""
		switch err := store.ValidateNewStackName(name); {
		case err != nil:
			problem = err.Error()
		case seen[name]:
			problem = "Another app here has this name."
		default:
			if err := h.Stacks.NameFree(storedHost(on), name, ""); err != nil {
				problem = "A stack named " + name + " exists."
			}
		}
		seen[name] = true
		apps, names = append(apps, dill.App{Project: project, Name: name}), append(names, problem)
		// Any name does for reading; the one that is made has a valid one.
		if ask[i] = apps[i]; store.ValidateStackName(name) != nil {
			ask[i].Name = "app"
		}
	}
	read, err := dill.SeveralFromHost(r.Context(), h.Deploys.Requests.Dir, on, ask)
	if err != nil {
		return nil, nil, nil, err.Error()
	}
	return apps, read, names, ""
}

func (h *bringPages) bringSeveralPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	apps, read, names, why := h.bringSeveralRead(w, r)
	view := bringSeveral{Error: why, Host: r.PostForm.Get("host"), Start: h.bringStartFor(r)}
	for i, app := range apps {
		one := bringOne{bringApp: newBringApp(app, read[i].Running), NameProblem: names[i], Alone: bringPageLink(view.Host, app.Project)}
		if err := read[i].Err; err != nil {
			one.Error = err.Error()
		}
		if !one.Blocked() {
			view.Ready++
		}
		view.Apps = append(view.Apps, one)
	}
	h.render(w, "bring-several", view)
}

// bringSeveralMake reads the apps again for their values and makes the stacks of
// those that nothing blocks and that are still what was reviewed.
func (h *bringPages) bringSeveralMake(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	refuse := func(why string) {
		audit.Failed(w)
		h.render(w, "bring-made", bringAll{Error: "No stack was made. " + why})
	}
	apps, read, names, why := h.bringSeveralRead(w, r)
	var start *bringStart
	if why == "" {
		start, why = h.bringStartOf(r)
	}
	versions, on := r.PostForm["version"], r.PostForm.Get("host")
	if why == "" && len(versions) != len(apps) {
		why = "Invalid form data."
	}
	if why != "" {
		refuse(why)
		return
	}
	var out bringAll
	var left []string
	for i, app := range apps {
		one, running := bringMade{Project: app.Project, Stack: app.Name}, read[i].Running
		made := false
		switch {
		case read[i].Err != nil:
			one.Why = read[i].Err.Error()
		case len(running.Blockers) > 0:
			one.Why = "Dill cannot do all this app uses. Bring it in on its own."
		case names[i] != "":
			one.Why = names[i]
		case versions[i] != running.Version:
			one.Why = bringChanged
		default:
			made, one.Why = h.makeBrought(r, bringTarget(on), app.Name, string(running.Result.Pkl), running, start)
		}
		if made {
			one.Href = broughtLink(h.atOf(on, app.Name), app, dill.Running{})
		} else {
			left = append(left, app.Project)
		}
		audit.NoteEach(r.Context(), bringTarget(on), app.Name, made)
		out.Made = append(out.Made, one)
	}
	if len(left) > 0 {
		out.Again = bringPageLink(on, left...)
	}
	h.render(w, "bring-made", out)
}
