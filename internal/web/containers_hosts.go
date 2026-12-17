package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/go-chi/chi/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostengine"
	"github.com/umayr/brine/internal/hosts"
)

// groupsOn is whether the Containers page groups its containers by host: only
// when the owner is signed in and at least one host is paired. Otherwise the
// page is the one it has always been.
func (h *Handler) groupsOn(r *http.Request) bool {
	return h.hosts != nil && auth.IsOwner(r) && len(h.hosts.dir.List()) > 0
}

type hostChoice struct {
	ID, Name string
	Selected bool
}

// containerGroupsPage builds the groups of the list: this host first, then the
// paired hosts by name. A group that has not been read yet is a skeleton, which
// reads itself when it is on screen.
func (h *Handler) containerGroupsPage(w http.ResponseWriter, r *http.Request, data *containerListData) bool {
	want := r.URL.Query().Get("host")
	all := h.hosts.dir.List()
	if want != "" && want != localGroupID {
		if _, ok := h.hosts.dir.Get(want); !ok {
			http.Error(w, "Host not found", http.StatusNotFound)
			return false
		}
	}
	data.HostChoices = []hostChoice{{ID: "", Name: "All hosts", Selected: want == ""}, {ID: localGroupID, Name: "This host", Selected: want == localGroupID}}
	if want == "" || want == localGroupID {
		data.Groups = append(data.Groups, localSkeleton())
	}
	for _, host := range all {
		data.HostChoices = append(data.HostChoices, hostChoice{ID: host.ID, Name: host.Name, Selected: want == host.ID})
		if want == "" || want == host.ID {
			data.Groups = append(data.Groups, h.hosts.engines.skeleton(host))
		}
	}
	return true
}

// containerGroup is one host's group, read now.
func (h *Handler) containerGroup(w http.ResponseWriter, r *http.Request) {
	if !h.hostsReadAllowed(w, r) {
		return
	}
	id := chi.URLParam(r, "host")
	var g hostGroup
	if id == localGroupID {
		g = h.localGroup(r.Context())
	} else {
		host, ok := h.hosts.dir.Get(id)
		if !ok {
			http.Error(w, "Host not found", http.StatusNotFound)
			return
		}
		g = h.hosts.engines.group(r.Context(), host)
	}
	h.renderPartial(w, r, "container-group", g)
}

// ---------------------------------------------------------------- detail

type remoteContainer struct {
	HostID, HostName string
	Row              groupRowView
	// Actions are all three, whatever the state: the page does not reload after
	// a change, as this host's detail page does not.
	Actions    []rowAction
	LogsURL    string
	MetricsURL string
	Why        string
}

// remoteHost finds the paired host an owner's request names.
func (h *Handler) remoteHost(w http.ResponseWriter, r *http.Request, param string) (hosts.Host, bool) {
	host, ok := h.hosts.dir.Get(chi.URLParam(r, param))
	if !ok {
		http.Error(w, "Host not found", http.StatusNotFound)
	}
	return host, ok
}

