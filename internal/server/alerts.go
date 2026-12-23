package server

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/webhooks"
)

// alertName names the stack and host of an alert. A stack or host that cannot
// be named is left for the message to say so.
func (s *Server) alertName(_ context.Context, stack, target webhooks.Resource) webhooks.AlertName {
	out := webhooks.AlertName{Stack: stack.Name, Host: target.Name}
	if out.Stack == "" && stack.ID != "" {
		if names, _, err := (&webhookDispatcher{s: s}).ActivityNames(); err == nil {
			out.Stack = names[stack.ID]
		}
	}
	if id, ok := strings.CutPrefix(target.ID, hostTargetPrefix); ok {
		name, paired := s.web.PairedHost(id)
		out.HostID, out.Gone = id, !paired
		if name != "" {
			out.Host = name
		}
	} else if target.ID != "" {
		out.Host = "this machine"
	}
	return out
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
