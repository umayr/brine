package server

import (
	"cmp"
	"context"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Alerts of what Needs attention lists and no event says. internal/findings
// says what is wrong; here it is only chosen what of it is alerted of, and when
// that can be said to be over.

const (
	findingAlertsInterval = time.Minute
	// engineGrace is how long the engine is unavailable before it is told, as
	// long as a host is gone.
	engineGrace = 5 * time.Minute
)

// alertFindings judges again and again until ctx ends. The first time is after
// one interval, when what was due at the start has had its turn.
func (s *Server) alertFindings(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if err := s.judgeAlerts(ctx); err != nil && ctx.Err() == nil {
			log.Printf("alerts: what needs attention was not recorded: %v", err)
		}
	}
}

// judgeAlerts judges once, where alerts can be sent and are wanted.
func (s *Server) judgeAlerts(ctx context.Context) error {
	hooks := s.hooks()
	if hooks == nil {
		if s.webhooks != nil {
			s.webhooks.ForgetTroubles()
		}
		return nil
	}
	wanted, err := hooks.WantsTroubles(ctx)
	if err != nil || !wanted {
		hooks.ForgetTroubles()
		return err
	}
	facts, judged := s.web.HeldFindings(ctx)
	// A request that is open on a stack, or a move of it, may change what is
	// wrong with its jobs and backup, so nothing is said of them meanwhile.
	held := func(st *store.Stack) bool {
		return s.deploys.Requests.Occupied(st.ID, st.CreatedAt) || s.deploys.Requests.Moving(st.ID) != nil
	}
	troubles, over := troublesOf(facts, judged, held)
	return hooks.WatchTroubles(ctx, troubles, over)
}

