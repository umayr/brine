// Package findings decides what is wrong. It takes facts that were read
// elsewhere, and the time, and says what needs a person: it reads nothing and
// knows no page, address, button or role. What shows a finding, as the pages
// do, decides what to link, how to order and who may see it.
package findings

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Optional are the kinds that can be turned off, in the order they are listed.
// Nothing that says of a failure, an unknown outcome, an unread source or a
// matter of security is one. ContainersSetAside is not: of an update that did
// not end, it can be all that says a stack is down.
var Optional = []Kind{StackNoBackup, ChangedOutside, DiskFull, TriggerExpired}

// Severity is how bad a finding is. Unknown is its own severity: it is never
// counted as failed and never as fine.
type Severity string

const (
	Err     Severity = "err"
	Unknown Severity = "unknown"
	Warn    Severity = "warn"
)

// rank orders severities, the worst first.
func (s Severity) rank() int {
	switch s {
	case Err:
		return 0
	case Unknown:
		return 1
	}
	return 2
}

// Kind is the fixed word for programs for what a finding is of. The word shown
// to people is Finding.Word.
type Kind string

const (
	InventoryUnavailable Kind = "inventory_unavailable"
	StackUnreadable      Kind = "stack_unreadable"

	ContainersNotRead     Kind = "containers_not_read"
	ContainersNotObserved Kind = "containers_not_observed"
	// Of one container, and of a stack by the worst of its containers.
	ContainerCrashed      Kind = "container_crashed"
	ContainerKilled       Kind = "container_killed"
	ContainerRestarting   Kind = "container_restarting"
	ContainerUnhealthy    Kind = "container_unhealthy"
	ContainerWaiting      Kind = "container_waiting_for_storage"
	ContainerNoNetwork    Kind = "container_no_network"
	ContainerStateUnknown Kind = "container_state_unknown"
	JobFailed             Kind = "job_failed"
	JobUnknown            Kind = "job_unknown"
	JobWarning            Kind = "job_warning" // it runs, badly
	ContainersSetAside    Kind = "containers_set_aside"

	HostRefused       Kind = "host_refused"
	HostUpgradeFailed Kind = "host_upgrade_failed"
	HostUpgrading     Kind = "host_upgrading"
	HostNotConnected  Kind = "host_not_connected"
	HostNotUsed       Kind = "host_not_used"
	EngineUnavailable Kind = "engine_unavailable"
	DiskFull          Kind = "disk_full"

	DeployFailed             Kind = "deploy_failed"
	DeployCancelled          Kind = "deploy_cancelled"
	DeployUnknown            Kind = "deploy_unknown"
	DeployRecordsUnavailable Kind = "deploy_records_unavailable"
	DataUnknown              Kind = "data_unknown"
	SnapshotNotDeleted       Kind = "snapshot_not_deleted"
	SnapshotRemovalUnknown   Kind = "snapshot_removal_unknown"
	ChangedOutside           Kind = "changed_outside"
	ApprovalWaiting          Kind = "approval_waiting"
	ApprovalExpired          Kind = "approval_expired"
	GitSyncFailed            Kind = "git_sync_failed"
	AutoDeployFailed         Kind = "auto_deploy_failed"
	AutoDeployRefused        Kind = "auto_deploy_refused"
	AutoDeployUnknown        Kind = "auto_deploy_unknown"
	MoveRunning              Kind = "move_running"
	MoveWaiting              Kind = "move_waiting"
	MoveUnknown              Kind = "move_unknown"

	StackBackupFailed       Kind = "stack_backup_failed"
	StackBackupSkipped      Kind = "stack_backup_skipped"
	StackBackupUnknown      Kind = "stack_backup_unknown"
	StackBackupOverdue      Kind = "stack_backup_overdue"
	StackBackupMissing      Kind = "stack_backup_missing"
	StackBackupOff          Kind = "stack_backup_off"
	StackBackupMoved        Kind = "stack_backup_other_target"
	StackBackupsUnavailable Kind = "stack_backups_unavailable"
	StackNoBackup           Kind = "stack_no_backup"

	// JobNotStarted is a job that a deploy stopped and that could not be
	// started again.
	JobNotStarted Kind = "job_not_started"
	// JobOverdue is a job that was not started at a time of its schedule, or the
	// data of a service, Subject.Service, that was not saved at one of its own.
	JobOverdue Kind = "job_overdue"

	// Brine's backup of itself.
	BackupFailed             Kind = "backup_failed"
	BackupOverdue            Kind = "backup_overdue"
	BackupHistoryUnavailable Kind = "backup_history_unavailable"

	TriggerExpired         Kind = "trigger_expired"
	TriggersUnavailable    Kind = "triggers_unavailable"
	TriggerStorageFailing  Kind = "trigger_storage_failing"
	DeliveryStorageFailing Kind = "delivery_storage_failing"
	DeliveryFailed         Kind = "webhook_delivery_failed"
	DeliveryRetrying       Kind = "webhook_retrying"
	DeliveriesUnavailable  Kind = "webhook_history_unavailable"

	AlertLost                  Kind = "alert_lost"
	AlertDestinationUnreadable Kind = "alert_destination_unreadable"
	AlertsNotDelivered         Kind = "alerts_not_delivered"
	AlertsUnavailable          Kind = "alerts_unavailable"
	AuditWriteFailed           Kind = "audit_write_failed"
	AuditUnavailable           Kind = "audit_unavailable"
)

