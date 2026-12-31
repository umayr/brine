package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// Needs attention as a program gets it, from the same gathering as the page. The
// role and account decide what of it is read, not how they signed in: a token
// gets what its owner's browser would.

// Attention answers r, by its role. A limited token is answered of stacks only.
func (h *Handler) Attention(r *http.Request) findings.Answer {
	if auth.Limited(r.Context()) {
		stacks, bound := auth.Bounds(r.Context())
		return h.home.heldAttention(r.Context(), stacks, !bound)
	}
	owner, account := auth.IsOwner(r), auth.IsAccount(r)
	records := account
	// A browser session that has ended is told of no records.
	if auth.CookieAuthenticated(r) {
		ok, done := h.home.session(r)
		defer done()
		records = ok
	}
	// Who is owner decides what more than a viewer's is told: each of these has
	// its page or route for an owner alone, though a page's queue may say more.
	see := sight{records: records, triggers: records && owner, alerts: records && owner, deliveries: owner, backups: owner, hosts: h.fleetOn(r), disks: h.home.liveAllowed(r),
		drafts: owner, people: owner, switches: owner, audit: owner}
	in, _ := h.home.gather(r.Context(), see, h.inventory())
	judged := findings.Judge(in.Facts, in.Now)
	var told, others []findings.Told
	for _, item := range in.queue(judged.Findings) {
		h.hides(&item, in.Now)
		if item.Other {
			others = append(others, h.told(item))
		} else {
			told = append(told, h.told(item))
		}
	}

	hidden := findings.WhyNotToAccount
	if account && !auth.CookieAuthenticated(r) {
		hidden = findings.WhyNotToToken
	}
	var unjudged []findings.Unjudged
	add := func(source findings.Source, why string) {
		unjudged = append(unjudged, findings.Unjudged{Source: source, Why: why})
	}
	for _, n := range judged.NotJudged {
		if h.switchedOff(n.Source) {
			continue
		}
		seen := true
		switch n.Source {
		case findings.SourceHosts, findings.SourceDeploys, findings.SourceStackBackups:
			seen = account
		case findings.SourceDisk:
			seen = see.disks
		case findings.SourceTriggers, findings.SourceAlerts:
			seen = owner
		case findings.SourceDeliveries:
			seen = see.deliveries
		case findings.SourceBackups:
			seen = see.backups
		case findings.SourceAudit:
			seen = see.audit
		}
		why := findings.WhyNotRead
		switch {
		case !seen:
			why = hidden
		case n.Failed:
			why = findings.WhyFailed
		}
		unjudged = append(unjudged, h.unjudged(n, why))
	}
	unjudged = append(unjudged, h.home.removedHosts(in)...)
	for source, seen := range map[findings.Source]bool{findings.SourceDrafts: see.drafts, findings.SourcePeople: see.people, findings.SourceSwitches: see.switches} {
		if !seen {
			add(source, hidden)
		}
	}
	if slices.ContainsFunc(told, func(t findings.Told) bool { return t.Kind == findings.DraftsUnavailable }) {
		add(findings.SourceDrafts, findings.WhyFailed)
	}
	if in.PeopleUnread {
		add(findings.SourcePeople, findings.WhyFailed)
	}
	return answer(told, others, unjudged, in.Off)
}

// AttentionOfStacks is Attention of a token that is for these stacks alone, such
// as an agent's.
func (h *Handler) AttentionOfStacks(ctx context.Context, stacks []auth.BoundStack) findings.Answer {
	return h.home.heldAttention(ctx, stacks, false)
}

// switchedOff is whether what source is read from is off, or not there, which
// leaves nothing to judge.
func (h *Handler) switchedOff(source findings.Source) bool {
	switch source {
	case findings.SourceHosts:
		return h.fleet == nil || len(h.fleet.dir.List()) == 0
	case findings.SourceStackBackups, findings.SourceTriggers, findings.SourceDeliveries, findings.SourceAlerts:
		return h.Webhooks == nil && !h.WebhooksFailed
	case findings.SourceBackups:
		return h.backup() == nil
	}
	return false
}

// heldWords stand for what a host, an engine or Git said, which may name what
// is not the token's.
const heldWords = "The stack's page says more."

var heldReasons = map[findings.Kind]bool{
	findings.DeployFailed: true, findings.DeployCancelled: true, findings.DeployUnknown: true, findings.GitSyncFailed: true,
	findings.MoveRunning: true, findings.MoveWaiting: true, findings.MoveUnknown: true,
}