// troublesOf is what of the findings is alerted of, and whether a trouble that
// is not among them is over: judged and well, or of what is gone.
func troublesOf(facts findings.Facts, judged findings.Result, held func(*store.Stack) bool) ([]webhooks.Trouble, func(string) bool) {
	stacks, byID := map[store.StackID]*store.Stack{}, map[string]*store.Stack{}
	for _, st := range facts.Stacks {
		stacks[st.ID], byID[webhookStackID(st)] = st, st
	}
	// Asked once, and only of a stack that there is something to say of.
	asked := map[string]bool{}
	isHeld := func(id string) bool {
		answer, ok := asked[id]
		if !ok {
			answer = held(byID[id])
			asked[id] = answer
		}
		return answer
	}
	type source struct {
		what findings.Source
		host string
	}
	unjudged := map[source]bool{}
	for _, n := range judged.NotJudged {
		unjudged[source{n.Source, n.Host}] = true
	}
	read := func(sources ...findings.Source) bool {
		return !slices.ContainsFunc(sources, func(what findings.Source) bool { return unjudged[source{what: what}] })
	}
	// A backup's own finding stands for its job, so a job is judged only where
	// the backups were.
	jobsRead := read(findings.SourceStacks, findings.SourceDeploys, findings.SourceStackBackups)

	var out []webhooks.Trouble
	add := func(t webhooks.Trouble) { out = append(out, t) }
	// ofStack is a trouble of the finding's stack, or false when the stack is
	// gone or something is at work on it.
	ofStack := func(f findings.Finding, of string) (webhooks.Trouble, *store.Stack, bool) {
		st := stacks[f.Subject.StackID]
		if st == nil || f.Other || isHeld(webhookStackID(st)) {
			return webhooks.Trouble{}, nil, false
		}
		target := webhooks.Resource{ID: hostdeploy.LocalHost}
		if st.Host != "" {
			target.ID = hostTargetID(st.Host)
		}
		return webhooks.Trouble{Of: of, Stack: webhooks.Resource{ID: webhookStackID(st), Name: st.Name, Kind: "stack"}, Target: target}, st, true
	}
	for _, f := range judged.Findings {
		switch f.Kind {
		case findings.EngineUnavailable:
			// A paired host's is told with the host.
			if f.Subject.Host == hostdeploy.LocalHost {
				add(webhooks.Trouble{Subject: webhooks.TroubleEngine, Of: webhooks.TroubleEngine, Target: webhooks.Resource{ID: hostdeploy.LocalHost}, After: engineGrace})
			}
		case findings.DiskFull:
			target := webhooks.Resource{ID: hostdeploy.LocalHost}
			if f.Subject.Host != hostdeploy.LocalHost {
				target = webhooks.Resource{ID: hostTargetID(f.Subject.Host), Name: f.Subject.HostName}
			}
			add(webhooks.Trouble{Subject: webhooks.TroubleDisk + "|" + f.Subject.Host, Of: webhooks.TroubleDisk, State: strings.ToLower(f.Word), Target: target})
		case findings.JobFailed, findings.JobUnknown, findings.DeployFailed, findings.DeployUnknown, findings.DeployCancelled,
			findings.ScheduledJobFailed, findings.ScheduledJobUnknown:
			if f.Subject.Job == "" || !jobsRead {
				continue
			}
			t, st, ok := ofStack(f, webhooks.TroubleJob)
			if !ok {
				continue
			}
			t.Subject, t.Job = webhooks.TroubleJob+"|"+t.Stack.ID+"|"+f.Subject.Job, f.Subject.Job
			t.State = "failed"
			if f.Kind == findings.JobUnknown || f.Kind == findings.DeployUnknown || f.Kind == findings.ScheduledJobUnknown {
				t.State = "unknown"
			}
			// A scheduled job that fails again is not news: without its run it is
			// told once, until it is over.
			if !f.Scheduled {
				t.Request, t.Container = f.Request, f.Subject.Container
				if t.Container == "" {
					t.Container = jobContainer(facts, st, f.Subject.Job)
				}
			}
			// A backup's run has the backup's own alert.
			t.Quiet = f.Backup || f.Acknowledged || f.Kind == findings.DeployCancelled
			add(t)
		case findings.StackBackupOverdue, findings.StackBackupMissing:
			t, _, ok := ofStack(f, webhooks.TroubleBackup)
			if !ok {
				continue
			}
			t.Subject, t.State = webhooks.TroubleBackup+"|"+t.Stack.ID, "overdue"
			if f.Kind == findings.StackBackupMissing {
				t.State = "missing"
			}
			for _, b := range facts.StackBackups {
				if b.Stack == f.Subject.Stack {
					t.Unless = webhooks.BackupSubject(t.Stack.ID, b.Schedule.TargetID)
				}
			}
			add(t)
		case findings.BackupOverdue:
			add(webhooks.Trouble{Subject: webhooks.TroubleBackup, Of: webhooks.TroubleBackup, State: "overdue", Unless: webhooks.BackupSubject("", "")})
		}
	}

	over := func(subject string) bool {
		of, rest, _ := strings.Cut(subject, "|")
		switch of {
		case webhooks.TroubleEngine:
			return facts.ContainersRead == findings.Done
		case webhooks.TroubleDisk:
			unpaired := rest != hostdeploy.LocalHost && facts.HostsRead == findings.Done &&
				!slices.ContainsFunc(facts.Hosts, func(h hosts.Host) bool { return h.ID == rest })
			disk := facts.Disks[rest]
			return unpaired || !unjudged[source{findings.SourceDisk, rest}] && disk != nil && !disk.NearlyFull()
		}
		if subject == webhooks.TroubleBackup {
			return read(findings.SourceBackups)
		}
		id, _, _ := strings.Cut(rest, "|")
		st := byID[id]
		if st == nil {
			// One whose data cannot be read is not known to be gone.
			return facts.StacksRead == findings.Done && len(facts.Unreadable) == 0
		}
		if isHeld(id) {
			return false
		}
		if of == webhooks.TroubleBackup {
			return read(findings.SourceStacks, findings.SourceStackBackups)
		}
		host := cmp.Or(st.Host, hostdeploy.LocalHost)
		// A host that is no longer paired is not judged either.
		containersRead := !unjudged[source{findings.SourceContainers, host}] && (st.Host == "" || facts.HostContainers[host].State == fleet.Known)
		return jobsRead && containersRead
	}
	return out, over
}

// jobContainer is the ID of the container the job's last run left, or "" where
// none was read.
func jobContainer(facts findings.Facts, st *store.Stack, job string) string {
	containers := facts.Containers
	if st.Host != "" {
		containers = facts.HostContainers[st.Host].Containers
	}
	i := slices.IndexFunc(containers, func(c engine.ContainerInfo) bool {
		return c.Labels["dill.job-stack"] == st.Name && c.Labels["dill.job-name"] == job
	})
	if i < 0 {
		return ""
	}
	return containers[i].ID
}