// When says what a finding's Since is the time of. It is empty where there is
// no time.
type When string

const (
	// Judged: since when is not known; it was so at the time of the judgement.
	Judged       When = "judged"
	Happened     When = "happened"
	LastSync     When = "last_sync"
	LastSeen     When = "last_seen"
	LastAnswered When = "last_answered"
	LastSuccess  When = "last_success"
	Tried        When = "tried"
	ReadAt       When = "read"
	Planned      When = "planned"
	Ended        When = "ended"
	RestoreBegan When = "restore"
	DeployBegan  When = "deploy"
)

// Subject is what a finding is about, as far as each applies.
type Subject struct {
	// Name is what it is called: the stack's name, the host's, the container's,
	// an endpoint's, or else what it is, such as "Audit log".
	Name string
	// Host is the host's ID, "local" for Brine's own machine.
	Host, HostName string
	// Stack is the "host/name" of a stack, StackName its name alone and StackID
	// its ID where it is known.
	Stack, StackName string
	StackID          store.StackID
	// Project is the Compose project of a container that is of no stack of
	// Brine's.
	Project   string
	Service   string
	Container string // ID
	Job       string
}

// Finding is one thing that needs a person. Reason is text the system
// reported (engine status, sync error, delivery error), not Brine's guess.
type Finding struct {
	Kind     Kind
	Severity Severity
	// Word is what is shown to people for it.
	Word, Reason string
	Subject      Subject
	Since        time.Time // zero when no time was reported
	SinceIs      When
	// Ended is the engine's own "12 minutes ago" for a container that ended.
	Ended string
	// Count is how many there are, of containers set aside, or how many times a
	// delivery was tried.
	Count int
	// Every is the schedule's interval, of an overdue backup of Brine's.
	Every time.Duration
	// Request is the request of a finding that a deploy record made. Backup is
	// set when it ran a stack's scheduled backup, and Acknowledged when a person
	// has acknowledged its unknown outcome.
	Request              string
	Backup, Acknowledged bool
	// Run is the run of a job that a finding is of, or that the record of a job's
	// start would have made.
	Run string
	// Other is set for a container that belongs to none of Brine's stacks. It is
	// listed apart and not counted.
	Other bool
	// Occurrence says which time of the thing this is, as a set: the request,
	// run, delivery or missed time, the containers it is about, or nothing where
	// there is none. None of it changes while the same thing lasts.
	Occurrence []string
	// OfContainers is set for what containers say.
	OfContainers bool
}

// once is the occurrence of one thing that has an ID, or none where it has none.
func once(id string) []string {
	if id == "" {
		return nil
	}
	return []string{id}
}

// Source is something facts are read from.
type Source string

