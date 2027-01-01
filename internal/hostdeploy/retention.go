package hostdeploy

import (
	"context"
	"fmt"
	"log"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/store"
)

// keptRecords is how many of a stack's newest resolved records are always kept.
const keptRecords = 20

// keptFailedRuns is how many of the newest scheduled starts of a job, and
// scheduled saves of the same services, that did not succeed are kept, besides
// the newest and the newest save that succeeded.
const keptFailedRuns = 20

// retire drops what a stack no longer needs, once a request Brine sent has its
// final answer: old records, and after a deploy that succeeded the project copies on
// the host that no kept record uses. Nothing here changes a request's outcome,
// and what fails is tried again after the next one. The caller holds the
// stack's lock, so no upload or record is made meanwhile.
func (s *Service) retire(r *Record) {
	ctx, cancel := context.WithTimeout(context.Background(), volumesTimeout)
	defer cancel()
	if err := s.prune(ctx, r.StackID); err != nil {
		log.Printf("host deploy: stack %q: old records and project copies are kept: %v", r.Stack, err)
		return
	}
	if r.Succeeded() {
		if err := s.removeCopies(ctx, r.StackID, r.Host); err != nil {
			log.Printf("host deploy: stack %q: old project copies are kept: %v", r.Stack, err)
		}
	}
}

// prune removes the records of a stack that are old and that nothing needs. A
// record that cannot be read may refer to any other, so then none is removed.
func (s *Service) prune(ctx context.Context, stack store.StackID) error {
	all, err := s.Store.List(stack)
	if err != nil {
		return err
	}
	noted, err := s.Store.Noted(stack)
	if err != nil {
		return err
	}
	kept := needed(all, noted)
	s.keepSaved(ctx, stack, all, kept)

	dir, err := s.Store.stackDir(stack)
	if err != nil {
		return err
	}
	want := says(all, noted)
	rest := all
	for _, r := range slices.Backward(all) {
		if kept[r.RequestID] {
			continue
		}
		// A record goes only if the others say the same without it: an old
		// success can be what ended an unknown restore or a stuck removal.
		without := slices.DeleteFunc(slices.Clone(rest), func(o *Record) bool { return o == r })
		if says(without, noted) != want {
			continue
		}
		if err := s.Store.remove(filepath.Join(dir, r.RequestID+".json")); err != nil {
			return err
		}
		rest = without
	}
	return nil
}

// needed are the records, of all newest first, that are kept for their own
// sake: the newest resolved ones, every unresolved or reviewed one, those that
// say what is on each host now, and the deploys those were made from. Scheduled
// starts are counted by job and scheduled saves by their services, apart, as
// there may be many a day.
func needed(all []*Record, noted Noted) map[string]bool {
	kept := map[string]bool{}
	byID := map[string]*Record{}
	hosts := map[string][]*Record{}
	resolved := 0
	// started are the jobs whose newest scheduled start was seen, and failed how
	// many of each did not succeed.
	started, failed := map[string]bool{}, map[string]int{}
	// saved are the services whose newest scheduled save was seen, and whose
	// newest that succeeded.
	saved, succeeded := map[string]bool{}, map[string]bool{}
	for _, r := range all {
		byID[r.RequestID] = r
		hosts[r.Host] = append(hosts[r.Host], r)
		switch {
		case r.State == StateReviewed || r.Unresolved():
			kept[r.RequestID], kept[r.GoBack] = true, true
		case r.Scheduled && r.ActionName() == ActionJobStart:
			job := jobName(r)
			if !started[job] {
				started[job], kept[r.RequestID] = true, true
			}
			// Succeeded is only ever true of a deploy.
			if r.Outcome != OutcomeSucceeded {
				if failed[job]++; failed[job] <= keptFailedRuns {
					kept[r.RequestID] = true
				}
			}
		case r.Scheduled && r.ActionName() == ActionSave:
			// No job's name has a NUL.
			of := "\x00" + strings.Join(r.SavedNames(), ",")
			if !saved[of] {
				saved[of], kept[r.RequestID] = true, true
			}
			if r.Outcome != OutcomeSucceeded {
				if failed[of]++; failed[of] <= keptFailedRuns {
					kept[r.RequestID] = true
				}
			} else if !succeeded[of] {
				succeeded[of], kept[r.RequestID] = true, true
			}
		case r.PlannedBy == AutomaticPlanner && r.NotNowDeclined() != nil:
			// Automatic work that is told not now is made again every few minutes.
			// Only the newest that still stands is kept, below.
		default:
			if resolved++; resolved <= keptRecords {
				kept[r.RequestID] = true
			}
		}
	}
	first := func(records []*Record, is func(*Record) bool) {
		if i := slices.IndexFunc(records, is); i >= 0 {
			kept[records[i].RequestID] = true
		}
	}
	for host, records := range hosts {
		if r := RunningNow(records); r != nil {
			kept[r.RequestID] = true
		}
		if r := NotNowStanding(records, host); r != nil {
			kept[r.RequestID] = true
		}
		sent := func(r *Record) bool { return r.State != StateReviewed && !r.Fenced }
		first(records, (*Record).Succeeded)
		first(records, func(r *Record) bool { return sent(r) && IsDeploy(r.ActionName()) })
		// What a save goes by: see Service.runningDeploy.
		changed := func(r *Record) bool { return r.State != StateReviewed && !r.LeftNoChange() }
		first(records, func(r *Record) bool { return changed(r) && IsDeploy(r.ActionName()) })
		first(records, func(r *Record) bool { return changed(r) && r.ActionName() == ActionRecover })
		first(records, func(r *Record) bool { return sent(r) && !IsJob(r.ActionName()) && r.ActionName() != ActionSave })
		first(records, func(r *Record) bool {
			switch r.ActionName() {
			case ActionDown, ActionTeardown, ActionRecover:
				return r.Outcome == OutcomeSucceeded
			}
			return false
		})
		for _, u := range noted.With(DataUnknown(records, host), records, host, time.Time{}) {
			kept[u.Base] = true
		}
	}
	for _, id := range slices.Collect(maps.Keys(kept)) {
		for r := byID[id]; r != nil && r.Base != ""; r = byID[r.Base] {
			if kept[r.Base] {
				break
			}
			kept[r.Base] = true
		}
	}
	return kept
}

