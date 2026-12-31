package server

import (
	"cmp"
	"net/http"
	"strings"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/store"
)

// scheduleFile keeps what Brine knows of the job schedules.
const scheduleFile = "job-schedules.json"

// recordScheduledStart records in the audit log a job that is started by its
// schedule, as a person's own run of it would be, and returns what records how
// that went.
func (s *Server) recordScheduledStart(stack *store.Stack, job string) func(started bool) {
	return s.recordScheduled(stack, "stack.job", stack.Name+"/"+job)
}

// recordScheduledSave is recordScheduledStart for a save of services' data.
func (s *Server) recordScheduledSave(stack *store.Stack, services []string) func(started bool) {
	return s.recordScheduled(stack, "stack.backup.run", stack.Name+"/"+strings.Join(services, ", "))
}

func (s *Server) recordScheduled(stack *store.Stack, action, object string) func(started bool) {
	e := audit.Entry{Time: time.Now(), Actor: "schedule", Action: action, Object: object,
		Stack: stack.Name, StackID: stack.ID, Host: cmp.Or(stack.Host, audit.LocalHost), Result: audit.ResultStarted, Op: audit.NewOp()}
	s.audit.Record(e)
	return func(started bool) {
		e.Time, e.Result, e.Status = time.Now(), audit.ResultAccepted, http.StatusOK
		if !started {
			e.Result, e.Status = audit.ResultInvalid, http.StatusConflict
		}
		s.audit.Record(e)
	}
}