const (
	SourceStacks       Source = "stacks"
	SourceContainers   Source = "containers"
	SourceHosts        Source = "hosts"
	SourceDisk         Source = "disk"
	SourceJobRuns      Source = "job_runs"
	SourceDeploys      Source = "deploys"
	SourceAutoDeploys  Source = "auto_deploys"
	SourceWaiting      Source = "waiting_plans"
	SourceMoves        Source = "moves"
	SourceStackBackups Source = "stack_backups"
	SourceTriggers     Source = "triggers"
	SourceDeliveries   Source = "webhook_deliveries"
	SourceAlerts       Source = "alerts"
	SourceBackups      Source = "backups"
	SourceAudit        Source = "audit"
)

// Read is what became of reading a source. The zero value is that nobody read
// it, so that a source left out of the facts is never taken as fine.
type Read int

const (
	Unread Read = iota
	Done
	Failed
)

// NotJudged is something nothing is said of, as it was not read.
type NotJudged struct {
	Source Source
	// Host is set for a source that each host has of its own.
	Host, HostName string
	// Failed is set where reading it was tried and failed.
	Failed bool
}

// Result is what Judge found, and what it could not judge. That a thing has no
// finding says it is fine only when nothing of it is NotJudged.
type Result struct {
	Findings  []Finding
	NotJudged []NotJudged
}

// Facts are what was read. Each source says what became of reading it, so one
// unreadable source never hides, or fakes, another. What a failed read left
// behind of the stacks, containers, triggers or Brine's backups is not judged.
type Facts struct {
	// Off are the kinds of Optional that are turned off: none of them is found.
	Off map[Kind]bool
	// Names are the paired hosts, which a stack's host is named by.
	Names hosts.Namer
	// PendingAfter is how old an unfinished request is before its outcome is
	// taken as unknown.
	PendingAfter time.Duration

	StacksRead Read
	Stacks     []*store.Stack
	// Unreadable are the stacks that are not in Stacks, as their data cannot be
	// read.
	Unreadable []store.UnreadableStack

	// ContainersRead and Containers are of Brine's own machine, and Local is its
	// read when it failed.
	ContainersRead Read
	Containers     []engine.ContainerInfo
	Local          fleet.Reading
	// Machine is what Brine's own machine is called, and LocalName the same,
	// set when more than one host is shown.
	Machine, LocalName string

	HostsRead Read
	// Hosts are the paired hosts, as the directory knows them.
	Hosts []hosts.Host
	// HostContainers is Brine's newest read of each host's containers, by host
	// ID, from reads already made.
	HostContainers map[string]fleet.Reading
	// Disks are the engine disks by host ID, Brine's own machine's too. A host
	// with none was not read.
	Disks map[string]*Disk

	// DeploysRead is of the records, what hosts noted and what the last checks
	// found changed. Deploys are the records of the host that deploys each
	// stack; reviewed requests that were never sent are left out.
	DeploysRead Read
	Deploys     []Deploy
	Noted       []Noted
	// JobRuns is what is known of the runs of each stack's jobs. A stack that is
	// not in it has none, and its job containers are all there is to go by.
	JobRuns map[store.StackID]deploys.StackRuns
	// Changed is the stacks changed outside Brine.
	Changed []string
	// AutoDeploys is what the last Git auto-deploy pass of each stack came to,
	// by its "host/name".
	AutoDeploysRead Read
	AutoDeploys     map[string]deploys.AutoDeployStatus
	// Waiting are the plans that wait for a second person.
	WaitingRead Read
	Waiting     []WaitingPlan
	// Moves are the stacks with a move to another host. One whose move cannot
	// be read is among them, with why.
	MovesRead Read
	Moves     []Move

	// StackBackups are the stacks' scheduled backup jobs, which are not Brine's
	// backup of itself (Backups below).
	StackBackupsRead Read
	StackBackups     []StackBackup

	TriggersRead Read
	Triggers     []webhooks.Trigger
	// Automation is the health of the webhook workers.
	Automation webhooks.Health

	DeliveriesRead Read
	Deliveries     []Delivery

	AlertsRead   Read
	Destinations []webhooks.AlertDestination
	AlertsLost   bool
	// Observing says alerts are made of the containers of each host.
	Observing bool

	// Backups is every recorded snapshot outcome; BackupInterval is the
	// configured schedule (0: manual only, so nothing can be overdue).
	BackupsRead    Read
	Backups        []backup.Record
	BackupInterval time.Duration

	// Audit is the audit log's status; nil when it was not read.
	Audit *audit.Status
}

