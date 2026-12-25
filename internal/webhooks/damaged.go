package webhooks

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"time"
)

// A request record that no longer reads is set aside: its bytes are kept here
// and the queue goes on. One that never started is removed from the queue, as
// nothing was sent for it. One that was running, or had no answer, still holds
// its stack as unknown while either of its two copies of the trigger reads.
const damagedSchema = `
CREATE TABLE IF NOT EXISTS incoming_damaged(id TEXT NOT NULL,record BLOB,binding BLOB,status TEXT NOT NULL,found INTEGER NOT NULL);
`

const reasonDamaged = "record_unreadable"

type damagedRow struct {
	id, trigger, status string
	record, binding     []byte
	created             time.Time
	r                   IncomingRequest
	t                   Trigger
	readR, readT        bool
}

// setAsideDamaged looks through the queue for records that do not read.
func (s *requests) setAsideDamaged(ctx context.Context) error {
	var damaged []damagedRow
	e := s.inTx(ctx, func(tx *sql.Tx) error {
		for d, e := range each(ctx, tx, func(d *damagedRow) []any {
			return []any{&d.id, &d.trigger, &d.status, &d.record, &d.binding, timeColumn{&d.created}}
		}, "SELECT id,trigger_id,status,record,binding,created FROM incoming_requests") {
			if e != nil {
				return e
			}
			d.readR = json.Unmarshal(d.record, &d.r) == nil && d.r.ID == d.id
			d.readT = json.Unmarshal(d.binding, &d.t) == nil && d.t.StackID != ""
			if !d.readR || !d.readT {
				damaged = append(damaged, d)
			}
		}
		for _, d := range damaged {
			if e := setAside(ctx, tx, d, s.now()); e != nil {
				return e
			}
		}
		return nil
	})
	if e != nil {
		return e
	}
	for _, d := range damaged {
		log.Printf("webhooks: a damaged request record was set aside (id %q, was %q)", d.id, d.status)
	}
	return nil
}

func setAside(ctx context.Context, tx *sql.Tx, d damagedRow, now time.Time) error {
	if e := write(ctx, tx, "INSERT INTO incoming_damaged(id,record,binding,status,found) VALUES(?,?,?,?,?)", d.id, d.record, d.binding, d.status, encodeTime(now)); e != nil {
		return e
	}
	var t Trigger
	if d.readT {
		t = d.t
	} else if d.readR {
		t = d.r.Binding
	}
	if t.StackID == "" || d.status != "running" && d.status != "unknown" {
		return write(ctx, tx, "DELETE FROM incoming_requests WHERE id=?", d.id)
	}
	r := d.r
	if !d.readR {
		r = IncomingRequest{ID: d.id, TriggerID: d.trigger, Binding: t, CreatedAt: d.created}
	}
	r.Status, r.Outcome, r.Reason, r.UpdatedAt = "unknown", "unknown", reasonDamaged, now
	if e := write(ctx, tx, "UPDATE incoming_requests SET binding=? WHERE id=?", marshal(t), d.id); e != nil {
		return e
	}
	return saveRequest(ctx, tx, r, d.status)
}

// DamagedRequests is how many records were set aside within the retention time.
func (s *requests) DamagedRequests(ctx context.Context) (int, error) {
	return count(ctx, s.db, "SELECT COUNT(*) FROM incoming_damaged")
}
