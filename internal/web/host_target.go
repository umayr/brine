package web

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

func (h *deployPages) hostEngineAlignment(stack *store.Stack) engineAlignment {
	content, _ := h.Stacks.ReadPkl(stack.Name)
	return h.stacks.engineAlignmentFor(stack, map[string]string{stack.EffectiveEntrypoint(): content})
}

func (h *deployPages) hostSetTarget(w http.ResponseWriter, r *http.Request) {
	if !h.Deploys.PairedOn() {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
		return
	}
	stack, ok := h.hostAccess(w, r, true)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}
	to := r.PostFormValue("host")
	if to == stack.Host {
		h.hostNotice(w, r, hostNoticeData{Tone: "neutral", Title: "No change", Text: "The stack already has this target."})
		return
	}
	if to != "" {
		if _, ok := h.fleet.dir.Get(to); !ok {
			h.hostNotice(w, r, hostNoticeData{Tone: "warn", Title: "Unknown host", Text: "That host is not paired."})
			return
		}
	}
	ctx, cancel := httpx.Detached(r.Context(), 30*time.Second)
	defer cancel()
	made, ok := h.changing(w, r, stack.Name)
	if !ok {
		return
	}
	defer made()
	paused, err := false, error(nil)
	if r.PostFormValue("move") != "" {
		paused, err = h.Deploys.LeaveLostHost(ctx, stack, to, r.PostFormValue("confirm"))
	} else {
		err = h.Deploys.SetTarget(ctx, stack, to)
	}
	if err != nil {
		d := hostNoticeData{Tone: "warn", Title: "The target was not changed", Text: h.targetRefusal(stack, err)}
		if d.Text == "" {
			d.Tone, d.Text = "err", safeError(err)
		}
		h.hostNotice(w, r, d)
		return
	}
	w.Header().Set("HX-Refresh", "true")
	text := "Nothing was moved or removed."
	if paused {
		text += " Git auto-deploy is now off."
	}
	h.hostNotice(w, r, hostNoticeData{Tone: "ok", Title: "Target changed", Text: text})
}

// targetRefusal is why a stack keeps its target, in words, or "" for an error
// that is no refusal.
func (h *deployPages) targetRefusal(stack *store.Stack, err error) string {
	var blocked *hostdeploy.BlockedError
	has, unread := "The stack has containers on its host", "The current host's containers cannot be read"
	if stack.Host == "" {
		here := h.hostName(hostdeploy.LocalHost)
		has, unread = "The stack has containers on "+here, "The containers on "+here+" cannot be read"
	}
	switch {
	case errors.As(err, &blocked):
		return "An earlier deploy request on this stack is not resolved."
	case errors.Is(err, deploys.ErrHasContainers):
		return has + ". Take them down first: moving a stack never removes anything."
	case errors.Is(err, deploys.ErrContainersUnread):
		return unread + ", so Brine cannot tell the stack has none."
	case errors.Is(err, deploys.ErrHostUnreached):
		return "The current host is not connected, so Brine cannot tell the stack has no containers there."
	case errors.Is(err, deploys.ErrNoHost):
		return "Only a stack on a paired host that cannot be reached is moved this way."
	case errors.Is(err, deploys.ErrHostConnected):
		return "The current host is connected. Take the stack down there, then set the target."
	case errors.Is(err, deploys.ErrConfirmName):
		return "Type the stack's name exactly to move it."
	}
	return ""
}