func (h *Handler) hostContainerDetail(w http.ResponseWriter, r *http.Request) {
	if !h.hostsReadAllowed(w, r) {
		return
	}
	host, ok := h.remoteHost(w, r, "id")
	if !ok {
		return
	}
	if !host.Connected {
		http.Error(w, host.Name+" is disconnected. The container can't be read.", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.hosts.engines.timeout)
	defer cancel()
	c, err := h.hosts.engines.Engine(host.ID).InspectContainer(ctx, chi.URLParam(r, "cid"))
	switch {
	case err == nil:
	case errors.Is(err, cerrdefs.ErrNotFound):
		http.Error(w, "Container not found", http.StatusNotFound)
		return
	case isReadTimeout(err):
		http.Error(w, host.Name+" didn't answer in "+timeoutText(h.hosts.engines.timeout)+".", http.StatusGatewayTimeout)
		return
	default:
		http.Error(w, host.Name+" could not read this container.", http.StatusBadGateway)
		return
	}
	why := changeRefusal(host)
	row := remoteRow(host, *c, why)
	data := &containerDetailData{
		pageData:         pageData{Page: "containers", ParentHref: "/containers?host=" + host.ID},
		Crumbs:           []Crumb{{Label: "Containers", Href: "/containers"}, {Label: host.Name, Href: "/containers?host=" + host.ID}, {Label: c.Name}},
		Container:        c,
		MetricsAvailable: remoteMetrics(host, h.hosts.engines.Engine(host.ID)),
		Remote: &remoteContainer{
			HostID: host.ID, HostName: host.Name, Row: row, Why: why, Actions: detailActions(*c, why),
			LogsURL:    "/web/hosts/" + host.ID + "/containers/" + c.ID + "/logs",
			MetricsURL: "/web/hosts/" + host.ID + "/containers/" + c.ID + "/metrics",
		},
	}
	h.render(w, r, "containers/detail.html", data)
}

// timeoutText is a deadline in whole seconds, as the group says it: "5 s".
func timeoutText(d time.Duration) string {
	return strconv.Itoa(int(d.Round(time.Second)/time.Second)) + " s"
}

// isReadTimeout is whether a read ended because its deadline passed, whichever
// side noticed first: this process's context or the agent link's gRPC status.
func isReadTimeout(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded
}

// remoteMetrics is whether a host reports a container's readings: its engine is
// Docker, as for this host, and its agent offers them.
func remoteMetrics(host hosts.Host, e engine.Engine) bool {
	d := host.Description
	return host.Connected && d != nil && d.GetEngine().GetKind() == agentapi.EngineKind_ENGINE_KIND_DOCKER &&
		hasFeature(d, agentapi.Feature_FEATURE_CONTAINER_STATS) && engine.Offers[engine.ContainerMetricsReader](e)
}

func (h *Handler) hostContainerMetrics(w http.ResponseWriter, r *http.Request) {
	if !h.hostsReadAllowed(w, r) {
		return
	}
	host, ok := h.remoteHost(w, r, "host")
	if !ok {
		return
	}
	e := h.hosts.engines.Engine(host.ID)
	if !remoteMetrics(host, e) {
		http.NotFound(w, r)
		return
	}
	data := containerMetricsData{Unavailable: true}
	ctx, cancel := context.WithTimeout(r.Context(), h.hosts.engines.timeout)
	defer cancel()
	if m, err := e.(engine.ContainerMetricsReader).ReadContainerMetrics(ctx, chi.URLParam(r, "id")); err == nil {
		data = projectContainerMetrics(m, time.Now())
	}
	h.renderPartial(w, r, "container-metrics", data)
}

func (h *Handler) hostContainerLogs(w http.ResponseWriter, r *http.Request) {
	if !h.hostsReadAllowed(w, r) {
		return
	}
	host, ok := h.remoteHost(w, r, "host")
	if !ok {
		return
	}
	if !host.Connected {
		http.Error(w, "Container logs unavailable", http.StatusBadGateway)
		return
	}
	h.streamContainerLogs(w, r, func() engine.Engine { return h.hosts.engines.Engine(host.ID) }, chi.URLParam(r, "id"))
}

// ---------------------------------------------------------------- changes

// hostNotice is what a change tells the page, over a header so that the row can
// be swapped as it always is.
type hostNotice struct {
	Title string `json:"title"`
	Text  string `json:"text"`
	Tone  string `json:"tone,omitempty"`
}

func setNotice(w http.ResponseWriter, n hostNotice) {
	b, _ := json.Marshal(map[string]hostNotice{"brine-host-notice": n})
	w.Header().Set("HX-Trigger", asciiJSON(b))
}

// asciiJSON escapes every non-ASCII rune as \uXXXX (a surrogate pair above
// U+FFFF). Browsers read header values as Latin-1, so raw UTF-8 in a header such
// as HX-Trigger arrives garbled; the JSON parser undoes the escapes.
func asciiJSON(b []byte) string {
	var sb strings.Builder
	for _, r := range string(b) {
		switch {
		case r < 0x80:
			sb.WriteRune(r)
		case r > 0xFFFF:
			r1, r2 := utf16.EncodeRune(r)
			fmt.Fprintf(&sb, `\u%04x\u%04x`, r1, r2)
		default:
			fmt.Fprintf(&sb, `\u%04x`, r)
		}
	}
	return sb.String()
}

func refuse(w http.ResponseWriter, status int, title, text string) {
	setNotice(w, hostNotice{Title: title, Text: text})
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, text, status)
}

// hostContainerChange asks a paired host's agent to start, stop or restart a
// container. Only an owner's browser session may. The page's own idea of the
// host's access is only a shortcut; the agent's answer decides.
func (h *Handler) hostContainerChange(verb string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if h.hosts == nil {
			http.NotFound(w, r)
			return
		}
		if !auth.CookieAuthenticated(r) || !auth.IsOwner(r) {
			http.Error(w, "Changing a container needs the owner signed in with a browser session.", http.StatusForbidden)
			return
		}
		host, ok := h.hosts.dir.Get(chi.URLParam(r, "host"))
		if !ok {
			http.Error(w, "Host not found", http.StatusNotFound)
			return
		}
		ref := chi.URLParam(r, "id")
		if why := changeRefusal(host); why != "" {
			refuse(w, http.StatusForbidden, "Not allowed", why)
			return
		}
		if !host.Connected {
			refuse(w, http.StatusServiceUnavailable, "Not sent", host.Name+" is disconnected. Nothing was sent.")
			return
		}
		e := h.hosts.engines.Engine(host.ID)
		readCtx, cancel := context.WithTimeout(r.Context(), h.hosts.engines.timeout)
		c, err := e.InspectContainer(readCtx, ref)
		cancel()
		switch {
		case errors.Is(err, cerrdefs.ErrNotFound):
			refuse(w, http.StatusNotFound, "Not found", "That container was not found on "+host.Name+". Nothing was sent.")
			return
		case err != nil:
			refuse(w, http.StatusBadGateway, "Not sent", host.Name+" could not read the container, so nothing was sent.")
			return
		}
		managed := engine.DillAssociated(c)
		emergency := verb == "stop" && r.PostFormValue("emergency") == "1"
		switch {
		case managed && emergency:
			slog.Warn("emergency stop of Dill-managed container bypasses Dill", "host", host.ID, "container", c.ID, "stack", c.Labels["dill.stack"], "service", c.Labels["dill.service"], "actor", auth.Identity(r))
		case managed:
			refuse(w, http.StatusConflict, "Managed by Dill", textManaged)
			return
		}

		// The request's deadline is the lifecycle one. It is not the read deadline.
		var call func(context.Context, string) error
		switch verb {
		case "start":
			call = e.StartContainer
		case "stop":
			call = e.StopContainer
		default:
			call = e.RestartContainer
		}
		err = call(r.Context(), c.ID)
		switch {
		case err == nil:
			h.hostChanged(w, r, host, c.ID, hostNotice{}, false)
		case errors.Is(err, hostengine.ErrResultUnknown):
			h.hostChanged(w, r, host, c.ID, hostNotice{Title: "Result unknown", Tone: "warn"}, true)
		default:
			status, title, text, unknown := changeFailure(host, c, verb, emergency, err)
			if unknown {
				h.hostChanged(w, r, host, c.ID, hostNotice{Title: "Result unknown", Tone: "warn"}, true)
				return
			}
			refuse(w, status, title, text)
		}
	}
}

