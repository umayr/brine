package web

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
)

// at is a stack's "host/name", as its addresses end in it.
func (h *Handler) at(st *store.Stack) string {
	return hosts.StackAt(h, st.Host, st.Name)
}

// namer is a hostNamer as hosts asks for one.
type namer func(id string) string

func (n namer) HostName(id string) string { return n(id) }

// atOf is at for a host and a name, where host may be "local".
func (h *Handler) atOf(host, name string) string {
	return hosts.StackAt(h, storedHost(host), name)
}

// refOf is the "host/name" the stack id has now, or, where it cannot be read,
// the one of name on host, which may be "local".
func (h *Handler) refOf(id store.StackID, host, name string) string {
	if st, err := h.Stacks.Get(id); err == nil {
		return h.at(st)
	}
	return h.atOf(host, name)
}

// stackNamed is the stack that the address asked for names.
func (h *Handler) stackNamed(r *http.Request) (*store.Stack, error) {
	return hosts.FindStack(h.Stacks, h, chi.URLParam(r, "host"), chi.URLParam(r, "name"))
}

// findAt is the stack that a form or a list names by its "host/name".
func (h *Handler) findAt(at string) (*store.Stack, error) {
	return hosts.FindAt(h.Stacks, h, at)
}

// noStackAt says that a list names a stack that is not there.
func noStackAt(at string) string {
	if !strings.Contains(at, "/") {
		return "Write the stack " + strconv.Quote(at) + " as host/name"
	}
	return "There is no stack " + strconv.Quote(at)
}

// addressed is the "host/name" of the address asked for.
func addressed(r *http.Request) string {
	return chi.URLParam(r, "host") + "/" + chi.URLParam(r, "name")
}

// stackLink is a stack where a page names it: At for its addresses, and Host,
// shown beside the name where there is more than one host.
type stackLink struct{ At, Name, Host string }

func (h *Handler) link(st *store.Stack) stackLink {
	return stackLink{At: h.at(st), Name: st.Name, Host: h.shownHost(st.Host)}
}

// shownHost is what a page writes beside the name of a stack on host, "" for
// this machine: nothing while there is only the one host.
func (h *Handler) shownHost(host string) string {
	if !h.manyHosts() {
		return ""
	}
	if host == "" {
		host = hostdeploy.LocalHost
	}
	return h.hostName(host)
}

// manyHosts reports whether stacks can be on more than one host.
func (h *Handler) manyHosts() bool {
	if h.Paired == nil {
		return false
	}
	hosts := len(h.Paired.List())
	if h.Deploys.LocalOn() {
		hosts++
	}
	return hosts > 1
}

// storedHost is a host's ID as a stack's metadata holds it: "" for this machine,
// which the deploy code calls "local".
func storedHost(host string) string {
	if host == hostdeploy.LocalHost {
		return ""
	}
	return host
}

// label is a stack's name in a sentence, with its host where there is more than
// one.
func (h *Handler) label(st *store.Stack) string {
	if host := h.shownHost(st.Host); host != "" {
		return st.Name + " on " + host
	}
	return st.Name
}

// addressName is what a stack's address calls host, which may be "local".
func (h *Handler) addressName(host string) string {
	return hosts.AddressName(h, storedHost(host))
}