// addHostTarget fills the stack page's host fields.
func (h *deployPages) addHostTarget(ctx context.Context, d *stackDetailData, stack *store.Stack) {
	if h.Deploys.PairedOn() {
		for _, host := range h.fleet.dir.List() {
			name := host.Name
			if name == "" {
				name = host.ID
			}
			d.HostChoices = append(d.HostChoices, targetChoice{ID: host.ID, Name: name, Selected: host.ID == stack.Host})
		}
	}
	id, deploys := h.Deploys.Host(stack)
	if stack.Host != "" && deploys {
		// Delete needs the host. Without it only Brine's record can go.
		host, paired := h.fleet.dir.Get(stack.Host)
		d.HostGone = !paired
		d.ForgetOffered = !paired || !host.Connected || host.Refused != ""
	}
	if !deploys {
		if stack.Host == "" {
			d.LocalDeploy, d.LocalDeploysOff = true, h.Deploys.LocalOff()
		}
		return
	}
	d.HostDeploy, d.LocalDeploy = true, id == hostdeploy.LocalHost
	d.Movable = len(d.HostChoices) > 0 && !d.ForgetOffered
	if d.LocalDeploy && h.LocalData != "" {
		d.LocalDataPath = filepath.Join(h.LocalData, stack.Name)
	}
	d.GitAutoDeploys = h.Deploys.AutoDeploys(stack)
	d.DataUnknown = readOnly(h.unknownData(stack, nil, nil, nil), mayOfContext(ctx))
	d.Earlier = h.earlierVersionOf(ctx, stack, id)
	d.GitAutoStatus = h.stacks.autoStatusOf(stack)
	d.HostName = h.hostName(id)
	// Only what the host lists is offered. If it cannot be asked, nothing beyond
	// Plan is offered and the page says why.
	askCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	actions, aerr := h.Deploys.Requests.Actions(askCtx, id)
	cancel()
	if aerr != nil {
		d.HostActionsUnknown = true
	}
	for _, a := range actions {
		switch a {
		case hostdeploy.ActionUpdate:
			d.HostCanUpdate = true
		case hostdeploy.ActionStart:
			d.HostCanStart = true
		case hostdeploy.ActionStop:
			d.HostCanStop = true
		case hostdeploy.ActionRestart:
			d.HostCanRestart = true
		case hostdeploy.ActionDown:
			d.HostCanDown = true
		case hostdeploy.ActionTeardown:
			d.HostCanTeardown = true
		case hostdeploy.ActionJob:
			d.HostCanRunJob = true
		}
	}
	d.HostCanRecover = slices.Contains(actions, hostdeploy.ActionRecover)
	if d.HostCanUpdate {
		// An update pulls what the host's plan lists, so it needs the list.
		askCtx, cancel = context.WithTimeout(ctx, 3*time.Second)
		support, err := h.Deploys.Requests.Supports(askCtx, id)
		cancel()
		if err != nil || !support.PlanImages {
			d.HostCanUpdate, d.HostNoUpdate = false, "Update is not offered: this host's agent does not report the stack's images. Update the agent. "
		}
	}
	if all, err := h.Deploys.Containers(ctx, id); err == nil {
		d.SetAside = setAsideNames(all[stack.Name])
	}
	rec, err := h.Deploys.Requests.Store.UnresolvedSince(stack.Name, stack.CreatedAt)
	// While Brine is running a request, set-aside containers are that update
	// at work. After one that ended unknown, it is acknowledged first.
	if rec != nil && len(d.SetAside) > 0 {
		if h.Deploys.Following(stack.Name, rec.RequestID) {
			d.SetAside = nil
		} else {
			d.RecoverBlocked = true
		}
	}
	// A paired host may still answer a request; a removed one never does. Records
	// that cannot be read are not known to hold none.
	d.ForgetUnresolved = rec != nil
	if err != nil || (rec != nil && !d.HostGone) {
		d.ForgetOffered = false
	}
	switch {
	case err != nil:
		d.HostNote = "Saved host deploy state cannot be read, so this stack cannot be deployed."
	case rec != nil:
		d.HostNote, d.HostPending = "A deploy request to "+d.HostName+" has no final answer.", true
	}
}

// setAsideNames are the containers an update set aside.
func setAsideNames(containers []engine.ContainerInfo) []string {
	var out []string
	for _, c := range containers {
		if engine.SetAside(c) {
			out = append(out, strings.TrimPrefix(c.Name, "/"))
		}
	}
	sort.Strings(out)
	return out
}