// heldAttention is what is wrong with the stacks a token is held to, or with all
// of them, and nothing else: no host's own findings, nothing of Brine's, and
// nothing that names another stack.
func (h *homePages) heldAttention(ctx context.Context, stacks []auth.BoundStack, all bool) findings.Answer {
	inv := h.inventory()
	// A stack of the token's that cannot be read cannot be told from one made
	// since under its ID, so it is only said that one could not be read.
	unread := all && len(inv.unreadable) > 0
	if !all {
		held := auth.Proposal{Stacks: stacks}
		inv.stacks = slices.DeleteFunc(slices.Clone(inv.stacks), func(s *store.Stack) bool { return !held.Covers(s.ID, s.CreatedAt) })
		inv.unreadable = nil
		for _, bound := range stacks {
			if _, err := h.Stacks.Get(bound.Ref()); err != nil && !errors.Is(err, store.ErrStackNotFound) {
				unread = true
			}
		}
	}
	see := sight{records: true, hosts: h.fleet != nil && len(h.fleet.dir.List()) > 0}
	in, _ := h.gather(ctx, see, inv)
	judged := findings.Judge(in.Facts, in.Now)

	// The stacks, by "host/name", and the hosts they are on.
	mine, on := map[string]store.StackID{}, map[string]bool{}
	for _, s := range in.Stacks {
		mine[h.at(s)], on[cmp.Or(s.Host, hostdeploy.LocalHost)] = s.ID, true
	}
	for _, s := range in.Unreadable {
		mine[h.atOf(s.Host, s.Name)], on[cmp.Or(s.Host, hostdeploy.LocalHost)] = "", true
	}
	var told []findings.Told
	for _, item := range in.queue(judged.Findings) {
		id, ok := mine[item.about.Stack]
		if !ok || id != "" && item.about.StackID != "" && item.about.StackID != id {
			continue
		}
		if heldReasons[item.code] {
			item.Reason = heldWords
		}
		h.hides(&item, in.Now)
		told = append(told, h.told(item))
	}

	var unjudged []findings.Unjudged
	for _, n := range judged.NotJudged {
		switch n.Source {
		case findings.SourceContainers, findings.SourceJobRuns:
			if !on[n.Host] {
				continue
			}
		case findings.SourceStacks, findings.SourceDeploys, findings.SourceAutoDeploys, findings.SourceWaiting, findings.SourceMoves:
		case findings.SourceStackBackups:
			if h.switchedOff(n.Source) {
				continue
			}
		default:
			continue
		}
		why := findings.WhyNotRead
		if n.Failed {
			why = findings.WhyFailed
		}
		unjudged = append(unjudged, h.unjudged(n, why))
	}
	unjudged = append(unjudged, h.removedHosts(in)...)
	if unread {
		unjudged = append(unjudged, findings.Unjudged{Source: findings.SourceStacks, Why: findings.WhyFailed})
	}
	// The same whatever Brine has, so that it tells nothing of it.
	for _, source := range []findings.Source{findings.SourceOtherStacks, findings.SourceHosts, findings.SourceDisk, findings.SourceTriggers,
		findings.SourceDeliveries, findings.SourceAlerts, findings.SourceBackups, findings.SourceAudit, findings.SourceDrafts, findings.SourcePeople,
		findings.SourceSwitches} {
		unjudged = append(unjudged, findings.Unjudged{Source: source, Why: findings.WhyNotToToken})
	}
	return answer(told, nil, unjudged, in.Off)
}

// unjudged is n as a program is told it, with its host's name.
func (h *Handler) unjudged(n findings.NotJudged, why string) findings.Unjudged {
	if n.HostName == "" && n.Host != "" {
		n.HostName = h.hostName(n.Host)
	}
	return findings.Unjudged{Source: n.Source, Host: n.Host, HostName: n.HostName, Why: why}
}

// removedHosts are those a stack is on that are not paired any more, whose
// containers nothing else would say are not read.
func (h *homePages) removedHosts(in attentionInput) (out []findings.Unjudged) {
	if in.HostsRead != findings.Done {
		return nil
	}
	known := map[string]bool{}
	for _, host := range in.Hosts {
		known[host.ID] = true
	}
	for _, s := range in.Stacks {
		if s.Host != "" && !known[s.Host] {
			known[s.Host] = true
			out = append(out, findings.Unjudged{Source: findings.SourceContainers, Host: s.Host, HostName: h.hostName(s.Host), Why: findings.WhyNotRead})
		}
	}
	return out
}

// told is an item as a program is told it.
func (h *Handler) told(item attentionItem) findings.Told {
	s := item.about
	if s.HostName == "" && s.Host != "" {
		s.HostName = h.hostName(s.Host)
	}
	out := findings.Told{Kind: item.code, Severity: findings.Severity(item.Sev), Word: item.Kind, Reason: item.Reason, Ended: item.Since,
		About: findings.About{Name: s.Name, Host: s.Host, HostName: s.HostName, Stack: s.Stack, StackID: string(s.StackID), Project: s.Project,
			Service: s.Service, Container: s.Container, Job: s.Job}}
	if len(item.records) > 0 {
		out.Hidden = true
		if until := item.record().Until; !until.IsZero() {
			out.HiddenUntil = &until
		}
	}
	// A time of judging says nothing of since when.
	if item.sinceIs != findings.Judged && !item.At.IsZero() {
		at := item.At.UTC()
		out.Since, out.SinceIs = &at, item.sinceIs
	}
	return out
}

// answer puts an Answer together, with empty lists and not null ones.
func answer(told, others []findings.Told, unjudged []findings.Unjudged, off map[findings.Kind]bool) findings.Answer {
	slices.SortStableFunc(unjudged, func(a, b findings.Unjudged) int {
		return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.Host, b.Host))
	})
	turnedOff := []findings.Kind{}
	for _, kind := range findings.Optional {
		if off[kind] {
			turnedOff = append(turnedOff, kind)
		}
	}
	return findings.Answer{Off: turnedOff, AllClear: len(told) == 0 && len(unjudged) == 0,
		Findings: append([]findings.Told{}, told...), Others: append([]findings.Told{}, others...), NotJudged: append([]findings.Unjudged{}, unjudged...)}
}
