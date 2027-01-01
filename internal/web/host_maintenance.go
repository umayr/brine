package web

// Stop all and Bring back, on a host's page and in the API. Which stacks they
// take is read here; what they do to each is a run of the routines engine.

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// neededTimeout bounds the look for the containers at an address.
const neededTimeout = 8 * time.Second

type maintenancePages struct{ *Handler }

func (h *maintenancePages) routes(r router) {
	r.short.Get("/web/hosts/{host}/maintenance", h.bar)
	r.short.Get("/web/hosts/{host}/stop-all", h.review)
	r.short.Post("/web/hosts/{host}/stop-all", h.page(h.stopAll))
	r.short.Post("/web/hosts/{host}/bring-back", h.page(h.bringBack))
	r.short.Post("/web/hosts/{host}/maintenance/stop", h.page(func(_ *http.Request, host string) (routines.Run, error) {
		return routines.Run{}, h.Routines.HaltMaintenance(host)
	}))
	r.short.Post("/web/hosts/{host}/maintenance/dismiss", h.page(func(_ *http.Request, host string) (routines.Run, error) {
		return routines.Run{}, working(h.Routines.Dismiss(host))
	}))
	r.Get("/api/hosts/{host}", h.apiHost)
	r.Post("/api/hosts/{host}/stop-all", h.apiStopAll)
	r.Post("/api/hosts/{host}/bring-back", h.apiBringBack)
}

var (
	errNoHost  = errors.New("there is no such host")
	errUnread  = errors.New("the host's containers cannot be read")
	errWorking = errors.New("Stop all or Bring back is still working")
)

// leftStack is a stack that something was not done to, and why in a few words.
type leftStack struct {
	Stack string `json:"stack"`
	Why   string `json:"why"`
}

func (h *Handler) knownHost(ctx context.Context, host string) bool {
	if host == hostdeploy.LocalHost {
		return h.Deploys.LocalOn()
	}
	_, ok := h.hostDirectory(ctx).Get(host)
	return ok
}

// stacksOn are the stacks that deploy to the host, in the order to start them.
func (h *Handler) stacksOn(host string) ([]store.Stack, error) {
	all, err := h.Stacks.List()
	if err != nil {
		return nil, err
	}
	var there []store.Stack
	for _, st := range all {
		if on, ok := h.Deploys.Host(st); ok && on == host {
			there = append(there, *st)
		}
	}
	return h.Groups.Order(there)
}

// stopPlan is what Stop all would do.
type stopPlan struct {
	// Stops are the stacks it would stop, in that order, and Left those it
	// would not.
	Stops []routines.Target
	Left  []leftStack
	// Others are the running containers that belong to no stack Brine deploys
	// there, which it does not touch.
	Others int
	// NoProxy says that this request came through a proxy that is none of the
	// host's containers, so it may be one that Stop all would stop.
	NoProxy bool
}

func (h *Handler) stopList(r *http.Request, host string) (plan stopPlan, err error) {
	if !h.knownHost(r.Context(), host) {
		return plan, errNoHost
	}
	read, err := h.Deploys.Containers(r.Context(), host)
	if err != nil {
		return plan, errUnread
	}
	stacks, err := h.stacksOn(host)
	if err != nil {
		return plan, err
	}
	needed, lost, err := h.needed(r, host, read)
	if err != nil {
		return plan, err
	}
	plan.NoProxy = lost
	for name, list := range read {
		if slices.ContainsFunc(stacks, func(st store.Stack) bool { return st.Name == name }) {
			continue
		}
		for _, c := range list {
			if c.State == "running" || c.State == "restarting" {
				plan.Others++
			}
		}
	}
	for _, st := range slices.Backward(stacks) {
		running, all := deploys.Running(st.Name, read[st.Name])
		switch {
		case needed[st.Name]:
			plan.Left = append(plan.Left, leftStack{st.Name, "runs Brine"})
		case len(running) == 0:
			plan.Left = append(plan.Left, leftStack{st.Name, "stopped"})
		default:
			m := routines.Target{Stack: st.ID, Name: st.Name, Identity: webhooks.StackID(st.ID, st.CreatedAt)}
			if !all {
				m.Services = running
				m.Waiting, _ = h.Deploys.Waits(&st)
			}
			plan.Stops = append(plan.Stops, m)
		}
	}
	return plan, nil
}

