package web

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosts"
)

// hostConsoleOffered is whether Brine will try a console on this host: it is
// connected, deploy access is known, and its agent said it offers consoles
// (Docker, allowed by the host's operator). The agent decides again.
func hostConsoleOffered(host hosts.Host) bool {
	return host.Connected && accessOf(host).Deploy && hasFeature(host.Description, agentapi.Feature_FEATURE_CONSOLE) &&
		host.Description.GetEngine().GetKind() == agentapi.EngineKind_ENGINE_KIND_DOCKER
}

// hostConsoleHost is the host a console request names, or false after the
// refusal has been written. It needs Brine's console switch and sign-in, not a
// Docker engine of Brine's own, and the owner: a shell on another machine is
// not for any other member.
func (h *Handler) hostConsoleHost(w http.ResponseWriter, r *http.Request) (hosts.Host, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if h.hosts == nil || h.localConsole == nil {
		http.NotFound(w, r)
		return hosts.Host{}, false
	}
	if h.auth == nil || !auth.CookieAuthenticated(r) || !auth.IsOwner(r) {
		http.Error(w, "A console needs the owner signed in with a browser session", http.StatusForbidden)
		return hosts.Host{}, false
	}
	host, ok := h.hosts.dir.Get(chi.URLParam(r, "host"))
	if !ok || !hostConsoleOffered(host) {
		http.Error(w, "Console launch unavailable", http.StatusForbidden)
		return hosts.Host{}, false
	}
	return host, true
}

func (h *Handler) hostConsoleLaunch(w http.ResponseWriter, r *http.Request) {
	host, ok := h.hostConsoleHost(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	h.launchConsole(w, r, id, host.ID+"/"+id)
}

func (h *Handler) hostConsoleAttach(w http.ResponseWriter, r *http.Request) {
	host, ok := h.hostConsoleHost(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	h.attachConsole(w, r, id, host.ID+"/"+id, "host console host="+host.ID, func(ctx context.Context) (io.ReadWriteCloser, error) {
		opener, ok := h.hosts.engines.Engine(host.ID).(engine.ContainerConsoleOpener)
		if !ok {
			return nil, errors.New("no console")
		}
		stream, err := opener.OpenContainerConsole(ctx, id)
		if err != nil || hasFeature(host.Description, agentapi.Feature_FEATURE_CONSOLE_RESIZE) {
			return stream, err
		}
		// An older agent ends a console that is sent a size: keep its size fixed.
		return fixedSizeConsole{stream}, nil
	})
}

// fixedSizeConsole hides the stream's ResizeConsole.
type fixedSizeConsole struct{ io.ReadWriteCloser }