// says is what the pages and checks conclude from the records, apart from what
// needed keeps by name.
func says(records []*Record, noted Noted) string {
	hosts := map[string][]*Record{}
	for _, r := range records {
		hosts[r.Host] = append(hosts[r.Host], r)
	}
	var out strings.Builder
	for _, host := range slices.Sorted(maps.Keys(hosts)) {
		mine := hosts[host]
		var stuck []string
		for _, x := range StuckRemovals(mine, host) {
			stuck = append(stuck, x.ID+" "+x.State)
		}
		unknown := noted.With(DataUnknown(mine, host), mine, host, time.Time{})
		deployed := slices.ContainsFunc(mine, func(r *Record) bool {
			return r.State != StateReviewed && r.Outcome != OutcomeDeclined && IsDeploy(r.ActionName())
		})
		onHost := slices.ContainsFunc(mine, func(r *Record) bool { return r.State != StateReviewed && r.StackOnHost })
		// A host whose last records go says nothing, as one that never had any.
		no := ""
		if r := NotNowStanding(mine, host); r != nil {
			no = r.RequestID
		}
		if len(unknown) > 0 || len(stuck) > 0 || deployed || onHost || no != "" {
			out.WriteString(fmt.Sprintf("%q %+v %v %t %t %s\n", host, unknown, stuck, deployed, onHost, no))
		}
	}
	return out.String()
}

// keepSaved keeps the records whose request saved data the host still has: they
// are what vouches that the snapshot is this stack's, and what a restore runs.
// A host that cannot be asked keeps every record that may have saved.
func (s *Service) keepSaved(ctx context.Context, stack store.StackID, all []*Record, kept map[string]bool) {
	name, gone := s.nameOf(stack)
	hosts := map[string][]*Record{}
	for _, r := range all {
		if !kept[r.RequestID] && mayHaveSaved(r) {
			hosts[r.Host] = append(hosts[r.Host], r)
		}
	}
	for host, records := range hosts {
		var list []*agentapi.DataSnapshot
		c, err := s.Dir.Client(host)
		if err == nil {
			err = gone
		}
		if err == nil {
			list, err = listSnapshots(ctx, c, name)
		}
		if err != nil {
			log.Printf("host deploy: stack %q: records that saved data are kept: the host was not read: %v", stack, err)
		}
		for _, r := range records {
			if err != nil || slices.ContainsFunc(list, func(x *agentapi.DataSnapshot) bool {
				return x.GetState() != "removed" && x.GetRequestId() == r.RequestID
			}) {
				kept[r.RequestID] = true
			}
		}
	}
}

// mayHaveSaved reports whether the request can have saved data: its plan had a
// snapshot step, or its result names one. A declined one ran nothing.
func mayHaveSaved(r *Record) bool {
	if r.Outcome == OutcomeDeclined || r.Fenced {
		return false
	}
	plan, err := PlanOf(r)
	return err != nil || len(plan.GetSnapshots()) > 0 || len(SnapshotResults(r)) > 0
}

// removeCopies removes the stack's project copies on the host that no record
// uses. The agent itself refuses the one its last deploy used and those of
// running requests.
func (s *Service) removeCopies(ctx context.Context, stack store.StackID, host string) error {
	records, err := s.Store.List(stack)
	if err != nil {
		return err
	}
	used := map[string]bool{}
	for _, r := range records {
		used[r.SnapshotID] = true
	}
	name, err := s.nameOf(stack)
	if err != nil {
		return err
	}
	c, err := s.Dir.Client(host)
	if err != nil {
		return err
	}
	list, err := c.ListSnapshots(ctx, &agentapi.ListSnapshotsRequest{Stack: name})
	if err != nil {
		return err
	}
	for _, x := range list.GetSnapshots() {
		if x.GetStack() != name || x.GetCurrent() || len(x.GetInUseBy()) > 0 || used[x.GetSnapshotId()] {
			continue
		}
		if _, err := c.RemoveSnapshot(ctx, &agentapi.RemoveSnapshotRequest{SnapshotId: x.GetSnapshotId()}); err != nil {
			log.Printf("host deploy: stack %q: a project copy was not removed: %v", stack, err)
		}
	}
	return nil
}