// judging is one Judge at work.
type judging struct {
	Facts
	now time.Time
	// toldJobs is each stack and job, joined by a NUL, that a request's or a
	// backup's own finding already names.
	toldJobs map[string]bool
	// ours is every stack of Brine's, on any host; nil when they could not be
	// read, and then no container is said to be another's.
	ours map[string]bool
	// runs are JobRuns by the stack's "host/name", and backupJobs its backup job.
	runs       map[string]deploys.StackRuns
	backupJobs map[string]string
}

// at is the "host/name" of a stack of host, "" or "local" for this machine.
func (j *judging) at(host, name string) string {
	if host == hostdeploy.LocalHost {
		host = ""
	}
	return hosts.StackAt(j.Names, host, name)
}

// of is the subject of a finding about the stack at "host/name".
func of(at string) Subject {
	_, name, _ := strings.Cut(at, "/")
	return Subject{Name: name, Stack: at, StackName: name}
}

// Judge says what needs a person, as of now, by these facts. It is in no order
// that means anything but that the same facts give the same findings.
func Judge(f Facts, now time.Time) Result {
	// What a failed read left is not judged.
	if f.StacksRead == Failed {
		f.Stacks = nil
	}
	if f.ContainersRead == Failed {
		f.Containers = nil
	}
	if f.TriggersRead == Failed {
		f.Triggers = nil
	}
	if f.BackupsRead == Failed {
		f.Backups = nil
	}
	j := &judging{Facts: f, now: now, toldJobs: map[string]bool{}}
	if j.StacksRead != Failed {
		j.ours = map[string]bool{}
		for _, s := range j.Stacks {
			j.ours[j.at(s.Host, s.Name)] = true
		}
		for _, s := range j.Unreadable {
			j.ours[j.at(s.Host, s.Name)] = true
		}
	}

	j.runs, j.backupJobs = map[string]deploys.StackRuns{}, map[string]string{}
	for _, s := range j.Stacks {
		if runs, ok := j.JobRuns[s.ID]; ok {
			j.runs[j.at(s.Host, s.Name)] = runs
		}
		j.backupJobs[j.at(s.Host, s.Name)] = s.BackupJob
	}
	j.StackBackups = slices.Clone(j.StackBackups)
	for i, b := range j.StackBackups {
		j.StackBackups[i].JobSucceeded = j.jobSucceeded(b.Stack)
	}

	var out []Finding
	out = append(out, j.stacksNotRead()...)
	latest := j.latestDeploys()
	covered := j.coveredJobs()
	// Of one job only one thing is said, so the order of these three counts.
	out = append(out, j.notStartedFindings()...)
	out = append(out, j.deployFindings(latest, covered)...)
	out = append(out, j.runFindings()...)
	out = append(out, j.overdueFindings()...)
	out = append(out, j.containerFindings()...)
	out = append(out, j.stackFindings()...)
	out = append(out, j.deliveryFindings()...)
	out = append(out, j.alertFindings()...)
	out = append(out, j.auditFindings()...)
	out = append(out, j.deliveriesUnavailable()...)
	out = append(out, j.unknownData()...)
	out = append(out, j.stuckRemovals()...)
	out = append(out, j.interrupted(latest)...)
	out = append(out, j.triggerFindings()...)
	out = append(out, j.backupFindings()...)
	out = append(out, j.stackBackupFindings()...)
	out = append(out, j.noBackupFindings()...)
	out = append(out, j.hostFindings()...)
	out = slices.DeleteFunc(out, func(f Finding) bool { return j.Off[f.Kind] && slices.Contains(Optional, f.Kind) })
	j.identify(out)
	return Result{Findings: out, NotJudged: j.notJudged()}
}

// identify fills in the ID and the host of the stack each finding is about.
func (j *judging) identify(out []Finding) {
	type stack struct {
		id   store.StackID
		host string
	}
	byAt := map[string]stack{}
	for _, s := range j.Unreadable {
		byAt[j.at(s.Host, s.Name)] = stack{host: cmp.Or(s.Host, hostdeploy.LocalHost)}
	}
	for _, s := range j.Stacks {
		byAt[j.at(s.Host, s.Name)] = stack{s.ID, cmp.Or(s.Host, hostdeploy.LocalHost)}
	}
	for i := range out {
		about := &out[i].Subject
		if s, ok := byAt[about.Stack]; ok {
			about.StackID, about.Host = cmp.Or(about.StackID, s.id), cmp.Or(about.Host, s.host)
		}
	}
}