// needed are the stacks of a host that Brine cannot do without, where it can
// tell: the one it or the host's agent runs in and the one whose network that
// shares, and on its own host the one its engine address names and the proxy
// this request came through. lost says that it came through a proxy that no
// container of the host is. Where a container has to be looked at and cannot be,
// that is an error.
func (h *Handler) needed(r *http.Request, host string, read map[string][]engine.ContainerInfo) (out map[string]bool, lost bool, err error) {
	out, shares, borrowed := map[string]bool{}, "", map[string]bool{}
	for stack, list := range read {
		for _, c := range list {
			if c.Self {
				out[stack], shares = true, c.NetworkOf
			}
			if stack != "" {
				borrowed[c.NetworkOf] = true
			}
		}
	}
	var engineName string
	var addresses []netip.Addr
	var proxy netip.Addr
	if host == hostdeploy.LocalHost {
		if u, err := url.Parse(h.EngineAddress); err == nil && u.Scheme == "tcp" {
			if addr, err := netip.ParseAddr(u.Hostname()); err == nil {
				addresses = append(addresses, addr)
			} else {
				engineName = u.Hostname()
			}
		}
		if peer, ok := auth.ProxyPeer(r); ok {
			proxy, addresses, lost = peer, append(addresses, peer), true
		}
	}
	// at are the containers, of a stack or not, that have one of the addresses.
	// One that shares another's network has that one's.
	at := map[string]bool{}
	if len(addresses) > 0 {
		ctx, cancel := context.WithTimeout(r.Context(), neededTimeout)
		defer cancel()
		for stack, list := range read {
			for _, c := range list {
				if c.State != "running" || c.NetworkOf != "" {
					continue
				}
				info, err := h.Agent.Engine().InspectContainer(ctx, c.ID)
				if err != nil {
					if stack != "" || borrowed[c.ID] {
						return nil, false, errUnread
					}
					continue
				}
				for _, a := range addresses {
					if slices.ContainsFunc(info.Networks, func(n engine.NetworkAttachment) bool { return n.IPv4 == a.String() || n.IPv6 == a.String() }) {
						at[c.ID], lost = true, lost && a != proxy
					}
				}
			}
		}
	}
	for stack, list := range read {
		for _, c := range list {
			if stack != "" && (shares != "" && c.ID == shares ||
				engineName != "" && (strings.TrimPrefix(c.Name, "/") == engineName || c.Labels["dill.service"] == engineName) ||
				c.State == "running" && (at[c.ID] || at[c.NetworkOf])) {
				out[stack] = true
			}
		}
	}
	return out, lost, nil
}

// stopAll starts Stop all of the host, as whoever r is: of the stacks that the
// confirmation listed, those that still run and may be stopped.
func (h *Handler) stopAll(r *http.Request, host string) (routines.Run, error) {
	plan, err := h.stopList(r, host)
	if err != nil {
		return routines.Run{}, err
	}
	if err := r.ParseForm(); err != nil {
		return routines.Run{}, err
	}
	confirmed := r.PostForm["stack"]
	stops := slices.DeleteFunc(plan.Stops, func(m routines.Target) bool { return !slices.Contains(confirmed, m.Identity) })
	return h.maintain(r, host, routines.Stop, stops)
}

// bringBack starts what Stop all stopped, foundations first.
func (h *Handler) bringBack(r *http.Request, host string) (routines.Run, error) {
	if !h.knownHost(r.Context(), host) {
		return routines.Run{}, errNoHost
	}
	kept, err := h.Routines.Maintenance(host)
	if err != nil {
		return routines.Run{}, err
	}
	stacks, err := h.stacksOn(host)
	if err != nil {
		return routines.Run{}, err
	}
	var targets []routines.Target
	for _, st := range stacks {
		if i := slices.IndexFunc(kept.Stopped, func(m routines.Target) bool { return m.Stack == st.ID }); i >= 0 {
			targets = append(targets, kept.Stopped[i])
		}
	}
	// What is gone from the host comes last, and is taken off the list.
	for _, m := range kept.Stopped {
		if !slices.ContainsFunc(stacks, func(st store.Stack) bool { return st.ID == m.Stack }) {
			targets = append(targets, m)
		}
	}
	return h.maintain(r, host, routines.Start, targets)
}

// keeping adds to each stop what an earlier Stop all kept of its stack, where
// nothing has touched it since: after a stop that left part of the stack running,
// only that part would be noted.
func (h *Handler) keeping(host string, stops []routines.Target) error {
	kept, err := h.Routines.Maintenance(host)
	if err != nil {
		return err
	}
	for i, now := range stops {
		j := slices.IndexFunc(kept.Stopped, func(m routines.Target) bool { return m.Stack == now.Stack })
		if j < 0 || kept.Stopped[j].Since == "" {
			continue
		}
		was := kept.Stopped[j]
		st, err := h.Stacks.Get(now.Stack)
		if err != nil {
			continue
		}
		if changed, err := h.Deploys.StartedOrStopped(st, was.Since, was.SinceAt); err != nil || changed {
			continue
		}
		was.Earlier = nil
		stops[i].Earlier = &was
		// None means all.
		stops[i].Services = nil
		if len(was.Services) > 0 && len(now.Services) > 0 {
			both := slices.Concat(was.Services, now.Services)
			slices.Sort(both)
			stops[i].Services = slices.Compact(both)
		}
		waiting := slices.Concat(was.Waiting, now.Waiting)
		slices.Sort(waiting)
		stops[i].Waiting = slices.Compact(waiting)
	}
	return nil
}

