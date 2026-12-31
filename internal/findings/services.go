package findings

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/umayr/brine/internal/audit"
)

// Delivery is one webhook delivery as persisted.
type Delivery struct {
	ID                              string
	Endpoint, Status, ErrorCategory string
	Attempts, HTTPStatus            int
	At                              time.Time
}

// deliveryFindings is a finding for each endpoint whose newest delivery was
// given up on or is being tried again.
func (j *judging) deliveryFindings() []Finding {
	newest := map[string]Delivery{}
	for _, o := range j.Deliveries {
		if cur, ok := newest[o.Endpoint]; !ok || o.At.After(cur.At) {
			newest[o.Endpoint] = o
		}
	}
	var out []Finding
	for _, endpoint := range slices.Sorted(maps.Keys(newest)) {
		o := newest[endpoint]
		reason := o.ErrorCategory
		if o.HTTPStatus != 0 {
			reason = fmt.Sprintf("HTTP %d", o.HTTPStatus)
			if o.ErrorCategory != "" {
				reason += " · " + o.ErrorCategory
			}
		}
		f := Finding{Severity: Warn, Reason: reason, Subject: Subject{Name: endpoint}, Count: o.Attempts, Since: o.At, SinceIs: since(o.At, Happened), Occurrence: once(o.ID)}
		switch {
		case o.Status == "exhausted":
			f.Kind, f.Word = DeliveryFailed, "Webhook delivery failed"
		case o.Status == "pending" && o.Attempts > 0 && reason != "":
			f.Kind, f.Word = DeliveryRetrying, "Webhook retrying"
		default:
			continue
		}
		if f.Reason == "" {
			f.Reason = "No delivery detail was recorded."
		}
		out = append(out, f)
	}
	return out
}

// judged is a finding of Brine itself, true as of now.
func (j *judging) judged(kind Kind, sev Severity, name, word, reason string) Finding {
	return Finding{Kind: kind, Severity: sev, Word: word, Reason: reason, Subject: Subject{Name: name}, Since: j.now, SinceIs: Judged}
}

func (j *judging) alertFindings() []Finding {
	var out []Finding
	if j.AlertsLost {
		out = append(out, j.judged(AlertLost, Unknown, "Alerts", "An alert was lost", "An alert could not be recorded or sent. Check Brine's log."))
	}
	for _, d := range j.Destinations {
		if d.Broken {
			out = append(out, j.judged(AlertDestinationUnreadable, Unknown, d.Name, "Alert destination unreadable", d.Error))
		} else if d.Error != "" {
			out = append(out, Finding{Kind: AlertsNotDelivered, Severity: Warn, Word: "Alerts not delivered", Reason: d.Error,
				Subject: Subject{Name: d.Name}, Since: d.FailedAt, SinceIs: since(d.FailedAt, Happened)})
		}
	}
	if j.AlertsRead == Failed {
		out = append(out, j.judged(AlertsUnavailable, Unknown, "Alerts", "Unavailable", "The alert destinations could not be read, so none can be assumed to work."))
	}
	return out
}

func (j *judging) auditFindings() []Finding {
	var out []Finding
	if a := j.Audit; a != nil {
		if a.WriteFailed {
			out = append(out, j.judged(AuditWriteFailed, Err, "Audit log", "Cannot record", "The last attempt to write the audit log failed, so recent operations may not be recorded. Operations continue; check disk space and permissions on the host."))
		}
		if a.State == audit.StateUnavailable {
			out = append(out, j.judged(AuditUnavailable, Unknown, "Audit log", "Unavailable", a.Reason+" Operations continue, but their records may be missing."))
		}
	}
	return out
}

func (j *judging) deliveriesUnavailable() []Finding {
	if j.DeliveriesRead != Failed {
		return nil
	}
	return []Finding{j.judged(DeliveriesUnavailable, Unknown, "Webhook delivery history", "Unavailable", "Recorded deliveries could not be read, so none can be assumed fine.")}
}
