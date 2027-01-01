package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// applyRoutines has the settings file's routines beside the saved ones. A stack
// is found by its address at each use; one that is not there is refused when a
// run comes to it, and does not stop the start.
func (s *Server) applyRoutines() error {
	f := s.Settings
	if len(f.Routines) == 0 {
		return nil
	}
	if len(f.Routines) > routines.MaxRoutines {
		return fmt.Errorf("%s: routines: %w", f.Path, routines.ErrFull)
	}
	zone, _, err := s.deploys.TimeZone()
	if err != nil {
		return fmt.Errorf("%s: routines: %w", f.Path, err)
	}
	for _, name := range settingsfile.Names(f.Routines) {
		// With the stacks as they are written: what they are is not asked yet.
		r, err := fileRoutine(name, f.Routines[name], zone, writtenTarget)
		if err == nil {
			err = routines.Check(&r)
		}
		if err == nil && r.Name != name {
			err = errors.New("a name has no spaces around it")
		}
		if err == nil && r.Schedule != nil && s.webhooks == nil {
			err = errors.New("a schedule needs sign-in, and storage that can be opened; Brine's log says more")
		}
		if err != nil {
			return f.Mistake("routines", name, err)
		}
	}
	s.routines.Fix(s.fileRoutines)
	return nil
}

// dropRoutineHooks removes the addresses of routines that are no more. A
// routine of the settings file has its ID of its name, so a later one of that
// name would otherwise be started with the old secret.
func (s *Server) dropRoutineHooks(ctx context.Context) {
	// Routines that cannot be read take no address from any.
	there, err := s.routines.IDs()
	if err != nil {
		return
	}
	hooks, err := s.webhooks.RoutineHooks(ctx)
	for _, hook := range hooks {
		if !there[hook.StackID] {
			err = errors.Join(err, s.webhooks.DeleteRoutineHook(ctx, hook.StackID))
		}
	}
	if err != nil {
		log.Print("The webhook of a routine that is gone could not be removed; it is tried again at the next start")
	}
}

// writtenTarget is a stack that is only what the file writes, which no stack's
// ID is.
func writtenTarget(ref string) routines.Target {
	return routines.Target{Stack: store.StackID("?" + ref), Name: ref}
}

// fileRoutines are the settings file's routines with their stacks as they are
// now.
func (s *Server) fileRoutines() []routines.Routine {
	// A zone that cannot be read leaves schedules invalid, which never start.
	zone, _, _ := s.deploys.TimeZone()
	find := hosts.Finder(s.Stacks, hostNames{s})
	dispatch := &webhookDispatcher{s: s}
	target := func(ref string) routines.Target {
		st, err := find(ref)
		if err != nil {
			return writtenTarget(ref)
		}
		return routines.Target{Stack: st.ID, Name: st.Name, Identity: webhookStackID(st), TargetID: dispatch.BackupTargetID(st)}
	}
	var out []routines.Routine
	for _, name := range settingsfile.Names(s.Settings.Routines) {
		// It was checked at the start.
		if r, err := fileRoutine(name, s.Settings.Routines[name], zone, target); err == nil {
			out = append(out, r)
		}
	}
	return out
}

// fileRoutine is a routine of the settings file, with each stack as target finds
// it. Its ID is of its name, and its version of what it says and of which stacks
// that is, so that a review of another is not started. Written is of its steps
// alone, as they are written.
func fileRoutine(name string, in settingsfile.Routine, zone string, target func(ref string) routines.Target) (routines.Routine, error) {
	sum := sha256.Sum256([]byte(name))
	r := routines.Routine{ID: "rtn_" + hex.EncodeToString(sum[:16]), Name: name}
	if at := in.Schedule; at != nil {
		if at.Zone != "" {
			zone = at.Zone
		}
		r.Schedule = &webhooks.DailySchedule{At: at.At, Day: at.Day, Zone: zone}
	}
	// Where a stack deploys is left out of the version: a host that is paired
	// again does not make it another routine.
	var says []string
	for _, step := range in.Steps {
		next := routines.Step{OnFailure: step.OnFailure}
		for i, list := range step.Lists() {
			if len(*list) == 0 {
				continue
			}
			if next.Action != "" {
				return r, errors.New("a step has one action")
			}
			next.Action = routines.Actions[i]
			for _, ref := range *list {
				job := ""
				if next.Action == routines.Job {
					cut := strings.LastIndex(ref, "/")
					if strings.Count(ref, "/") != 2 || cut == len(ref)-1 {
						return r, fmt.Errorf("write the job %q as host/name/job", ref)
					}
					ref, job = ref[:cut], ref[cut+1:]
				}
				m := target(ref)
				m.Job = job
				next.On = append(next.On, m)
				says = append(says, next.Action, string(m.Stack), m.Identity, job, next.OnFailure)
			}
		}
		if next.Action == "" {
			return r, errors.New("a step has one action, on at least one stack")
		}
		r.Steps = append(r.Steps, next)
		says = append(says, "")
	}
	written, err := json.Marshal(in.Steps)
	if err != nil {
		return r, err
	}
	steps := sha256.Sum256(written)
	r.Written = hex.EncodeToString(steps[:16])
	data, err := json.Marshal([]any{r.Schedule, says, r.Written})
	if err != nil {
		return r, err
	}
	version := sha256.Sum256(data)
	// Of 48 bits, which JSON numbers hold exactly.
	for _, b := range version[:6] {
		r.Version = r.Version<<8 | int(b)
	}
	return r, nil
}
