package web

import (
	"cmp"
	"net/http"
	"strings"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/gitcred"
)

type gitSettingsData struct {
	pageData
	BrowserSession, Available bool
	Credentials               []gitcred.Summary
	Defaults                  gitDefaults
}

func (h *settingsPages) settingsGit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	d := &gitSettingsData{pageData: h.head(r, "settings"), BrowserSession: auth.CookieAuthenticated(r), Defaults: h.gitDefaults()}
	list, err := h.Git.Credentials.List()
	d.Available, d.Credentials = err == nil, list
	h.render(w, "settings/git.html", d)
}

func (h *settingsPages) gitForm(w http.ResponseWriter, r *http.Request) (func(), bool) {
	return h.credentialForm(w, r, "Sign in with a browser session to manage Git credentials.")
}

// credentialForm reads a change to saved credentials, which only the owner's
// browser session may make. The returned function ends the submission.
func (h *Handler) credentialForm(w http.ResponseWriter, r *http.Request, signIn string) (func(), bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.CookieAuthenticated(r) {
		http.Error(w, signIn, http.StatusForbidden)
		return nil, false
	}
	_, release, ok := h.Auth.SubmissionLease(r)
	if !ok {
		http.Error(w, "Session expired", http.StatusForbidden)
		return nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if r.ParseForm() != nil {
		release()
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return nil, false
	}
	return release, true
}

// gitFingerprint shows the fingerprints of the pasted host keys, for the owner
// to confirm. Nothing is saved.
func (h *settingsPages) gitFingerprint(w http.ResponseWriter, r *http.Request) {
	done, ok := h.gitForm(w, r)
	if !ok {
		return
	}
	defer done()
	_, fingerprints, err := gitcred.HostKeys(r.PostForm.Get("host_keys"))
	if err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	h.render(w, "git-fingerprint", map[string]any{"List": fingerprints, "Value": strings.Join(fingerprints, " ")})
}

func (h *settingsPages) gitSave(w http.ResponseWriter, r *http.Request) {
	done, ok := h.gitForm(w, r)
	if !ok {
		return
	}
	defer done()
	f := r.PostForm
	var entry gitcred.Entry
	var err error
	switch f.Get("kind") {
	case gitcred.HTTPS:
		entry, err = gitcred.NewHTTPS(f.Get("host"), f.Get("username"), f.Get("token"))
	case gitcred.SSH:
		entry, err = gitcred.NewSSH(f.Get("host"), f.Get("key"), f.Get("host_keys"), f.Get("confirmed"))
	default:
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	if err == nil {
		err = h.Git.Credentials.Save(entry)
	}
	if err != nil {
		// Every error here is a fixed sentence: none repeats what was typed.
		h.renderAlert(w, "error", err.Error())
		return
	}
	w.Header().Set("HX-Redirect", "/settings/git")
}

func (h *settingsPages) gitDelete(w http.ResponseWriter, r *http.Request) {
	done, ok := h.gitForm(w, r)
	if !ok {
		return
	}
	defer done()
	if err := h.Git.Credentials.Delete(r.PostForm.Get("host"), r.PostForm.Get("kind")); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	w.Header().Set("HX-Redirect", "/settings/git")
}

// defaultInterval is git.DefaultPoll as a form shows it.
const defaultInterval = "5m"

// gitDefaults are the settings for new repositories and Git stacks. With Err
// they are not known.
type gitDefaults struct {
	Interval   string
	Submodules bool
	Hosts      []string
	Err        error
}

func (h *Handler) gitDefaults() gitDefaults {
	s, err := h.Git.Settings.Read()
	return gitDefaults{cmp.Or(s.PollInterval, defaultInterval), s.Submodules, s.SubmoduleHosts, err}
}

func (h *settingsPages) gitDefaultsSave(w http.ResponseWriter, r *http.Request) {
	done, ok := h.gitForm(w, r)
	if !ok {
		return
	}
	defer done()
	f := r.PostForm
	if err := h.Git.Settings.Save(git.Settings{
		PollInterval: f.Get("poll_interval"), Submodules: f.Get("submodules") == "on", SubmoduleHosts: strings.Fields(f.Get("submodule_hosts")),
	}); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	h.renderAlert(w, "success", "Saved")
}
