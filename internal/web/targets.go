package web

import (
	"context"
	"net/http"
	"time"
)

type targetsData struct {
	pageData
	Local localTargetView
}

type localTargetView struct {
	Engine, Socket, Status, Location string
	StateTone, StateLabel, StateNote string
}

func (h *Handler) targetsPage(w http.ResponseWriter, r *http.Request) {
	data := targetsData{pageData: pageData{Page: "targets"}}
	data.Local = h.localTargetView(r.Context())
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
