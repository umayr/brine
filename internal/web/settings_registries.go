package web

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	dill "github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/registrylogin"
)

// EnableRegistryLogins gives the pages the logins hosts pull with. They only
// ever write them.
func (h *Handler) EnableRegistryLogins(s *registrylogin.Store) { h.registryLogins = s }

type registryHost struct {
	ID, Name string
	Here     bool
}

type savedRegistry struct {
	registrylogin.Summary
	Only []registryHost // the hosts that may use it, unless all may
	Test []registryHost // those to test it from
}

type registrySettingsData struct {
	pageData
	BrowserSession, Available bool
	Logins                    []savedRegistry
	Hosts                     []registryHost
	// Without are the hosts whose agent takes no saved login, and Mirrored
	// those whose engine would show one for Docker Hub to its mirrors too.
	Without, Mirrored []string
}

// registryHosts are the hosts a login can be for, Brine's own first.
func (h *Handler) registryHosts(ctx context.Context) []registryHost {
	var out []registryHost
	for id, name := range h.hostNames(ctx) {
		out = append(out, registryHost{id, name, id == hostdeploy.LocalHost && h.machineIsHere()})
	}
	slices.SortFunc(out, func(a, b registryHost) int {
		if (a.ID == hostdeploy.LocalHost) != (b.ID == hostdeploy.LocalHost) {
			if a.ID == hostdeploy.LocalHost {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

func (h *Handler) settingsRegistries(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	d := &registrySettingsData{pageData: pageData{Page: "settings"}, BrowserSession: auth.CookieAuthenticated(r), Hosts: h.registryHosts(r.Context())}
	if h.registryLogins != nil {
		list, err := h.registryLogins.List()
		d.Available = err == nil
		for _, login := range list {
			row := savedRegistry{Summary: login}
			for _, host := range d.Hosts {
				if login.Allows(host.ID) {
					row.Test = append(row.Test, host)
				}
			}
			for _, id := range login.Hosts {
				row.Only = append(row.Only, registryHost{id, h.hostName(id), id == hostdeploy.LocalHost && h.machineIsHere()})
			}
			d.Logins = append(d.Logins, row)
		}
	}
	directory := h.hostDirectory(r.Context())
	for _, host := range d.Hosts {
		known, ok := directory.Get(host.ID)
		switch {
		case !ok || known.Description == nil:
		case !hasFeature(known.Description, agentapi.Feature_FEATURE_SAVED_LOGINS):
			d.Without = append(d.Without, host.Name)
		case !hasFeature(known.Description, agentapi.Feature_FEATURE_SAVED_HUB_LOGIN):
			d.Mirrored = append(d.Mirrored, host.Name)
		}
	}
	h.render(w, r, "settings/registries.html", d)
}

// registryForm is gitForm for the registry logins.
func (h *Handler) registryForm(w http.ResponseWriter, r *http.Request) (func(), bool) {
	if h.registryLogins == nil {
		http.Error(w, "Registry logins are not available.", http.StatusForbidden)
		return nil, false
	}
	return h.credentialForm(w, r, "Sign in with a browser session to manage registry logins.")
}

func (h *Handler) registrySave(w http.ResponseWriter, r *http.Request) {
	done, ok := h.registryForm(w, r)
	if !ok {
		return
	}
	defer done()
	f := r.PostForm
	known := h.hostNames(r.Context())
	for _, id := range f["host"] {
		if known[id] == "" {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
	}
	login, err := registrylogin.New(f.Get("registry"), f.Get("username"), f.Get("password"), f.Get("all_hosts") == "on", f["host"])
	if err == nil {
		err = h.registryLogins.Save(login)
	}
	h.registryChanged(w, login.Registry, err)
}

func (h *Handler) registryDelete(w http.ResponseWriter, r *http.Request) {
	done, ok := h.registryForm(w, r)
	if !ok {
		return
	}
	defer done()
	registry := r.PostForm.Get("registry")
	h.registryChanged(w, registry, h.registryLogins.Delete(registry))
}

func (h *Handler) registryChanged(w http.ResponseWriter, registry string, err error) {
	if err != nil {
		// Every error here is a fixed sentence: none repeats what was typed.
		h.renderAlert(w, "error", sentence(err.Error())+".")
		return
	}
	if c := h.imageUpdates.checker; c != nil {
		c.LoginChanged(registry)
	}
	w.Header().Set("HX-Redirect", "/settings/registries")
}

// registryTest tries a saved login from one host.
func (h *Handler) registryTest(w http.ResponseWriter, r *http.Request) {
	done, ok := h.registryForm(w, r)
	if !ok {
		return
	}
	defer done()
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	level, text := h.tryRegistryLogin(ctx, r.PostForm.Get("registry"), r.PostForm.Get("host"))
	h.renderAlert(w, level, text)
}

func (h *Handler) tryRegistryLogin(ctx context.Context, registry, host string) (level, text string) {
	login, err := h.registryLogins.For(host, registry)
	if err != nil {
		return "error", sentence(err.Error()) + "."
	}
	name := h.hostNames(ctx)[host]
	if login == nil || name == "" {
		return "error", "No login is saved that this host may use."
	}
	unasked := "Could not ask: " + name + " did not answer."
	if h.hostDeploy == nil {
		return "warning", unasked
	}
	support, err := h.hostDeploy.Supports(ctx, host)
	if err != nil {
		return "warning", unasked
	}
	if !support.SavedLogins {
		return "warning", "Could not ask: the agent on " + name + " takes no saved logins. It is older, or may not deploy."
	}
	client, err := h.deploys.Client(host)
	if err != nil {
		return "warning", unasked
	}
	answer, err := client.CheckRegistryLogin(ctx, &agentapi.CheckRegistryLoginRequest{Login: login})
	if err != nil {
		return "warning", unasked
	}
	switch answer.GetState() {
	case agentapi.LoginState_LOGIN_STATE_WORKS:
		return "success", "Works: " + registry + " accepted the login from " + name + "."
	case agentapi.LoginState_LOGIN_STATE_REFUSED:
		return "error", "Refused: " + registry + " did not accept the login from " + name + "."
	case agentapi.LoginState_LOGIN_STATE_NOT_ASKED:
		return "warning", "Could not ask: " + registry + " wants no login for its address, so this says nothing about yours."
	case agentapi.LoginState_LOGIN_STATE_NOT_SENT:
		why := cmp.Or(dill.LoginBlock(answer.GetNotSent()), errNotSaid)
		return "warning", "Could not ask: the login for " + registry + " was not sent: " + why.Error() + "."
	}
	return "warning", "Could not ask: " + registry + " gave " + name + " no clear answer."
}
