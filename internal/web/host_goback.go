package web

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// Going back to an earlier version is hostdeploy's: a reviewed deploy of the
// files and images of an earlier successful deploy. Here it is offered, warned
// about and reported.

// earlierStamp is how earlierWhat writes a time: pages show it as they show
// other times (dated), and the API gives it as it is.
const earlierStamp = "2006-01-02 15:04 UTC"

var earlierDated = regexp.MustCompile(`version deployed (\d{4}-\d\d-\d\d \d\d:\d\d UTC)`)

// datedPart is some words, and the time that follows them, if any.
type datedPart struct {
	Text any
	At   time.Time
}

// dated cuts what a page says at the time of an earlier version.
func dated(said any) []datedPart {
	words, _ := said.(string)
	var out []datedPart
	for {
		m := earlierDated.FindStringSubmatchIndex(words)
		if m == nil {
			break
		}
		at, err := time.Parse(earlierStamp, words[m[2]:m[3]])
		if err != nil {
			break
		}
		out, words = append(out, datedPart{Text: words[:m[2]], At: at}), words[m[3]:]
	}
	if len(out) == 0 {
		return []datedPart{{Text: said}}
	}
	return append(out, datedPart{Text: words})
}

// earlierWhat names the version a deploy went back to: its revision, or when
// the deploy that first ran it was made. It is empty for any other request.
func earlierWhat(rec *hostdeploy.Record) string {
	switch {
	case rec.GoBack == "":
		return ""
	case rec.Revision != "":
		return "revision " + rec.Revision
	case rec.GoBackFrom != nil:
		return "the version deployed " + rec.GoBackFrom.UTC().Format(earlierStamp)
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
func (h *deployPages) offerGoBack(ctx context.Context, stack store.StackID, host string, rows []*hostRecordView) {
	// Not a deploy of a deleted stack of this name.
	records, err := h.Deploys.Records(stack)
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
	goBacks, err := h.Deploys.Requests.GoBacks(ctx, stack, host)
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
	// Restore is the kept version of a workspace stack that has the running
	// files, or 0 when they differ in no known way or no version has them.
	Restore int
	// Edited is whether the source also differs from the newest deploy that was
	// not a going back, so that it has changes nothing ever ran.
	Edited bool
}

func (h *deployPages) earlierVersionOf(ctx context.Context, stack *store.Stack, host string) *earlierVersion {
	records, err := h.Deploys.Records(stack.ID)
	if err != nil {
		return nil
	}
	running := hostdeploy.RunningNow(records)
	rec := running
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
	v := &earlierVersion{What: earlierWhat(rec), WhatAt: earlierAt(rec), At: rec.CreatedAt, Source: "workspace"}
	if stack.Git != nil {
		v.Source = "Git"
	}
	v.Differs, _ = h.Deploys.SourceSince(ctx, stack, rec)
	if v.Differs != "differs" {
		return v
	}
	if newest := newestForward(records, host, rec); newest != nil {
		since, _ := h.Deploys.SourceSince(ctx, stack, newest)
		v.Edited = since == "differs"
	}
	if stack.Git == nil && running.FilesDigest != "" {
		// Without the history there is no Restore to offer, and History says why.
		versions, _ := h.Versions.List(ctx, stack, 0, -1)
		if i := slices.IndexFunc(versions, func(kept history.Version) bool { return kept.Digest == running.FilesDigest }); i >= 0 {
			v.Restore = versions[i].Number
		}
	}
	return v
}

// newestForward is the newest successful deploy on host before back that
// deployed the source, not an earlier version.
func newestForward(records []*hostdeploy.Record, host string, back *hostdeploy.Record) (newest *hostdeploy.Record) {
	for _, r := range records {
		if r.Host == host && r.Succeeded() && hostdeploy.IsDeploy(r.ActionName()) && r.GoBack == "" && r.Base == "" &&
			r.Sent().Before(back.Sent()) && (newest == nil || r.Sent().After(newest.Sent())) {
			newest = r
		}
	}
	return newest
}

const autoDeployPaused = "Auto-deploy is paused. Turn it on again in the stack's Git settings."
