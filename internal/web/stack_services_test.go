package web

import (
	"testing"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/updates"
)

// A row says nothing of a container that simply runs, and of any other what is
// wrong, why, and where its last log lines are read.
func TestServiceRowWords(t *testing.T) {
	health := func(s string) *string { return &s }
	const lines = "/web/stacks/local/web/logs?follow=0&tail=8&container=web-app-1"
	for name, c := range map[string]struct {
		container                engine.ContainerInfo
		stale                    bool
		mark, words, why, linked string
	}{
		"running":      {container: ci("web-app-1", "app", "running", "Up 2 days"), mark: levelOK},
		"crashed":      {container: ci("web-app-1", "app", "exited", "Exited (1) 18 minutes ago"), mark: levelWrong, words: "crashed 18 min ago", why: "Exit 1.", linked: lines},
		"restarting":   {container: ci("web-app-1", "app", "restarting", "Restarting (1) 5 seconds ago"), mark: levelWrong, words: "restarting", why: "It ends, and the engine starts it again.", linked: lines},
		"not known":    {container: ci("web-app-1", "app", "unknown", ""), mark: levelUnknown, words: "state not known"},
		"last report":  {container: ci("web-app-1", "app", "running", "Up 2 days"), stale: true, mark: levelUnknown, words: "last reported running"},
		"last crashed": {container: ci("web-app-1", "app", "exited", "Exited (1) 18 minutes ago"), stale: true, mark: levelUnknown, words: "last reported crashed 18 min ago", why: "Exit 1."},
	} {
		t.Run(name, func(t *testing.T) {
			row := newServiceRow(c.container, "local/web", c.stale)
			if row.Mark != c.mark || row.Words != c.words || row.Why != c.why || row.Lines != c.linked {
				t.Errorf("got mark %q, words %q, why %q, lines %q", row.Mark, row.Words, row.Why, row.Lines)
			}
		})
	}
	sick := ci("web-app-1", "app", "running", "Up 2 days (unhealthy)")
	sick.HealthStatus = health("unhealthy")
	if row := newServiceRow(sick, "local/web", false); row.Mark != levelWrong || row.Words != "unhealthy" || row.Health != "unhealthy" || row.Up != "2 days" {
		t.Errorf("unhealthy: %+v", row)
	}
}

// A row names the newest version short of a major one, a newer image of the
// same tag where that is all there is, and says when it cannot tell.
func TestRowUpdate(t *testing.T) {
	versions := func(state string, newer ...updates.Newer) *updates.Version {
		return &updates.Version{State: state, Newer: newer, Reason: "the registry needs a login"}
	}
	patch, minor, major := updates.Newer{Tag: "11.4.1", Step: "patch"}, updates.Newer{Tag: "11.5", Step: "minor"}, updates.Newer{Tag: "12.0", Step: "major"}
	for name, c := range map[string]struct {
		service     updates.Service
		to, unclear string
	}{
		"minor":           {updates.Service{Versions: versions(updates.Available, patch, minor, major)}, "11.5", ""},
		"only major":      {updates.Service{Versions: versions(updates.Available, major)}, "12.0", ""},
		"same tag":        {updates.Service{State: updates.Available}, "new image", ""},
		"nothing newer":   {updates.Service{State: updates.Current}, "", ""},
		"cannot tell":     {updates.Service{State: updates.CannotTell, Reason: "no tag"}, "", "no tag"},
		"versions unread": {updates.Service{State: updates.Current, Versions: versions(updates.CannotTell)}, "", "the registry needs a login"},
	} {
		t.Run(name, func(t *testing.T) {
			u := &rowUpdate{Service: c.service}
			if u.To() != c.to || u.Unclear() != c.unclear {
				t.Errorf("to %q, unclear %q", u.To(), u.Unclear())
			}
		})
	}
}
