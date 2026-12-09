package server

import (
	"context"
	"encoding/hex"
	"path/filepath"
	"strings"
	"time"

	"github.com/umayr/brine/internal/procedure"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

// Neither the caller nor the saved schedule supplies a socket address.
func (d *webhookDispatcher) procedureOption() (web.WebhookOption, bool) {
	if d.s.cfg == nil {
		return web.WebhookOption{}, false
	}
	p, rev := d.s.cfg.ProcedureSocket, d.s.cfg.ProcedureRevision
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || len(rev) != 64 || rev != strings.ToLower(rev) {
		return web.WebhookOption{}, false
	}
	if _, e := hex.DecodeString(rev); e != nil {
		return web.WebhookOption{}, false
	}
	return web.WebhookOption{StackID: "procedure_" + rev, StackName: "Offline Procedure / " + rev, TargetID: hookDigest("runner_", p), TargetName: "Private Procedure runner (daily only)", Actions: []string{"procedure"}}, true
}
func (d *webhookDispatcher) validateProcedure(t webhooks.Trigger) error {
	opt, ok := d.procedureOption()
	if !ok || t.Schedule == nil || t.Action != "procedure" || t.StackID != opt.StackID || t.TargetID != opt.TargetID {
		return webhooks.ErrUnsupported
	}
	return nil
}
func (d *webhookDispatcher) executeProcedure(ctx context.Context, t webhooks.Trigger, r webhooks.IncomingRequest) webhooks.TriggerResult {
	result := webhooks.TriggerResult{Status: "rejected", Reason: "admission_denied"}
	if d.validateProcedure(t) != nil || r.TriggerID != t.ID || t.ID == "" {
		return result
	}
	loc, e := time.LoadLocation(t.Schedule.Zone)
	if e != nil {
		return result
	}
	date := r.CreatedAt.In(loc).Format("2006-01-02")
	if r.IdempotencyKey != "daily:"+date {
		return result
	}
	until := r.CreatedAt.Truncate(time.Minute).Add(time.Minute)
	if t.ExpiresAt.Before(until) {
		until = t.ExpiresAt
	}
	if !time.Now().Before(until) {
		return result
	}
	id := procedure.SlotID(t.ID, r.IdempotencyKey)
	result.OperationID = id
	state, e := (procedure.Client{Socket: d.s.cfg.ProcedureSocket}).Run(ctx, id, d.s.cfg.ProcedureRevision, until)
	if e == nil {
		switch state {
		case procedure.Succeeded, procedure.Failed:
			result.Status = "completed"
			result.Outcome = string(state)
			result.Reason = "runner_confirmed"
			return result
		case procedure.Rejected:
			result.Reason = "runner_refused"
			return result
		}
	}
	result.Status = "unknown"
	result.Outcome = "unknown"
	result.Reason = "runner_unconfirmed"
	return result
}
