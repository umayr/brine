package webhooks

import (
	"context"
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
	created             int64
	r                   IncomingRequest
	t                   Trigger
	readR, readT        bool
}

// setAsideDamaged looks through the queue for records that do not read.
func (s *Service) setAsideDamaged(ctx context.Context) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return storage(e)
	}
	defer tx.Rollback()
	rows, e := tx.QueryContext(ctx, "SELECT id,trigger_id,status,record,binding,created FROM incoming_requests")
	if e != nil {
		return storage(e)
	}
	var damaged []damagedRow
	for rows.Next() {
		var d damagedRow
		if e := rows.Scan(&d.id, &d.trigger, &d.status, &d.record, &d.binding, &d.created); e != nil {
			rows.Close()
			return storage(e)
		}
		d.readR = json.Unmarshal(d.record, &d.r) == nil && d.r.ID == d.id
		d.readT = json.Unmarshal(d.binding, &d.t) == nil && d.t.StackID != ""
		if !d.readR || !d.readT {
			damaged = append(damaged, d)
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return storage(e)
	}
	now := s.now()
	for _, d := range damaged {
		if _, e = tx.ExecContext(ctx, "INSERT INTO incoming_damaged(id,record,binding,status,found) VALUES(?,?,?,?,?)", d.id, d.record, d.binding, d.status, encodeTime(now)); e != nil {
			return storage(e)
		}
		t, known := d.t, d.readT
		if !known && d.readR && d.r.Binding.StackID != "" {
			t, known = d.r.Binding, true
		}
		if known && (d.status == "running" || d.status == "unknown") {
			r := d.r
			if !d.readR {
				r = IncomingRequest{ID: d.id, TriggerID: d.trigger, Binding: t, CreatedAt: time.UnixMilli(d.created).UTC()}
			}
			r.Status, r.Outcome, r.Reason, r.UpdatedAt = "unknown", "unknown", reasonDamaged, now
			_, e = tx.ExecContext(ctx, "UPDATE incoming_requests SET binding=?,record=?,status='unknown',updated=? WHERE id=?", marshal(t), marshal(r), encodeTime(now), d.id)
		} else {
			_, e = tx.ExecContext(ctx, "DELETE FROM incoming_requests WHERE id=?", d.id)
		}
		if e != nil {
			return storage(e)
		}
	}
	if e := tx.Commit(); e != nil {
		return storage(e)
	}
	for _, d := range damaged {
		log.Printf("webhooks: a damaged request record was set aside (id %q, was %q)", d.id, d.status)
	}
	return nil
}

// DamagedRequests is how many records were set aside within the retention time.
func (s *Service) DamagedRequests(ctx context.Context) (n int, e error) {
	if e := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM incoming_damaged").Scan(&n); e != nil {
		return 0, storage(e)
	}
	return n, nil
}
