package audit

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// What a role below owner does is kept in its own files: however much of it
// there is, it pushes out only its own older entries, and nothing is left
// unwritten. The log reads as one, by time.
func TestAFloodPushesOutOnlyItsOwnRole(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := Open(dir, MinMaxBytes)
	at := time.Now().Add(-time.Hour)
	send := func(actor, below, action string) {
		at = at.Add(time.Millisecond)
		s.Record(Entry{Time: at, Actor: actor, Below: below, Action: action, Result: ResultAccepted, Status: 200})
	}
	send("owner", "", "credentials.update")
	send("alice", "deployer", "stack.deploy")
	for range 2000 {
		send("vic", "viewer", "person.token")
	}
	for range 2000 {
		send("alice", "deployer", "stack.start")
	}
	s = Open(dir, MinMaxBytes) // and after a restart
	send("alice", "deployer", "stack.deploy")

	read := func(filter string) []Entry {
		page, err := s.Read(filter, 0, 100000)
		if err != nil || page.Status.Dropped != 0 || page.Status.Throttled != 0 {
			t.Fatal(err, page.Status)
		}
		return page.Entries
	}
	all := read("")
	if got := read("credentials.update"); len(got) != 1 {
		t.Error("the owner's entry:", got)
	}
	if got := read("stack.deploy"); len(got) != 1 || !got[0].Time.Equal(all[0].Time) {
		t.Error("the deployer's next deploy is not the newest entry:", got, all[0])
	}
	if len(read("vic")) == 0 {
		t.Error("the deployer's flood pushed the viewer's entries out")
	}
	if !slices.IsSortedFunc(all, func(a, b Entry) int { return b.Time.Compare(a.Time) }) || all[len(all)-1].Actor != "owner" {
		t.Error("not one list by time")
	}
	page, err := s.Read("", 3, 2)
	if err != nil || page.Total != len(all) || len(page.Entries) != 2 || !page.Entries[0].Time.Equal(all[3].Time) {
		t.Error("a later page:", page.Total, len(all), page.Entries, err)
	}

	var export strings.Builder
	if err := s.Export(&export); err != nil {
		t.Fatal(err)
	}
	var exported []time.Time
	for line := range strings.Lines(export.String()) {
		var e Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err, line)
		}
		exported = append(exported, e.Time)
	}
	if len(exported) != len(all) || !slices.IsSortedFunc(exported, time.Time.Compare) {
		t.Error("export:", len(exported), len(all))
	}

	// A backup has each journal in its own file, so that a restore is the same.
	restored := t.TempDir()
	for path, copyTo := range s.Backups() {
		if err := copyTo(t.Context(), filepath.Join(restored, filepath.Base(path))); err != nil {
			t.Fatal(err)
		}
	}
	page, err = Open(restored, MinMaxBytes).Read("", 0, 100000)
	if err != nil || len(page.Entries) != len(all) {
		t.Error("restored:", len(page.Entries), len(all), err)
	}
}

// One account's refusals are limited by themselves.
func TestRefusalsAreLimitedByActor(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), 0)
	refuse := func(actor string) {
		s.Record(Entry{Time: time.Now(), Actor: actor, Below: "viewer", Refusal: true, Action: "auth.refused", Result: ResultRefused, Status: 403})
	}
	for range 3 * anonymousBurst {
		refuse("loud")
	}
	refuse("quiet")
	page, err := s.Read("", 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var loud, quiet int
	for _, e := range page.Entries {
		if strings.Contains(e.Actor, "loud") {
			loud++
		} else {
			quiet++
		}
	}
	if loud != anonymousBurst || quiet != 1 {
		t.Fatal(loud, quiet)
	}
}