// stacksNotRead is what says that the stacks, or this machine's containers,
// could not be read, and which stacks' data cannot be.
func (j *judging) stacksNotRead() (out []Finding) {
	if j.StacksRead == Failed {
		out = append(out, Finding{Kind: InventoryUnavailable, Severity: Err, Word: "Inventory unavailable", Reason: "No current inventory was returned.",
			Subject: Subject{Name: "Stacks"}, Since: j.now, SinceIs: Judged})
	}
	if j.ContainersRead == Failed {
		f := containersNotRead(j.Machine, hostdeploy.LocalHost, j.Local)
		// A paired host's agent says that its engine is down. Of this machine the
		// failed read does, agent or none, and it is as wrong.
		if j.Local.Why == fleet.EngineDown {
			f.Kind, f.Severity, f.Word = EngineUnavailable, Err, engineUnavailableWord
		}
		out = append(out, f)
	}
	for _, s := range j.Unreadable {
		out = append(out, Finding{Kind: StackUnreadable, Severity: Unknown, Word: "Stack data unreadable",
			Reason: "Auto-deploy, triggers and schedules skip it. Its containers may still run.", Subject: of(j.at(s.Host, s.Name)), Since: j.now, SinceIs: Judged})
	}
	return out
}

// notJudged is every source, and every host's part of one, that was not read.
func (j *judging) notJudged() (out []NotJudged) {
	source := func(s Source, read Read) {
		if read != Done {
			out = append(out, NotJudged{Source: s, Failed: read == Failed})
		}
	}
	source(SourceStacks, j.StacksRead)
	source(SourceHosts, j.HostsRead)
	source(SourceDeploys, j.DeploysRead)
	source(SourceAutoDeploys, j.AutoDeploysRead)
	source(SourceWaiting, j.WaitingRead)
	source(SourceMoves, j.MovesRead)
	source(SourceStackBackups, j.StackBackupsRead)
	source(SourceTriggers, j.TriggersRead)
	source(SourceDeliveries, j.DeliveriesRead)
	source(SourceAlerts, j.AlertsRead)
	source(SourceBackups, j.BackupsRead)
	audited := Unread
	if j.Audit != nil {
		audited = Done
	}
	source(SourceAudit, audited)

	host := func(s Source, id, name string, failed bool) {
		out = append(out, NotJudged{Source: s, Host: id, HostName: name, Failed: failed})
	}
	if j.ContainersRead != Done {
		host(SourceContainers, hostdeploy.LocalHost, j.Machine, j.ContainersRead == Failed)
	}
	if j.Disks[hostdeploy.LocalHost] == nil {
		host(SourceDisk, hostdeploy.LocalHost, j.Machine, false)
	}
	// A host's runs are not judged where those of any of its stacks are not.
	unread := map[string]bool{}
	for _, s := range j.Stacks {
		if runs, ok := j.JobRuns[s.ID]; ok && !runs.Current {
			id := cmp.Or(s.Host, hostdeploy.LocalHost)
			unread[id] = unread[id] || runs.Failed
		}
	}
	for _, id := range slices.Sorted(maps.Keys(unread)) {
		name := j.Machine
		if i := slices.IndexFunc(j.Hosts, func(h hosts.Host) bool { return h.ID == id }); i >= 0 {
			name = j.Hosts[i].Name
		} else if id != hostdeploy.LocalHost {
			name = ""
		}
		host(SourceJobRuns, id, name, unread[id])
	}
	for _, h := range j.Hosts {
		read := j.HostContainers[h.ID]
		// Without the stacks a host's containers cannot be told apart.
		if !usable(h) || read.State != fleet.Known || j.StacksRead == Failed {
			host(SourceContainers, h.ID, h.Name, read.Why != "")
		}
		// The disk of a host that is not used, or whose containers' read failed,
		// is not judged either.
		if j.Disks[h.ID] == nil || !usable(h) || read.Why != "" {
			host(SourceDisk, h.ID, h.Name, false)
		}
	}
	return out
}
