package web

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sync"

	"github.com/umayr/brine/internal/auth"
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
// asks for once it is shown. What cannot be told is left out, without a word: a
// file without a line is not known to be unused.
func (h *stackPages) stackUsedBy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	lines, err := h.fileUses(r, id)
	// A failure that was logged when the recipe was evaluated is not again.
	if err != nil && !errors.Is(err, dill.ErrStillUnevaluated) {
		// The error may name what the recipe holds, so it is not repeated.
		log.Printf("stack %s: who uses its files is not known", h.Stacks.Label(id))
	}
	h.render(w, "used-by", lines)
}

// fileUses reads the stack's files under its lock and evaluates a private copy
// of them once the lock is released.
func (h *stackPages) fileUses(r *http.Request, id store.StackID) ([]fileUsed, error) {
	ctx := r.Context()
	unlock, err := h.holdStack(ctx, id, (*dill.Runner).ReadStackContext)
	if err != nil {
		return nil, err
	}
	release := sync.OnceFunc(unlock)
	defer release()
	stack, err := h.Stacks.Get(id)
	if err != nil {
		return nil, err
	}
	// Dill names binds from the folder a linked entrypoint leads to, which is
	// not the one these files are listed in.
	if info, err := os.Lstat(stack.PklPath); err != nil || info.Mode()&fs.ModeSymlink != 0 {
		return nil, err
	}
	listed, _, err := h.pageFiles(r, stack)
	if err != nil {
		return nil, err
	}
	copied, err := h.Agent.Dill().Copy(ctx, stack.PklPath)
	release()
	if err != nil {
		return nil, err
	}
	defer copied.Close()
	uses, err := copied.Uses(ctx)
	if err != nil {
		return nil, err
	}
	return usedFiles(stack, listed.Names, uses, h.serviceLinks(ctx, h.at(stack), stack)), nil
}

// usedFiles are the files that something is known to use, each with who does:
// services, then jobs, then the recipe that imports it.
func usedFiles(stack *store.Stack, files []string, uses dill.Uses, links map[string]string) []fileUsed {
	entrypoint := stack.EffectiveEntrypoint()
	var out []fileUsed
	for _, file := range files {
		var services, jobs []string
		for _, b := range uses.Binds {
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
		if file != entrypoint && slices.Contains(uses.Imports, file) {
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
func (h *stackPages) serviceLinks(ctx context.Context, ref string, stack *store.Stack) map[string]string {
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
			if !auth.Opens(ctx, links[service]) {
				links[service] = ""
			}
		}
	}
	return links
}