func (h *Handler) maintain(r *http.Request, host, action string, targets []routines.Target) (routines.Run, error) {
	if action == routines.Stop {
		if err := h.keeping(host, targets); err != nil {
			return routines.Run{}, err
		}
	}
	run, err := h.Routines.Maintain(r.Context(), host, action, targets, h.sender(r), h.Auth.Standing(r, auth.RoleDeployer))
	return run, working(err)
}

// working says of a host what ErrActive says of a routine.
func working(err error) error {
	if errors.Is(err, routines.ErrActive) {
		return errWorking
	}
	return err
}

func maintenanceStatus(err error) int {
	switch {
	case errors.Is(err, errNoHost):
		return http.StatusNotFound
	case errors.Is(err, routines.ErrNothing), errors.Is(err, errWorking):
		return http.StatusConflict
	case errors.Is(err, errUnread):
		return http.StatusServiceUnavailable
	}
	return routinesStatus(err)
}

// ---------------------------------------------------------------- pages

// maintenanceBar is the notice on a host's page.
type maintenanceBar struct {
	Host, CSRF string
	May        bool
	// Working says what is being done, to the stack On, which is Step of the
	// run. It is empty once the run has ended.
	Working, On, Step string
	// Stopped is how many stacks can be brought back, stopped At.
	Stopped int
	At      time.Time
	// Short are the stacks the last run did not get to, under Report.
	Report string
	Short  []leftStack
}

// Forgets is what Dismiss asks before it forgets which stacks to bring back,
// or empty where there is only a report to clear.
func (b maintenanceBar) Forgets() string {
	switch b.Stopped {
	case 0:
		return ""
	case 1:
		return "Forget which 1 stack to bring back? It stays stopped."
	}
	return "Forget which " + strconv.Itoa(b.Stopped) + " stacks to bring back? They stay stopped."
}

// Shown reports whether there is anything to say.
func (b maintenanceBar) Shown() bool { return b.Working != "" || b.Stopped > 0 || len(b.Short) > 0 }

func (h *Handler) maintenanceBar(r *http.Request, host string) maintenanceBar {
	b := maintenanceBar{Host: host, CSRF: h.csrf(r), May: mayOf(r).CanRun()}
	kept, err := h.Routines.Maintenance(host)
	// The page of routines says that they cannot be read.
	if err != nil {
		return b
	}
	b.Stopped, b.At = len(kept.Stopped), kept.At
	run := kept.Run
	if run == nil || len(run.Items) == 0 {
		return b
	}
	words := map[string][2]string{routines.Stop: {"Stopping", "Not stopped"}, routines.Start: {"Starting", "Not started"}}[run.Items[0].Action]
	if run.Active() {
		b.Working = words[0]
		for i, it := range run.Items {
			if it.State == routines.Running || it.State == routines.Planned {
				b.On, b.Step = it.Stack, strconv.Itoa(i+1)+" of "+strconv.Itoa(len(run.Items))
				break
			}
		}
		return b
	}
	b.Report = words[1]
	for _, it := range run.Items {
		switch it.State {
		case routines.Failed, routines.Refused, routines.Unknown, routines.Waiting:
			b.Short = append(b.Short, leftStack{it.Stack, itemWhy(it)})
		}
	}
	return b
}

// itemWhy is why an item did not succeed.
func itemWhy(it routines.Item) string {
	_, word := routineLook(it.State)
	if it.Words != "" {
		return it.Words
	}
	if why := routineReason(it.Reason); why != "" {
		return why
	}
	return word
}

// admit lets in who may do what role does on this page, and gives the host.
func (h *maintenancePages) admit(w http.ResponseWriter, r *http.Request, role auth.Role) (string, bool) {
	if !h.routineAccess(w, r, role) {
		return "", false
	}
	host := chi.URLParam(r, "host")
	if !h.knownHost(r.Context(), host) {
		http.Error(w, "Host not found", http.StatusNotFound)
		return "", false
	}
	return host, true
}

func (h *maintenancePages) bar(w http.ResponseWriter, r *http.Request) {
	if host, ok := h.admit(w, r, auth.RoleViewer); ok {
		h.render(w, "host-maintenance", h.maintenanceBar(r, host))
	}
}

