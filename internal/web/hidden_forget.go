package web

// The hiding of a thing is forgotten once it was read to be mended, so that the
// next time is told again. What was not read now, or not asked for, or is turned
// off, forgets nothing.

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hidden"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// ForgetHidden forgets the hiding of what is mended, by what Brine holds: no
// engine or host is asked for its containers.
func (h *Handler) ForgetHidden(ctx context.Context) error {
	if len(h.Hidden.Records()) == 0 {
		return nil
	}
	see := sight{held: true, records: true, triggers: true, alerts: true, deliveries: true, backups: true, hosts: h.fleet != nil, disks: true,
		drafts: true, people: true, switches: true, audit: true}
	in, _ := h.home.gather(ctx, see, h.inventory())
	return h.Hidden.Forget(time.Now(), h.mendedBy(in))
}

func hasContainerOf(containers []engine.ContainerInfo, stack string) bool {
	return slices.ContainsFunc(containers, func(c engine.ContainerInfo) bool { return c.Stack == stack })
}

// mendedBy says of a record whether in shows its thing to be mended.
func (h *Handler) mendedBy(in attentionInput) func(hidden.Record) bool {
	judged := findings.Judge(in.Facts, in.Now)
	present := map[findings.Identity]bool{}
	for _, item := range in.queue(judged.Findings) {
		present[item.identity] = true
	}
	type source struct {
		what findings.Source
		host string
	}
	unread := map[source]bool{}
	for _, n := range judged.NotJudged {
		unread[source{n.Source, n.Host}] = true
	}
	read := func(sources ...findings.Source) bool {
		return !slices.ContainsFunc(sources, func(what findings.Source) bool { return unread[source{what: what}] })
	}
	paired := func(id string) (hosts.Host, bool) {
		i := slices.IndexFunc(in.Hosts, func(h hosts.Host) bool { return h.ID == id })
		if i < 0 {
			return hosts.Host{}, false
		}
		return in.Hosts[i], true
	}
	// containersOn is the containers of a host, where they were read now.
	containersOn := func(host string) (ok bool) {
		if unread[source{findings.SourceContainers, host}] {
			return false
		}
		if host == hostdeploy.LocalHost {
			return true
		}
		on := in.HostContainers[host]
		return on.State == fleet.Known && on.Why == ""
	}
	stacks := map[string]*store.Stack{}
	for _, st := range in.Stacks {
		stacks[string(st.ID)] = st
	}
	at := func(st *store.Stack) string { return h.at(st) }

	ofStack := func(r hidden.Record) bool {
		st := stacks[r.Stack]
		if st == nil {
			if !read(findings.SourceStacks) {
				return false
			}
			// One named by its "host/name" has no ID that could be read.
			if strings.Contains(r.Stack, "/") {
				return !slices.ContainsFunc(in.Stacks, func(st *store.Stack) bool { return at(st) == r.Stack })
			}
			// One whose data cannot be read is not known to be gone.
			return len(in.Unreadable) == 0
		}
		if !read(findings.SourceStacks) || h.Deploys.Requests.Occupied(st.ID, st.CreatedAt) || h.Deploys.Requests.Moving(st.ID) != nil {
			return false
		}
		host := st.Host
		if host == "" {
			host = hostdeploy.LocalHost
		}
		// Runs that are not of now say nothing. A stack with none has none to say.
		runs, known := in.JobRuns[st.ID]
		ran := !known || runs.Answered && runs.Current
		switch r.Kind {
		case findings.OfContainersKind:
			return containersOn(host) && (r.Job == "" || ran && read(findings.SourceDeploys, findings.SourceStackBackups))
		case findings.JobFailed, findings.JobUnknown, findings.JobNotStarted:
			return ran && containersOn(host) && read(findings.SourceDeploys, findings.SourceStackBackups)
		case findings.JobOverdue:
			// Nothing is found of a host that is away.
			if st.Host != "" {
				if on, ok := paired(st.Host); !read(findings.SourceHosts) || !ok || !on.Connected {
					return false
				}
			}
			return ran
		case findings.ContainersSetAside:
			return containersOn(host)
		case findings.DeployFailed, findings.DeployCancelled, findings.DeployUnknown:
			return read(findings.SourceDeploys) && (r.Job == "" || ran && read(findings.SourceStackBackups))
		case findings.DataUnknown, findings.SnapshotNotDeleted, findings.SnapshotRemovalUnknown:
			return read(findings.SourceDeploys)
		case findings.ChangedOutside:
			// What the last check found is not kept across a restart, so only
			// a check, or a deploy since, says that it is mended.
			if !read(findings.SourceDeploys) {
				return false
			}
			on, hosted := h.Deploys.Host(st)
			if !hosted {
				return false
			}
			facts, err := h.Deploys.Facts(st, on)
			if err != nil {
				return false
			}
			if found, seen := h.Deploys.LastDrift(st.ID, facts.DriftKey); seen {
				return found.Running != "changed"
			}
			return slices.ContainsFunc(in.Deploys, func(d findings.Deploy) bool {
				return d.Record.StackID == st.ID && d.Record.Outcome == hostdeploy.OutcomeSucceeded && d.Record.Sent().After(r.At)
			})
		case findings.ApprovalWaiting, findings.ApprovalExpired:
			return read(findings.SourceWaiting)
		case findings.StackUnreadable, findings.GitSyncFailed:
			return true
		case findings.AutoDeployFailed, findings.AutoDeployRefused, findings.AutoDeployUnknown:
			// Without a pass since Brine started nothing is known, and a failed
			// sync is told in its place.
			_, passed := in.AutoDeploys[at(st)]
			return read(findings.SourceAutoDeploys) && passed && (st.Git == nil || st.Git.SyncError == "")
		case findings.MoveRunning, findings.MoveWaiting, findings.MoveUnknown:
			return read(findings.SourceMoves)
		case findings.StackBackupFailed, findings.StackBackupSkipped, findings.StackBackupUnknown, findings.StackBackupOverdue,
			findings.StackBackupMissing, findings.StackBackupOff, findings.StackBackupMoved:
			return read(findings.SourceStackBackups)
		case findings.StackNoBackup:
			if !read(findings.SourceStackBackups) {
				return false
			}
			if slices.ContainsFunc(in.StackBackups, func(b findings.StackBackup) bool { return b.Stack == at(st) }) {
				return true
			}
			// What a recipe's schedules back up cannot be told without what
			// Brine keeps of them.
			if h.Deploys.SchedulesUnread() != nil {
				return false
			}
			// A stack that is down has no containers to say what it writes.
			containers := in.Containers
			if st.Host != "" {
				containers = in.HostContainers[host].Containers
			}
			return containersOn(host) && hasContainerOf(containers, st.Name)
		case findings.DraftWaiting:
			return !present[findings.Identity{Kind: findings.DraftsUnavailable, Name: "Drafts"}]
		}
		return false
	}

	ofHost := func(r hidden.Record) bool {
		if r.Host != hostdeploy.LocalHost {
			if _, ok := paired(r.Host); !ok {
				return read(findings.SourceHosts)
			}
		}
		switch r.Kind {
		case findings.OfContainersKind, findings.ContainersNotRead:
			return containersOn(r.Host)
		case findings.ContainersNotObserved:
			return in.Observing && containersOn(r.Host)
		case findings.EngineUnavailable:
			if r.Host == hostdeploy.LocalHost {
				return containersOn(r.Host)
			}
			return read(findings.SourceHosts)
		case findings.HostRefused, findings.HostUpgradeFailed, findings.HostUpgrading, findings.HostNotConnected, findings.HostNotUsed:
			return read(findings.SourceHosts)
		case findings.DiskFull:
			disk := in.Disks[r.Host]
			return !unread[source{findings.SourceDisk, r.Host}] && disk != nil && !disk.NearlyFull()
		}
		return false
	}

	ofBrine := func(r hidden.Record) bool {
		switch r.Kind {
		case findings.InventoryUnavailable:
			return read(findings.SourceStacks)
		case findings.DeployRecordsUnavailable:
			return read(findings.SourceDeploys)
		case findings.StackBackupsUnavailable:
			return read(findings.SourceStackBackups)
		case findings.BackupFailed, findings.BackupOverdue, findings.BackupHistoryUnavailable:
			return read(findings.SourceBackups)
		case findings.TriggerExpired, findings.TriggersUnavailable:
			return read(findings.SourceTriggers)
		case findings.TriggerStorageFailing:
			return in.Automation.Incoming == webhooks.WorkerRunning
		case findings.DeliveryStorageFailing:
			return in.Automation.Delivery == webhooks.WorkerRunning
		case findings.DeliveryFailed, findings.DeliveryRetrying, findings.DeliveriesUnavailable:
			return read(findings.SourceDeliveries)
		case findings.AlertLost, findings.AlertDestinationUnreadable, findings.AlertsNotDelivered, findings.AlertsUnavailable:
			return read(findings.SourceAlerts)
		case findings.AuditWriteFailed, findings.AuditUnavailable:
			return read(findings.SourceAudit)
		case findings.DraftWaiting, findings.DraftUnreadable:
			return !present[findings.Identity{Kind: findings.DraftsUnavailable, Name: "Drafts"}]
		case findings.DraftsUnavailable, findings.SwitchesUnreadable, findings.SchedulesNotRunning:
			return true
		case findings.PeopleWaiting, findings.PeopleListNearlyFull:
			return !in.PeopleUnread
		}
		return false
	}

	return func(r hidden.Record) bool {
		switch {
		case present[r.Identity] || in.Off[r.Kind] && slices.Contains(findings.Optional, r.Kind):
			return false
		case r.Stack != "":
			return ofStack(r)
		case r.Host != "":
			return ofHost(r)
		}
		return ofBrine(r)
	}
}