// changeFailure says what a failed change means. A reason the agent gave says
// nothing was changed; anything Brine cannot place is unknown, never success.
func changeFailure(host hosts.Host, c *engine.ContainerInfo, verb string, emergency bool, err error) (status int, title, text string, unknown bool) {
	switch {
	case errors.Is(err, cerrdefs.ErrPermissionDenied):
		return http.StatusForbidden, "Not allowed", textReadOnly(host.Name), false
	case errors.Is(err, cerrdefs.ErrNotImplemented):
		// The agent refuses Dill's containers and its own. Brine knows the
		// first by their labels, so this is the agent itself.
		if engine.DillAssociated(c) || verb == "start" {
			return http.StatusConflict, "Managed by Dill", textManaged, false
		}
		return http.StatusConflict, "Not allowed", textSelf, false
	case errors.Is(err, cerrdefs.ErrNotFound):
		return http.StatusNotFound, "Not found", "That container was not found on " + host.Name + ". Nothing was changed.", false
	case errors.Is(err, cerrdefs.ErrConflict):
		return http.StatusConflict, "Busy", host.Name + " is already changing this container. Nothing was changed.", false
	case errors.Is(err, cerrdefs.ErrUnavailable):
		if agentapi.ReasonOf(err) == agentapi.ReasonEngineUnavailable {
			return http.StatusBadGateway, "Not changed", host.Name + "'s container engine is not answering. Nothing was changed.", false
		}
		return http.StatusBadGateway, "Not sent", host.Name + " could not be reached. Nothing was sent.", false
	case errors.Is(err, cerrdefs.ErrInvalidArgument), errors.Is(err, cerrdefs.ErrResourceExhausted):
		return http.StatusBadGateway, "Not changed", host.Name + " refused the request. Nothing was changed.", false
	}
	return 0, "", "", true
}

// hostChanged answers after a change was sent: it reads the container again and
// shows what it found. An unknown result says so, whatever the read finds.
func (h *Handler) hostChanged(w http.ResponseWriter, r *http.Request, host hosts.Host, id string, notice hostNotice, unknown bool) {
	// The change may have outlived the request, but the answer to it is still
	// worth reading.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), h.hosts.engines.timeout)
	defer cancel()
	e := h.hosts.engines.Engine(host.ID)
	c, err := e.InspectContainer(ctx, id)
	if err != nil {
		text := "The change was accepted, but " + host.Name + " could not be read again, so the container's state is unknown."
		if unknown {
			text = "The result is unknown; the container could not be read."
		}
		setNotice(w, hostNotice{Title: "Not confirmed", Text: text, Tone: "warn"})
		http.Error(w, text, http.StatusBadGateway)
		return
	}
	if unknown {
		notice.Text = "The result is unknown; the container was read again."
	}
	setNotice(w, notice)
	if r.URL.Query().Get("view") == "state" {
		h.renderPartial(w, r, "container-state", c)
		return
	}
	h.renderPartial(w, r, "host-container-row", remoteRow(host, *c, changeRefusal(host)))
}

// detailActions are start, stop and restart. A container Dill manages has its
// stop turned into the emergency one, and nothing else.
func detailActions(c engine.ContainerInfo, why string) []rowAction {
	managed := engine.DillAssociated(&c)
	actions := []rowAction{{Label: "Start", Verb: "start"}, {Label: "Stop", Verb: "stop"}, {Label: "Restart", Verb: "restart"}}
	if managed {
		actions[0].Off, actions[0].Why = true, textManaged
		actions[1] = rowAction{Label: "Emergency stop", Verb: "stop", Emergency: true}
		actions[2].Off, actions[2].Why = true, textManaged
	}
	if why != "" {
		for i := range actions {
			actions[i].Off, actions[i].Why = true, why
		}
	}
	return actions
}