// review is what Stop all would do, to confirm.
func (h *maintenancePages) review(w http.ResponseWriter, r *http.Request) {
	host, ok := h.admit(w, r, auth.RoleDeployer)
	if !ok {
		return
	}
	data := struct {
		Host, CSRF, Problem string
		stopPlan
	}{Host: host, CSRF: h.csrf(r)}
	var err error
	if kept, e := h.Routines.Maintenance(host); e == nil && kept.Run != nil && kept.Run.Active() {
		err = errWorking
	} else {
		data.stopPlan, err = h.stopList(r, host)
	}
	if err != nil {
		data.Problem = sentence(err.Error()) + "."
	}
	h.render(w, "host-stop-all", data)
}

// page does what a button of the host's page asks and goes back to it.
func (h *maintenancePages) page(do func(r *http.Request, host string) (routines.Run, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host, ok := h.admit(w, r, auth.RoleDeployer)
		if !ok {
			return
		}
		if _, err := do(r, host); err != nil {
			http.Error(w, sentence(err.Error())+".", maintenanceStatus(err))
			return
		}
		http.Redirect(w, r, hostsPath+"/"+url.PathEscape(host), http.StatusSeeOther)
	}
}

// ---------------------------------------------------------------- API

// apiMaintenance is a host's maintenance as the API tells it.
type apiMaintenance struct {
	// Stopped are the stacks that Bring back would start, as "host/name".
	Stopped []string      `json:"stopped"`
	At      time.Time     `json:"at,omitzero"`
	Run     *routines.Run `json:"run,omitempty"`
}

// apiHostID is the host that the API's address names, by name or ID.
func (h *maintenancePages) apiHostID(w http.ResponseWriter, r *http.Request, role auth.Role) (string, bool) {
	if !h.routineAccess(w, r, role) {
		return "", false
	}
	host, ok := hosts.ByAddressName(h.Handler, chi.URLParam(r, "host"))
	if host == "" {
		host = hostdeploy.LocalHost
	}
	if !ok || !h.knownHost(r.Context(), host) {
		routinesReply(w, http.StatusNotFound, errNoHost)
		return "", false
	}
	return host, true
}

func routinesReply(w http.ResponseWriter, status int, err error) {
	hooksReply(w, status, map[string]string{"error": strings.TrimSuffix(sentence(err.Error()), ".") + "."})
}

func (h *maintenancePages) apiHost(w http.ResponseWriter, r *http.Request) {
	host, ok := h.apiHostID(w, r, auth.RoleViewer)
	if !ok {
		return
	}
	kept, err := h.Routines.Maintenance(host)
	if err != nil {
		routinesReply(w, maintenanceStatus(err), err)
		return
	}
	out := apiMaintenance{Stopped: []string{}, At: kept.At, Run: kept.Run}
	if len(kept.Stopped) == 0 {
		out.At = time.Time{}
	}
	for _, m := range kept.Stopped {
		out.Stopped = append(out.Stopped, h.stepRefs(routines.Routine{Steps: []routines.Step{{On: []routines.Target{m}}}}).Steps[0].On[0])
	}
	if run := out.Run; run != nil {
		// As a routine's runs are told.
		run.Person.Grant = auth.Grant{}
		for i := range run.Items {
			run.Items[i].ID, run.Items[i].Reviewed = "", ""
		}
	}
	hooksReply(w, http.StatusOK, map[string]any{"host": host, "maintenance": out})
}

func (h *maintenancePages) apiStopAll(w http.ResponseWriter, r *http.Request) {
	host, ok := h.apiHostID(w, r, auth.RoleDeployer)
	if !ok {
		return
	}
	plan, err := h.stopList(r, host)
	var run routines.Run
	if err == nil {
		run, err = h.maintain(r, host, routines.Stop, plan.Stops)
	}
	if err != nil {
		routinesReply(w, maintenanceStatus(err), err)
		return
	}
	names := make([]string, len(plan.Stops))
	for i, m := range plan.Stops {
		names[i] = m.Name
	}
	hooksReply(w, http.StatusAccepted, map[string]any{"run": run.ID, "stops": names, "leaves": plan.Left, "other_containers": plan.Others})
}

func (h *maintenancePages) apiBringBack(w http.ResponseWriter, r *http.Request) {
	host, ok := h.apiHostID(w, r, auth.RoleDeployer)
	if !ok {
		return
	}
	run, err := h.bringBack(r, host)
	if err != nil {
		routinesReply(w, maintenanceStatus(err), err)
		return
	}
	hooksReply(w, http.StatusAccepted, map[string]any{"run": run.ID})
}
