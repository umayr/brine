package hostdeploy

import (
	"encoding/json"
	"sync/atomic"

	"github.com/umayr/brine/internal/agentapi"
)

// decoded is what has been decoded of a record's protojson. It is kept with the
// record the store keeps for one version of a file, so a page that is read again
// and again decodes it once, and it goes when the file changes or is removed.
// Nothing of it is handed out to be changed, and a failed decode is not kept.
type decoded struct {
	// request, plan and result are what was read: a copy of the record whose
	// field a caller replaced is decoded again.
	request, plan, result json.RawMessage

	asked     atomic.Pointer[agentapi.DeployRequest]
	removals  atomic.Pointer[[]*agentapi.PlannedRemoval]
	snapshots atomic.Pointer[[]SnapshotResult]
}

// isStill reports whether now is the bytes that were read, rather than others
// put in their place.
func isStill(read, now json.RawMessage) bool {
	return len(now) > 0 && len(read) == len(now) && &read[0] == &now[0]
}

// peek is request() for reading only: what it returns is shared.
func (r *Record) peek() *agentapi.DeployRequest {
	d := r.decoded
	if d == nil || !isStill(d.request, r.Request) {
		return r.request()
	}
	if req := d.asked.Load(); req != nil {
		return req
	}
	req := r.request()
	if req != nil {
		d.asked.Store(req)
	}
	return req
}

// removals are those of the record's plan, and false when it cannot be read.
// They are shared, for reading only.
func (r *Record) removals() ([]*agentapi.PlannedRemoval, bool) {
	d := r.decoded
	if d != nil && isStill(d.plan, r.Plan) {
		if kept := d.removals.Load(); kept != nil {
			return *kept, true
		}
	}
	plan, err := PlanOf(r)
	if err != nil {
		return nil, false
	}
	out := plan.GetRemovals()
	if d != nil && isStill(d.plan, r.Plan) {
		d.removals.Store(&out)
	}
	return out, true
}
