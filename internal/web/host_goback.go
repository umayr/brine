package web

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// Going back to an earlier version is hostdeploy's: a reviewed deploy of the
// files and images of an earlier successful deploy. Here it is offered, warned
// about and reported.

// earlierWhat names the version a deploy went back to: its revision, or when
// the deploy that first ran it was made. It is empty for any other request.
func earlierWhat(rec *hostdeploy.Record) string {
	switch {
	case rec.GoBack == "":
		return ""
	case rec.Revision != "":
		return "revision " + rec.Revision
	case rec.GoBackFrom != nil:
		return "the version of " + rec.GoBackFrom.UTC().Format("2006-01-02 15:04 UTC")
	}
	return "an earlier version"
}

// earlierAt is when the version a deploy went back to was deployed, where no
// revision names it, so that the pages can give the time as they give others.
func earlierAt(rec *hostdeploy.Record) *time.Time {
	if rec.GoBack == "" || rec.Revision != "" {
		return nil
	}
	return rec.GoBackFrom
}

// hasData reports whether the plan names storage that going back leaves as the
// newer version wrote it: a volume, or a file or folder bound from the host.
func hasData(plan *agentapi.DeployPlan) bool {
	for _, c := range plan.GetChanges() {
		switch c.GetResource().GetKind() {
		case "volume", "file", "folder":
			return true
		}
	}
	for _, c := range plan.GetChecks().GetItems() {
		if c.GetId() == "bind.source" {
			return true
		}
	}
	return false
}

// offerGoBack marks the history rows that can be gone back to, and says on the
// others what is missing. It asks the host once, and only when a row is a
// candidate.
func (h *Handler) offerGoBack(ctx context.Context, stack, host string, rows []*hostRecordView) {
	// Not a deploy of a deleted stack of this name.
	records, err := h.deploys.Records(stack)
	if err != nil {
		return
	}
	running := hostdeploy.RunningNow(records)
	byID := map[string]*hostdeploy.Record{}
	for _, rec := range records {
		if rec.Succeeded() && rec.Host == host && (running == nil || rec.RequestID != running.RequestID) {
			byID[rec.RequestID] = rec
		}
	}
	if len(byID) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	goBacks, err := h.hostDeploy.GoBacks(ctx, stack, host)
	for _, row := range rows {
		rec := byID[row.RequestID]
		if rec == nil {
			continue
		}
		if err != nil {
			row.GoBackMissing = "the host could not be asked"
			continue
		}
		var missing *hostdeploy.GoBackError
		if _, _, ierr := goBacks.Images(rec); errors.As(ierr, &missing) {
			row.GoBackMissing = missing.Missing
		} else {
			row.CanGoBack = ierr == nil
		}
	}
}

// earlierVersion is what the stack page says while an earlier version runs.
type earlierVersion struct {
	What   string
	WhatAt *time.Time
	At     time.Time
	// Source is where the stack's files come from, and Differs how they compare
	// with what runs: "differs", "same", or "unknown" when they cannot be read.
	Source, Differs string
}

func (h *Handler) earlierVersionOf(ctx context.Context, stack *store.Stack, host string) *earlierVersion {
	records, err := h.deploys.Records(stack.Name)
	if err != nil {
		return nil
	}
	rec := hostdeploy.RunningNow(records)
	// A restore runs an earlier deploy's files, and one that had itself gone
	// back still is an earlier version.
	for rec != nil && rec.GoBack == "" && rec.Base != "" {
		i := slices.IndexFunc(records, func(r *hostdeploy.Record) bool { return r.RequestID == rec.Base })
		if i < 0 {
			break
		}
		rec = records[i]
	}
	if rec == nil || rec.GoBack == "" || rec.Host != host || !rec.Succeeded() {
		return nil
	}
	v := &earlierVersion{What: earlierWhat(rec), WhatAt: earlierAt(rec), At: rec.CreatedAt, Source: "workspace", Differs: "unknown"}
	if stack.Git != nil {
		v.Source = "Git"
	}
	src, err := h.deploys.Source(ctx, stack, nil)
	if err != nil {
		return v
	}
	digest, err := hostdeploy.ArchiveDigest(src)
	switch {
	case err != nil:
	case digest == rec.ArchiveDigest:
		v.Differs = "same"
	default:
		v.Differs = "differs"
	}
	return v
}

// GoBackResult is what a go back made over the API did besides the deploy.
type GoBackResult struct {
	hostdeploy.AutomateResult
	Paused bool
	// Changed names the variables that differ from that deploy, and Known is
	// false when Brine cannot tell.
	Changed []string
	Known   bool
}

// AutomateHostGoBack plans and applies a go back to the deploy with the request
// ID earlier, as the review page does, with rollback where the host supports it.
// pause turns Git auto-deploy off before anything is sent.
func (h *Handler) AutomateHostGoBack(ctx context.Context, name, actor, earlier string, pause bool) (GoBackResult, error) {
	var out GoBackResult
	stack, err := h.store.Get(name)
	if err != nil {
		return out, err
	}
	host, ok := h.deploys.Host(stack)
	if !ok {
		return out, hostdeploy.ErrNotDeployable
	}
	vars, err := h.deploys.Variables(name)
	if err != nil {
		return out, deploys.ErrVariables
	}
	in := hostdeploy.PlanInput{Stack: name, Host: host, Actor: actor, Variables: vars, DeployOptions: hostdeploy.DeployOptions{GoBack: earlier, Rollback: hostdeploy.IfSupported}}
	if pause && h.GitAutoDeploys(stack) {
		in.BeforeSend = func() error {
			err := h.pauseAutoDeploy(name)
			out.Paused = err == nil
			return err
		}
	}
	out.AutomateResult, err = h.hostDeploy.Automate(ctx, in, nil)
	if out.Record != nil {
		out.Changed, out.Known = h.changedSince(out.Record)
	}
	return out, err
}

// changedSince names the variables that differ between a go back and the deploy
// it goes back to.
func (h *Handler) changedSince(rec *hostdeploy.Record) ([]string, bool) {
	earlier, err := h.hostDeploy.Store.Load(rec.Stack, rec.GoBack)
	if err != nil {
		return nil, false
	}
	names, known := h.hostDeploy.Store.ChangedVariables(earlier, rec)
	// As the Variables pages name them.
	for i, name := range names {
		names[i] = strings.TrimPrefix(name, configvars.Prefix)
	}
	return names, known
}

// ErrPauseAutoDeploy means Git auto-deploy could not be turned off, so the go
// back that asked for it was not sent.
var ErrPauseAutoDeploy = errors.New("Git auto-deploy could not be paused")

const autoDeployPaused = "Auto-deploy is paused. Turn it on again in the stack's Git settings."

// pauseAutoDeploy turns Git auto-deploy off.
func (h *Handler) pauseAutoDeploy(name string) error {
	stack, err := h.store.Get(name)
	if err == nil && stack.Git == nil {
		err = errors.New("the stack is not Git-backed")
	}
	if err == nil {
		src := *stack.Git
		src.AutoDeploy = false
		err = h.store.UpdateGitSource(name, &src)
	}
	if err != nil {
		log.Printf("stack %s: auto-deploy could not be paused: %v", name, err)
		return ErrPauseAutoDeploy
	}
	return nil
}
