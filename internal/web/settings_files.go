package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
)

// EnableFiles is startup-only: dir is the data directory, which holds whether an
// owner can look into stacks' data. Without it nobody can.
func (h *Handler) EnableFiles(dir string) { h.files = &hostdeploy.FileSettingsStore{Dir: dir} }

func (h *Handler) fileSettings() (hostdeploy.FileSettings, error) {
	if h.files == nil {
		return hostdeploy.FileSettings{MaxBytes: hostdeploy.DefaultFileLimit}, nil
	}
	return h.files.Load()
}

const (
	mebibyte = 1 << 20
	// maxFileLimit is the largest limit that can be set, in MiB.
	maxFileLimit = 1 << 20
)

type fileSettingsData struct {
	pageData
	BrowserSession, On bool
	LimitMiB           uint64
	Hosts              []fileHost
	// Damaged is why files.json cannot be used.
	Damaged, Error, Done string
	Password             bool
}

type fileHost struct {
	ID, Name string
	Here, On bool
	// Why says why its stacks' data cannot be opened now.
	Why string
}

func (h *Handler) showFileSettings(w http.ResponseWriter, r *http.Request, status int, data *fileSettingsData) {
	data.pageData = pageData{Page: "settings"}
	if data.BrowserSession = auth.CookieAuthenticated(r); data.BrowserSession {
		now, err := h.fileSettings()
		if err != nil {
			data.Damaged = sentence(err.Error()) + "."
		}
		data.On, data.LimitMiB = now.On, max(1, now.MaxBytes/mebibyte)
		data.Hosts = h.fileHosts(r.Context(), now)
		data.Password = h.auth.Person(r) == "" || !h.auth.FreshSignIn(r)
	}
	w.Header().Set("Cache-Control", "no-store")
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	h.render(w, r, "settings/files.html", data)
}

// fileHosts is what each host last said of itself; none is asked.
func (h *Handler) fileHosts(ctx context.Context, now hostdeploy.FileSettings) (out []fileHost) {
	var list []hosts.Host
	if local, ok := h.localHost(ctx); ok {
		list = append(list, local)
	}
	if h.deploys.PairedOn() {
		list = append(list, h.hosts.dir.List()...)
	}
	names := h.hostNames(ctx)
	for _, host := range list {
		f := fileHost{ID: host.ID, Name: names[host.ID], Here: host.ID == hostdeploy.LocalHost, On: slices.Contains(now.Hosts, host.ID)}
		err := hostdeploy.CanOpenFiles(host.Description)
		switch {
		case host.Refused != "" || host.Description == nil:
			f.Why = "Not connected, so whether it can is not known."
		case errors.Is(err, hostdeploy.ErrFilesUnsupported):
			f.Why = "Its agent cannot do this. Update it first."
		case errors.Is(err, hostdeploy.ErrNotReady):
			f.Why = "Its agent or engine is not ready."
		case err != nil:
			f.Why = "Its agent has no deploy access."
		}
		out = append(out, f)
	}
	return out
}

func (h *Handler) settingsFiles(w http.ResponseWriter, r *http.Request) {
	h.showFileSettings(w, r, http.StatusOK, &fileSettingsData{})
}

// saveFiles opens or closes stacks' data. Whatever opens more than before needs
// the password; closing never does.
func (h *Handler) saveFiles(w http.ResponseWriter, r *http.Request) {
	if h.files == nil {
		http.NotFound(w, r)
		return
	}
	if !ownerHere(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if r.ParseForm() != nil {
		h.showFileSettings(w, r, http.StatusBadRequest, &fileSettingsData{Error: "The form could not be read. Nothing was changed."})
		return
	}
	limit, err := strconv.ParseUint(r.PostForm.Get("limit"), 10, 64)
	if err != nil || limit == 0 || limit > maxFileLimit {
		h.showFileSettings(w, r, http.StatusBadRequest, &fileSettingsData{Error: "The largest download is a whole number of MiB, from 1 to 1048576. Nothing was changed."})
		return
	}
	now, damaged := h.fileSettings()
	next := hostdeploy.FileSettings{On: r.PostForm.Get("on") == "on", MaxBytes: limit * mebibyte}
	more := damaged != nil || next.On && !now.On || next.MaxBytes > now.MaxBytes
	chosen := r.PostForm["host"]
	for _, host := range h.fileHosts(r.Context(), now) {
		if !slices.Contains(chosen, host.ID) {
			continue
		}
		if !host.On && host.Why != "" {
			h.showFileSettings(w, r, http.StatusConflict, &fileSettingsData{Error: host.Name + " cannot be added. " + host.Why + " Nothing was changed."})
			return
		}
		more = more || !host.On
		next.Hosts = append(next.Hosts, host.ID)
	}
	if more {
		if err := h.auth.Confirm(r, r.PostForm.Get("password")); err != nil {
			h.showFileSettings(w, r, tokenStatus(err), &fileSettingsData{Error: sentence(err.Error()) + ". Nothing was changed."})
			return
		}
	}
	if err := h.files.Save(next); err != nil {
		h.showFileSettings(w, r, http.StatusInternalServerError, &fileSettingsData{Error: sentence(err.Error()) + "."})
		return
	}
	saved := "off"
	if next.On {
		saved = "on: " + strconv.FormatUint(limit, 10) + " MiB, " + strconv.Itoa(len(next.Hosts)) + " hosts"
	}
	audit.NoteObject(r.Context(), saved)
	h.showFileSettings(w, r, http.StatusOK, &fileSettingsData{Done: "Saved."})
}
