package webhooks

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/settingsfile"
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
	// Broken are the services with a broken container, each with the word the
	// pages say of it. Running are those with a running one.
	Broken  map[string]string
	Running []string
	// Unknown says that something of the stack could not be judged.
	Unknown bool
	// Held says whether a request on the stack is open. It is asked only of a
	// stack that has something to tell.
	Held func() bool
}

// apps are the apps in trouble, and what Brine may do for them.
type apps struct {
	*database
	outbox *outbox
	file   settingsfile.Reliability // read in place of what is saved
	mu     sync.Mutex
	seen   map[string]map[string]*appSight // by target and stack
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
func (s *apps) ForgetApps(targetID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.seen, targetID)
}

// WatchApps takes one read of every stack of a target. It publishes
// stack.broken when a service has been broken for brokenAfter and was not told
// of, and stack.recovered when the services that were told of run again and
// nothing has been wrong for calmAfter. An app that is stopped or gone instead
// is forgotten and nothing is said.
func (s *apps) WatchApps(ctx context.Context, target Resource, samples []AppSample) error {
	s.mu.Lock()
	defer s.mu.Unlock()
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
	if s.seen == nil {
		s.seen = map[string]map[string]*appSight{}
	}
	before, now := s.seen[target.ID], s.now()
	sights := map[string]*appSight{}
	s.seen[target.ID] = sights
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
		for service := range a.Broken {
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
		if slices.ContainsFunc(due, func(service string) bool { return !slices.Contains(was.Services, service) }) {
			all := append(slices.Clone(was.Services), due...)
			slices.Sort(all)
			words := make([]string, len(due))
			for i, service := range due {
				words[i] = a.Broken[service]
			}
			if e = s.tellApp(ctx, "stack.broken", a.Stack, target, due, words, slices.Compact(all)); e != nil {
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
		if e = s.tellApp(ctx, event, a.Stack, target, was.Services, nil, nil); e != nil {
			return e
		}
		delete(sights, a.Stack.ID)
	}
	return nil
}

func (s *apps) brokenApps(ctx context.Context, targetID string) (map[string]brokenApp, error) {
	type row struct {
		id    string
		value []byte
	}
	rows, e := all(ctx, s.db, func(r *row) []any { return []any{&r.id, &r.value} }, "SELECT stack,value FROM broken_apps WHERE target=?", targetID)
	out := map[string]brokenApp{}
	for _, r := range rows {
		var app brokenApp
		// A damaged row may be told again, never taken as fine.
		if json.Unmarshal(r.value, &app) == nil && app.Stack.ID == r.id {
			out[r.id] = app
		}
	}
	return out, e
}

// tellApp publishes what became of an app and remembers it in one step. words
// are what is wrong with each of services, when that is what is told. keep are
// the services that are told of now; none forgets the app. An empty event says
// nothing and only forgets.
func (s *apps) tellApp(ctx context.Context, event string, stack, target Resource, services, words, keep []string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if event == "" {
			s.outbox.alerts.recordAlerts(ctx, tx, []alertChange{{clears: []string{appSubject(stack.ID, target.ID)}}})
		} else if e := s.publishApp(ctx, tx, event, stack, target, "", services, words); e != nil {
			return e
		}
		if len(keep) == 0 {
			return write(ctx, tx, "DELETE FROM broken_apps WHERE stack=? AND target=?", stack.ID, target.ID)
		}
		if n, e := count(ctx, tx, "SELECT COUNT(*) FROM broken_apps"); e != nil || n >= maxBrokenApps {
			return cmp.Or(e, ErrCapacity)
		}
		return write(ctx, tx, "INSERT INTO broken_apps(stack,target,value) VALUES(?,?,?) ON CONFLICT(stack,target) DO UPDATE SET value=excluded.value",
			stack.ID, target.ID, marshal(brokenApp{Stack: stack, Services: keep[:min(len(keep), maxEventServices*4)]}))
	})
}

func (s *apps) publishApp(ctx context.Context, tx *sql.Tx, event string, stack, target Resource, reason string, services, words []string) error {
	return s.outbox.publishTx(ctx, tx, Event{ID: newID("evt_app_"), SchemaVersion: 1, Type: event, OccurredAt: s.now(), Stack: stack, Target: target, Reason: reason,
		Services: services[:min(len(services), maxEventServices)], ServiceWords: words[:min(len(words), maxEventServices)]}, "")
}

func appSubject(stackID, targetID string) string {
	return strings.Join([]string{"app", stackID, targetID}, "|")
}
