package web

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"path"
	"slices"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// fileUsed is the line above one file of the Compose tab: who uses it.
type fileUsed struct {
	File string
	By   []fileUser
}

// fileUser is a service, a job or a module. Href is empty for one that has
// nowhere to lead.
type fileUser struct{ Name, Href string }

// stackUsedBy says who uses the files of a stack, for the lines the Compose tab
// asks for once it is shown. What cannot be told is left out: a file without a
// line is not known to be unused.
func (h *stackPages) stackUsedBy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	release, admitted := h.readStack(w, r, id)
	if !admitted {
		return
	}
	defer release()
	stack, err := h.Stacks.Get(id)
	if err != nil {
		http.Error(w, "Stack not found", http.StatusNotFound)
		return
	}
	files, err := h.Stacks.Files(id)
	if err != nil {
		http.Error(w, "Unable to list stack files", http.StatusInternalServerError)
		return
	}
	uses, err := h.usesOf(r.Context(), stack, release)
	if err != nil {
		// The error may name what the recipe holds, so it is not repeated.
		log.Printf("stack %s: who uses its files is not known", h.Stacks.Label(id))
		h.render(w, "used-by", []fileUsed(nil))
		return
	}
	h.render(w, "used-by", usedFiles(stack, files, uses, h.serviceLinks(h.at(stack), stack)))
}

// usesOf evaluates a private copy of the stack's saved files, releasing the
// stack's lock once it is made.
func (h *stackPages) usesOf(ctx context.Context, stack *store.Stack, release func()) (dill.Uses, error) {
	copied, err := h.Agent.Dill().Copy(ctx, stack.PklPath)
	release()
	if err != nil {
		return dill.Uses{}, err
	}
	defer copied.Close()
	return copied.Uses(ctx)
}

// usedFiles are the files that something is known to use, each with who does:
// services, then jobs, then the recipe that imports it.
func usedFiles(stack *store.Stack, files []string, uses dill.Uses, links map[string]string) []fileUsed {
	entrypoint := stack.EffectiveEntrypoint()
	// The recipe's names are relative to the entrypoint's folder.
	folder := path.Dir(entrypoint)
	var out []fileUsed
	for _, file := range files {
		var services, jobs []string
		for _, b := range uses.Binds {
			b.Path = path.Join(folder, b.Path)
			if b.Covers(file) {
				services, jobs = append(services, b.Services...), append(jobs, b.Jobs...)
			}
		}
		slices.Sort(services)
		slices.Sort(jobs)
		var by []fileUser
		for _, name := range slices.Compact(services) {
			by = append(by, fileUser{Name: name, Href: links[name]})
		}
		for _, name := range slices.Compact(jobs) {
			by = append(by, fileUser{Name: "job " + name})
		}
		if file != entrypoint && slices.ContainsFunc(uses.Imports, func(at string) bool { return path.Join(folder, at) == file }) {
			by = append(by, fileUser{Name: entrypoint})
		}
		if len(by) > 0 {
			out = append(out, fileUsed{File: file, By: by})
		}
	}
	return out
}

// serviceLinks is where each service of the stack leads, by the containers last
// read, which the stack's page just did: no host is asked here. A service with
// one container leads to it and one with several to the Overview. There is no
// link for one with none, or while the containers are not known.
func (h *stackPages) serviceLinks(ref string, stack *store.Stack) map[string]string {
	id, prefix := hostdeploy.LocalHost, ""
	if stack.Host != "" {
		id, prefix = stack.Host, "/hosts/"+url.PathEscape(stack.Host)
	}
	rows, at, ok := h.engines.Latest(id)
	if !ok || h.engines.Now().Sub(at) >= fleet.Fresh {
		return nil
	}
	links := map[string]string{}
	for _, c := range deploys.ServiceContainers(stack.Name, byStack(rows)[stack.Name]) {
		service := deploys.ServiceOf(c, stack.Name)
		if _, more := links[service]; more {
			links[service] = stackHref(ref) + "?tab=overview"
		} else {
			links[service] = prefix + "/containers/" + url.PathEscape(c.ID)
		}
	}
	return links
}
