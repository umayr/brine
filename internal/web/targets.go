package web

import (
	"bytes"
	"context"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// RemoteTarget is one enrolled remote host as the registry reports it. State is
// shown as reported. Zero LastSeen means the registry does not report one.
type RemoteTarget struct {
	ID, Name, State string
	// Legacy marks an old SSH entry: shown read-only, with no actions.
	Legacy   bool
	LastSeen time.Time
}

// RemoteTargetLister lists the enrolled hosts. It must not contact the hosts.
type RemoteTargetLister func(context.Context) ([]RemoteTarget, error)

// EnableRemoteTargets is startup-only. It turns on remote navigation and lets the
// Targets page list enrolled hosts.
func (h *Handler) EnableRemoteTargets(list RemoteTargetLister) {
	h.remoteEnabled = true
	h.remoteTargets = list
}

type targetsData struct {
	pageData
	Local        localTargetView
	Remote       []remoteTargetView
	RemoteError  bool // the enrolled host list could not be read: unknown, not empty
	ShowLastSeen bool
}

type localTargetView struct {
	Engine, Socket, Status, Location string
	StateTone, StateLabel, StateNote string
}

type remoteTargetView struct {
	Name, ID, StateTone, State, Mode string
	InventoryHref, DeployHref        string
	Legacy                           bool
	LastSeen, LastSeenISO            string
}

// remoteStateTone maps a registry state to a badge tone. Anything that is not
// recognised stays "unknown" and keeps its reported text.
func remoteStateTone(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "reachable", "online", "available":
		return "ok"
	case "unreachable", "offline", "unavailable", "error", "failed":
		return "err"
	case "revoked", "disabled", "forgotten":
		return "warn"
	case "enrolled":
		return "info"
	default:
		return "unknown"
	}
}

func (h *Handler) targetsPage(w http.ResponseWriter, r *http.Request) {
	data := targetsData{pageData: pageData{Page: "targets"}}
	data.Local = h.localTargetView(r.Context())
	if h.remoteEnabled && h.remoteTargets != nil {
		hosts, err := h.remoteTargets(r.Context())
		if err != nil {
			data.RemoteError = true
		}
		for _, host := range hosts {
			v := remoteTargetView{
				Name: host.Name, ID: host.ID, State: host.State, StateTone: remoteStateTone(host.State),
				InventoryHref: "/remote/inventory?host=" + url.QueryEscape(host.ID),
				Mode:          "Read and deploy",
				DeployHref:    "/remote/deployment?host=" + url.QueryEscape(host.ID),
			}
			if v.Name == "" {
				v.Name = host.ID
			}
			if v.State == "" {
				v.State = "Not reported"
			}
			if host.Legacy {
				v.Legacy, v.Mode, v.StateTone, v.InventoryHref, v.DeployHref = true, "Not supported", "warn", "", ""
			}
			if !host.LastSeen.IsZero() {
				data.ShowLastSeen = true
				v.LastSeenISO = host.LastSeen.UTC().Format(time.RFC3339)
				v.LastSeen = host.LastSeen.UTC().Format("2006-01-02 15:04:05 UTC")
			}
			data.Remote = append(data.Remote, v)
		}
	}
	h.render(w, r, "targets/index.html", &data)
}

// localTargetView reports the configured local engine and what one engine
// listing observes right now. Configuration alone never counts as reachable.
func (h *Handler) localTargetView(ctx context.Context) localTargetView {
	v := localTargetView{Engine: h.engine, StateTone: "unknown", StateLabel: "Unknown", StateNote: "Reachability has not been observed."}
	if v.Engine == "" {
		v.Engine = "docker"
	}
	if h.agent == nil {
		return v
	}
	if d := h.agent.Dill(); d != nil {
		id := d.TargetIdentity()
		v.Socket, v.Status, v.Location = id.Socket, id.Status, id.Location()
	}
	eng := h.agent.Engine()
	if eng == nil {
		return v
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := eng.ListContainers(ctx); err != nil {
		v.StateTone, v.StateLabel, v.StateNote = "err", "Unavailable", "The engine did not answer a container listing."
	} else {
		v.StateTone, v.StateLabel, v.StateNote = "ok", "Reachable", "The engine answered a container listing."
	}
	return v
}

// RenderShell writes an already rendered remote page inside Brine's standard
// shell: header, navigation, palette, keyboard layer and theme. body must be
// trusted markup produced by an html/template. It exists so the remote UI
// package, which this package must not import, can share the shell.
func (h *Handler) RenderShell(w http.ResponseWriter, r *http.Request, status int, title string, body template.HTML) {
	ts, err := h.templates()
	if err != nil {
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	t, ok := ts.pages["remote/shell.html"]
	if !ok {
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}
	data := &remoteShellData{pageData: pageData{Page: "targets"}, Title: title, Body: body}
	var out bytes.Buffer
	if err := t.Execute(&out, h.withGlobalTemplateData(r, data)); err != nil {
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = out.WriteTo(w)
}

type remoteShellData struct {
	pageData
	Title string
	Body  template.HTML
}
