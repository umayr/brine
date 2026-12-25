package webhooks

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// An app that was running and breaks by itself. The samples of containers say
// which services are broken; this decides when that is worth an event, and when
// it is over.

const appSchema = `CREATE TABLE IF NOT EXISTS broken_apps(stack TEXT NOT NULL,target TEXT NOT NULL,value BLOB NOT NULL,PRIMARY KEY(stack,target));`

const (
	// brokenAfter is how long a service is broken before it is told.
	brokenAfter = 2 * time.Minute
	// calmAfter is how long nothing is wrong before an app is called fine. It
	// is longer, so that one that breaks again and again is told once.
	calmAfter = 5 * time.Minute
	// maxBrokenApps bounds what is remembered.
	maxBrokenApps = 1000
)

// AppSample is what one read of a target's containers says of one stack.
type AppSample struct {
	Stack Resource
	// Broken are the services with a broken container, Running those with a
	// running one.
	Broken, Running []string
	// Unknown says that something of the stack could not be judged.
	Unknown bool
	// Held says whether a request on the stack is open. It is asked only of a
	// stack that has something to tell.
	Held func() bool
}

type appSight struct {
	since map[string]time.Time // by broken service
	calm  time.Time
}

// brokenApp is what was told and is not over.
type brokenApp struct {
	Stack    Resource `json:"stack"`
	Services []string `json:"services"`
}

// ForgetApps starts the times of a target's apps again: it could not be read,
// so nothing is known to have lasted.
func (s *Service) ForgetApps(targetID string) {
	s.appsMu.Lock()
	defer s.appsMu.Unlock()
	delete(s.apps, targetID)
}

// WatchApps takes one read of every stack of a target. It publishes
// stack.broken when a service has been broken for brokenAfter and was not told
// of, and stack.recovered when the services that were told of run again and
// nothing has been wrong for calmAfter. An app that is stopped or gone instead
// is forgotten and nothing is said.
func (s *Service) WatchApps(ctx context.Context, target Resource, samples []AppSample) error {
	s.appsMu.Lock()
	defer s.appsMu.Unlock()
	told, e := s.brokenApps(ctx, target.ID)
	if e != nil {
		return e
	}
	listed := map[string]bool{}
	for _, a := range samples {
		listed[a.Stack.ID] = true
	}
	// A stack that was deleted or moved away has no containers here.
	for id, was := range told {
		if !listed[id] {
			samples = append(samples, AppSample{Stack: was.Stack})
		}
	}
	if s.apps == nil {
		s.apps = map[string]map[string]*appSight{}
	}
	before, now := s.apps[target.ID], s.now()
	sights := map[string]*appSight{}
	s.apps[target.ID] = sights
	for _, a := range samples {
		was, known := told[a.Stack.ID]
		if !known && len(a.Broken) == 0 || a.Held != nil && a.Held() {
			continue
		}
		sight := &appSight{since: map[string]time.Time{}}
		sights[a.Stack.ID] = sight
		old := before[a.Stack.ID]
		if old == nil {
			old = &appSight{}
		}
		var due []string
		for _, service := range a.Broken {
			since, ok := old.since[service]
			if !ok {
				since = now
			}
			sight.since[service] = since
			if now.Sub(since) >= brokenAfter {
				due = append(due, service)
			}
		}
		slices.Sort(due)
		due = slices.Compact(due)
		if slices.ContainsFunc(due, func(service string) bool { return !slices.Contains(was.Services, service) }) {
			all := append(slices.Clone(was.Services), due...)
			slices.Sort(all)
			if e = s.tellApp(ctx, "stack.broken", a.Stack, target, due, slices.Compact(all)); e != nil {
				return e
			}
			continue
		}
		if !known || len(a.Broken) > 0 || a.Unknown {
			continue
		}
		if sight.calm = old.calm; sight.calm.IsZero() {
			sight.calm = now
		}
		if now.Sub(sight.calm) < calmAfter {
			continue
		}
		event := "stack.recovered"
		if slices.ContainsFunc(was.Services, func(service string) bool { return !slices.Contains(a.Running, service) }) {
			event = "" // stopped or removed, which is not fine
		}
		if e = s.tellApp(ctx, event, a.Stack, target, was.Services, nil); e != nil {
			return e
		}
		delete(sights, a.Stack.ID)
	}
	return nil
}

func (s *Service) brokenApps(ctx context.Context, targetID string) (map[string]brokenApp, error) {
	rows, e := s.db.QueryContext(ctx, "SELECT stack,value FROM broken_apps WHERE target=?", targetID)
	if e != nil {
		return nil, storage(e)
	}
	defer rows.Close()
	out := map[string]brokenApp{}
	for rows.Next() {
		var id string
		var value []byte
		var app brokenApp
		// A damaged row may be told again, never taken as fine.
		if e := rows.Scan(&id, &value); e != nil {
			return nil, storage(e)
		}
		if json.Unmarshal(value, &app) == nil && app.Stack.ID == id {
			out[id] = app
		}
	}
	if e := rows.Err(); e != nil {
		return nil, storage(e)
	}
	return out, nil
}

// tellApp publishes what became of an app and remembers it in one step. keep
// are the services that are told of now; none forgets the app. An empty event
// says nothing and only forgets.
func (s *Service) tellApp(ctx context.Context, event string, stack, target Resource, services, keep []string) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return storage(e)
	}
	defer tx.Rollback()
	if event == "" {
		s.recordAlerts(ctx, tx, []alertChange{{clears: []string{appSubject(stack.ID, target.ID)}}})
	} else {
		out := Event{ID: newID("evt_app_"), SchemaVersion: 1, Type: event, OccurredAt: s.now(), Stack: stack, Target: target,
			Services: services[:min(len(services), maxEventServices)]}
		if e = s.publishTx(ctx, tx, out, ""); e != nil {
			return e
		}
	}
	if len(keep) == 0 {
		_, e = tx.ExecContext(ctx, "DELETE FROM broken_apps WHERE stack=? AND target=?", stack.ID, target.ID)
	} else {
		var count int
		if e := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM broken_apps").Scan(&count); e != nil {
			return storage(e)
		}
		if count >= maxBrokenApps {
			return ErrCapacity
		}
		_, e = tx.ExecContext(ctx, "INSERT INTO broken_apps(stack,target,value) VALUES(?,?,?) ON CONFLICT(stack,target) DO UPDATE SET value=excluded.value",
			stack.ID, target.ID, marshal(brokenApp{Stack: stack, Services: keep[:min(len(keep), maxEventServices*4)]}))
	}
	if e == nil {
		e = tx.Commit()
	}
	return storage(e)
}

func appSubject(stackID, targetID string) string {
	return strings.Join([]string{"app", stackID, targetID}, "|")
}
