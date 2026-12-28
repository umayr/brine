package server

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// alertName names the stack and host of an alert. A stack or host that cannot
// be named is left for the message to say so.
func (s *Server) alertName(_ context.Context, stack, target webhooks.Resource) webhooks.AlertName {
	out := webhooks.AlertName{Stack: stack.Name, Host: target.Name}
	if stack.ID != "" {
		if names, _, err := (&webhookDispatcher{s: s}).ActivityNames(); err == nil {
			out.At = names[stack.ID]
			if _, name, ok := strings.Cut(out.At, "/"); ok && out.Stack == "" {
				out.Stack = name
			}
		}
	}
	if id, ok := strings.CutPrefix(target.ID, hostTargetPrefix); ok {
		name, paired := s.web.PairedHost(id)
		out.HostID, out.Gone = id, !paired
		if s.Hosts.Paired != nil {
			if host, found := s.Hosts.Paired.Get(id); found && host.UpgradeFailed != "" {
				out.Note = "Upgrading its agent did not work."
			}
		}
		if name != "" {
			out.Host = name
		}
	} else if target.ID != "" {
		out.Host = s.web.HostName(hostdeploy.LocalHost)
	}
	return out
}

// alertAutoDeploy records that Git auto-deploy of a stack was refused for
// reason before anything was sent, or with no reason that it was not.
func (s *Server) alertAutoDeploy(ctx context.Context, id store.StackID, reason string) {
	if s.webhooks == nil {
		return
	}
	st, err := s.Stacks.Get(id)
	if err != nil {
		return
	}
	sid := webhookStackID(st)
	if sid == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if reason == "" {
		err = s.webhooks.AutoDeployPassed(ctx, sid)
	} else {
		target := webhooks.Resource{ID: (&webhookDispatcher{s: s}).localTargetID(), Kind: "local"}
		if st.Host != "" {
			target = webhooks.Resource{ID: hostTargetID(st.Host), Name: s.web.HostName(st.Host), Kind: "host"}
		}
		err = s.webhooks.AutoDeployRefused(ctx, webhooks.Resource{ID: sid, Name: st.Name, Kind: "stack"}, target, reason)
	}
	if err != nil {
		log.Print("alerts: an automatic deploy's refusal could not be recorded")
	}
}

// alertBackup records how a backup of Brine's own state ended.
func (s *Server) alertBackup(record backup.Record) {
	if s.webhooks == nil {
		return
	}
	event := webhooks.Event{ID: webhooks.NewOperationID(), SchemaVersion: 1, Type: "brine.backup_failed", OccurredAt: time.Now().UTC()}
	if record.Result == backup.Succeeded {
		event.Type = "brine.backup_succeeded"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.webhooks.Publish(ctx, event); err != nil {
		log.Print("alerts: the backup's result could not be recorded")
	}
}
